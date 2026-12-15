package notify_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/progress"
	"github.com/thanoslabs/beacon/internal/progress/progresstest"
)

const look = 2 * time.Millisecond

// The database answers every look, and the work itself fails: each of the
// pipeline's workers has to notice. A failed item is put back for a while,
// so most looks find nothing and succeed.

func TestGroupsThatAlwaysFailStallTheWorker(t *testing.T) {
	f := newEscalationFixture(t)
	f.join("db1")
	f.clock.Advance(30 * time.Second)
	breakIt, repair := progresstest.RefuseWrites("INSERT", "notifications")
	progresstest.StallsWhileWorkFails(t, f.pool, f.clock, breakIt, repair, func(ctx context.Context, w *progress.Worker) {
		f.p.RunGroups(ctx, look, w)
	})
}

func TestEscalationsThatAlwaysFailStallTheWorker(t *testing.T) {
	f := newEscalationFixture(t)
	f.open("db1")
	f.clock.Advance(5 * time.Minute)
	breakIt, repair := progresstest.RefuseWrites("INSERT", "notifications")
	progresstest.StallsWhileWorkFails(t, f.pool, f.clock, breakIt, repair, func(ctx context.Context, w *progress.Worker) {
		f.p.RunEscalations(ctx, look, w)
	})
}

// service is a channel that answers every message with err.
type service struct{ err error }

func (s service) Send(context.Context, notify.Message) (string, error) { return "ref", s.err }

func TestDeliveriesThatAlwaysFailStallTheWorker(t *testing.T) {
	refuseAttempts, acceptAttempts := progresstest.RefuseWrites("INSERT", "notification_attempts")
	for _, tt := range []struct{ name, breakIt, repair string }{
		{"the attempt cannot be recorded", refuseAttempts, acceptAttempts},
		{"the group cannot be loaded", `ALTER TABLE alerts RENAME TO hidden`, `ALTER TABLE hidden RENAME TO alerts`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newGroupFixture(t)
			p := f.pipeline(notify.Config{Workers: 2, PollInterval: look}, service{})
			p.SetClock(f.clock.Now)
			f.enqueue(p, f.fire("DiskFull").GroupID, notify.ReasonGroupUpdate)
			progresstest.StallsWhileWorkFails(t, f.pool, f.clock, tt.breakIt, tt.repair, p.Run)
		})
	}
}

// TestRefusalsByAServiceAreProgress: the attempt is on record, and the
// metrics and the timeline say that the service refused. Beacon works.
func TestRefusalsByAServiceAreProgress(t *testing.T) {
	f := newGroupFixture(t)
	p := f.pipeline(notify.Config{Workers: 1, PollInterval: look}, service{err: errors.New("invalid_auth")})
	p.SetClock(f.clock.Now)
	group := f.fire("DiskFull").GroupID
	f.enqueue(p, group, notify.ReasonGroupUpdate)
	tracker := progress.NewTracker()
	tracker.SetClock(f.clock.Now)
	w := tracker.Worker("delivery")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Run(ctx, w) }()
	defer func() { cancel(); <-done }()
	for attempt := 1; attempt <= 5; attempt++ {
		deadline := time.Now().Add(20 * time.Second)
		for {
			var recorded int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM notification_attempts`).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded >= attempt {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("attempt %d was not made", attempt)
			}
			time.Sleep(look)
		}
		// Recorded just before it is reported.
		time.Sleep(50 * time.Millisecond)
		if s := tracker.Stalled(); len(s) != 0 {
			t.Fatalf("stalled after attempt %d was refused and recorded", attempt)
		}
		f.clock.Advance(90 * time.Second)
	}
}
