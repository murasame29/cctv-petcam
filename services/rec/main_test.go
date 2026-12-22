package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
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
	nc, err := nats.Connect("nats://127.0.0.1:14222")
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.MaxWait(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	const addr = "rtsp://127.0.0.1:18554/cage"
	input := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=1920x1080:rate=30", "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-g", "30", "-f", "rtsp", "-rtsp_transport", "tcp", addr)
	input.Stderr = os.Stderr
	if err := input.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { input.Process.Kill(); input.Wait() }()
	cam := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"source": map[string]any{"url": addr}}}}
	cam.SetGroupVersionKind(cameraKind)
	cam.SetName("cage")
	cam.SetNamespace("default")
	if err := api.Create(ctx, cam); err != nil {
		t.Fatal(err)
	}
	c := &controller{api, "default", t.TempDir(), make(map[string]*worker)}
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
		if err := c.sync(ctx); err != nil {
			t.Fatal(err)
		}
		if err := api.Get(ctx, client.ObjectKeyFromObject(cam), cam); err != nil {
			t.Fatal(err)
		}
		phase, _, _ := unstructured.NestedString(cam.Object, "status", "phase")
		if phase == "Recording" {
			break
		}
	}
	w := c.workers[string(cam.GetUID())]
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(w.playlist), "*.ts"))
	if len(files) == 0 {
		t.Fatal("missing segment")
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height,r_frame_rate", "-of", "csv=p=0", w.playlist).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("h264,1920,1080,30/1")) {
		t.Fatalf("probe: %s", out)
	}
	t.Logf("HLS: %s", out)
	if err := flush(ctx, c.root, js); err == nil {
		t.Fatal("expected missing stream")
	}
	_, err = js.AddStream(&nats.StreamConfig{Name: "PETCAM_TEST", Subjects: []string{subject}})
	if err != nil {
		t.Fatal(err)
	}
	defer js.DeleteStream("PETCAM_TEST")
	if err = api.Delete(ctx, cam); err != nil {
		t.Fatal(err)
	}
	if err = c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(c.workers) != 0 {
		t.Fatal("camera still recording")
	}
	for range 2 {
		if err = flush(ctx, c.root, js); err != nil {
			t.Fatal(err)
		}
	}
	info, err := js.StreamInfo("PETCAM_TEST")
	if err != nil {
		t.Fatal(err)
	}
	files, _ = filepath.Glob(filepath.Join(filepath.Dir(w.playlist), "*.ts"))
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
