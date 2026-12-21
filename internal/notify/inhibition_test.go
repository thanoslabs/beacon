package notify_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/progress/progresstest"
)

// inhibitionFixture is an escalation fixture whose pipeline also follows an
// inhibition rule: a HostDown alert holds back every other alert of its
// host.
type inhibitionFixture struct {
	*escalationFixture
	inhibitor *inhibit.Inhibitor
}

func newInhibitionFixture(t *testing.T) *inhibitionFixture {
	t.Helper()
	f := &inhibitionFixture{escalationFixture: newEscalationFixture(t)}
	f.inhibitor = inhibit.New(f.pool)
	f.inhibitor.OnChange(f.alerts.WakeGroupsWaitingOn)
	f.inhibitor.OnChange(f.p.WakeEscalationsWaitingOn)
	f.inhibitor.SetRules(hostDown(t))
	f.p.SetInhibitor(f.inhibitor)
	return f
}

func hostDown(t *testing.T) []inhibit.Rule {
	t.Helper()
	rules, err := inhibit.Rules([]config.InhibitionRule{{
		Name:   "host-down",
		Source: config.LabelMatchers{Match: map[string]string{"alertname": "HostDown"}},
		Target: config.LabelMatchers{MatchRE: map[string]string{"alertname": ".+"}},
		Equal:  []string{"host"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// fire fires an alert with this name for a host, in the group of its name.
func (f *inhibitionFixture) fire(name, host string) alert.Alert {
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

func (f *inhibitionFixture) resolve(a alert.Alert) {
	f.t.Helper()
	if _, found, err := f.alerts.ResolveFromSource(context.Background(), f.sourceID, a.Fingerprint, time.Time{}); err != nil || !found {
		f.t.Fatalf("ResolveFromSource = %v, %v", found, err)
	}
}

// TestInhibitedAlertPagesWhenTheSourceResolves is the heart of it: while
// the broad alert is open, the narrow one of the same host is stored and
// pages nobody; an alert of another host pages; and once the broad alert
// resolves, the narrow one that still fires pages at the next look.
func TestInhibitedAlertPagesWhenTheSourceResolves(t *testing.T) {
	f := newInhibitionFixture(t)
	ctx := context.Background()
	down := f.fire("HostDown", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("the broad alert pages", down.GroupID, "escalation_step")

	disk := f.fire("DiskFull", "db1")
	other := f.fire("CPUHigh", "db2")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("inhibited", disk.GroupID, "")
	f.expect("another host", other.GroupID, "escalation_step")
	g, err := f.alerts.Group(ctx, disk.GroupID)
	if err != nil || !slices.Equal(g.Waiting, []string{inhibit.Key(down.ID)}) || g.NotifyAt == nil || !g.NotifyAt.Equal(f.clock.Now().Add(notify.InhibitionRecheck)) {
		t.Fatalf("group = %+v, %v; want it waiting for the HostDown alert, and looked at again within the recheck", g, err)
	}
	if got := f.groupEvents(disk.GroupID); got != "notification_inhibited" {
		t.Errorf("group events = %q", got)
	}

	// Looking again changes nothing and repeats nothing.
	f.clock.Advance(notify.InhibitionRecheck)
	f.tick()
	f.expect("still inhibited", disk.GroupID, "")
	if got := f.groupEvents(disk.GroupID); got != "notification_inhibited" {
		t.Errorf("group events = %q, want one", got)
	}

	// The broad alert resolves: the next look, without waiting for the
	// recheck, pages the narrow one.
	f.clock.Advance(10 * time.Second)
	f.resolve(down)
	if n := f.tick(); n < 1 {
		t.Fatalf("%d groups were looked at after the source resolved", n)
	}
	f.expect("the source resolved", disk.GroupID, "escalation_step")
}

// TestAnAlertDoesNotInhibitItself: the broad alert matches the target of the
// rule too, and still pages.
func TestAnAlertDoesNotInhibitItself(t *testing.T) {
	f := newInhibitionFixture(t)
	down := f.fire("HostDown", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("alone", down.GroupID, "escalation_step")
}

// TestInhibitedAlertThatResolvesNeverPages: nobody was told that it fired.
func TestInhibitedAlertThatResolvesNeverPages(t *testing.T) {
	f := newInhibitionFixture(t)
	f.fire("HostDown", "db1")
	disk := f.fire("DiskFull", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.resolve(disk)
	f.clock.Advance(time.Hour)
	f.tick()
	f.expect("resolved while inhibited", disk.GroupID, "")
}

// TestEscalationWaitsWhileInhibited: an escalation under way stops paging
// more people while every firing alert of its group is inhibited, and goes
// on once the source resolves.
func TestEscalationWaitsWhileInhibited(t *testing.T) {
	f := newInhibitionFixture(t)
	disk := f.fire("DiskFull", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("pages first", disk.GroupID, "escalation_step")

	down := f.fire("HostDown", "db1")
	if n := f.after(5 * time.Minute); n != 1 {
		t.Fatalf("%d escalations looked at, want 1", n)
	}
	if got := f.pages(disk.GroupID); got != "#alerts" {
		t.Errorf("pages while inhibited = %q, want the first step alone", got)
	}
	if got := f.groupEvents(disk.GroupID); got != "escalated,notification_inhibited" {
		t.Errorf("events = %s", got)
	}

	f.resolve(down)
	f.escalate()
	if got := f.pages(disk.GroupID); got != "#alerts #team" {
		t.Errorf("pages after the source resolved = %q, want the second step", got)
	}
}

// TestRuleThatLeavesTheFilesLetsItsTargetsPage: a reload that removes the
// rule wakes what it held back.
func TestRuleThatLeavesTheFilesLetsItsTargetsPage(t *testing.T) {
	f := newInhibitionFixture(t)
	f.fire("HostDown", "db1")
	disk := f.fire("DiskFull", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("inhibited", disk.GroupID, "")

	f.inhibitor.SetRules(nil)
	if err := f.inhibitor.Wake(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.tick()
	f.expect("the rule is gone", disk.GroupID, "escalation_step")
}

// TestSourceResolvingPagesOnceAmongReplicas: when the source resolves,
// several replicas look for due groups at the same moment, and each group
// it held back pages once.
func TestSourceResolvingPagesOnceAmongReplicas(t *testing.T) {
	f := newInhibitionFixture(t)
	ctx := context.Background()
	down := f.fire("HostDown", "db1")
	var groups []string
	for _, name := range []string{"DiskFull", "CPUHigh", "MemoryHigh", "LoadHigh", "SwapFull", "InodesFull"} {
		groups = append(groups, f.fire(name, "db1").GroupID)
	}
	f.clock.Advance(30 * time.Second)
	f.tick()
	for _, g := range groups {
		f.expect("inhibited", g, "")
	}

	f.clock.Advance(time.Minute)
	f.resolve(down)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int
	)
	for range 6 {
		p := f.replica()
		p.SetInhibitor(f.inhibitor)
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
	// The HostDown group is looked at too, to tell that it resolved.
	if total < len(groups) {
		t.Errorf("%d groups were looked at, want at least %d", total, len(groups))
	}
	for _, g := range groups {
		if got := f.pages(g); got != "#alerts" {
			t.Errorf("pages of a group = %q, want the first step once", got)
		}
	}

	// The escalations: the host goes down again, which holds every second
	// step back while replicas look for due steps at the same moment, and
	// once it is back up each runs once.
	down = f.fire("HostDown", "db1")
	escalateAmongReplicas := func() {
		var wg sync.WaitGroup
		for range 6 {
			p := f.replica()
			p.SetInhibitor(f.inhibitor)
			wg.Go(func() {
				if _, err := p.EscalateDue(ctx); err != nil {
					t.Errorf("EscalateDue: %v", err)
				}
			})
		}
		wg.Wait()
		f.escalate()
	}
	f.clock.Advance(5 * time.Minute)
	escalateAmongReplicas()
	for _, g := range groups {
		if got := f.pages(g); got != "#alerts" {
			t.Errorf("while the host is down: pages of a group = %q, want the first step alone", got)
		}
	}
	f.clock.Advance(time.Minute)
	f.resolve(down)
	escalateAmongReplicas()
	for _, g := range groups {
		if got := f.pages(g); got != "#alerts #team" {
			t.Errorf("after the host is back: pages of a group = %q, want the second step once", got)
		}
	}
}

// TestAFailedGroupKeepsItsRetry: once the source resolves, a group that it
// held back is due; when telling about it fails, the group waits for its
// retry, and the look for due groups does not make it due again every
// second meanwhile.
func TestAFailedGroupKeepsItsRetry(t *testing.T) {
	f := newInhibitionFixture(t)
	ctx := context.Background()
	down := f.fire("HostDown", "db1")
	disk := f.fire("DiskFull", "db1")
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("held back", disk.GroupID, "")

	breakIt, repair := progresstest.RefuseWrites("INSERT", "notifications")
	if _, err := f.pool.Exec(ctx, breakIt); err != nil {
		t.Fatal(err)
	}
	f.resolve(down)
	if _, err := f.p.NotifyDueGroups(ctx); err == nil {
		t.Fatal("NotifyDueGroups succeeded while notifications cannot be written")
	}
	var waiting []string
	if err := f.pool.QueryRow(ctx, `SELECT waiting_for FROM alert_groups WHERE id = $1`, disk.GroupID).Scan(&waiting); err != nil || len(waiting) != 0 {
		t.Errorf("waiting_for after the failure = %v, %v; want the resolved source forgotten", waiting, err)
	}
	f.clock.Advance(time.Second)
	if n, _ := f.p.NotifyDueGroups(ctx); n != 0 {
		t.Errorf("%d groups looked at a second after the failure, want none before the retry", n)
	}
	if _, err := f.pool.Exec(ctx, repair); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(30 * time.Second)
	f.tick()
	f.expect("the retry", disk.GroupID, "escalation_step")
}
