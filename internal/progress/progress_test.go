package progress_test

import (
	"errors"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/progress"
)

var errWork = errors.New("broken")

// worker is one worker with a clock that the test moves.
type worker struct {
	*progress.Worker
	tracker *progress.Tracker
	now     time.Time
}

func newWorker() *worker {
	w := &worker{tracker: progress.NewTracker(), now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}
	w.tracker.SetClock(func() time.Time { return w.now })
	w.Worker = w.tracker.Worker("steps")
	return w
}

// over runs do every second for d, and reports whether the worker was
// stalled at any moment and whether it is at the end.
func (w *worker) over(d time.Duration, do func(second int)) (ever, atEnd bool) {
	for i := range int(d / time.Second) {
		w.now = w.now.Add(time.Second)
		do(i)
		atEnd = len(w.tracker.Stalled()) > 0
		ever = ever || atEnd
	}
	return ever, atEnd
}

func TestAWorkerThatHangsIsStalled(t *testing.T) {
	w := newWorker()
	if len(w.tracker.Stalled()) != 1 {
		t.Error("a worker that has not looked yet is not stalled")
	}
	w.Report(false, nil)
	if ever, _ := w.over(progress.StalledAfter, func(int) {}); ever {
		t.Error("stalled before the limit")
	}
	if _, end := w.over(time.Second, func(int) {}); !end {
		t.Error("not stalled past the limit")
	}
	w.Report(false, nil)
	if len(w.tracker.Stalled()) != 0 {
		t.Error("still stalled after a look that succeeded")
	}
	// A look that fails says nothing, however often it is made.
	if _, end := w.over(3*time.Minute, func(int) { w.Report(false, errWork) }); !end {
		t.Error("not stalled while every look fails")
	}
	(*progress.Worker)(nil).Report(true, nil) // must not panic
}

// TestEmptyLooksDoNotHideFailures: a failed item is put back for thirty
// seconds, and the looks in between find nothing.
func TestEmptyLooksDoNotHideFailures(t *testing.T) {
	w := newWorker()
	failing := func(i int) {
		if i%30 == 0 {
			w.Report(true, errWork)
		} else {
			w.Report(false, nil)
		}
	}
	if ever, _ := w.over(progress.StalledAfter, failing); ever {
		t.Error("stalled before it has failed for long")
	}
	if _, end := w.over(time.Minute, failing); !end {
		t.Error("not stalled although all its work fails")
	}
	w.Report(true, nil)
	if len(w.tracker.Stalled()) != 0 {
		t.Error("still stalled after it completed an item")
	}
}

// TestOneBadItemBesideGoodOnes: one that always fails does not make a worker
// stalled that completes others.
func TestOneBadItemBesideGoodOnes(t *testing.T) {
	w := newWorker()
	ever, _ := w.over(time.Hour, func(i int) {
		w.Report(i%30 == 0, map[bool]error{true: errWork}[i%30 == 0])
		if i%90 == 45 {
			w.Report(true, nil)
		}
	})
	// The first second finds an item at once, so it has looked by then.
	if ever {
		t.Error("stalled although it completes work")
	}
}

// TestFailuresLapse: an item failed and then went away, and nothing else
// comes. A quiet install must not stay stalled for that.
func TestFailuresLapse(t *testing.T) {
	w := newWorker()
	w.Report(true, errWork)
	if ever, _ := w.over(time.Hour, func(int) { w.Report(false, nil) }); ever {
		t.Error("stalled by a single failure")
	}
	w.over(5*time.Minute, func(i int) { w.Report(i%30 == 0, map[bool]error{true: errWork}[i%30 == 0]) })
	if len(w.tracker.Stalled()) != 1 {
		t.Fatal("not stalled while failing")
	}
	if _, end := w.over(11*time.Minute, func(int) { w.Report(false, nil) }); end {
		t.Error("still stalled although what failed is gone")
	}
	// Failures that begin anew are measured anew.
	if ever, _ := w.over(time.Minute, func(i int) { w.Report(i == 0, map[bool]error{true: errWork}[i == 0]) }); ever {
		t.Error("stalled by the first of new failures")
	}
}
