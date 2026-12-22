package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/nats-io/nats.go"
)

const subject = "cctv.recording.segment.ready.v1"

type segmentEvent struct {
	Start      *time.Time `json:"start_at,omitempty"`
	End        *time.Time `json:"end_at,omitempty"`
	ID         string     `json:"id"`
	CameraUID  string     `json:"camera_uid"`
	StorageKey string     `json:"storage_key"`
	Completed  time.Time  `json:"completed_at"`
	Size       int64      `json:"size"`
}

func publish(ctx context.Context, root, address string) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var conn *nats.Conn
	defer func() {
		if conn != nil {
			conn.Close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if conn == nil || conn.IsClosed() {
			var err error
			conn, err = nats.Connect(address, nats.Timeout(2*time.Second))
			if err != nil {
				log.Print("NATS unavailable, retaining pending segments")
				continue
			}
		}
		js, err := conn.JetStream(nats.MaxWait(3 * time.Second))
		if err != nil {
			continue
		}
		if err = flush(ctx, root, js); err != nil {
			log.Print("segment publication failed, retrying")
		}
	}
}

// FFmpeg atomically renames completed segments. Keep the relative path as
// the idempotency key if the process exits between PubAck and marker creation.
func flush(ctx context.Context, root string, js nats.JetStreamContext) error {
	paths, err := filepath.Glob(filepath.Join(root, "*", "session-*", "*.ts"))
	if err != nil {
		return err
	}
	var session string
	var timeline map[string]interval
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		marker := path + ".sent"
		if _, err := os.Stat(marker); err == nil {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || info.Size() == 0 {
			continue
		}
		key, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		uid := filepath.Base(filepath.Dir(filepath.Dir(path)))
		if dir := filepath.Dir(path); session != dir {
			session = dir
			timeline = sessionTimeline(dir)
		}
		event := segmentEvent{ID: key, CameraUID: uid, StorageKey: key, Completed: info.ModTime().UTC(), Size: info.Size()}
		if span, ok := timeline[filepath.Base(path)]; ok {
			event.Start = &span.Start
			event.End = &span.End
		} else if time.Since(info.ModTime()) < 15*time.Second {
			// The segment rename precedes publication of the updated playlist.
			continue
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err = js.Publish(subject, payload, nats.MsgId(key)); err != nil {
			return err
		}
		if err = os.WriteFile(marker, nil, 0600); err != nil {
			return err
		}
	}
	return nil
}
