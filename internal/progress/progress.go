// Package progress knows whether the background workers of this process are
// getting on with their work.
//
// A worker that is stuck or fails on every pass looks, from outside, like
// one with nothing to do. So each reports the passes it completed, and one
// that has completed none for a while is stalled.
//
// This is a memory of the process on purpose: it says whether this replica
// works, which no other replica can know or needs to.
package progress

import (
	"sync/atomic"
	"time"
)

// StalledAfter is how long a worker may go without completing a pass. The
// slowest pass is a delivery that runs into its timeout and then waits to be
// recorded, which is well under a minute.
const StalledAfter = 2 * time.Minute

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

// Worker adds a worker. It is stalled until it has completed a pass.
func (t *Tracker) Worker(name string) *Worker {
	w := &Worker{name: name, now: t.now}
	t.workers = append(t.workers, w)
	return w
}

// Stalled names the workers that have not completed a pass recently.
func (t *Tracker) Stalled() []string {
	var stalled []string
	for _, w := range t.workers {
		last := w.last.Load()
		if last == nil || t.now().Sub(*last) > StalledAfter {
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
	last atomic.Pointer[time.Time]
}

// Passed records that the worker has just completed a pass: it looked for
// work and did what it found, or there was none. A pass that failed is not
// reported.
func (w *Worker) Passed() {
	if w == nil {
		return
	}
	now := w.now()
	w.last.Store(&now)
}
