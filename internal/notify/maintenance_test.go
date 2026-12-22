package notify_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/silence"
)

// maintenanceFixture is an escalation fixture whose pipeline also listens to
// maintenance windows.
type maintenanceFixture struct {
	*escalationFixture
	windows *maintenance.Store
}

func newMaintenanceFixture(t *testing.T) *maintenanceFixture {
	t.Helper()
	f := &maintenanceFixture{escalationFixture: newEscalationFixture(t)}
	f.windows = maintenance.NewStore(f.pool)
	f.windows.SetClock(f.clock.Now)
	f.windows.OnEnd(f.alerts.WakeGroupsWaitingOn)
	f.windows.OnEnd(f.p.WakeEscalationsWaitingOn)
	f.p.SetWindows(f.windows)
	return f
}

// window creates a window for a host, from now, for the duration.
func (f *maintenanceFixture) window(host string, d time.Duration) maintenance.Window {
	f.t.Helper()
	w, err := f.windows.Create(context.Background(), maintenance.New{
		Matchers: []silence.Matcher{{Label: "host", Operator: silence.Equal, Value: host}},
		EndsAt:   f.clock.Now().Add(d), Reason: "patching " + host,
	}, f.author)
	if err != nil {
		f.t.Fatalf("create window: %v", err)
	}
	return w
}

// TestAlertInMaintenanceIsShownAndPagesWhenTheWindowEnds is the heart of
// it: an alert that arrives in a window is stored like any other and pages
// nobody, and when the window ends while it still fires, it pages then.
func TestAlertInMaintenanceIsShownAndPagesWhenTheWindowEnds(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	w := f.window("db1", 2*time.Hour)

	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	if n := f.tick(); n != 1 {
		t.Fatalf("%d groups were looked at, want 1", n)
	}
	f.expect("in maintenance", a.GroupID, "")
	g, err := f.alerts.Group(ctx, a.GroupID)
	if err != nil || g.NotifiedAt != nil || g.NotifyAt == nil || !g.NotifyAt.Equal(w.EndsAt) || !slices.Equal(g.Waiting, []string{w.Key()}) || g.SilenceID != "" {
		t.Fatalf("group = %+v, %v; want it not notified, due when the window ends and waiting for it", g, err)
	}
	if got := f.groupEvents(a.GroupID); got != "notification_in_maintenance" {
		t.Errorf("group events = %q, want the timeline to say that a window held the notification back", got)
	}
	if found, err := f.windows.Find(ctx, []map[string]string{a.Labels, {"host": "db2"}}); err != nil || found[0] == nil || found[0].Reason != "patching db1" || found[1] != nil {
		t.Errorf("Find = %v, %v; want the window for db1 alone", found, err)
	}

	// Repeats change nothing, and the timeline does not repeat itself.
	for range 3 {
		f.clock.Advance(20 * time.Minute)
		f.join("db1")
		f.tick()
	}
	f.expect("an hour into the window", a.GroupID, "")
	if got := f.groupEvents(a.GroupID); got != "notification_in_maintenance" {
		t.Errorf("group events = %q", got)
	}

	// The window ends and the alert still fires: now it pages.
	f.clock.Advance(time.Hour)
	if n := f.tick(); n != 1 {
		t.Fatalf("%d groups were notified when the window ended, want 1", n)
	}
	f.expect("the window ended", a.GroupID, "escalation_step")
	if g, _ := f.alerts.Group(ctx, a.GroupID); g.NotifiedAt == nil || len(g.Waiting) != 0 {
		t.Errorf("group after the window = %+v", g)
	}
}

func TestAlertThatResolvesInMaintenanceNeverPages(t *testing.T) {
	f := newMaintenanceFixture(t)
	f.window("db1", 2*time.Hour)
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.clock.Advance(time.Hour)
	f.resolveFromSource("db1")
	f.clock.Advance(24 * time.Hour)
	if n := f.tick(); n != 0 {
		t.Errorf("%d groups were due after the alert resolved in maintenance", n)
	}
	f.expect("resolved in maintenance", a.GroupID, "")
	if g, _ := f.alerts.Group(context.Background(), a.GroupID); len(g.Waiting) != 0 {
		t.Errorf("a resolved group still waits for %v", g.Waiting)
	}
}

// TestEndingAWindowEarlyPagesAtOnce: ending a window early does not leave
// its alerts quiet until the end it used to have, for the group and for the
// escalation alike.
func TestEndingAWindowEarlyPagesAtOnce(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	w := f.window("db1", 8*time.Hour)
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("in maintenance", a.GroupID, "")

	f.clock.Advance(10 * time.Minute)
	if _, err := f.windows.End(ctx, w.ID); err != nil {
		t.Fatalf("End: %v", err)
	}
	if n := f.tick(); n != 1 {
		t.Fatalf("%d groups were notified after the window was ended, want 1", n)
	}
	f.expect("the window was ended", a.GroupID, "escalation_step")

	// The escalation: a window that begins while it runs holds the next
	// step back, and ending it lets the step run at the next look.
	w = f.window("db1", 8*time.Hour)
	if n := f.after(5 * time.Minute); n != 1 {
		t.Fatalf("%d escalations looked at, want 1", n)
	}
	f.check("in maintenance", a.GroupID, "#alerts", "active step 0 pass 0 due in 7h55m0s")
	if got := f.groupEvents(a.GroupID); got != "notification_in_maintenance,escalated,notification_in_maintenance" {
		t.Errorf("events = %s", got)
	}
	if _, err := f.windows.End(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if n := f.escalate(); n != 1 {
		t.Fatalf("%d steps ran after the window was ended, want 1", n)
	}
	f.check("after the window was ended", a.GroupID, "#alerts #team", "active step 1 pass 0 due in 10m0s")
}

// TestEscalationWaitsForTheWindowToEnd: the next step waits for the end of
// the occurrence, and an alert that no window covers keeps the group
// escalating.
func TestEscalationWaitsForTheWindowToEnd(t *testing.T) {
	f := newMaintenanceFixture(t)
	g := f.open("db1")
	f.clock.Advance(time.Minute)
	f.window("db1", 30*time.Minute)
	f.after(4 * time.Minute)
	f.check("in maintenance", g, "#alerts", "active step 0 pass 0 due in 26m0s")
	if n := f.after(25 * time.Minute); n != 0 {
		t.Error("a step ran in maintenance")
	}
	f.after(time.Minute)
	f.check("the window ran out", g, "#alerts #team", "active step 1 pass 0 due in 10m0s")

	f.window("db1", 10*time.Hour)
	f.join("db2")
	f.after(10 * time.Minute)
	f.check("one of two alerts in maintenance", g, "#alerts #team #managers", "active step 2 pass 0 due in 15m0s")
}

// TestWindowThatRepeats: each occurrence holds what fires in it, and the
// time between occurrences does not.
func TestWindowThatRepeats(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	// The fixture's clock is 12:00 UTC. The window is every day from 12:00
	// to 13:00 in Berlin, which is 11:00 to 12:00 UTC in March.
	start := time.Date(2026, 2, 1, 11, 0, 0, 0, time.UTC)
	w, err := f.windows.Create(ctx, maintenance.New{
		Matchers: []silence.Matcher{{Label: "host", Operator: silence.Equal, Value: "db1"}},
		StartsAt: start, EndsAt: start.Add(time.Hour), Repeat: config.RepeatDaily, TimeZone: "Europe/Berlin", Reason: "nightly backup",
	}, f.author)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Between two occurrences: the alert pages.
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("between occurrences", a.GroupID, "escalation_step")
	f.resolveFromSource("db1")

	// The next day, in the occurrence: it waits for its end.
	f.clock.Advance(23*time.Hour + 15*time.Minute)
	b := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("in the occurrence", b.GroupID, "")
	g, _ := f.alerts.Group(ctx, b.GroupID)
	if want := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC); g.NotifyAt == nil || !g.NotifyAt.Equal(want) || !slices.Equal(g.Waiting, []string{w.Key()}) {
		t.Fatalf("group = due %v waiting for %v; want due at the end of the occurrence, %v", g.NotifyAt, g.Waiting, want)
	}
	f.clock.Advance(45 * time.Minute)
	f.tick()
	f.expect("after the occurrence", b.GroupID, "escalation_step")
}

// TestWindowsOfTheFiles: a window of the configuration acts as one created
// through the API, and a change of the files wakes what waited for one.
func TestWindowsOfTheFiles(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	start := config.Timestamp(f.clock.Now().Add(-time.Hour))
	configured, err := maintenance.Configured([]config.MaintenanceWindow{{
		Name: "db-upgrade", Reason: "upgrading the database", Match: map[string]string{"host": "db1"}, StartsAt: &start, Duration: config.Duration(4 * time.Hour),
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.windows.SetConfigured(configured)
	a := f.join("db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("in the window of the files", a.GroupID, "")
	if g, _ := f.alerts.Group(ctx, a.GroupID); !slices.Equal(g.Waiting, []string{"maintenance:config:db-upgrade"}) {
		t.Fatalf("group waits for %v", g.Waiting)
	}

	// The files no longer have it.
	f.windows.SetConfigured(nil)
	if err := f.windows.Wake(ctx, maintenance.ConfiguredPrefix); err != nil {
		t.Fatal(err)
	}
	if n := f.tick(); n != 1 {
		t.Fatalf("%d groups looked again after the files changed, want 1", n)
	}
	f.expect("the window left the files", a.GroupID, "escalation_step")
}

// TestSilenceAndWindowTogether: a group waits for both, says so once for
// each, and looks again when the first of them ends.
func TestSilenceAndWindowTogether(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	s := f.silence("db1", 3*time.Hour)
	w := f.window("db2", time.Hour)
	a := f.join("db1")
	f.join("db2")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("both quiet", a.GroupID, "")
	g, _ := f.alerts.Group(ctx, a.GroupID)
	if g.SilenceID != s.ID || !slices.Equal(g.Waiting, []string{w.Key()}) || g.NotifyAt == nil || !g.NotifyAt.Equal(w.EndsAt) {
		t.Fatalf("group = %+v; want it waiting for both, due when the window ends", g)
	}
	if got := f.groupEvents(a.GroupID); got != "notification_silenced,notification_in_maintenance" {
		t.Errorf("events = %s", got)
	}
	// The window ends: db2 pages, db1 stays out of the message.
	f.clock.Advance(time.Hour)
	f.tick()
	f.expect("the window ended", a.GroupID, "escalation_step")
}

// TestEveryWindowIsRemembered: a group remembers every window that keeps one
// of its alerts quiet, not only the one that ends first, so ending a later
// window early wakes it, and each window gets its event.
func TestEveryWindowIsRemembered(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	first := f.window("db1", 2*time.Hour)
	later := f.window("db2", 4*time.Hour)
	a := f.join("db1")
	f.join("db2")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("both in maintenance", a.GroupID, "")
	want := []string{first.Key(), later.Key()}
	slices.Sort(want)
	if g, err := f.alerts.Group(ctx, a.GroupID); err != nil || !slices.Equal(g.Waiting, want) || g.NotifyAt == nil || !g.NotifyAt.Equal(first.EndsAt) {
		t.Fatalf("group = %+v, %v; want it waiting for both windows and due when the first ends", g, err)
	}
	if got := f.groupEvents(a.GroupID); got != "notification_in_maintenance,notification_in_maintenance" {
		t.Errorf("group events = %q, want one for each window", got)
	}

	// The window that ends later is ended first: db2 pages now, not when
	// the other window ends.
	f.clock.Advance(time.Hour)
	if _, err := f.windows.End(ctx, later.ID); err != nil {
		t.Fatalf("End: %v", err)
	}
	if n := f.tick(); n != 1 {
		t.Fatalf("%d groups were looked at after the later window was ended, want 1", n)
	}
	f.expect("the later window was ended", a.GroupID, "escalation_step")
	if g, _ := f.alerts.Group(ctx, a.GroupID); !slices.Equal(g.Waiting, []string{first.Key()}) {
		t.Errorf("group waits for %v, want the window that still holds db1", g.Waiting)
	}
}

// TestWindowEndPagesOnceAmongReplicas: when a window ends, on time or early,
// several replicas look for due groups at the same moment, and each group
// pages once.
func TestWindowEndPagesOnceAmongReplicas(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	var all []string
	for round, early := range []bool{false, true} {
		w, err := f.windows.Create(ctx, maintenance.New{
			Matchers: []silence.Matcher{{Label: "alertname", Operator: silence.Matches, Value: "A[0-9]+"}},
			EndsAt:   f.clock.Now().Add(time.Hour), Reason: "patching",
		}, f.author)
		if err != nil {
			t.Fatal(err)
		}
		var groups []string
		for i := range 8 {
			groups = append(groups, f.fireInto(round*100+i))
		}
		f.tick()
		for _, g := range groups {
			f.expect("in maintenance", g, "")
		}

		if early {
			f.clock.Advance(10 * time.Minute)
			if _, err := f.windows.End(ctx, w.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			f.clock.Advance(time.Hour)
		}
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			total int
		)
		for range 6 {
			p := f.replica()
			p.SetWindows(f.windows)
			wg.Go(func() {
				n, err := p.NotifyDueGroups(ctx)
				if err != nil {
					t.Errorf("NotifyDueGroups: %v", err)
				}
				mu.Lock()
				total += n
				mu.Unlock()
			})
		}
		wg.Wait()
		total += f.tick()
		if total != len(groups) {
			t.Errorf("early %v: %d groups were notified, want %d", early, total, len(groups))
		}
		for _, g := range groups {
			if got := f.pages(g); got != "#alerts" {
				t.Errorf("early %v: pages of a group = %q, want the first step once", early, got)
			}
		}
		all = append(all, groups...)
	}

	// The escalations: a window that begins holds every second step back
	// while replicas look for due steps at the same moment, and when it is
	// ended each runs once.
	w, err := f.windows.Create(ctx, maintenance.New{
		Matchers: []silence.Matcher{{Label: "alertname", Operator: silence.Matches, Value: "A[0-9]+"}},
		EndsAt:   f.clock.Now().Add(time.Hour), Reason: "patching",
	}, f.author)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(10 * time.Minute)
	escalateAmongReplicas := func() int {
		var (
			wg    sync.WaitGroup
			mu    sync.Mutex
			total int
		)
		for range 6 {
			p := f.replica()
			p.SetWindows(f.windows)
			wg.Go(func() {
				n, err := p.EscalateDue(ctx)
				if err != nil {
					t.Errorf("EscalateDue: %v", err)
				}
				mu.Lock()
				total += n
				mu.Unlock()
			})
		}
		wg.Wait()
		return total + f.escalate()
	}
	escalateAmongReplicas()
	for _, g := range all {
		if got := f.pages(g); got != "#alerts" {
			t.Errorf("during the window: pages of a group = %q, want the first step alone", got)
		}
	}
	if _, err := f.windows.End(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	escalateAmongReplicas()
	for _, g := range all {
		if got := f.pages(g); got != "#alerts #team" {
			t.Errorf("after the window: pages of a group = %q, want the second step once", got)
		}
	}
}
