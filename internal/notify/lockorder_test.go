package notify_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/thanoslabs/beacon/internal/alert"
)

// TestNotifyingAGroupDoesNotBlockItsObservers: a group is due, and someone
// acts on one of its alerts at the same moment. The observer of that change
// locks the group's waiting notifications and then queues one, which refers
// to the group; the notification of the group holds the group and then
// waits for those waiting notifications. Holding the group must not keep
// the observer from writing a row that refers to it, or each waits for the
// other until Postgres ends one of them.
//
// The observer is played by a second connection with the statements of
// enqueueUpdate, so that it can stop between the two.
func TestNotifyingAGroupDoesNotBlockItsObservers(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.sent()
	// An update waits in the queue, and an alert that joins makes the
	// group due again once its interval has passed.
	if _, err := f.alerts.Apply(ctx, a.ID, alert.ActionAcknowledge, alert.System(), alert.Options{}); err != nil {
		t.Fatal(err)
	}
	f.join("db2")
	f.clock.Advance(5 * time.Minute)
	f.expect("before", a.GroupID, "escalation_step,group_update")

	observer, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = observer.Rollback(ctx) }()
	if _, err := observer.Exec(ctx, `SELECT 1 FROM notifications WHERE alert_group_id = $1 AND status = 'pending' AND attempts = 0 FOR UPDATE`, a.GroupID); err != nil {
		t.Fatal(err)
	}

	notified := make(chan error, 1)
	go func() {
		_, err := f.p.NotifyDueGroups(ctx)
		notified <- err
	}()
	// The notification of the group waits for the notifications that the
	// observer holds.
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waiting int
		err := f.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the notification of the group never waited for the observer")
		}
	}

	_, err = observer.Exec(ctx, `INSERT INTO notifications (alert_group_id, integration_id, destination, reason, next_attempt_at, created_at)
		VALUES ($1, $2, '#other', 'group_update', $3, $3)`, a.GroupID, f.integrationID, f.clock.Now())
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		t.Fatalf("the observer deadlocked with the notification of the group: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := observer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-notified; err != nil {
		t.Fatalf("NotifyDueGroups: %v", err)
	}
}
