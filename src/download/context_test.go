package download_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/neepii/torrent_player/src/download"
	"github.com/neepii/torrent_player/src/peer"
	"github.com/neepii/torrent_player/src/pipeline"
)

func TestCancellationInterruptsHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ready := make(chan struct{})
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, peer.HandshakeLen)
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		close(ready)
		io.Copy(io.Discard, c)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source, err := download.New(metadata([]byte("data"), 4), []pipeline.PeerData{{AddrPort: netip.MustParseAddrPort(ln.Addr().String())}}, [20]byte{}, download.Options{Context: ctx})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	result := make(chan error, 1)
	go func() { _, err := source.ReadPiece(); result <- err }()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("handshake not sent")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt handshake")
	}
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		t.Fatal("peer connection remained open")
	}
}
