// Package progress knows whether the background workers of this process are
// getting on with their work.
//
// A worker that hangs, or whose work always fails, looks from outside like
// one with nothing to do. So each reports what becomes of every look for
// work, and one that hangs or only fails is stalled.
//
// This is a memory of the process on purpose: it says whether this replica
// works, which no other replica can know or needs to.
package progress

import (
	"sync"
	"time"
)

const (
	// StalledAfter is how long a worker may go without a look that
	// succeeds, and how long it may fail without completing anything. The
	// slowest look is a delivery that runs into its timeout and then waits
	// to be recorded, which is well under a minute.
	StalledAfter = 2 * time.Minute
	// failuresLapse is how long after its last failure a worker is no
	// longer taken to be failing. Work that fails is tried again within
	// minutes, so when no failure follows, the work has gone: its alert was
	// resolved, or it was given up. It is longer than the longest wait
	// between two attempts, which is the backoff of deliveries.
	failuresLapse = 10 * time.Minute
)

// Tracker holds the workers of a process. Add every worker before the first
// call to Stalled.
type Tracker struct {
	workers []*Worker
	now     func() time.Time
}

// NewTracker returns a tracker without workers.
func NewTracker() *Tracker { return &Tracker{now: time.Now} }

// SetClock replaces the clock, so tests can move time. Call it before Worker.
func (t *Tracker) SetClock(now func() time.Time) { t.now = now }

// Worker adds a worker. It is stalled until it has looked for work once.
func (t *Tracker) Worker(name string) *Worker {
	w := &Worker{name: name, now: t.now}
	t.workers = append(t.workers, w)
	return w
}

// Stalled names the workers that hang or only fail.
func (t *Tracker) Stalled() []string {
	var stalled []string
	for _, w := range t.workers {
		if w.stalled(t.now()) {
			stalled = append(stalled, w.name)
		}
	}
	return stalled
}

// Worker is one background worker. A nil Worker can be used and remembers
// nothing, for callers that do not ask.
type Worker struct {
	name string
	now  func() time.Time

	mu sync.Mutex
	// looked is when the worker last found out whether there was work.
	looked time.Time
	// failingSince is the first failure since an item was last completed,
	// and failed the latest one. Both are zero when there is none.
	failingSince, failed time.Time
}

// Report says what became of one look for work: whether there was an item,
// and the error of looking for it or of dealing with it.
//
// Finding nothing does not make up for a failure. An item that failed is put
// back for a while, and until then there is nothing to find.
func (w *Worker) Report(found bool, err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	switch {
	case err == nil:
		w.looked = now
		if found {
			w.failingSince, w.failed = time.Time{}, time.Time{}
		}
	case found:
		w.looked = now
		if w.failed.IsZero() || now.Sub(w.failed) > failuresLapse {
			w.failingSince = now
		}
		w.failed = now
	default:
		// The look itself failed, so nothing is known.
	}
}

func (w *Worker) stalled(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.looked.IsZero() || now.Sub(w.looked) > StalledAfter {
		return true
	}
	return w.failed.Sub(w.failingSince) > StalledAfter && now.Sub(w.failed) <= failuresLapse
}
