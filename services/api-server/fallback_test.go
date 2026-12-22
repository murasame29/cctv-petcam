package main

import (
	"testing"
	"time"
)

func TestCoverage(t *testing.T) {
	makeSegment := func(key string, a, b int64) segment {
		return segment{Key: "cam/session-" + key + "/1.ts", Start: time.Unix(a, 0), End: time.Unix(b, 0)}
	}
	rows := []segment{
		makeSegment("1", 0, 10),
		makeSegment("b-2", 5, 15),
		makeSegment("1", 10, 20),
		makeSegment("b-2", 16, 26),
		makeSegment("b-2", 26, 36),
		makeSegment("3", 30, 40),
		makeSegment("b-2", 40, 50),
	}
	got := coverage(rows)
	if len(got) != 6 || got[1].Start.Unix() != 10 || !got[2].backup() || !got[3].backup() || !got[5].backup() {
		t.Fatal(got)
	}
}
