package sei

import (
	"encoding/binary"
	"fmt"
	"io"
)

// box holds the byte range of an MP4 box's payload (after the header).
type box struct {
	start int64
	end   int64
}

// readBoxHeader reads an MP4 box header at pos (the reader must be positioned
// there). It returns the box type, its total size including the header, and
// the header length. A size field of 0 means the box runs to limit; a size
// field of 1 means a 64-bit size follows. The size is not validated beyond
// being at least the header length: callers decide whether a box overrunning
// limit is an error or a truncated file.
func readBoxHeader(r io.Reader, pos, limit int64) (typ [4]byte, size, hdrLen int64, err error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return typ, 0, 0, err
	}
	copy(typ[:], hdr[4:8])
	hdrLen = 8
	switch size32 := binary.BigEndian.Uint32(hdr[:4]); size32 {
	case 0:
		size = limit - pos
	case 1:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return typ, 0, 0, fmt.Errorf("truncated extended box size: %w", err)
		}
		size = int64(binary.BigEndian.Uint64(ext[:])) //nolint:gosec // G115: negative values rejected below
		hdrLen = 16
	default:
		size = int64(size32)
	}
	if size < hdrLen {
		return typ, 0, 0, fmt.Errorf("invalid box size %d at offset %d", size, pos)
	}
	return typ, size, hdrLen, nil
}

// findBox scans for a named 4-byte box type within [start, end) of r and
// returns the payload range.  It does not descend into containers.  A child
// box that claims to extend past end is rejected, so a returned range never
// escapes its parent.
func findBox(r io.ReadSeeker, start, end int64, name [4]byte) (box, error) {
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return box{}, err
	}
	pos := start
	for pos+8 <= end {
		typ, size, hdrLen, err := readBoxHeader(r, pos, end)
		if err != nil {
			return box{}, err
		}
		if size > end-pos {
			return box{}, fmt.Errorf("box %q at offset %d overruns its parent", typ, pos)
		}
		if typ == name {
			return box{start: pos + hdrLen, end: pos + size}, nil
		}
		pos += size
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return box{}, err
		}
	}
	return box{}, fmt.Errorf("box %q not found", name)
}

func boxName(s string) [4]byte {
	var b [4]byte
	copy(b[:], s)
	return b
}

// readFPSAndDuration parses the first trak's mdhd and stts to compute the
// average fps and clip duration.  Returns ok=false on any parse error so the
// caller can fall back to the configured default.
func readFPSAndDuration(r io.ReadSeeker) (fps, durationS float64, ok bool) {
	size, err := seekerSize(r)
	if err != nil {
		return 0, 0, false
	}

	moov, err := findBox(r, 0, size, boxName("moov"))
	if err != nil {
		return 0, 0, false
	}
	trak, err := findBox(r, moov.start, moov.end, boxName("trak"))
	if err != nil {
		return 0, 0, false
	}
	mdia, err := findBox(r, trak.start, trak.end, boxName("mdia"))
	if err != nil {
		return 0, 0, false
	}

	// mdhd: version(1) + flags(3) + creation(4|8) + modification(4|8) + timescale(4) + duration(4|8)
	mdhd, err := findBox(r, mdia.start, mdia.end, boxName("mdhd"))
	if err != nil {
		return 0, 0, false
	}
	if _, err := r.Seek(mdhd.start, io.SeekStart); err != nil {
		return 0, 0, false
	}
	var versionByte [1]byte
	if _, err := io.ReadFull(r, versionByte[:]); err != nil {
		return 0, 0, false
	}
	version := versionByte[0]
	// skip flags(3)
	if _, err := r.Seek(3, io.SeekCurrent); err != nil {
		return 0, 0, false
	}
	var timescale uint32
	var mdhdDuration uint64
	if version == 1 {
		// creation_time(8) + modification_time(8) + timescale(4) + duration(8)
		var buf [28]byte
		if _, err := io.ReadFull(r, buf[:]); err != nil {
			return 0, 0, false
		}
		timescale = binary.BigEndian.Uint32(buf[16:20])
		mdhdDuration = binary.BigEndian.Uint64(buf[20:28])
	} else {
		// creation_time(4) + modification_time(4) + timescale(4) + duration(4)
		var buf [16]byte
		if _, err := io.ReadFull(r, buf[:]); err != nil {
			return 0, 0, false
		}
		timescale = binary.BigEndian.Uint32(buf[8:12])
		mdhdDuration = uint64(binary.BigEndian.Uint32(buf[12:16]))
	}
	if timescale == 0 {
		return 0, 0, false
	}

	// stts: version(1)+flags(3)+entry_count(4) then pairs of (sample_count(4), sample_delta(4))
	minf, err := findBox(r, mdia.start, mdia.end, boxName("minf"))
	if err != nil {
		return 0, 0, false
	}
	stbl, err := findBox(r, minf.start, minf.end, boxName("stbl"))
	if err != nil {
		return 0, 0, false
	}
	stts, err := findBox(r, stbl.start, stbl.end, boxName("stts"))
	if err != nil {
		return 0, 0, false
	}
	totalFrames, totalDeltas, ok := readSTTS(r, stts)
	if !ok {
		return 0, 0, false
	}
	if totalDeltas == 0 {
		return 0, 0, false
	}

	fps = float64(totalFrames) * float64(timescale) / float64(totalDeltas)
	durationS = float64(mdhdDuration) / float64(timescale)
	return fps, durationS, true
}

// sttsChunkEntries is how many stts entries readSTTS reads per call, so a
// large (or hostile) table is read in bounded memory with few syscalls.
const sttsChunkEntries = 512

// readSTTS sums the sample counts and durations in an stts box.  The entry
// count comes from the file, so it is checked against the box size before any
// of the table is read.
func readSTTS(r io.ReadSeeker, stts box) (totalFrames, totalDeltas uint64, ok bool) {
	// version(1) + flags(3) + entry_count(4), then entry_count * (count(4), delta(4))
	if stts.end-stts.start < 8 {
		return 0, 0, false
	}
	if _, err := r.Seek(stts.start+4, io.SeekStart); err != nil {
		return 0, 0, false
	}
	var countBuf [4]byte
	if _, err := io.ReadFull(r, countBuf[:]); err != nil {
		return 0, 0, false
	}
	entryCount := int64(binary.BigEndian.Uint32(countBuf[:]))
	if entryCount > (stts.end-stts.start-8)/8 {
		return 0, 0, false
	}
	var buf [sttsChunkEntries * 8]byte
	for entryCount > 0 {
		n := min(entryCount, sttsChunkEntries)
		chunk := buf[:n*8]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return 0, 0, false
		}
		for i := 0; i < len(chunk); i += 8 {
			count := uint64(binary.BigEndian.Uint32(chunk[i:]))
			delta := uint64(binary.BigEndian.Uint32(chunk[i+4:]))
			totalFrames += count
			totalDeltas += count * delta
		}
		entryCount -= n
	}
	return totalFrames, totalDeltas, true
}

// seekerSize seeks to the end and returns the file size, then seeks back.
func seekerSize(r io.ReadSeeker) (int64, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	_, err = r.Seek(0, io.SeekStart)
	return size, err
}
