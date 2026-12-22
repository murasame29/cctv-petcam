package main

import (
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

func (s segment) session() string { return path.Base(path.Dir(s.Key)) }
func (s segment) backup() bool    { return strings.HasPrefix(s.session(), "session-b-") }
func mediaPath(key string) string {
	if strings.Contains(key, "/session-b-") {
		return "/backup/" + key
	}
	return "/recordings/" + key
}

// The query returns start-time order. Keep uninterrupted primary runs; only
// expose a complete secondary GOP when it contributes otherwise missing time.
func coverage(rows []segment) []segment {
	runs := []segment{}
	for _, s := range rows {
		if s.backup() {
			continue
		}
		if n := len(runs); n > 0 && !s.Start.After(runs[n-1].End) {
			if s.End.After(runs[n-1].End) {
				runs[n-1].End = s.End
			}
		} else {
			runs = append(runs, s)
		}
	}
	return slices.DeleteFunc(rows, func(s segment) bool {
		if !s.backup() {
			return false
		}
		i, _ := slices.BinarySearchFunc(runs, s.Start, func(run segment, start time.Time) int { return run.End.Compare(start) })
		if i < len(runs) && runs[i].End.Equal(s.Start) {
			i++
		}
		return i < len(runs) && !runs[i].Start.After(s.Start) && !runs[i].End.Before(s.End)
	})
}

func available(s segment, size int64) bool {
	info, err := os.Stat(mediaPath(s.Key))
	return err == nil && info.Mode().IsRegular() && info.Size() == size && size > 0
}
