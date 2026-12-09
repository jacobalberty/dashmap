package sei

import (
	"bytes"
	"testing"

	"github.com/jacobalberty/dashmap/internal/pb"
	"github.com/jacobalberty/dashmap/internal/sei/seitest"
)

func fuzzSeeds(f *testing.F) {
	nal := seitest.SEINAL(&pb.SeiMetadata{FrameSeqNo: 1, LatitudeDeg: 30.4, LongitudeDeg: -91.1})
	f.Add(seitest.MP4(nil))
	f.Add(seitest.MP4(nal))
	f.Add(append(seitest.MP4(append(nal, nal...)), seitest.Moov(1000, 36, 1000/36)...))
	f.Add(seitest.Moov(90000, 1080, 2500))
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 1, 'm', 'd', 'a', 't', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
}

// FuzzExtract checks that arbitrary input never panics or hangs Extract.
// Run with: go test -fuzz=FuzzExtract ./internal/sei
func FuzzExtract(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Extract(bytes.NewReader(data), 36)
	})
}

// FuzzProbe checks that arbitrary input never panics or hangs Probe.
func FuzzProbe(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Probe(bytes.NewReader(data))
	})
}
