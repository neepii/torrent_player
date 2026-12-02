package playback_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/neepii/torrent_player/src/playback"
)

// fakePlayer writes a stub executable that records the arguments it was given,
// one per line, so tests can inspect how Player.Start builds the command line.
func fakePlayer(t *testing.T) (path, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	path = filepath.Join(dir, "fake-player")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(argsFile) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub player: %v", err)
	}
	return path, argsFile
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TestPlayerStartArgs checks that Start passes the caller's own options in order
// followed by the stream URL.
func TestPlayerStartArgs(t *testing.T) {
	path, argsFile := fakePlayer(t)

	socketPath := filepath.Join(t.TempDir(), "stream.sock")
	p := &playback.Player{
		Path:       path,
		SocketPath: socketPath,
		Args:       []string{"--vo=null", "--no-config"},
	}

	cmd, err := p.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait for stub player: %v", err)
	}

	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read recorded args: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")

	want := append([]string{}, p.Args...)
	want = append(want, "ffmpeg://unix:"+socketPath)
	if !slices.Equal(got, want) {
		t.Errorf("player args = %q, want %q", got, want)
	}
	if last := got[len(got)-1]; last != p.URL() {
		t.Errorf("last argument = %q, want the stream URL %q", last, p.URL())
	}
}
