package sei

import (
	"bytes"
	"testing"

	"github.com/jacobalberty/dashmap/internal/pb"
)

func fuzzSeeds(f *testing.F) {
	nal := buildSEINAL(&pb.SeiMetadata{FrameSeqNo: 1, LatitudeDeg: 30.4, LongitudeDeg: -91.1})
	f.Add(buildMP4(nil))
	f.Add(buildMP4(nal))
	f.Add(append(buildMP4(append(nal, nal...)), buildMoovBox(1000, 36, 1000/36)...))
	f.Add(buildMoovBox(90000, 1080, 2500))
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
