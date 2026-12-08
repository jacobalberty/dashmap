package ingest

import (
	"math"
	"time"

	"github.com/jacobalberty/dashmap/internal/pb"
)

// trackPointRow holds one downsampled SEI sample ready for DB insertion.
type trackPointRow struct {
	ts                  time.Time
	lat                 float64
	lon                 float64
	speedMPS            float32
	headingDeg          float64
	gear                int16
	autopilot           int16
	blinkerLeft         bool
	blinkerRight        bool
	brakeApplied        bool
	acceleratorPedalPos float32
	steeringWheelAngle  float32
	accelX              float64
	accelY              float64
	accelZ              float64
	seiVersion          int32
}

// validFix reports whether lat/lon is a usable GPS position. (0, 0) is what
// the car reports without a fix; NaN or out-of-range values would be stored
// and then break JSON encoding of the track in the API.
func validFix(lat, lon float64) bool {
	if lat == 0 && lon == 0 {
		return false
	}
	return math.Abs(lat) <= 90 && math.Abs(lon) <= 180 // false for NaN
}

// maxSampleOffset bounds how far into a clip a sample's frame number may put
// it. Tesla clips are about a minute long; a sample claiming to be further in
// has a corrupt frame number, and its timestamp would be nonsense.
const maxSampleOffset = time.Hour

// downsample converts a slice of pb.SeiMetadata (in file order) into
// track_point rows at ~1/rateHz samples per second.  It uses the first sample
// in each 1/rateHz bucket that has a valid GPS fix: finite, in range, and not
// (0, 0). Wall-clock = clipTS + (frame_seq_no − firstSeq) / fps; samples whose
// frame number is before the first sample's or implausibly far after it are
// dropped.
func downsample(samples []*pb.SeiMetadata, clipTS time.Time, fps, rateHz float64) []trackPointRow {
	if len(samples) == 0 || fps <= 0 || rateHz <= 0 {
		return nil
	}
	firstSeq := samples[0].GetFrameSeqNo()
	bucketDur := 1.0 / rateHz

	seen := map[int64]bool{}
	var rows []trackPointRow
	for _, m := range samples {
		lat := m.GetLatitudeDeg()
		lon := m.GetLongitudeDeg()
		if !validFix(lat, lon) {
			continue
		}
		seq := m.GetFrameSeqNo()
		if seq < firstSeq {
			continue // unsigned subtraction would wrap to a huge offset
		}
		relSec := float64(seq-firstSeq) / fps
		if relSec > maxSampleOffset.Seconds() {
			continue
		}
		bucket := int64(math.Floor(relSec / bucketDur))
		if seen[bucket] {
			continue
		}
		seen[bucket] = true

		ts := clipTS.Add(time.Duration(relSec * float64(time.Second)))
		rows = append(rows, trackPointRow{
			ts:                  ts,
			lat:                 lat,
			lon:                 lon,
			speedMPS:            m.GetVehicleSpeedMps(),
			headingDeg:          m.GetHeadingDeg(),
			gear:                int16(m.GetGearState().Number()),      //nolint:gosec // G115: small protobuf enum/version value
			autopilot:           int16(m.GetAutopilotState().Number()), //nolint:gosec // G115: small protobuf enum/version value
			blinkerLeft:         m.GetBlinkerOnLeft(),
			blinkerRight:        m.GetBlinkerOnRight(),
			brakeApplied:        m.GetBrakeApplied(),
			acceleratorPedalPos: m.GetAcceleratorPedalPosition(),
			steeringWheelAngle:  m.GetSteeringWheelAngle(),
			accelX:              m.GetLinearAccelerationMps2X(),
			accelY:              m.GetLinearAccelerationMps2Y(),
			accelZ:              m.GetLinearAccelerationMps2Z(),
			seiVersion:          int32(m.GetVersion()), //nolint:gosec // G115: small protobuf enum/version value
		})
	}
	return rows
}
