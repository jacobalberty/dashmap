package sei

import (
	"bytes"
	"testing"

	"github.com/jacobalberty/dashmap/internal/pb"
	"github.com/jacobalberty/dashmap/internal/sei/seitest"
)

func TestExtract_NoSEI(t *testing.T) {
	// An MP4 with an empty mdat contains no SEI; Extract should return HasSEI=false.
	mp4 := seitest.MP4(nil)
	r := bytes.NewReader(mp4)
	res, err := Extract(r, 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.HasSEI {
		t.Error("expected HasSEI=false for empty mdat")
	}
	if len(res.Samples) != 0 {
		t.Errorf("expected 0 samples, got %d", len(res.Samples))
	}
}

func TestExtract_WithSEI(t *testing.T) {
	want := &pb.SeiMetadata{
		Version:         1,
		FrameSeqNo:      93654,
		LatitudeDeg:     30.412841,
		LongitudeDeg:    -91.099508,
		VehicleSpeedMps: 11.16,
		GearState:       pb.SeiMetadata_GEAR_DRIVE,
	}
	nal := seitest.SEINAL(want)
	mp4 := seitest.MP4(nal)

	r := bytes.NewReader(mp4)
	res, err := Extract(r, 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if !res.HasSEI {
		t.Fatal("expected HasSEI=true")
	}
	if len(res.Samples) != 1 {
		t.Fatalf("expected 1 sample, got %d", len(res.Samples))
	}
	got := res.Samples[0]
	if got.FrameSeqNo != want.FrameSeqNo {
		t.Errorf("FrameSeqNo: got %d, want %d", got.FrameSeqNo, want.FrameSeqNo)
	}
	if got.GetLatitudeDeg() < 30.41 || got.GetLatitudeDeg() > 30.42 {
		t.Errorf("LatitudeDeg out of range: %f", got.GetLatitudeDeg())
	}
}

func TestExtract_MultipleSEI(t *testing.T) {
	var mdat []byte
	for i := range uint64(5) {
		mdat = append(mdat, seitest.SEINAL(&pb.SeiMetadata{FrameSeqNo: i})...)
	}
	r := bytes.NewReader(seitest.MP4(mdat))
	res, err := Extract(r, 36)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if len(res.Samples) != 5 {
		t.Fatalf("expected 5 samples, got %d", len(res.Samples))
	}
	for i, s := range res.Samples {
		if s.FrameSeqNo != uint64(i) {
			t.Errorf("sample %d: FrameSeqNo=%d, want %d", i, s.FrameSeqNo, i)
		}
	}
}

func TestProbe_True(t *testing.T) {
	mp4 := seitest.MP4(seitest.SEINAL(&pb.SeiMetadata{FrameSeqNo: 1}))
	r := bytes.NewReader(mp4)
	found, err := Probe(r)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !found {
		t.Error("expected Probe=true")
	}
}

func TestProbe_False(t *testing.T) {
	r := bytes.NewReader(seitest.MP4(nil))
	found, err := Probe(r)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if found {
		t.Error("expected Probe=false for empty mdat")
	}
}

func TestStripEmulationPrevention(t *testing.T) {
	// 00 00 03 xx → 00 00 xx  (0x03 after two 0x00s is stripped)
	in := []byte{0x00, 0x00, 0x03, 0x42, 0x00, 0x00, 0x03, 0x00}
	out := stripEmulationPrevention(in)
	want := []byte{0x00, 0x00, 0x42, 0x00, 0x00, 0x00}
	if !bytes.Equal(out, want) {
		t.Errorf("stripEmulationPrevention: got %x, want %x", out, want)
	}
}

func TestStripEmulationPrevention_NoOp(t *testing.T) {
	in := []byte{0x00, 0x01, 0x03, 0x00, 0x00, 0x04}
	out := stripEmulationPrevention(in)
	if !bytes.Equal(out, in) {
		t.Errorf("expected no change: got %x", out)
	}
}

func TestReadFPSAndDuration(t *testing.T) {
	// timescale=10000, frameCount=2154, frameDelta=278 → fps = 2154*10000/(2154*278) ≈ 35.97 ≈ 36
	moov := seitest.Moov(10000, 2154, 278)
	ftyp := seitest.Box("ftyp", []byte("isom"))
	mp4 := append(ftyp, moov...)
	mp4 = append(mp4, seitest.MP4(nil)[12:]...) // append an mdat

	r := bytes.NewReader(mp4)
	fps, dur, ok := readFPSAndDuration(r)
	if !ok {
		t.Fatal("readFPSAndDuration returned ok=false")
	}
	// fps should be ≈ 35.97
	if fps < 35 || fps > 37 {
		t.Errorf("fps out of expected range: %f", fps)
	}
	// duration = 2154*278/10000 = 59.8s
	if dur < 59 || dur > 61 {
		t.Errorf("durationS out of expected range: %f", dur)
	}
}

func TestReadFPSAndDuration_Fallback(t *testing.T) {
	// An MP4 with no moov box: readFPSAndDuration should return ok=false.
	mp4 := seitest.MP4(nil)
	r := bytes.NewReader(mp4)
	_, _, ok := readFPSAndDuration(r)
	if ok {
		t.Error("expected ok=false when no moov present")
	}
}

func TestExtract_FPSFromHeader(t *testing.T) {
	// Build an MP4 with a moov box (timescale=10000, 100 frames, delta=417 ≈ 24fps)
	// and an mdat with one SEI NAL.  Extract should use header fps, not fallback.
	moov := seitest.Moov(10000, 100, 417) // 10000/417 ≈ 23.98 fps
	ftyp := seitest.Box("ftyp", []byte("isom"))
	nal := seitest.SEINAL(&pb.SeiMetadata{FrameSeqNo: 0})
	mdat := seitest.Box("mdat", nal)
	mp4 := append(ftyp, moov...)
	mp4 = append(mp4, mdat...)

	r := bytes.NewReader(mp4)
	res, err := Extract(r, 99) // fallback=99 should NOT be used
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if res.FPS > 25 {
		t.Errorf("expected ~24fps from header, got %f (fallback 99 used?)", res.FPS)
	}
}
