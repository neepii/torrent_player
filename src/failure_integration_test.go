package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackpal/bencode-go"
	"github.com/neepii/torrent_player/src/cli"
	"github.com/neepii/torrent_player/src/peer"
	"github.com/neepii/torrent_player/src/playback"
)

// The test executable doubles as a player so lifecycle tests need no mpv,
// display server or audio device. Exit is observed through cmd.Wait in run.
func TestFailurePlayerProcess(t *testing.T) {
	if os.Getenv("TORRENT_FAILURE_PLAYER") != "1" {
		return
	}
	url := os.Args[len(os.Args)-1]
	conn, err := net.Dial("unix", strings.TrimPrefix(url, "ffmpeg://unix:"))
	if err != nil {
		os.Exit(20)
	}
	out, err := os.Create(os.Getenv("TORRENT_PLAYER_OUTPUT"))
	if err != nil {
		os.Exit(21)
	}
	if marker := os.Getenv("TORRENT_PLAYER_EXIT_MARKER"); marker != "" {
		go io.Copy(out, conn)
		for {
			if _, err := os.Stat(marker); err == nil {
				os.Exit(7)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	_, err = io.Copy(out, conn)
	out.Close()
	conn.Close()
	if os.Getenv("TORRENT_PLAYER_HANG") == "1" {
		select {}
	}
	if err != nil {
		os.Exit(22)
	}
	os.Exit(0)
}

func TestFailurePipeline(t *testing.T) {
	data, err := os.ReadFile("../testdata/swarm/sample.mp4")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"valid", "corrupt", "disconnect", "player-exit"} {
		t.Run(mode, func(t *testing.T) {
			// Short paths keep unix sockets below macOS's sockaddr_un limit.
			dir, err := os.MkdirTemp("/tmp", "tp-failure-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			marker := filepath.Join(dir, "request")
			output := filepath.Join(dir, "output")
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var attempts, active atomic.Int32
			var wg sync.WaitGroup
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					attempts.Add(1)
					active.Add(1)
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer active.Add(-1)
						defer c.Close()
						c.SetDeadline(time.Now().Add(10 * time.Second))
						raw := make([]byte, peer.HandshakeLen)
						if _, err := io.ReadFull(c, raw); err != nil {
							return
						}
						hs, err := peer.DecodeHandshake(raw)
						if err != nil {
							return
						}
						if _, err = c.Write(peer.NewHandshake(hs.InfoHash, [20]byte{}).Encode()); err != nil {
							return
						}
						dec, enc := peer.NewDecoder(c), peer.NewEncoder(c)
						msg, err := dec.Decode()
						if err != nil {
							return
						}
						if _, ok := msg.(*peer.Interested); !ok {
							return
						}
						if enc.Encode(&peer.Unchoke{}) != nil {
							return
						}
						msg, err = dec.Decode()
						if err != nil {
							return
						}
						req, ok := msg.(*peer.Request)
						if !ok {
							return
						}
						if mode == "player-exit" {
							os.WriteFile(marker, []byte("requested"), 0600)
							io.Copy(io.Discard, c)
							return
						}
						block := append([]byte(nil), data...)
						if mode == "corrupt" {
							block[0] ^= 1
						}
						wire := peer.NewPiece(req.PieceIndex, req.Begin, block).Encode()
						if mode == "disconnect" {
							c.Write(wire[:9])
							return
						}
						if _, err = c.Write(wire); err != nil {
							return
						}
						io.Copy(io.Discard, c)
					}()
				}
			}()
			defer func() { ln.Close(); <-done; wg.Wait() }()
			tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				address := ln.Addr().(*net.TCPAddr)
				compact := []byte{127, 0, 0, 1, 0, 0}
				binary.BigEndian.PutUint16(compact[4:], uint16(address.Port))
				bencode.Marshal(w, map[string]any{"interval": int64(30), "peers": string(compact)})
			}))
			defer tracker.Close()
			sum := sha1.Sum(data)
			var meta bytes.Buffer
			if err := bencode.Marshal(&meta, map[string]any{"announce": tracker.URL, "info": map[string]any{"length": int64(len(data)), "name": "sample.mp4", "piece length": int64(16384), "pieces": string(sum[:])}}); err != nil {
				t.Fatal(err)
			}
			torrentPath := filepath.Join(dir, "sample.torrent")
			if err := os.WriteFile(torrentPath, meta.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			binaryPath, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TORRENT_FAILURE_PLAYER", "1")
			t.Setenv("TORRENT_PLAYER_OUTPUT", output)
			if mode == "corrupt" {
				t.Setenv("TORRENT_PLAYER_HANG", "1")
			} else {
				t.Setenv("TORRENT_PLAYER_HANG", "")
			}
			if mode == "player-exit" {
				t.Setenv("TORRENT_PLAYER_EXIT_MARKER", marker)
			} else {
				t.Setenv("TORRENT_PLAYER_EXIT_MARKER", "")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			socket := filepath.Join(dir, "stream.sock")
			err = runWithPlayer(ctx, &cli.Config{TorrentFile: torrentPath, SocketFile: socket}, playback.Player{Path: binaryPath, Args: []string{"-test.run=^TestFailurePlayerProcess$", "--"}})
			if ctx.Err() != nil {
				t.Fatal("pipeline required forced deadline to terminate")
			}
			if mode == "valid" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("expected pipeline failure")
			}
			if mode == "corrupt" && !strings.Contains(err.Error(), "hash mismatch") {
				t.Fatalf("unexpected error: %v", err)
			}
			got, readErr := os.ReadFile(output)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "valid" && len(got) == 0 {
				t.Fatal("valid stream produced no playback bytes")
			}
			if mode != "valid" && len(got) != 0 {
				t.Fatalf("unverified data reached player: %d bytes", len(got))
			}
			want := int32(3)
			if mode == "valid" || mode == "player-exit" {
				want = 1
			}
			if attempts.Load() != want {
				t.Fatalf("connections=%d want %d", attempts.Load(), want)
			}
			if _, err := os.Stat(socket); !os.IsNotExist(err) {
				t.Fatalf("socket was not removed: %v", err)
			}
			// The source must have released the peer, not merely returned an error.
			deadline := time.Now().Add(time.Second)
			for active.Load() != 0 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if active.Load() != 0 {
				t.Fatal("peer connection remained open")
			}
		})
	}
}
