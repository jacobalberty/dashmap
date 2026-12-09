package sei

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"testing"

	"github.com/jacobalberty/dashmap/internal/pb"
	"github.com/jacobalberty/dashmap/internal/sei/seitest"
)

// A NAL length field far larger than the file must not be allocated.
func TestExtract_OversizedNALLengthIsNotAllocated(t *testing.T) {
	nal := seitest.SEINAL(&pb.SeiMetadata{LatitudeDeg: 1, LongitudeDeg: 2})
	// Claim ~4 GiB for a SEI NAL; the header bytes still say "SEI type 6/5".
	binary.BigEndian.PutUint32(nal[0:4], 0xFFFFFFF0)
	mp4 := seitest.MP4(nal)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	res, err := Extract(bytes.NewReader(mp4), 36)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.HasSEI {
		t.Error("expected no samples from a NAL whose length overruns mdat")
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("Extract allocated %d bytes for a %d-byte file", grew, len(mp4))
	}
}

// A SEI NAL that fits in the file but exceeds maxSEINALSize is skipped, and
// parsing continues with the next NAL.
func TestExtract_SkipsSEINALOverCap(t *testing.T) {
	big := make([]byte, 4+maxSEINALSize+1)
	binary.BigEndian.PutUint32(big[0:4], uint32(maxSEINALSize+1))
	big[4], big[5] = 0x06, 0x05
	good := seitest.SEINAL(&pb.SeiMetadata{LatitudeDeg: 1, LongitudeDeg: 2})
	res, err := Extract(bytes.NewReader(seitest.MP4(append(big, good...))), 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if len(res.Samples) != 1 {
		t.Fatalf("got %d samples, want 1 (the NAL after the oversized one)", len(res.Samples))
	}
}

// An empty mdat (size == header) is empty: boxes after it must not be walked
// as NAL units.
func TestExtract_EmptyMdatFollowedByMoov(t *testing.T) {
	sei := seitest.SEINAL(&pb.SeiMetadata{LatitudeDeg: 1, LongitudeDeg: 2})
	// Put SEI-looking bytes in a free box after an empty mdat.
	mp4 := append(seitest.MP4(nil), seitest.Box("free", sei)...)
	res, err := Extract(bytes.NewReader(mp4), 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.HasSEI {
		t.Error("bytes after an empty mdat were parsed as NALs")
	}
}

// An mdat with size 0 extends to EOF.
func TestExtract_MdatToEOF(t *testing.T) {
	nal := seitest.SEINAL(&pb.SeiMetadata{LatitudeDeg: 1, LongitudeDeg: 2})
	mp4 := seitest.MP4(nal)
	binary.BigEndian.PutUint32(mp4[12:16], 0) // mdat size field (after 12-byte ftyp)
	res, err := Extract(bytes.NewReader(mp4), 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if len(res.Samples) != 1 {
		t.Fatalf("got %d samples, want 1", len(res.Samples))
	}
}

// An stts entry count larger than the box can hold is rejected without
// reading the table.
func TestReadFPSAndDuration_STTSCountOverrunsBox(t *testing.T) {
	moov := seitest.Moov(1000, 10, 100)
	i := bytes.Index(moov, []byte("stts"))
	binary.BigEndian.PutUint32(moov[i+8:i+12], 0xFFFFFFFF) // entry_count
	if _, _, ok := readFPSAndDuration(bytes.NewReader(moov)); ok {
		t.Fatal("expected ok=false for an stts entry count that overruns the box")
	}
}

// A child box that claims to extend past its parent is rejected.
func TestFindBox_ChildOverrunsParent(t *testing.T) {
	inner := seitest.Box("mdhd", make([]byte, 24))
	binary.BigEndian.PutUint32(inner[0:4], 1000) // claims 1000 bytes
	outer := seitest.Box("mdia", inner)
	if _, err := findBox(bytes.NewReader(outer), 8, int64(len(outer)), boxName("mdhd")); err == nil {
		t.Fatal("expected an error for a child box overrunning its parent")
	}
}

// countingReader counts bytes read, to show Probe stops early.
type countingReader struct {
	*bytes.Reader
	read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.read += n
	return n, err
}

func TestProbe_StopsAtFirstSEI(t *testing.T) {
	nal := seitest.SEINAL(&pb.SeiMetadata{LatitudeDeg: 1, LongitudeDeg: 2})
	var mdat []byte
	for range 1000 {
		mdat = append(mdat, nal...)
	}
	r := &countingReader{Reader: bytes.NewReader(seitest.MP4(mdat))}
	found, err := Probe(r)
	if err != nil || !found {
		t.Fatalf("Probe = %v, %v", found, err)
	}
	if r.read > 4*len(nal)+64 {
		t.Errorf("Probe read %d bytes of %d; want it to stop after the first SEI NAL", r.read, len(mdat))
	}
}

func TestExtractProtoPayload_RejectsMisplacedMarker(t *testing.T) {
	// A non-padding byte before the marker means this is not Tesla's layout.
	nal := []byte{0x06, 0x05, 0x10, 0x42, 0x00, 0x69, 0x08, 0x01, 0x80}
	if p := extractProtoPayload(nal); p != nil {
		t.Errorf("payload = %x, want nil", p)
	}
	ok := []byte{0x06, 0x05, 0x10, 0x42, 0x42, 0x69, 0x08, 0x01, 0x80}
	if p := extractProtoPayload(ok); string(p) != "\x08\x01" {
		t.Errorf("payload = %x, want 0801", p)
	}
}
