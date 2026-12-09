// Package ingest keeps the database in step with a TeslaCam footage tree.
//
// The worker (Run, in run.go) scans the whole tree whenever the watcher
// (watch.go) sees a change. A scan (scan.go) discovers the event folders and
// RecentClips, syncs the event rows, plans each clip against what the
// database already records (clip.go), processes the clips that need it, and
// prunes footage that is gone. What the database holds is cached between
// scans in a scanState (state.go); the SQL lives in store.go, and SEI samples
// become track points in trackpoints.go.
package ingest
