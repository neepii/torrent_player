package playback_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/neepii/torrent_player/src/playback"
)

const (
	// avPath is 2 s of H.264 video with a keyframe every 0.5 s plus a 8 kHz
	// AAC audio track.
	avPath = "../../testdata/playback/av.mp4"
	// subtitledPath is the single-video fixture with a mov_text subtitle track.
	subtitledPath = "../../testdata/playback/subtitled.mp4"
	// av20Path is the same 20 s video+audio content; its fragmented form is
	// larger than mpv's default stream buffer.
	av20Path = "../../testdata/playback/av20.mp4"
)

// remux decodes a remuxed stream so tests can inspect its tracks and
// fragments.
func remux(t *testing.T, path string) *mp4.File {
	t.Helper()
	var buf bytes.Buffer
	r := playback.Remuxer{}
	if err := r.WriteTo(&buf, openSource(t, path)); err != nil {
		t.Fatalf("WriteTo(%s): %v", path, err)
	}
	f, err := mp4.DecodeFile(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("decode remuxed stream: %v", err)
	}
	if !f.IsFragmented() {
		t.Fatalf("remuxed %s is not fragmented", path)
	}
	return f
}

// initTrack is the per-track state taken from the remuxed init segment.
type initTrack struct {
	handler   string
	timescale uint64
	trex      *mp4.TrexBox
}

// initTracks indexes the remuxed init segment's tracks by track ID.
func initTracks(t *testing.T, f *mp4.File) map[uint32]initTrack {
	t.Helper()
	if f.Init == nil || f.Init.Moov == nil || f.Init.Moov.Mvex == nil {
		t.Fatal("remuxed stream has no init segment")
	}
	tracks := make(map[uint32]initTrack)
	for _, trak := range f.Init.Moov.Traks {
		id := trak.Tkhd.TrackID
		var trex *mp4.TrexBox
		for _, candidate := range f.Init.Moov.Mvex.Trexs {
			if candidate.TrackID == id {
				trex = candidate
				break
			}
		}
		if trex == nil {
			t.Fatalf("track %d has no trex box", id)
		}
		tracks[id] = initTrack{
			handler:   trak.Mdia.Hdlr.HandlerType,
			timescale: uint64(trak.Mdia.Mdhd.Timescale),
			trex:      trex,
		}
	}
	return tracks
}

// TestRemuxerCopiesVideoAndAudioTracks checks that a video+audio MP4 is remuxed
// with one track per input track, one traf per fragment, and fragments that
// follow each other in media time.
func TestRemuxerCopiesVideoAndAudioTracks(t *testing.T) {
	f := remux(t, avPath)
	tracks := initTracks(t, f)
	if len(tracks) != 2 {
		t.Fatalf("init segment has %d tracks, want 2", len(tracks))
	}
	if got := len(f.Init.Moov.Mvex.Trexs); got != 2 {
		t.Fatalf("init segment has %d trex boxes, want 2", got)
	}

	handlers := map[string]int{}
	for _, trak := range f.Init.Moov.Traks {
		handlers[trak.Mdia.Hdlr.HandlerType]++
		stbl := trak.Mdia.Minf.Stbl
		switch trak.Mdia.Hdlr.HandlerType {
		case "vide":
			if stbl.Stsd.AvcX == nil {
				t.Error("video track has no AVC sample description")
			}
		case "soun":
			if len(stbl.Stsd.Children) == 0 {
				t.Error("audio track has no sample description")
			}
		}
	}
	if handlers["vide"] != 1 || handlers["soun"] != 1 {
		t.Fatalf("init segment handlers = %v, want one vide and one soun", handlers)
	}

	// Fragment counts per handler: the video has four keyframes, the audio has
	// none, so it is split at the one-second target instead. The 8 kHz AAC track
	// holds 1024-sample frames, that is 17 frames over 2.176 s.
	wantFragments := map[string]int{"vide": 4, "soun": 3}
	gotFragments := map[string]int{}
	gotSamples := map[string]int{}
	var lastStart float64
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			if got := len(frag.Moof.Trafs); got != 1 {
				t.Fatalf("fragment has %d trafs, want 1", got)
			}
			traf := frag.Moof.Trafs[0]
			id := traf.Tfhd.TrackID
			track, ok := tracks[id]
			if !ok {
				t.Fatalf("fragment references unknown track %d", id)
			}
			gotFragments[track.handler]++

			start := float64(traf.Tfdt.BaseMediaDecodeTime()) / float64(track.timescale)
			if start < lastStart {
				t.Errorf("fragment for %s starts at %.3fs, before the previous fragment at %.3fs",
					track.handler, start, lastStart)
			}
			lastStart = start

			samples, err := frag.GetFullSamples(track.trex)
			if err != nil {
				t.Fatalf("full samples of %s fragment: %v", track.handler, err)
			}
			if len(samples) == 0 {
				t.Errorf("%s fragment at %.3fs has no samples", track.handler, start)
			}
			gotSamples[track.handler] += len(samples)
		}
	}

	for handler, want := range wantFragments {
		if got := gotFragments[handler]; got != want {
			t.Errorf("%s fragments = %d, want %d", handler, got, want)
		}
	}
	if got := gotSamples["vide"]; got != 20 {
		t.Errorf("video samples = %d, want 20", got)
	}
	if got := gotSamples["soun"]; got != 17 {
		t.Errorf("audio samples = %d, want 17", got)
	}

	// Audio payloads must be copied, not re-encoded: the summed sample sizes
	// have to match the source track.
	src, err := mp4.DecodeFile(openSource(t, avPath))
	if err != nil {
		t.Fatalf("decode source: %v", err)
	}
	var wantAudioBytes uint64
	for _, trak := range src.Moov.Traks {
		if trak.Mdia.Hdlr.HandlerType != "soun" {
			continue
		}
		stsz := trak.Mdia.Minf.Stbl.Stsz
		for nr := 1; nr <= int(stsz.GetNrSamples()); nr++ {
			wantAudioBytes += uint64(stsz.GetSampleSize(nr))
		}
	}
	var gotAudioBytes uint64
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			traf := frag.Moof.Trafs[0]
			if tracks[traf.Tfhd.TrackID].handler != "soun" {
				continue
			}
			samples, err := frag.GetFullSamples(tracks[traf.Tfhd.TrackID].trex)
			if err != nil {
				t.Fatalf("full audio samples: %v", err)
			}
			for _, s := range samples {
				gotAudioBytes += uint64(len(s.Data))
			}
		}
	}
	if gotAudioBytes != wantAudioBytes {
		t.Errorf("audio payload = %d bytes, want %d bytes of source samples", gotAudioBytes, wantAudioBytes)
	}
}

// TestRemuxerRejectsUnsupportedTrackTypes checks that only video and audio are
// copied, so a subtitle track fails with a message naming the handler.
func TestRemuxerRejectsUnsupportedTrackTypes(t *testing.T) {
	var buf bytes.Buffer
	err := (&playback.Remuxer{}).WriteTo(&buf, openSource(t, subtitledPath))
	if err == nil {
		t.Fatal("WriteTo accepted a file with a subtitle track")
	}
	for _, want := range []string{"is not supported", "video and audio"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}
