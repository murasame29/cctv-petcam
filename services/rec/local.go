package main

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// The local profile uses one fixed camera and a private MediaMTX relay.
func local(ctx context.Context) error {
	root := os.Getenv("RECORDING_DIR")
	limit, err := strconv.ParseInt(os.Getenv("RECORDING_LIMIT_MIB"), 10, 64)
	if err != nil || limit <= 0 || !filepath.IsAbs(root) {
		return errors.New("set RECORDING_LIMIT_MIB and absolute RECORDING_DIR")
	}
	address := os.Getenv("NATS_URL")
	conn, err := nats.Connect(address)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	if _, err = js.AddStream(&nats.StreamConfig{Name: "PETCAM", Subjects: []string{subject}, Storage: nats.FileStorage, MaxAge: 7 * 24 * time.Hour}); err != nil {
		return err
	}
	go publish(ctx, root, address)
	w := &worker{source: source{"rtsp://relay:8554/cage", "tcp"}, dir: filepath.Join(root, "cage")}
	defer w.stop()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	previous := ""
	var nextCheck time.Time
	var full bool
	for {
		if time.Now().After(nextCheck) {
			var size int64
			err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.Type().IsRegular() && filepath.Ext(path) == ".ts" {
					info, err := entry.Info()
					if err != nil {
						return err
					}
					size += info.Size()
				}
				return nil
			})
			full = err != nil || size >= limit*1024*1024
			nextCheck = time.Now().Add(30 * time.Second)
		}
		phase := "Recording storage unavailable or full"
		if full {
			w.stop()
		} else {
			phase = w.tick(ctx)
		}
		if phase != previous {
			log.Print(phase)
			previous = phase
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
