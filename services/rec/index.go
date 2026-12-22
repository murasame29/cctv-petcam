package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/nats-io/nats.go"
)

// Index staging files separately from the eventual merged recording.
const schemaSQL = `
CREATE TABLE IF NOT EXISTS recording_segments (
 storage_key text PRIMARY KEY,
 camera_uid text NOT NULL,
 start_at timestamptz,
 end_at timestamptz,
 completed_at timestamptz NOT NULL,
 size_bytes bigint NOT NULL CHECK (size_bytes > 0),
 CHECK ((start_at IS NULL) = (end_at IS NULL)),
 CHECK (end_at > start_at)
);
ALTER TABLE recording_segments ADD COLUMN IF NOT EXISTS pruned_at timestamptz;
CREATE INDEX IF NOT EXISTS recording_camera_time
 ON recording_segments (camera_uid, start_at);

-- Recompute coverage on read so an out-of-order recovery closes its gap.
CREATE OR REPLACE VIEW recording_gaps AS
 SELECT camera_uid, covered_until AS start_at, start_at AS end_at
 FROM (
   SELECT camera_uid, start_at, max(end_at) OVER (
     PARTITION BY camera_uid ORDER BY start_at, storage_key
     ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
   ) AS covered_until
   FROM recording_segments WHERE start_at IS NOT NULL AND pruned_at IS NULL
 ) AS coverage
 WHERE start_at > covered_until + interval '10 milliseconds';
`

func indexRecordings(ctx context.Context, dsn, address string) error {
	if dsn == "" || address == "" {
		return errors.New("set DATABASE_URL and NATS_URL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errors.New("invalid database configuration")
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, schemaSQL); err != nil {
		return errors.New("cannot initialize recording index")
	}
	nc, err := connectBus(address)
	if err != nil {
		return errors.New("cannot connect to NATS")
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return err
	}
	if err := ensureStreams(js); err != nil {
		return err
	}
	sub, err := js.PullSubscribe(subject, "rec-index-v1", nats.ManualAck(), nats.AckExplicit())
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
		var event segmentEvent
		if json.Unmarshal(msg.Data, &event) != nil || event.StorageKey == "" || event.ID != event.StorageKey || event.CameraUID == "" || event.Size <= 0 || event.Completed.IsZero() || !validRange(event) {
			log.Printf("invalid recording event on %s", subject)
			if err := msg.Term(); err != nil {
				return err
			}
			continue
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = saveSegment(writeCtx, db, event)
		cancel()
		if err != nil {
			log.Print("index write failed, requesting redelivery")
			if err := msg.NakWithDelay(5 * time.Second); err != nil {
				return err
			}
			continue
		}
		// Replaying after a failed publish is safe: the storage key is unique.
		if _, err = js.Publish(indexedSubject, msg.Data, nats.MsgId(event.ID)); err != nil {
			if err := msg.NakWithDelay(5 * time.Second); err != nil {
				return err
			}
			continue
		}
		if err := msg.Ack(); err != nil {
			return err
		}
	}
	return nil
}

func validRange(e segmentEvent) bool {
	if e.Start == nil {
		return e.End == nil
	}
	return e.End != nil && e.Start.Before(*e.End)
}

func saveSegment(ctx context.Context, db *sql.DB, e segmentEvent) error {
	_, err := db.ExecContext(ctx, `
 INSERT INTO recording_segments(storage_key,camera_uid,start_at,end_at,completed_at,size_bytes)
 VALUES ($1,$2,$3,$4,$5,$6)
 ON CONFLICT (storage_key) DO NOTHING`, e.StorageKey, e.CameraUID, e.Start, e.End, e.Completed, e.Size)
	return err
}
