package playback_test

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neepii/torrent_player/src/playback"
)

func dialIPC3(t *testing.T, path string) net.Conn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("unix", path); err == nil {
			return c
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("mpv ipc %s did not appear", path)
	return nil
}

func ipc3(t *testing.T, conn net.Conn, cmd ...any) error {
	t.Helper()
	msg, err := json.Marshal(map[string]any{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Write(append(msg, '\n'))
	return err
}

func runSwitch(t *testing.T, src string, opts []string, switchAt time.Duration) (seeks, partial int, verdict string) {
	t.Helper()
	socketPath := filepath.Join(t.TempDir(), "stream.sock")
	a := &playback.Adapter{SocketPath: socketPath}
	l, err := a.Listen()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	streamErr := make(chan error, 1)
	go func() { streamErr <- a.Stream(l, f) }()

	ipcPath := filepath.Join(t.TempDir(), "ipc.sock")
	logPath := filepath.Join(t.TempDir(), "mpv.log")
	args := []string{"--no-config", "--vo=null", "--ao=null", "--input-ipc-server=" + ipcPath, "-v", "--log-file=" + logPath,
		"--demuxer-lavf-o=fflags=+ignidx"}
	args = append(args, opts...)
	args = append(args, "ffmpeg://unix:"+socketPath)
	cmd := exec.Command("mpv", args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	conn := dialIPC3(t, ipcPath)
	time.Sleep(switchAt)
	e1 := ipc3(t, conn, "cycle", "audio")
	time.Sleep(1200 * time.Millisecond)
	e2 := ipc3(t, conn, "cycle", "audio")
	time.Sleep(6 * time.Second)
	_ = ipc3(t, conn, "quit")
	select {
	case <-wait:
	case <-time.After(10 * time.Second):
	}
	conn.Close()
	data, _ := os.ReadFile(logPath)
	log := string(data)
	verdict = "ok"
	if e1 != nil || e2 != nil {
		verdict = "ipc-dead"
	}
	if strings.Contains(log, "Errors when loading file") {
		verdict = "load-error"
	}
	if err := <-streamErr; err != nil {
		verdict += " streamErr=" + err.Error()
	}
	return strings.Count(log, "Seek failed"), strings.Count(log, "partial file"), verdict
}

func TestDbgLavfBuf(t *testing.T) {
	src := "../../testdata/swarm/sample.mp4"
	combos := [][]string{
		{},
		{"--stream-buffer-size=64MiB", "--demuxer-max-bytes=32MiB"},
		{"--stream-buffer-size=128MiB", "--demuxer-max-bytes=32MiB"},
		{"--demuxer-lavf-buffersize=10MiB", "--demuxer-max-bytes=4MiB"},
		{"--demuxer-lavf-buffersize=10MiB", "--demuxer-max-bytes=8MiB"},
	}

	for _, c := range combos {
		seeks, partial, verdict := runSwitch(t, src, c, 8*time.Second)
		t.Logf("opts=%-58q seeks=%-3d partial=%-3d %s", strings.Join(c, " "), seeks, partial, verdict)
	}
}
