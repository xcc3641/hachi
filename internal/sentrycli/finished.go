package sentrycli

import (
	"sync"
	"time"
)

// finishedFiles remembers the files assemble finished and freed the chunks
// of, for as long as chunks are staged (ttl). Two CI builds of one project
// upload the same files with the same token at once: the second chunk
// upload is deduplicated against the first build's chunks, and the first
// assemble deletes them, so the second build's assemble finds them gone.
// Accepted-but-not-stored files leave no debug_files row, and a stored file
// polled without its debug_id cannot be looked up by checksum alone; this is
// what answers them. In memory: a restart between the two assembles costs a
// re-upload, as it did before.
type finishedFiles struct {
	ttl time.Duration
	now func() time.Time

	mu sync.Mutex
	m  map[finishedKey]finishedFile
}

type finishedKey struct {
	scope     string // upload token, as chunks are scoped
	projectID int64
	sum       string // SHA-1 of the whole file
}

type finishedFile struct {
	res     assembleResult
	debugID string // stored under; "" = accepted, not stored
	at      time.Time
}

func newFinishedFiles(ttl time.Duration) *finishedFiles {
	return &finishedFiles{ttl: ttl, now: time.Now, m: map[finishedKey]finishedFile{}}
}

func (f *finishedFiles) add(k finishedKey, res assembleResult, debugID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[k] = finishedFile{res: res, debugID: debugID, at: f.now()}
}

func (f *finishedFiles) get(k finishedKey) (assembleResult, string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.m[k]
	if !ok || f.now().Sub(e.at) > f.ttl {
		return assembleResult{}, "", false
	}
	return e.res, e.debugID, true
}

// prune drops entries older than ttl.
func (f *finishedFiles) prune() {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	for k, e := range f.m {
		if now.Sub(e.at) > f.ttl {
			delete(f.m, k)
		}
	}
}
