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

// TestReplicasEndTheSameSnoozesOnce: several replicas start at the same
// moment on the same due snoozes, with nothing to keep them apart. All
// complete, and each snooze ends once.
func TestReplicasEndTheSameSnoozesOnce(t *testing.T) {
	f := newEscalationFixture(t)
	ctx := context.Background()
	var alerts []alert.Alert
	for _, name := range []string{"DiskFull", "CPUHigh"} {
		for _, host := range []string{"db1", "db2"} {
			alerts = append(alerts, f.fireAs(name, host))
		}
	}
	f.clock.Advance(30 * time.Second)
	if n := f.tick(); n != 2 {
		t.Fatalf("%d groups notified, want 2", n)
	}
	for round := range 10 {
		for _, a := range alerts {
			if _, err := f.alerts.Apply(ctx, a.ID, alert.ActionSnooze, alert.System(), alert.Options{SnoozeUntil: f.clock.Now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		f.clock.Advance(time.Minute)
		start := make(chan struct{})
		errs := make(chan error, 4)
		for range 4 {
			go func() {
				<-start
				_, err := f.alerts.ExpireSnoozes(ctx)
				errs <- err
			}()
		}
		close(start)
		for range 4 {
			if err := <-errs; err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		var ended int
		if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM alert_events WHERE type = 'snooze_ended'`).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		if want := 4 * (round + 1); ended != want {
			t.Fatalf("round %d: %d snoozes ended in all, want %d", round, ended, want)
		}
	}
}

// TestASilenceThatEndsDuringSnoozeExpiryDoesNotDeadlock: two groups wait for
// the end of one silence, and an alert of each has a snooze that has run
// out. The silence is ended early while the snoozes end. Expiry locks the
// escalations in the order of their groups; ending the silence must too.
func TestASilenceThatEndsDuringSnoozeExpiryDoesNotDeadlock(t *testing.T) {
	f := newEscalationFixture(t)
	ctx := context.Background()
	f.alerts.Observe(pauseObserver)
	disk, cpu := f.fireAs("DiskFull", "db1"), f.fireAs("CPUHigh", "db1")
	f.fireAs("DiskFull", "db2")
	f.fireAs("CPUHigh", "db2")
	f.clock.Advance(30 * time.Second)
	if n := f.tick(); n != 2 {
		t.Fatalf("%d groups notified, want 2", n)
	}
	first, second := disk, cpu
	if second.GroupID < first.GroupID {
		first, second = second, first
	}
	s := f.silence("db2", time.Hour)
	// Both wait for the silence, as a step does when every alert that fires
	// is silenced. The escalation of the first group is written again, so
	// that an update that scans the table finds the second group's first.
	_, err := f.pool.Exec(ctx, `UPDATE escalations SET silence_id = $1, next_step_at = $2 WHERE alert_group_id = ANY($3::uuid[])`,
		s.ID, f.clock.Now().Add(time.Hour), []string{first.GroupID, second.GroupID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE escalations SET updated_at = updated_at WHERE alert_group_id = $1`, first.GroupID); err != nil {
		t.Fatal(err)
	}
	for _, a := range []alert.Alert{first, second} {
		if _, err := f.alerts.Apply(ctx, a.ID, alert.ActionSnooze, alert.System(), alert.Options{SnoozeUntil: f.clock.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	f.clock.Advance(time.Minute)

	// Expiry is held once it has locked the first group's escalation.
	held := newPause()
	expired, ended := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.alerts.ExpireSnoozes(context.WithValue(ctx, pauseKey{}, held))
		expired <- err
	}()
	select {
	case <-held.reached:
	case err := <-expired:
		t.Fatalf("expiry ended before it was held: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("expiry was never held")
	}
	go func() {
		_, err := f.silences.Expire(ctx, s.ID)
		ended <- err
	}()
	f.waitForLocks(1, ended)
	close(held.release)
	for name, done := range map[string]chan error{"expiry": expired, "the end of the silence": ended} {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s never ended", name)
		}
	}
	for _, g := range []string{first.GroupID, second.GroupID} {
		var due bool
		if err := f.pool.QueryRow(ctx, `SELECT next_step_at <= $2 FROM escalations WHERE alert_group_id = $1`, g, f.clock.Now()).Scan(&due); err != nil {
			t.Fatal(err)
		}
		if !due {
			t.Errorf("the escalation of group %s still waits for the silence that ended", g)
		}
	}
}
