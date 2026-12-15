package notify_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
)

// repaging is the policy of the escalation fixture, which pages a group
// again four hours after its escalation stopped.
func (f *escalationFixture) repaging() map[string]notify.Policy {
	policies := f.threeSteps()
	policy := policies[f.policyID]
	policy.RepageAfter = 4 * time.Hour
	policies[f.policyID] = policy
	return policies
}

func newRepageFixture(t *testing.T) *escalationFixture {
	t.Helper()
	f := newEscalationFixture(t)
	f.p.SetPolicies(f.repaging())
	return f
}

// respond applies an action of a person to every alert of a group.
func (f *escalationFixture) respond(groupID string, action alert.Action, opts alert.Options) {
	f.t.Helper()
	if _, err := f.alerts.ApplyToGroup(context.Background(), groupID, action, alert.ChatUser("slack", "U0ADA", "ada"), opts); err != nil {
		f.t.Fatal(err)
	}
}

// repages returns the re-page events on a group's timeline, as JSON.
func (f *escalationFixture) repages(groupID string) string {
	f.t.Helper()
	events, err := f.alerts.GroupTimeline(context.Background(), groupID)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Type == notify.EventRepaged {
			data, _ := json.Marshal(e.Data)
			out = append(out, string(data))
		}
	}
	return strings.Join(out, "\n")
}

// TestRepageAfterAcknowledgement: a group that was acknowledged and is
// still not resolved is paged again, for as long as that is so, and each
// time is on the timeline. Only the first step runs, because someone has
// the group: the rest of the policy is for when nobody does.
func TestRepageAfterAcknowledgement(t *testing.T) {
	f := newRepageFixture(t)
	g := f.open("db1")
	f.clock.Advance(time.Minute)
	f.respond(g, alert.ActionAcknowledge, alert.Options{})
	f.check("acknowledged", g, "#alerts", "acknowledged step 0 pass 0 due in 4h0m0s")

	if n := f.after(4*time.Hour - time.Second); n != 0 {
		t.Error("paged again before the time")
	}
	f.after(time.Second)
	f.check("four hours later", g, "#alerts #alerts", "acknowledged step 0 pass 0 due in 4h0m0s")
	if n := f.escalate(); n != 0 {
		t.Error("the same re-page ran twice")
	}
	f.after(4 * time.Hour)
	f.check("eight hours later", g, "#alerts #alerts #alerts", "acknowledged step 0 pass 0 due in 4h0m0s")

	want := `{"policy":"default","repage":1,"repage_after":"4h","was":"acknowledged"}
{"policy":"default","repage":2,"repage_after":"4h","was":"acknowledged"}`
	if got := f.repages(g); got != want {
		t.Errorf("re-pages on the timeline:\n%s\nwant:\n%s", got, want)
	}

	// Resolving the group ends it.
	f.resolveFromSource("db1")
	f.check("resolved", g, "#alerts #alerts #alerts", "resolved step 0 pass 0")
	if n := f.after(48 * time.Hour); n != 0 {
		t.Error("a resolved group was paged again")
	}
}

// TestRepageAfterAnExhaustedPolicy: when every step ran and nobody
// responded, the whole policy runs again after the interval, from the
// first step, until someone responds.
func TestRepageAfterAnExhaustedPolicy(t *testing.T) {
	f := newRepageFixture(t)
	g := f.open("db1")
	for range 6 {
		f.after(15 * time.Minute)
	}
	pages := "#alerts #team #managers #alerts #team #managers"
	f.check("exhausted", g, pages, "exhausted step 2 pass 1 due in 4h0m0s")
	a, err := f.alerts.GroupAlerts(context.Background(), g)
	if err != nil || a[0].Status != alert.StatusFiring {
		t.Fatalf("the alert of an exhausted policy is %v, %v; want firing", a, err)
	}

	f.after(4 * time.Hour)
	f.check("paged again", g, pages+" #alerts", "active step 0 pass 0 due in 5m0s")
	f.after(5 * time.Minute)
	f.check("and on through the policy", g, pages+" #alerts #team", "active step 1 pass 0 due in 10m0s")
	if got, want := f.repages(g), `{"policy":"default","repage":1,"repage_after":"4h","was":"exhausted"}`; got != want {
		t.Errorf("re-pages on the timeline: %s, want %s", got, want)
	}

	// Someone takes it, and it is asked about again if it stays open.
	f.respond(g, alert.ActionAcknowledge, alert.Options{})
	f.check("acknowledged", g, pages+" #alerts #team", "acknowledged step 1 pass 0 due in 4h0m0s")
}

// TestRepageCountsFromWhenTheEscalationStopped: acknowledging one more
// alert of a group that waits for its re-page does not push it back, and an
// alert that joins is paged with it, not before.
func TestRepageCountsFromWhenTheEscalationStopped(t *testing.T) {
	f := newRepageFixture(t)
	g := f.open("db1")
	f.respond(g, alert.ActionAcknowledge, alert.Options{})
	f.clock.Advance(time.Hour)
	if joined := f.join("db2"); joined.GroupID != g {
		t.Fatalf("db2 joined %s, want the acknowledged group", joined.GroupID)
	}
	if n := f.escalate(); n != 0 {
		t.Error("an alert that joined paged at once")
	}
	f.clock.Advance(time.Hour)
	f.respond(g, alert.ActionAcknowledge, alert.Options{})
	f.check("both acknowledged, two hours in", g, "#alerts", "acknowledged step 0 pass 0 due in 2h0m0s")

	// An alert that nobody took is firing when the re-page comes: the
	// policy runs on from there.
	f.join("db3")
	f.after(2 * time.Hour)
	f.check("paged again with an alert firing", g, "#alerts #alerts", "active step 0 pass 0 due in 5m0s")
}

// TestRepageLeavesSnoozesAndSilencesAlone: a snooze says when to ask again
// and a silence says not to, and a re-page overrules neither.
func TestRepageLeavesSnoozesAndSilencesAlone(t *testing.T) {
	t.Run("snoozed", func(t *testing.T) {
		f := newRepageFixture(t)
		g := f.open("db1")
		f.respond(g, alert.ActionSnooze, alert.Options{SnoozeUntil: f.clock.Now().Add(24 * time.Hour)})
		f.check("snoozed", g, "#alerts", "acknowledged step 0 pass 0")
		if n := f.after(23 * time.Hour); n != 0 {
			t.Error("a snoozed group was paged again")
		}
	})
	t.Run("acknowledged, then snoozed", func(t *testing.T) {
		f := newRepageFixture(t)
		g := f.open("db1")
		f.respond(g, alert.ActionAcknowledge, alert.Options{})
		f.respond(g, alert.ActionSnooze, alert.Options{SnoozeUntil: f.clock.Now().Add(24 * time.Hour)})
		f.after(5 * time.Hour)
		f.check("during the snooze", g, "#alerts", "acknowledged step 0 pass 0")
		f.clock.Advance(19 * time.Hour)
		if _, err := f.alerts.ExpireSnoozes(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.escalate()
		f.check("the snooze ended", g, "#alerts #alerts", "active step 0 pass 0 due in 5m0s")
	})
	t.Run("silenced", func(t *testing.T) {
		f := newRepageFixture(t)
		g := f.open("db1")
		f.respond(g, alert.ActionAcknowledge, alert.Options{})
		f.clock.Advance(3 * time.Hour)
		s := f.silence("db1", 10*time.Hour)
		f.after(time.Hour)
		f.check("silenced", g, "#alerts", "acknowledged step 0 pass 0 due in 9h0m0s")
		if got := f.repages(g); got != "" {
			t.Errorf("a re-page that waits is on the timeline as done: %s", got)
		}
		// Ending the silence early lets it through at once.
		if _, err := f.silences.Expire(context.Background(), s.ID); err != nil {
			t.Fatal(err)
		}
		f.escalate()
		f.check("the silence ended", g, "#alerts #alerts", "acknowledged step 0 pass 0 due in 4h0m0s")
	})
}

// TestRepageFollowsTheConfiguration: a setting or a policy that a reload
// took away pages nobody again, also where a re-page was already waiting.
func TestRepageFollowsTheConfiguration(t *testing.T) {
	for name, policies := range map[string]func(f *escalationFixture) map[string]notify.Policy{
		"the setting is gone": func(f *escalationFixture) map[string]notify.Policy { return f.threeSteps() },
		"the policy is gone":  func(*escalationFixture) map[string]notify.Policy { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRepageFixture(t)
			g := f.open("db1")
			f.respond(g, alert.ActionAcknowledge, alert.Options{})
			f.p.SetPolicies(policies(f))
			f.after(4 * time.Hour)
			f.check("after the reload", g, "#alerts", "acknowledged step 0 pass 0")
		})
	}
}

// TestRepagesSurviveARestartAndFireOnce: the timer is a column in Postgres.
// The process that set it is gone when it falls due, and of several that
// start at that moment exactly one pages each group.
func TestRepagesSurviveARestartAndFireOnce(t *testing.T) {
	f := newRepageFixture(t)
	var groups []string
	for i := range 12 {
		groups = append(groups, f.fireInto(i))
	}
	f.tick()
	for _, g := range groups {
		f.respond(g, alert.ActionAcknowledge, alert.Options{})
	}
	f.clock.Advance(5 * time.Hour)

	var wg sync.WaitGroup
	for range 6 {
		p := f.replica()
		p.SetPolicies(f.repaging())
		wg.Go(func() {
			if _, err := p.EscalateDue(context.Background()); err != nil {
				t.Errorf("EscalateDue: %v", err)
			}
		})
	}
	wg.Wait()
	f.escalate()
	for _, g := range groups {
		f.check("after the restart", g, "#alerts #alerts", "acknowledged step 0 pass 0 due in 4h0m0s")
		if got := strings.Count(f.repages(g), "repage_after"); got != 1 {
			t.Errorf("%d re-pages on the timeline, want 1", got)
		}
	}
}
