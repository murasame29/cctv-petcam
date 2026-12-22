package main

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestBackupCompaction(t *testing.T) {
	dsn := os.Getenv("PETCAM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	uid := strconv.FormatInt(time.Now().UnixNano(), 10)
	defer db.Exec("DELETE FROM recording_segments WHERE camera_uid=$1", uid)
	c := compactor{db, t.TempDir(), t.TempDir(), false}
	primary := uid + "/session-1/0.ts"
	backup := uid + "/session-b-1/0.ts"
	a := filepath.Join(c.primary, primary)
	b := filepath.Join(c.secondary, backup)
	for _, file := range []string{a, b} {
		if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
	}
	generate := func(color string) []byte {
		out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=c="+color+":s=128x128:r=10", "-t", "1", "-c:v", "libx264", "-f", "mpegts", "pipe:1").Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	original := generate("red")
	start := time.Now().Add(-2 * time.Hour)
	end := start.Add(time.Second)
	store := func(key, path string, data []byte) {
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("DELETE FROM recording_segments WHERE storage_key=$1", key); err != nil {
			t.Fatal(err)
		}
		if err = saveSegment(t.Context(), db, segmentEvent{CameraUID: uid, Start: &start, End: &end, Size: int64(len(data)), Completed: end, StorageKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	store(backup, b, original)
	if err = os.WriteFile(b+".sent", nil, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(wantPresent bool) {
		t.Helper()
		if err = c.compact(t.Context(), backup); err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(b)
		if (err == nil) != wantPresent {
			t.Fatalf("expected backup present=%v, got %v", wantPresent, err)
		}
		var pruned bool
		if err = db.QueryRow("SELECT pruned_at IS NOT NULL FROM recording_segments WHERE storage_key=$1", backup).Scan(&pruned); err != nil || pruned == wantPresent {
			t.Fatal("incorrect index", err)
		}
	}
	c.apply = true
	check(true)
	store(primary, a, generate("blue"))
	check(true)
	store(primary, a, original)
	c.apply = false
	check(true)
	c.apply = true
	check(false)
	check(false)
	if _, err = os.Stat(a); err != nil {
		t.Fatal(err)
	}
}
