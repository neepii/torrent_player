package playback

import (
	"io"
	"sort"
	"time"

	"github.com/Eyevinn/mp4ff/mp4"
)

// nonVideoFragmentDuration is how much media a fragment of a track without
// keyframes, such as an audio track, should describe when FragmentDuration is
// zero. Without a target such a track would get one fragment per sample.
const nonVideoFragmentDuration = time.Second

// Remuxer rewrites a progressive (non-fragmented) MP4 file as fragmented MP4.
//
// The output is the in-process equivalent of
//
//	ffmpeg -i in.mp4 -c copy -movflags frag_keyframe+empty_moov+default_base_moof
//
// that is, an init segment (ftyp + empty moov with mvex/trex) followed by one
// moof/mdat fragment per fragment boundary. Sample payloads are copied, never
// re-encoded.
type Remuxer struct {
	// FragmentDuration, when greater than zero, limits how much media a single
	// fragment may describe: a new fragment starts at the first keyframe at or
	// after this much media has passed. Zero means a new fragment at every
	// keyframe, which matches the frag_keyframe movflag.
	FragmentDuration time.Duration
}

// WriteTo writes src as fragmented MP4 to w.
//
// src must be a progressive, faststart MP4: the moov box has to come before
// every mdat box, so the movie header can be read without pulling the sample
// data through a sequential source first. src must stay readable for the whole
// call, since sample data is read on demand. Video and audio tracks are copied
// without re-encoding; any other handler type is rejected.
//
// Every fragment carries the samples of exactly one track, and the fragments of
// all tracks are written in media-time order, so the tracks are interleaved.
// Fragments are written as they are produced, so a player can start before the
// last fragment exists.
func (r *Remuxer) WriteTo(w io.Writer, src io.ReadSeeker) error {
	inFile, err := mp4.DecodeFile(src, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return errf("decode MP4: %w", err)
	}
	if inFile.IsFragmented() {
		return errf("input is already fragmented")
	}
	if inFile.Moov == nil || inFile.Moov.Mvhd == nil {
		return errf("input has no moov box with an mvhd box")
	}
	if len(inFile.Moov.Traks) == 0 {
		return errf("input has no tracks")
	}
	if err := checkFastStart(inFile); err != nil {
		return err
	}

	tracks := make([]*track, 0, len(inFile.Moov.Traks))
	for i, trak := range inFile.Moov.Traks {
		if err := checkTrack(trak); err != nil {
			return errf("track %d: %w", i+1, err)
		}
		bounds, err := r.fragmentBounds(trak)
		if err != nil {
			return errf("track %d: %w", i+1, err)
		}
		tracks = append(tracks, &track{
			trak:      trak,
			timescale: uint64(trak.Mdia.Mdhd.Timescale),
			bounds:    bounds,
		})
	}

	init, err := initSegment(inFile, tracks)
	if err != nil {
		return err
	}
	if err := init.Encode(w); err != nil {
		return errf("write init segment: %w", err)
	}
	// The player cannot use any fragment before it has the init segment, so
	// hand that out as soon as it exists rather than with the first fragment.
	if err := flush(w); err != nil {
		return errf("flush init segment: %w", err)
	}

	frags := orderFragments(tracks)
	for i, f := range frags {
		frag, err := createFragment(f.track.trak, src, f.track.trackID, uint32(i+1), f.bounds.start, f.bounds.end)
		if err != nil {
			return err
		}
		if err := frag.Encode(w); err != nil {
			return errf("write fragment %d: %w", i+1, err)
		}
		// Hand the fragment to the player as soon as it exists instead of
		// keeping it in a buffer until the whole stream has been remuxed.
		if err := flush(w); err != nil {
			return errf("flush fragment %d: %w", i+1, err)
		}
	}
	return nil
}

// checkFastStart requires moov to precede every mdat box.
//
// moov carries the sample tables the remuxer needs to plan the fragments, and
// it is read before any fragment is written. If an mdat box comes first, a
// source that can only be read in file order has to serve all of that mdat
// before the init segment exists, so the player would get nothing until the
// whole file has been downloaded.
func checkFastStart(inFile *mp4.File) error {
	seenMoov := false
	for _, box := range inFile.Children {
		switch box.Type() {
		case "moov":
			seenMoov = true
		case "mdat":
			if !seenMoov {
				return errf("input is not faststart: an mdat box precedes moov, so playback cannot start before the whole file has been downloaded")
			}
		}
	}
	return nil
}

// flush pushes pending bytes to a writer that buffers them, so the player
// receives each part of the stream as soon as it exists.
func flush(w io.Writer) error {
	f, ok := w.(flusher)
	if !ok {
		return nil
	}
	return f.Flush()
}

// track is one input track prepared for fragmenting.
type track struct {
	trak      *mp4.TrakBox
	trackID   uint32 // output track ID, assigned by the init segment
	timescale uint64
	bounds    []sampleBounds
}

// orderedFragment is one track fragment waiting to be written.
type orderedFragment struct {
	track  *track
	bounds sampleBounds
}

// startSeconds is the fragment's start media time in seconds.
func (f orderedFragment) startSeconds() float64 {
	return float64(f.bounds.decodeTime) / float64(f.track.timescale)
}

// orderFragments returns the fragments of all tracks in media-time order, so a
// player receives the tracks interleaved instead of one complete track after
// another.
func orderFragments(tracks []*track) []orderedFragment {
	var frags []orderedFragment
	for _, t := range tracks {
		for _, b := range t.bounds {
			frags = append(frags, orderedFragment{track: t, bounds: b})
		}
	}
	sort.SliceStable(frags, func(i, j int) bool {
		return frags[i].startSeconds() < frags[j].startSeconds()
	})
	return frags
}

// flusher is a writer that holds back data until it is flushed, such as a
// bufio.Writer, so that the remuxer can push each fragment out on its own.
type flusher interface {
	Flush() error
}

// checkTrack rejects tracks this remuxer cannot copy. Video must be H.264;
// audio is copied with whatever sample description it has.
func checkTrack(trak *mp4.TrakBox) error {
	if trak.Mdia == nil || trak.Mdia.Mdhd == nil || trak.Mdia.Hdlr == nil ||
		trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil {
		return errf("track has no complete mdia/minf/stbl structure")
	}
	if trak.Mdia.Mdhd.Timescale == 0 {
		return errf("track has a zero timescale")
	}
	stbl := trak.Mdia.Minf.Stbl
	switch {
	case stbl.Stsd == nil:
		return errf("track has no stsd box")
	case stbl.Stts == nil:
		return errf("track has no stts box")
	case stbl.Stsz == nil:
		return errf("track has no stsz box")
	case stbl.Stsc == nil:
		return errf("track has no stsc box")
	case stbl.Stco == nil && stbl.Co64 == nil:
		return errf("track has no stco or co64 box")
	}

	switch handler := trak.Mdia.Hdlr.HandlerType; handler {
	case "vide":
		if stbl.Stsd.AvcX == nil {
			return errf("video track has no AVC sample description")
		}
	case "soun":
		if len(stbl.Stsd.Children) == 0 {
			return errf("audio track has no sample description")
		}
	default:
		return errf("track handler %q is not supported, only video and audio are", handler)
	}

	if err := trak.CheckDataIsSelfContained(); err != nil {
		return errf("track data is not self-contained: %w", err)
	}
	return nil
}

// initSegment builds the fragmented init segment for tracks and assigns each
// track the output track ID used in its fragments.
func initSegment(inFile *mp4.File, tracks []*track) (*mp4.InitSegment, error) {
	init := mp4.CreateEmptyInit()
	init.Moov.Mvhd.Timescale = inFile.Moov.Mvhd.Timescale
	init.Moov.Mvex.AddChild(&mp4.MehdBox{FragmentDuration: int64(inFile.Moov.Mvhd.Duration)})

	for _, t := range tracks {
		trak := t.trak
		// The handler type doubles as the media type: CreateHdlr accepts both
		// "vide"/"soun" and "video"/"audio".
		out := init.AddEmptyTrack(trak.Mdia.Mdhd.Timescale, trak.Mdia.Hdlr.HandlerType, trak.Mdia.Mdhd.GetLanguage())
		// Copy the sample descriptions unchanged: payloads are never re-encoded,
		// so the codec configuration has to travel as it is.
		for _, entry := range trak.Mdia.Minf.Stbl.Stsd.Children {
			out.Mdia.Minf.Stbl.Stsd.AddChild(entry)
		}
		// The edit list carries the encoder delay and start offset that keep the
		// tracks aligned; dropping it shifts audio against video.
		if edts := trak.Edts; edts != nil {
			out.Edts = edts
			out.Children = []mp4.Box{out.Tkhd, edts, out.Mdia}
		}
		t.trackID = out.Tkhd.TrackID
	}

	ftyp, err := init.GenerateFtyp(mp4.FtypOptions{})
	if err != nil {
		return nil, errf("generate ftyp: %w", err)
	}
	init.SetFtyp(ftyp)
	return init, nil
}

// sampleBounds is an inclusive, one-based sample number interval together with
// the decode time of its first sample, in the track's timescale.
type sampleBounds struct {
	start, end uint32
	decodeTime uint64
}

// fragmentBounds splits the track's samples into fragments. Video fragments
// start at a keyframe; tracks without keyframes, such as audio, are split at a
// target duration so they do not produce one fragment per sample.
func (r *Remuxer) fragmentBounds(trak *mp4.TrakBox) ([]sampleBounds, error) {
	stbl := trak.Mdia.Minf.Stbl
	nrSamples := trak.GetNrSamples()
	if nrSamples == 0 {
		return nil, errf("track has no samples")
	}

	video := trak.Mdia.Hdlr.HandlerType == "vide"
	target := r.trackFragmentDuration(trak)

	var bounds []sampleBounds
	var lastStart uint64
	for nr := uint32(1); nr <= nrSamples; nr++ {
		start := false
		switch {
		case len(bounds) == 0:
			start = true
		case video && stbl.Stss != nil && !stbl.Stss.IsSyncSample(nr):
			// Fragments may only start at a keyframe.
		case target == 0:
			start = true
		default:
			decodeTime, _, err := stbl.Stts.GetDecodeTime(nr)
			if err != nil {
				return nil, errf("decode time of sample %d: %w", nr, err)
			}
			start = decodeTime-lastStart >= target
		}
		if !start {
			continue
		}
		decodeTime, _, err := stbl.Stts.GetDecodeTime(nr)
		if err != nil {
			return nil, errf("decode time of sample %d: %w", nr, err)
		}
		bounds = append(bounds, sampleBounds{start: nr, decodeTime: decodeTime})
		lastStart = decodeTime
	}

	for i := range bounds {
		bounds[i].end = nrSamples
		if i+1 < len(bounds) {
			bounds[i].end = bounds[i+1].start - 1
		}
	}
	return bounds, nil
}

// trackFragmentDuration converts FragmentDuration to the track's media
// timescale. Zero means a fragment at every keyframe, which only works for
// video; other tracks fall back to nonVideoFragmentDuration.
func (r *Remuxer) trackFragmentDuration(trak *mp4.TrakBox) uint64 {
	timescale := uint64(trak.Mdia.Mdhd.Timescale)
	if r.FragmentDuration > 0 {
		return uint64(r.FragmentDuration) * timescale / uint64(time.Second)
	}
	if trak.Mdia.Hdlr.HandlerType == "vide" {
		return 0
	}
	return uint64(nonVideoFragmentDuration) * timescale / uint64(time.Second)
}

// createFragment builds one moof/mdat fragment for the given sample interval.
func createFragment(trak *mp4.TrakBox, src io.ReadSeeker, trackID, seq uint32, start, end uint32) (*mp4.Fragment, error) {
	stbl := trak.Mdia.Minf.Stbl
	samples, err := trak.GetSampleData(start, end)
	if err != nil {
		return nil, errf("samples %d-%d: %w", start, end, err)
	}
	data, err := readSampleData(trak, src, start, end)
	if err != nil {
		return nil, err
	}

	frag, err := mp4.CreateFragment(seq, trackID)
	if err != nil {
		return nil, errf("create fragment %d: %w", seq, err)
	}

	var pos uint32
	for i, s := range samples {
		decodeTime, _, err := stbl.Stts.GetDecodeTime(start + uint32(i))
		if err != nil {
			return nil, errf("decode time of sample %d: %w", start+uint32(i), err)
		}
		if pos+s.Size > uint32(len(data)) {
			return nil, errf("sample %d runs past the sample data", start+uint32(i))
		}
		frag.AddFullSample(mp4.FullSample{
			Sample:     s,
			DecodeTime: decodeTime,
			Data:       data[pos : pos+s.Size],
		})
		pos += s.Size
	}
	return frag, nil
}

// readSampleData reads the payload of an inclusive sample number interval.
func readSampleData(trak *mp4.TrakBox, src io.ReadSeeker, start, end uint32) ([]byte, error) {
	ranges, err := trak.GetRangesForSampleInterval(start, end)
	if err != nil {
		return nil, errf("ranges for samples %d-%d: %w", start, end, err)
	}
	var data []byte
	for _, r := range ranges {
		if _, err := src.Seek(int64(r.Offset), io.SeekStart); err != nil {
			return nil, errf("seek to %d: %w", r.Offset, err)
		}
		chunk := make([]byte, r.Size)
		if _, err := io.ReadFull(src, chunk); err != nil {
			return nil, errf("read %d bytes at %d: %w", r.Size, r.Offset, err)
		}
		data = append(data, chunk...)
	}
	return data, nil
}
