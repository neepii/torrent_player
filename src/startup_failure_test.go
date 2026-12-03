package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackpal/bencode-go"
	"github.com/neepii/torrent_player/src/cli"
	"github.com/neepii/torrent_player/src/playback"
)

func TestStartupFailureCases(t *testing.T) {
	for _, mode := range []string{"invalid_torrent", "unreachable_tracker", "zero_peers"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Write([]byte("d8:intervali60e5:peers0:e"))
			}))
			defer srv.Close()
			announce := srv.URL
			if mode == "unreachable_tracker" {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				announce = "http://" + ln.Addr().String() + "/announce"
				ln.Close()
			}
			var encoded bytes.Buffer
			if err := bencode.Marshal(&encoded, map[string]any{"announce": announce, "info": map[string]any{"length": int64(4), "name": "sample.mp4", "piece length": int64(4), "pieces": string(make([]byte, 20))}}); err != nil {
				t.Fatal(err)
			}
			data := encoded.Bytes()
			if mode == "invalid_torrent" {
				data = data[:len(data)-1]
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "sample.torrent")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(dir, "stream.sock")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := runWithPlayer(ctx, &cli.Config{TorrentFile: path, SocketFile: socket}, playback.Player{Path: "player-must-not-start"})
			if ctx.Err() != nil {
				t.Fatal("startup failure did not terminate promptly")
			}
			want := map[string]string{"invalid_torrent": "invalid bencode", "unreachable_tracker": "tracker: announce request failed", "zero_peers": "tracker: no peers"}[mode]
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v, want %q", err, want)
			}
			if _, err := os.Stat(socket); !os.IsNotExist(err) {
				t.Fatalf("unexpected socket: %v", err)
			}
			expected := int32(0)
			if mode == "zero_peers" {
				expected = 1
			}
			if calls.Load() != expected {
				t.Fatalf("tracker requests=%d want %d", calls.Load(), expected)
			}
		})
	}
}
