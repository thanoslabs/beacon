package notify_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/alert"
)

// pause holds the first change of one call to ExpireSnoozes after the
// observers before it have run, which is after the escalation of its group is
// locked.
type pause struct {
	reached, release chan struct{}
	once             sync.Once
}

type pauseKey struct{}

func newPause() *pause { return &pause{reached: make(chan struct{}), release: make(chan struct{})} }

// pauseObserver holds a change made with a context that carries a pause.
func pauseObserver(ctx context.Context, _ pgx.Tx, ev alert.Event, _ alert.Alert) error {
	if p, ok := ctx.Value(pauseKey{}).(*pause); ok && ev.Type == alert.EventSnoozeEnded {
		p.once.Do(func() {
			close(p.reached)
			<-p.release
		})
	}
	return nil
}

// fireAs fires an alert with a name of its own for a host, which puts it in
// a group of that name.
func (f *groupFixture) fireAs(name, host string) alert.Alert {
	f.t.Helper()
	labels := map[string]string{"alertname": name, "host": host}
	key, shared := alert.GroupKey("", []string{"alertname"}, labels)
	a, _, err := f.alerts.Fire(context.Background(), alert.Firing{
		SourceID: f.sourceID, Fingerprint: name + "/" + host, Severity: alert.SeverityCritical, Labels: labels,
		Group: alert.Grouping{Key: key, Labels: shared, Wait: 30 * time.Second, Interval: 5 * time.Minute, EscalationPolicyID: f.policyID},
	})
	if err != nil {
		f.t.Fatalf("Fire: %v", err)
	}
	return a
}

// TestReplicasEndSnoozesTogetherWithoutDeadlock: two replicas end snoozes at
// the same moment, and each took alerts of the same two groups. The first
// change of each is held after it has locked its group's escalation, which
// is when taking the groups in different orders deadlocks. Both must
// complete, and each snooze must end once.
func TestReplicasEndSnoozesTogetherWithoutDeadlock(t *testing.T) {
	f := newEscalationFixture(t)
	ctx := context.Background()
	f.alerts.Observe(pauseObserver)

	disk := f.join("db1")
	cpu := f.fireAs("CPUHigh", "db1")
	f.clock.Advance(30 * time.Second)
	if n := f.tick(); n != 2 {
		t.Fatalf("%d groups notified, want 2", n)
	}
	disk2 := f.join("db2")
	cpu2 := f.fireAs("CPUHigh", "db2")

	// The first replica takes one alert of each group, the disk group's
	// snooze ending first; the second takes the others, the CPU group's
	// first. Ordered by when their snoozes end, they meet the groups in
	// opposite orders.
	snooze := func(a alert.Alert, d time.Duration) {
		t.Helper()
		if _, err := f.alerts.Apply(ctx, a.ID, alert.ActionSnooze, alert.System(), alert.Options{SnoozeUntil: f.clock.Now().Add(d)}); err != nil {
			t.Fatal(err)
		}
	}
	snooze(disk, time.Minute)
	snooze(cpu2, 2*time.Minute)
	snooze(cpu, 3*time.Minute)
	snooze(disk2, 4*time.Minute)
	f.clock.Advance(5 * time.Minute)

	hold, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(ctx) //nolint:errcheck // it is over by then
	if _, err := hold.Exec(ctx, `SELECT 1 FROM alerts WHERE id = ANY($1::uuid[]) FOR UPDATE`, []string{cpu2.ID, disk2.ID}); err != nil {
		t.Fatal(err)
	}

	first, second := newPause(), newPause()
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.alerts.ExpireSnoozes(context.WithValue(ctx, pauseKey{}, first))
		firstDone <- err
	}()
	select {
	case <-first.reached:
	case err := <-firstDone:
		t.Fatalf("the first replica ended before it was held: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the first replica was never held")
	}
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := f.alerts.ExpireSnoozes(context.WithValue(ctx, pauseKey{}, second))
		secondDone <- err
	}()
	// The second replica is held too, or waits for the first.
	reached := make(chan error, 1)
	go func() {
		<-second.reached
		reached <- nil
	}()
	f.waitForLocks(1, reached)
	close(first.release)
	close(second.release)

	for name, done := range map[string]chan error{"first": firstDone, "second": secondDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the %s replica: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the %s replica never ended", name)
		}
	}

	var ended int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM alert_events WHERE type = 'snooze_ended'`).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if ended != 4 {
		t.Errorf("%d snoozes ended, want 4", ended)
	}
	for _, a := range []alert.Alert{disk, disk2, cpu, cpu2} {
		got, err := f.alerts.Get(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != alert.StatusFiring {
			t.Errorf("alert %s is %s, want firing", a.Labels["alertname"]+"/"+a.Labels["host"], got.Status)
		}
	}
}
