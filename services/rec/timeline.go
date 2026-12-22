package main

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type interval struct {
	Start time.Time `json:"start_at"`
	End   time.Time `json:"end_at"`
}

func sessionTimeline(dir string) map[string]interval {
	playlist, err := os.Open(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		return nil
	}
	defer playlist.Close()
	return readTimeline(playlist)
}

// FFmpeg writes PROGRAM-DATE-TIME with a numeric timezone for each segment.
// Only use explicit anchors so a missing timestamp cannot shift later segments.
func readTimeline(r io.Reader) map[string]interval {
	timeline := make(map[string]interval)
	var start time.Time
	var duration time.Duration
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			seconds, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			duration, _ = time.ParseDuration(seconds + "s")
		case strings.HasPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:"):
			stamp := strings.TrimPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:")
			var err error
			start, err = time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				start, _ = time.Parse("2006-01-02T15:04:05-0700", stamp)
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			if !start.IsZero() && duration > 0 {
				timeline[line] = interval{start.UTC(), start.UTC().Add(duration)}
			}
			start = time.Time{}
			duration = 0
		}
	}
	return timeline
}
