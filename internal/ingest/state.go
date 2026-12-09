package ingest

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// scanState is what the worker remembers between scans: what the database
// holds for each segment and event, so a scan with nothing new reads and
// writes nothing in Postgres. The worker is the only writer, so it stays
// accurate; it is reloaded after a failed scan, in case a write went through
// that it does not know about.
type scanState struct {
	loaded    bool
	segments  map[string]knownSegment // by rel path
	eventIDs  map[string]int64        // by folder rel path
	eventSent map[string]uint64       // folder rel path -> fingerprint of the row last upserted
	hwGen     string                  // hardware generation last written

	loads          int // times the state was loaded from Postgres
	eventsUpserted int // event rows sent by the last scan
}

func (st *scanState) load(ctx context.Context, pool *pgxpool.Pool, carID int64) error {
	if st.loaded {
		return nil
	}
	segs, err := loadSegments(ctx, pool, carID)
	if err != nil {
		return err
	}
	ids, err := loadEventIDs(ctx, pool, carID)
	if err != nil {
		return err
	}
	st.segments, st.eventIDs, st.eventSent, st.hwGen = segs, ids, map[string]uint64{}, ""
	st.loaded = true
	st.loads++
	return nil
}
