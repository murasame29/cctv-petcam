package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// The camera can omit the first keyframe timestamp. FFmpeg supplies DTS=0
// while the next packet also starts at zero. Place only that untimed packet
// one frame before the origin, keeping the camera clock on all other packets.
const repairFirstTimestamp = `setts=pts=if(eq(N\,0)*eq(PTS\,NOPTS)\,-DURATION\,PTS):dts=if(eq(N\,0)*eq(PTS\,NOPTS)\,-DURATION\,DTS)`

type worker struct {
	backup               bool
	source               source
	dir, playlist        string
	cmd                  *exec.Cmd
	done                 chan error
	started, last, retry time.Time
	delay                time.Duration
}

func (w *worker) stop() {
	if w.cmd == nil {
		return
	}
	_ = w.cmd.Process.Signal(os.Interrupt)
	select {
	case <-w.done:
	case <-time.After(3 * time.Second):
		_ = w.cmd.Process.Kill()
		<-w.done
	}
	w.cmd = nil
}

func (w *worker) failed() string {
	w.delay = min(time.Minute, max(5*time.Second, w.delay*2))
	w.retry = time.Now().Add(w.delay)
	return "Retrying"
}

func (w *worker) tick(ctx context.Context) string {
	if w.cmd != nil {
		select {
		case <-w.done:
			w.cmd = nil
			_ = os.Remove(filepath.Dir(w.playlist)) // Only remove empty failed sessions.
			return w.failed()
		default:
		}
		if info, err := os.Stat(w.playlist); err == nil {
			w.last = info.ModTime()
		}
		if time.Since(maxTime(w.started, w.last)) > 45*time.Second {
			w.stop()
			return w.failed()
		}
		if !w.last.IsZero() {
			w.delay = 0
			return "Recording"
		}
		return "Connecting"
	}
	if time.Now().Before(w.retry) {
		return "Retrying"
	}
	if err := os.MkdirAll(w.dir, 0750); err != nil {
		return w.failed()
	}
	prefix := "session-"
	if w.backup {
		prefix = "session-b-"
	}
	session, err := os.MkdirTemp(w.dir, prefix)
	if err != nil {
		return w.failed()
	}
	w.playlist = filepath.Join(session, "index.m3u8")
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error",
		"-rtsp_transport", w.source.transport, "-timeout", "10000000", "-i", w.source.address,
		"-map", "0:v:0", "-c:v", "copy", "-bsf:v", repairFirstTimestamp, "-f", "hls", "-hls_time", "10", "-hls_list_size", "0",
		"-hls_flags", "temp_file+program_date_time", "-hls_segment_filename", filepath.Join(session, "%09d.ts"), w.playlist)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		_ = os.Remove(session)
		return w.failed()
	}
	w.cmd = cmd
	w.started = time.Now()
	w.last = time.Time{}
	w.done = make(chan error, 1)
	go func() { w.done <- cmd.Wait() }()
	return "Connecting"
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
