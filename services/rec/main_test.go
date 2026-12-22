package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestCameraRecording(t *testing.T) {
	if os.Getenv("PETCAM_INTEGRATION") != "1" {
		t.Skip("requires local MediaMTX, JetStream and envtest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	env := &envtest.Environment{CRDDirectoryPaths: []string{"config"}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer env.Stop()
	api, err := client.New(cfg, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Isolate integration streams, including when a cluster is port-forwarded.
	originalReady, originalIndexed, originalSubject, originalResult := readyStream, indexedStream, subject, indexedSubject
	defer func() {
		readyStream, indexedStream, subject, indexedSubject = originalReady, originalIndexed, originalSubject, originalResult
	}()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	readyStream = "TEST_READY_" + suffix
	indexedStream = "TEST_INDEXED_" + suffix
	subject = "test." + suffix + "." + subject
	indexedSubject = "test." + suffix + "." + indexedSubject
	nc, err := connectBus("nats://127.0.0.1:14223")
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	addr := os.Getenv("PETCAM_RTSP_URL")
	sourceSpec := map[string]any{}
	if addr == "" {
		addr = "rtsp://127.0.0.1:18555/cage"
		input := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30", "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "30", "-f", "rtsp", "-rtsp_transport", "tcp", addr)
		input.Stderr = os.Stderr
		if err := input.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { input.Process.Kill(); input.Wait() }()
	} else {
		username, password := os.Getenv("PETCAM_USERNAME"), os.Getenv("PETCAM_PASSWORD")
		if username == "" || password == "" {
			t.Fatal("set PETCAM_USERNAME and PETCAM_PASSWORD")
		}
		secret := &core.Secret{ObjectMeta: metav1.ObjectMeta{Name: "camera-test", Namespace: "default"}, StringData: map[string]string{"username": username, "password": password}}
		if err := api.Create(ctx, secret); err != nil {
			t.Fatal(err)
		}
		sourceSpec["credentialsSecretRef"] = map[string]any{"name": secret.Name}
	}
	sourceSpec["url"] = addr
	cam := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"source": sourceSpec}}}
	cam.SetGroupVersionKind(cameraKind)
	dual := addr == "rtsp://127.0.0.1:18555/cage"
	if dual {
		unstructured.SetNestedField(cam.Object, int64(2), "spec", "recording", "replicas")
	}
	cam.SetName("cage")
	cam.SetNamespace("default")
	if err := api.Create(ctx, cam); err != nil {
		t.Fatal(err)
	}
	c := &controller{Client: api, namespace: "default", root: t.TempDir(), workers: make(map[string]*worker)}
	c.reserve = ^uint64(0)
	if err = c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = api.Get(ctx, client.ObjectKeyFromObject(cam), cam); err != nil {
		t.Fatal(err)
	}
	phase, _, _ := unstructured.NestedString(cam.Object, "status", "phase")
	if phase != "StorageUnavailable" || len(c.workers) != 0 {
		t.Fatal("storage reserve ignored")
	}
	c.reserve = 1
	backup := &controller{Client: api, namespace: "default", root: t.TempDir(), workers: map[string]*worker{}, backup: true}
	defer func() {
		for _, w := range backup.workers {
			w.stop()
		}
	}()
	defer func() {
		for _, w := range c.workers {
			w.stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("recording timeout")
		case <-time.After(time.Second):
		}
		if err := backup.sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err := api.Get(ctx, client.ObjectKeyFromObject(cam), cam); err != nil {
			t.Fatal(err)
		}
		phase, _, _ := unstructured.NestedString(cam.Object, "status", "phase")
		files, _ := filepath.Glob(filepath.Join(c.root, "*", "session-*", "*.ts"))
		backupPhase, _, _ := unstructured.NestedString(cam.Object, "status", "backupPhase")
		if phase == "Recording" && len(files) >= 2 && (!dual || backupPhase == "Recording") {
			break
		}
	}
	w := c.workers[string(cam.GetUID())]
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(w.playlist), "*.ts"))
	if len(files) == 0 {
		t.Fatal("missing segment")
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height,r_frame_rate", "-of", "csv=p=0", w.playlist).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("h264,1920,1080,")) {
		t.Fatalf("probe: %s", out)
	}
	t.Logf("HLS: %s", out)
	for _, name := range []string{readyStream, indexedStream} {
		if _, err := js.StreamInfo(name); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatal("requires empty test JetStream")
		}
	}
	if err := flush(ctx, c.root, js); err == nil {
		t.Fatal("expected missing stream")
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: readyStream, Subjects: []string{subject}})
	if err != nil {
		t.Fatal(err)
	}
	defer js.DeleteStream(readyStream)
	defer js.DeleteStream(indexedStream)
	if dual {
		b := backup.workers[string(cam.GetUID())]
		if !strings.HasPrefix(filepath.Base(filepath.Dir(b.playlist)), "session-b-") {
			t.Fatal("backup key collision")
		}
		previous := cam.DeepCopy()
		unstructured.SetNestedField(cam.Object, int64(1), "spec", "recording", "replicas")
		if err = api.Patch(ctx, cam, client.MergeFrom(previous)); err != nil {
			t.Fatal(err)
		}
		if err = backup.sync(ctx); err != nil || len(backup.workers) > 0 {
			t.Fatal("backup still running", err)
		}
		verifyTimeline(t, b.playlist)
		if err = c.sync(ctx); err != nil || c.workers[string(cam.GetUID())] != w {
			t.Fatal("primary interrupted", err)
		}
	}
	if err = api.Delete(ctx, cam); err != nil {
		t.Fatal(err)
	}
	if err = c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.workers) != 0 {
		t.Fatal("camera still recording")
	}
	verifyTimeline(t, w.playlist)
	for range 2 {
		if err = flush(ctx, c.root, js); err != nil {
			t.Fatal(err)
		}
	}
	info, err := js.StreamInfo(readyStream)
	if err != nil {
		t.Fatal(err)
	}
	files, _ = filepath.Glob(filepath.Join(filepath.Dir(w.playlist), "*.ts"))
	t.Logf("%d segments, %d events", len(files), info.State.Msgs)
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(readyStream, seq)
		if err != nil {
			t.Fatal(err)
		}
		var event segmentEvent
		if err = json.Unmarshal(msg.Data, &event); err != nil {
			t.Fatal(err)
		}
		if event.Start == nil || event.End == nil || !event.End.After(*event.Start) || event.CameraUID != string(cam.GetUID()) {
			t.Fatal("missing segment metadata")
		}
	}
	if dsn := os.Getenv("PETCAM_TEST_DATABASE_URL"); dsn != "" {
		verifyIndex(t, ctx, dsn, string(cam.GetUID()), len(files), js)
		indexed, err := js.StreamInfo(indexedStream)
		if err != nil || indexed.State.Msgs != info.State.Msgs {
			t.Fatalf("unexpected indexed event count: %v", err)
		}
		t.Logf("%d indexed events", indexed.State.Msgs)
	}
	if int(info.State.Msgs) != len(files) {
		t.Fatalf("%d events for %d files", info.State.Msgs, len(files))
	}
}

func TestSource(t *testing.T) {
	c := &controller{}
	for _, address := range []string{"file:///tmp/example", "rtsp://user:pass@camera/stream", "rtsp:///trackID=1"} {
		cam := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"source": map[string]any{"url": address}}}}
		if _, err := c.source(t.Context(), cam); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
}

func TestRetryBackoff(t *testing.T) {
	w := &worker{}
	for _, delay := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if w.failed() != "Retrying" || w.delay != delay*time.Second {
			t.Fatal(w.delay)
		}
	}
}

func verifyTimeline(t *testing.T, playlist string) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=dts,pts", "-of", "json", playlist).Output()
	if err != nil {
		t.Fatal(err)
	}
	var probe struct{ Packets []struct{ DTS, PTS *int64 } }
	if err = json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	if len(probe.Packets) == 0 {
		t.Fatal("empty recording")
	}
	for i, p := range probe.Packets {
		if p.DTS == nil || p.PTS == nil || (i > 0 && *p.DTS <= *probe.Packets[i-1].DTS) {
			t.Fatalf("bad timestamp at packet %d", i)
		}
	}
	t.Logf("%d packets with increasing DTS", len(probe.Packets))
	// Keep the MPEG-TS clock when checking decoded frames so sub-frame
	// differences are not rounded to the same nominal 30 fps tick.
	out, err = exec.Command("ffmpeg", "-v", "warning", "-xerror", "-i", playlist, "-fps_mode", "passthrough", "-enc_time_base", "1:90000", "-f", "null", "-").CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Fatalf("decode: %v %s", err, out)
	}
}

func TestTimeline(t *testing.T) {
	timeline := readTimeline(strings.NewReader(`#EXTM3U
#EXTINF:10.125000,
#EXT-X-PROGRAM-DATE-TIME:2026-12-23T05:57:11.185+0900
000.ts
#EXTINF:10.000000,
001.ts
#EXTINF:1.25,
#EXT-X-PROGRAM-DATE-TIME:2026-12-23T06:00:00+09:00
002.ts
`))
	if len(timeline) != 2 || timeline["000.ts"].End.Format(time.RFC3339Nano) != "2026-12-22T20:57:21.31Z" || timeline["002.ts"].End.Nanosecond() != 250000000 {
		t.Fatal(timeline)
	}
}

func verifyIndex(t *testing.T, ctx context.Context, dsn, uid string, count int, js nats.JetStreamContext) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("database connection failed")
	}
	defer db.Close()
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- indexRecordings(runCtx, dsn, "nats://127.0.0.1:14223") }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var rows int
		err = db.QueryRowContext(ctx, `SELECT count(*) FROM recording_segments WHERE camera_uid=$1 AND start_at<$2 AND end_at>$3`, uid, time.Now().Add(time.Minute), time.Now().Add(-2*time.Minute)).Scan(&rows)
		indexed, streamErr := js.StreamInfo(indexedStream)
		if err == nil && rows == count && streamErr == nil && indexed.State.Msgs == uint64(count) {
			t.Logf("time range returned %d segments", rows)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("timed out waiting for recording index")
}

func TestGapRecovery(t *testing.T) {
	dsn := os.Getenv("PETCAM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("invalid test database")
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	uid := strconv.FormatInt(time.Now().UnixNano(), 10)
	base := time.Now().UTC()
	for i, step := range []struct{ start, end, gaps int }{{0, 10, 0}, {2, 4, 0}, {20, 30, 1}, {10, 20, 0}} {
		_, err = tx.Exec("INSERT INTO recording_segments (storage_key,camera_uid,start_at,end_at,completed_at,size_bytes) VALUES ($1,$2,$3,$4,now(),1)", uid+"/"+strconv.Itoa(i), uid, base.Add(time.Duration(step.start)*time.Second), base.Add(time.Duration(step.end)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		var count int
		if err = tx.QueryRow("SELECT count(*) FROM recording_gaps WHERE camera_uid=$1", uid).Scan(&count); err != nil || count != step.gaps {
			t.Fatalf("step %d: gaps=%d err=%v", i, count, err)
		}
	}
}
