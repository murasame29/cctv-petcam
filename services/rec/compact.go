package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

var secondaryKey = regexp.MustCompile("^[a-zA-Z0-9-]+/session-b-[0-9]+/[0-9]+[.]ts$")
var primaryKey = regexp.MustCompile("^[a-zA-Z0-9-]+/session-[0-9]+/[0-9]+[.]ts$")

// Compare compressed video packets, ignoring transport timestamps and TS headers.
func packetHashes(ctx context.Context, path string, size int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return nil, errors.New("segment size or type mismatch")
	}
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_packets", "-show_data_hash", "sha256", "-show_entries", "packet=data_hash", "-of", "json", path)
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	out, err := cmd.Output()
	if diagnostics.Len() > 0 {
		return nil, errors.New("ffprobe reported a media error")
	}
	if err != nil {
		return nil, err
	}
	var data struct {
		Packets []struct {
			Hash string `json:"data_hash"`
		}
	}
	if err = json.Unmarshal(out, &data); err != nil {
		return nil, err
	}
	if len(data.Packets) == 0 {
		return nil, errors.New("empty video")
	}
	var hashes bytes.Buffer
	for _, p := range data.Packets {
		if len(p.Hash) != 71 || !strings.HasPrefix(p.Hash, "SHA256:") {
			return nil, errors.New("invalid packet hash")
		}
		hashes.WriteString(p.Hash)
		hashes.WriteByte('\n')
	}
	return hashes.Bytes(), nil
}

type compactor struct {
	db                 *sql.DB
	primary, secondary string
	apply              bool
}

func (c compactor) compact(ctx context.Context, key string) error {
	if !secondaryKey.MatchString(key) {
		return nil
	}
	var uid string
	var start, end time.Time
	var size int64
	err := c.db.QueryRowContext(ctx, `SELECT camera_uid,start_at,end_at,size_bytes FROM recording_segments
 WHERE storage_key=$1 AND start_at IS NOT NULL AND pruned_at IS NULL
 AND completed_at < now()-interval '1 hour'`, key).Scan(&uid, &start, &end, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.HasPrefix(key, uid+"/") {
		return errors.New("camera mismatch")
	}
	path := filepath.Join(c.secondary, key)
	marker := path + ".sent"
	if _, err = os.Stat(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil {
		return nil
	}
	backup, err := packetHashes(ctx, path, size)
	if errors.Is(err, os.ErrNotExist) && c.apply {
		return c.finish(ctx, key, marker)
	}
	if err != nil {
		return err
	}
	rows, err := c.db.QueryContext(ctx, `SELECT storage_key,start_at,end_at,size_bytes FROM recording_segments
 WHERE camera_uid=$1 AND start_at<$2 AND end_at>$3 AND pruned_at IS NULL ORDER BY start_at,storage_key`, uid, end, start)
	if err != nil {
		return err
	}
	defer rows.Close()
	covered := start
	var packets []byte
	for rows.Next() {
		var primary string
		var from, to time.Time
		var length int64
		if err = rows.Scan(&primary, &from, &to, &length); err != nil {
			return err
		}
		if !primaryKey.MatchString(primary) || !strings.HasPrefix(primary, uid+"/") {
			continue
		}
		if from.After(covered) {
			return nil
		}
		hashes, err := packetHashes(ctx, filepath.Join(c.primary, primary), length)
		if err != nil {
			return err
		}
		packets = append(packets, hashes...)
		if to.After(covered) {
			covered = to
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if covered.Before(end) || !bytes.Contains(packets, backup) {
		return nil
	}
	log.Printf("verified duplicate %s apply=%t", key, c.apply)
	if !c.apply {
		return nil
	}
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return c.finish(ctx, key, marker)
}

func (c compactor) finish(ctx context.Context, key, marker string) error {
	if _, err := c.db.ExecContext(ctx, "UPDATE recording_segments SET pruned_at=now() WHERE storage_key=$1 AND pruned_at IS NULL", key); err != nil {
		return err
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func runCompactor(ctx context.Context) error {
	mode := os.Getenv("COMPACTION_MODE")
	if mode != "preview" && mode != "apply" {
		return errors.New("set COMPACTION_MODE to preview or apply")
	}
	db, err := sql.Open("pgx", os.Getenv("DATABASE_URL"))
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer db.Close()
	c := compactor{db, "/recordings", "/backup", mode == "apply"}
	nc, err := connectBus(os.Getenv("NATS_URL"))
	if err != nil {
		return errors.New("cannot connect to NATS")
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	sub, err := js.PullSubscribe(indexedSubject, "rec-compact-"+mode, nats.AckExplicit(), nats.ManualAck(), nats.AckWait(90*time.Second))
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		msgs, err := sub.Fetch(1, nats.MaxWait(time.Second))
		if errors.Is(err, nats.ErrTimeout) {
			continue
		}
		if err != nil {
			return err
		}
		msg := msgs[0]
		var e segmentEvent
		if json.Unmarshal(msg.Data, &e) != nil || !secondaryKey.MatchString(e.StorageKey) || e.Start == nil {
			err = msg.Ack()
		} else if wait := time.Until(e.Completed.Add(61 * time.Minute)); wait > 0 {
			err = msg.NakWithDelay(wait)
		} else {
			check, cancel := context.WithTimeout(ctx, time.Minute)
			failure := c.compact(check, e.StorageKey)
			cancel()
			if failure != nil {
				log.Printf("retry compaction for %s: %v", e.StorageKey, failure)
				err = msg.NakWithDelay(5 * time.Minute)
			} else {
				err = msg.Ack()
			}
		}
		if err != nil {
			return fmt.Errorf("compaction ack: %w", err)
		}
	}
	return nil
}
