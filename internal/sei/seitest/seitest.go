// Package seitest builds minimal MP4 files carrying Tesla-style SEI
// telemetry, for tests of the sei parser and of ingest.
package seitest

import (
	"encoding/binary"

	"google.golang.org/protobuf/proto"

	"github.com/jacobalberty/dashmap/internal/pb"
)

// Box returns an MP4 box of the given type around the concatenated payloads.
func Box(name string, payloads ...[]byte) []byte {
	var payload []byte
	for _, p := range payloads {
		payload = append(payload, p...)
	}
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[0:4], uint32(len(b))) //nolint:gosec // test data is small
	copy(b[4:8], name)
	copy(b[8:], payload)
	return b
}

// MP4 returns a 12-byte ftyp box, then the given boxes (e.g. Moov), then an
// mdat box holding mdatPayload. The mdat header therefore starts at offset
// 12 when no boxes are given.
func MP4(mdatPayload []byte, boxes ...[]byte) []byte {
	out := Box("ftyp", []byte("isom"))
	for _, b := range boxes {
		out = append(out, b...)
	}
	return append(out, Box("mdat", mdatPayload)...)
}

// EmptyMP4 returns an MP4 with an empty mdat: a valid file with no SEI.
func EmptyMP4() []byte { return MP4(nil) }

// SEINAL returns a 4-byte-length-prefixed SEI NAL (type 6, payload type 5)
// carrying m the way Tesla does: a run of 0x42 padding, the 0x69 marker, the
// protobuf, and an RBSP stop byte.
func SEINAL(m *pb.SeiMetadata) []byte {
	raw, err := proto.Marshal(m)
	if err != nil {
		panic(err)
	}
	body := []byte{0x06, 0x05, byte(len(raw) + 5), 0x42, 0x42, 0x42, 0x69} //nolint:gosec // size byte is informational
	body = append(body, raw...)
	body = append(body, 0x80)
	nal := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(nal[:4], uint32(len(body))) //nolint:gosec // test data is small
	copy(nal[4:], body)
	return nal
}

// Moov returns a moov→trak→mdia→(mdhd, minf→stbl→stts) box tree describing
// frameCount frames of frameDelta ticks at timescale ticks per second.
func Moov(timescale, frameCount, frameDelta uint32) []byte {
	be := func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
	mdhd := Box("mdhd",
		[]byte{0, 0, 0, 0}, // version + flags
		be(0), be(0),       // creation, modification time
		be(timescale), be(frameCount*frameDelta))
	stts := Box("stts",
		[]byte{0, 0, 0, 0}, // version + flags
		be(1),              // entry count
		be(frameCount), be(frameDelta))
	return Box("moov", Box("trak", Box("mdia", mdhd, Box("minf", Box("stbl", stts)))))
}

// TrackMP4 returns an MP4 of n frames at 36 fps, each with an SEI sample at
// lat/lon (frame numbers 0..n-1, gear drive).
func TrackMP4(n int, lat, lon float64) []byte {
	var mdat []byte
	for i := range n {
		mdat = append(mdat, SEINAL(&pb.SeiMetadata{
			FrameSeqNo: uint64(i), LatitudeDeg: lat, LongitudeDeg: lon, //nolint:gosec // i >= 0
			GearState: pb.SeiMetadata_GEAR_DRIVE, Version: 1,
		})...)
	}
	return MP4(mdat, Moov(36000, uint32(n), 1000)) //nolint:gosec // test data is small
}
