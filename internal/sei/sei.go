// Package sei parses SEI metadata embedded in Tesla dashcam MP4 files.
// It is a pure Go port of sei_extractor.py from the dashcam-master reference.
package sei

import (
	"encoding/binary"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"

	"github.com/jacobalberty/dashmap/internal/pb"
)

// ExtractorVersion is bumped whenever the parsing algorithm changes in a way
// that would produce different track_point rows for the same file.  Ingest uses
// this to decide whether to reprocess a segment.
//
// History:
//   - 1: initial extractor.
//   - 2: no parsing change. Bumped once so every clip is re-extracted: before
//     #67, a clip whose back camera file was ingested before its front file
//     kept both files' track points, doubling its track. Re-extraction now
//     replaces a clip's points as a whole, which repairs those clips.
const ExtractorVersion = 2

// Result is returned by Extract.
type Result struct {
	HasSEI    bool
	FPS       float64
	DurationS float64
	Samples   []*pb.SeiMetadata // in file order
}

// Extract reads the MP4 at r, parses SEI metadata from all NALs, and returns
// the full sample list in file order.  fallbackFPS is used when the MP4 header
// cannot be parsed for fps.
func Extract(r io.ReadSeeker, fallbackFPS float64) (*Result, error) {
	fps, durationS, fpsOK := readFPSAndDuration(r)
	if !fpsOK {
		fps = fallbackFPS
	}

	start, end, err := findMdat(r)
	if err != nil {
		return nil, fmt.Errorf("sei: find mdat: %w", err)
	}

	var samples []*pb.SeiMetadata
	if err := iterNALs(r, start, end, func(nal []byte) bool {
		payload := extractProtoPayload(nal)
		if payload == nil {
			return true
		}
		var m pb.SeiMetadata
		if err := proto.Unmarshal(payload, &m); err != nil {
			return true
		}
		samples = append(samples, &m)
		return true
	}); err != nil {
		return nil, err
	}

	return &Result{
		HasSEI:    len(samples) > 0,
		FPS:       fps,
		DurationS: durationS,
		Samples:   samples,
	}, nil
}

// Probe returns true if the file contains at least one SEI user-data-unregistered
// NAL with a valid protobuf payload.  It stops at the first match (Tesla puts
// one on every frame, starting with the first), so it is cheap to call on
// non-representative camera files.
func Probe(r io.ReadSeeker) (bool, error) {
	start, end, err := findMdat(r)
	if err != nil {
		return false, fmt.Errorf("sei: probe find mdat: %w", err)
	}

	found := false
	if err := iterNALs(r, start, end, func(nal []byte) bool {
		payload := extractProtoPayload(nal)
		if payload == nil {
			return true
		}
		var m pb.SeiMetadata
		found = proto.Unmarshal(payload, &m) == nil
		return !found
	}); err != nil && !found {
		return false, err
	}
	return found, nil
}

// H.264 NAL and SEI values used to find Tesla's telemetry.
const (
	nalTypeSEI              = 6    // nal_unit_type of an SEI NAL (low 5 bits of the first byte)
	seiUserDataUnregistered = 5    // SEI payload type that carries Tesla's protobuf
	teslaPad                = 0x42 // padding bytes before the marker
	teslaMarker             = 0x69 // marks the start of the protobuf payload
)

// maxSEINALSize caps the SEI NAL units read into memory. Tesla's SEI payloads
// are a few hundred bytes; anything larger is corrupt or hostile and is skipped
// rather than allocated.
const maxSEINALSize = 1 << 20

// findMdat returns the absolute byte range [start, end) of the mdat payload.
// An mdat whose size field is 0 ("extends to EOF") ends at the end of the file.
// The range is always clamped to the file size.
func findMdat(r io.ReadSeeker) (start, end int64, err error) {
	fileSize, err := seekerSize(r)
	if err != nil {
		return 0, 0, err
	}
	var pos int64
	for pos+8 <= fileSize {
		typ, size, hdrLen, err := readBoxHeader(r, pos, fileSize)
		if err != nil {
			return 0, 0, err
		}
		// Truncated files are common (recording cut off); clamp rather than reject.
		boxEnd := pos + min(size, fileSize-pos)
		if typ == boxName("mdat") {
			return pos + hdrLen, boxEnd, nil
		}
		pos = boxEnd
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return 0, 0, err
		}
	}
	return 0, 0, fmt.Errorf("mdat atom not found")
}

// iterNALs walks the length-prefixed NALs in the mdat payload [start, end) and
// calls fn for each NAL that is type 6 (SEI) subtype 5
// (user-data-unregistered), until fn returns false. A NAL whose length runs
// past end stops the walk:
// the file is truncated or the length is garbage, and either way nothing after
// it can be trusted.
func iterNALs(r io.ReadSeeker, start, end int64, fn func([]byte) bool) error {
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return err
	}
	pos := start
	for pos+4 <= end {
		var lenBuf [4]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			break // short read — treat as the end of mdat
		}
		nalSize := int64(binary.BigEndian.Uint32(lenBuf[:]))
		pos += 4
		if nalSize > end-pos {
			break
		}
		next := pos + nalSize

		if nalSize < 2 || nalSize > maxSEINALSize {
			if _, err := r.Seek(next, io.SeekStart); err != nil {
				return err
			}
			pos = next
			continue
		}

		var first2 [2]byte
		if _, err := io.ReadFull(r, first2[:]); err != nil {
			break
		}
		if (first2[0]&0x1F) != nalTypeSEI || first2[1] != seiUserDataUnregistered {
			// not SEI user-data-unregistered — skip
			if _, err := r.Seek(next, io.SeekStart); err != nil {
				return err
			}
			pos = next
			continue
		}

		nal := make([]byte, nalSize)
		nal[0], nal[1] = first2[0], first2[1]
		if _, err := io.ReadFull(r, nal[2:]); err != nil {
			break
		}
		pos = next
		if !fn(nal) {
			break
		}
	}
	return nil
}

// extractProtoPayload extracts the protobuf payload from a Tesla SEI NAL unit,
// porting the Python reference exactly. The layout is:
//
//	nal[0]      NAL header (type 6, SEI)
//	nal[1]      SEI payload type (5, user data unregistered)
//	nal[2]      payload size (not relied on)
//	nal[3:]     a run of teslaPad bytes, then teslaMarker
//	...         the protobuf, with H.264 emulation-prevention bytes
//	nal[len-1]  the RBSP stop byte
//
// It returns nil if the marker is not where it should be.
func extractProtoPayload(nal []byte) []byte {
	for i := 3; i < len(nal)-1; i++ {
		switch nal[i] {
		case teslaPad:
			continue
		case teslaMarker:
			return stripEmulationPrevention(nal[i+1 : len(nal)-1])
		default:
			return nil
		}
	}
	return nil
}

// stripEmulationPrevention removes H.264 emulation-prevention bytes:
// any 0x03 byte that follows two consecutive 0x00 bytes is dropped.
func stripEmulationPrevention(data []byte) []byte {
	out := make([]byte, 0, len(data))
	zeros := 0
	for _, b := range data {
		if zeros >= 2 && b == 0x03 {
			zeros = 0
			continue
		}
		out = append(out, b)
		if b == 0x00 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}
