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

// dialIPC connects to mpv's IPC socket. It returns nil if mpv exits before the
// socket appears, which is a result worth reporting rather than a test failure.
func dialIPC3(t *testing.T, path string, done <-chan struct{}) net.Conn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("unix", path); err == nil {
			return c
		}
		select {
		case <-done:
			return nil
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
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
	defer f.Close()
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
		l.Close()
		t.Fatalf("start mpv: %v", err)
	}
	// done is closed once mpv exits; waitErr is only read after that.
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()

	conn := dialIPC3(t, ipcPath, done)
	if conn == nil {
		verdict = "no-ipc"
	} else {
		time.Sleep(switchAt)
		if err := ipc3(t, conn, "cycle", "audio"); err != nil {
			verdict = "ipc-dead"
		}
		time.Sleep(1200 * time.Millisecond)
		if err := ipc3(t, conn, "cycle", "audio"); err != nil {
			verdict = "ipc-dead"
		}
		time.Sleep(6 * time.Second)
		select {
		case <-done:
			// mpv quit on its own, e.g. after a seek the socket cannot serve.
			verdict = strings.TrimSpace(verdict + " exited-early")
		default:
			_ = ipc3(t, conn, "quit")
		}
	}

	// Closing the listener releases Stream if mpv never connected, so the
	// goroutine below cannot outlive the test.
	l.Close()
	// The log file is only complete once mpv has exited.
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		<-done
		verdict = strings.TrimSpace(verdict + " kill-timeout")
	}
	if waitErr != nil && !strings.Contains(verdict, "exited-early") {
		verdict = strings.TrimSpace(verdict + " exit=" + waitErr.Error())
	}
	if conn != nil {
		conn.Close()
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mpv log: %v", err)
	}
	log := string(data)
	if strings.Contains(log, "Errors when loading file") {
		verdict = "load-error"
	}
	if verdict == "" {
		verdict = "ok"
	}
	if err := <-streamErr; err != nil {
		verdict += " streamErr=" + err.Error()
	}
	if verdict != "ok" {
		t.Logf("mpv log tail:\n%s", logTail(log, 20))
	}
	return strings.Count(log, "Seek failed"), strings.Count(log, "partial file"), verdict
}

// logTail returns the last n lines of log.
func logTail(log string, n int) string {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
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
