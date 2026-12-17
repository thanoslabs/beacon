package summary_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/provision/provisiontest"
	"github.com/thanoslabs/beacon/internal/schedule"
	"github.com/thanoslabs/beacon/internal/silence"
	"github.com/thanoslabs/beacon/internal/summary"
)

// weekly is due on Mondays at 09:00 UTC. The tests begin on Wednesday
// 4 March 2026, so the first summary is due on the 9th.
var (
	weekly = schedule.Recurrence{TimeZone: "UTC", Days: 7, Time: "09:00", Day: "monday"}
	begin  = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
)

func monday(day int) time.Time { return time.Date(2026, 3, day, 9, 0, 0, 0, time.UTC) }

type sent struct {
	integrationID string
	summary       notify.Summary
	last          bool
}

type fixture struct {
	t             *testing.T
	pool          *pgxpool.Pool
	store         *summary.Store
	alerts        *alert.Store
	silences      *silence.Store
	sourceID      string
	integrationID string
	policyID      string
	otherPolicyID string

	mu    sync.Mutex
	now   time.Time
	fail  error
	calls []sent
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := postgrestest.NewMigrated(t)
	f := &fixture{
		t: t, pool: pool, now: begin, alerts: alert.NewStore(pool), silences: silence.NewStore(pool),
		sourceID:      provisiontest.Row(t, pool, provision.Sources, "test"),
		integrationID: provisiontest.Row(t, pool, provision.Integrations, "chat"),
		policyID:      provisiontest.Row(t, pool, provision.EscalationPolicies, "platform"),
		otherPolicyID: provisiontest.Row(t, pool, provision.EscalationPolicies, "shop"),
	}
	f.alerts.SetClock(f.clock)
	f.silences.SetClock(f.clock)
	f.store = f.replica()
	return f
}

// replica is another process on the same database.
func (f *fixture) replica() *summary.Store {
	s := summary.NewStore(f.pool, slog.New(slog.DiscardHandler), f.alerts, f.silences, f)
	s.SetClock(f.clock)
	return s
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) at(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = now
}

func (f *fixture) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

// SendSummary makes the fixture the sender of its stores.
func (f *fixture) SendSummary(_ context.Context, integrationID string, s notify.Summary, last bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sent{integrationID, s, last})
	return f.fail
}

func (f *fixture) apply(plans ...summary.Plan) {
	f.t.Helper()
	if err := f.store.Apply(context.Background(), plans); err != nil {
		f.t.Fatalf("Apply: %v", err)
	}
}

func (f *fixture) plan(policyID, destination string, r schedule.Recurrence) summary.Plan {
	return summary.Plan{PolicyID: policyID, IntegrationID: f.integrationID, Destination: destination, Recurrence: r}
}

// send lets the store send what is due and returns what it tried.
func (f *fixture) send() []sent {
	f.t.Helper()
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	if _, err := f.store.SendDue(context.Background()); err != nil {
		f.t.Fatalf("SendDue: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// one is send for exactly one summary.
func (f *fixture) one() notify.Summary {
	f.t.Helper()
	calls := f.send()
	if len(calls) != 1 {
		f.t.Fatalf("%d summaries were sent, want 1", len(calls))
	}
	return calls[0].summary
}

func (f *fixture) none() {
	f.t.Helper()
	if calls := f.send(); len(calls) != 0 {
		f.t.Fatalf("%d summaries were sent at %v, want none: %+v", len(calls), f.clock(), calls)
	}
}

func (f *fixture) fire(host, policyID string) alert.Alert {
	f.t.Helper()
	labels := map[string]string{"alertname": "DiskFull", "host": host}
	a, _, err := f.alerts.Fire(context.Background(), alert.Firing{
		SourceID: f.sourceID, Fingerprint: host, Severity: alert.SeverityCritical, Labels: labels,
		Group: alert.Grouping{Key: host, Labels: labels, EscalationPolicyID: policyID},
	})
	if err != nil {
		f.t.Fatalf("Fire: %v", err)
	}
	return a
}

func (f *fixture) resolve(host string) {
	f.t.Helper()
	if _, found, err := f.alerts.ResolveFromSource(context.Background(), f.sourceID, host, time.Time{}); err != nil || !found {
		f.t.Fatalf("ResolveFromSource(%s) = %v, %v", host, found, err)
	}
}

func hosts(s notify.Summary) []string {
	out := []string{}
	for _, a := range s.Overview.Oldest {
		out = append(out, a.Labels["host"])
	}
	return out
}

func wantPeriod(t *testing.T, s notify.Summary, from, to time.Time) {
	t.Helper()
	if !s.From.Equal(from) || !s.To.Equal(to) {
		t.Errorf("the period is %v to %v, want %v to %v", s.From, s.To, from, to)
	}
}

func TestSummaryIsSentOncePerPeriod(t *testing.T) {
	f := newFixture(t)
	f.store.SetPublicURL("https://beacon.example.com/")
	f.apply(f.plan("", "#ops", weekly))
	f.none()

	f.at(monday(9).Add(-time.Second))
	f.none()
	f.at(monday(9))
	calls := f.send()
	if len(calls) != 1 || calls[0].integrationID != f.integrationID || calls[0].last {
		t.Fatalf("sent %+v, want one summary through the integration", calls)
	}
	first := calls[0].summary
	wantPeriod(t, first, monday(2), monday(9))
	if first.Destination != "#ops" || first.Policy != "" || first.URL != "https://beacon.example.com/alerts" {
		t.Errorf("summary = %+v", first)
	}
	f.none()

	f.at(monday(16))
	second := f.one()
	wantPeriod(t, second, monday(9), monday(16))
	if second.ID == first.ID {
		t.Errorf("two summaries share the identifier %s", first.ID)
	}
}

func TestSummaryCountsThePeriodAndListsTheOldestFirst(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.apply(f.plan("", "#all", weekly), f.plan(f.policyID, "#platform", weekly))

	// Before the period: one that stays open, one that is resolved in it.
	f.at(time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC))
	f.fire("old", f.policyID)
	f.fire("closed-later", f.policyID)
	f.at(begin)
	f.fire("new", f.policyID)
	f.resolve("closed-later")
	f.at(begin.Add(time.Hour))
	acked := f.fire("acked", f.policyID)
	if _, err := f.alerts.Apply(ctx, acked.ID, alert.ActionAcknowledge, alert.Source(f.sourceID), alert.Options{}); err != nil {
		t.Fatalf("acknowledge: %v", err)
	}
	f.fire("brief", f.policyID)
	f.resolve("brief")
	f.at(begin.Add(2 * time.Hour))
	f.fire("elsewhere", f.otherPolicyID)
	f.fire("nowhere", "")
	if _, err := f.silences.Create(ctx, silence.New{
		Matchers: []silence.Matcher{{Label: "host", Operator: silence.Equal, Value: "old"}},
		EndsAt:   monday(30), Comment: "known",
	}, access.Principal{UserID: f.user(), Role: access.RoleMember}); err != nil {
		t.Fatalf("silence: %v", err)
	}

	f.at(monday(9))
	calls := f.send()
	if len(calls) != 2 {
		t.Fatalf("sent %d summaries, want 2", len(calls))
	}
	got := map[string]notify.Summary{}
	for _, c := range calls {
		got[c.summary.Destination] = c.summary
	}
	for destination, want := range map[string]struct {
		policy, counts string
		hosts          []string
	}{
		"#all":      {"", "5 fired, 2 resolved, 5 still firing (1 acknowledged)", []string{"old", "new", "acked", "elsewhere", "nowhere"}},
		"#platform": {"platform", "3 fired, 2 resolved, 3 still firing (1 acknowledged)", []string{"old", "new", "acked"}},
	} {
		s := got[destination]
		if s.Policy != want.policy || s.Counts() != want.counts {
			t.Errorf("%s: policy %q, %q; want %q, %q", destination, s.Policy, s.Counts(), want.policy, want.counts)
		}
		if h := hosts(s); len(h) != len(want.hosts) || h[0] != "old" || h[1] != "new" || h[2] != "acked" {
			t.Errorf("%s lists %v, want %v", destination, h, want.hosts)
		}
		for _, a := range s.Overview.Oldest {
			if silenced := a.Labels["host"] == "old"; s.Silenced[a.ID] != silenced {
				t.Errorf("%s: %s is silenced: %v, want %v", destination, a.Labels["host"], s.Silenced[a.ID], silenced)
			}
		}
	}
}

func (f *fixture) user() string {
	f.t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO users (email) VALUES ('ada@example.com') RETURNING id::text`).Scan(&id); err != nil {
		f.t.Fatalf("insert user: %v", err)
	}
	return id
}

func TestReplicasSendASummaryOnce(t *testing.T) {
	f := newFixture(t)
	plans := []summary.Plan{f.plan("", "#all", weekly), f.plan(f.policyID, "#platform", weekly)}
	stores := make([]*summary.Store, 4)
	var wg sync.WaitGroup
	// Every replica applies the configuration and sends, at the same time.
	for i := range stores {
		stores[i] = f.replica()
		wg.Go(func() {
			if err := stores[i].Apply(context.Background(), plans); err != nil {
				t.Errorf("Apply: %v", err)
			}
		})
	}
	wg.Wait()
	f.at(monday(9))
	for _, s := range stores {
		wg.Go(func() {
			if _, err := s.SendDue(context.Background()); err != nil {
				t.Errorf("SendDue: %v", err)
			}
		})
	}
	wg.Wait()
	if len(f.calls) != 2 {
		t.Errorf("%d summaries were sent, want each of the 2 once", len(f.calls))
	}
}

func TestFailedSummaryIsTriedAgain(t *testing.T) {
	f := newFixture(t)
	f.apply(f.plan("", "#ops", weekly))
	f.at(monday(9))
	f.failWith(errors.New("no route to host"))
	first := f.one()
	f.none()
	f.at(monday(9).Add(time.Minute))
	f.failWith(nil)
	again := f.one()
	if again.ID != first.ID {
		t.Errorf("the second attempt has the identifier %s, the first %s", again.ID, first.ID)
	}
	f.at(monday(9).Add(time.Hour))
	f.none()

	// A service that says how long to wait is given that long.
	f.at(monday(16))
	f.failWith(notify.RetryAfter(errors.New("rate limited"), 10*time.Minute))
	f.one()
	f.at(monday(16).Add(9 * time.Minute))
	f.none()
	f.at(monday(16).Add(10 * time.Minute))
	f.one()
}

func TestSummaryThatIsGivenUpIsCoveredByTheNext(t *testing.T) {
	for name, tt := range map[string]struct {
		err      error
		attempts int
	}{
		"permanent":        {notify.Permanent(errors.New("channel_not_found")), 1},
		"after every wait": {errors.New("no route to host"), 8},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.apply(f.plan("", "#ops", weekly))
			f.failWith(tt.err)
			n := 0
			for now := monday(9); now.Before(monday(9).Add(24 * time.Hour)); now = now.Add(time.Minute) {
				f.at(now)
				for _, c := range f.send() {
					n++
					if c.last != (n == 8) {
						t.Errorf("attempt %d says last = %v", n, c.last)
					}
				}
			}
			if n != tt.attempts {
				t.Errorf("%d attempts, want %d", n, tt.attempts)
			}
			f.failWith(nil)
			f.at(monday(16))
			wantPeriod(t, f.one(), monday(2), monday(16))
		})
	}
}

func TestDowntimeIsCoveredByOneSummary(t *testing.T) {
	f := newFixture(t)
	f.apply(f.plan("", "#ops", weekly))
	f.at(monday(23).Add(5 * time.Hour))
	wantPeriod(t, f.one(), monday(2), monday(23))
	f.none()
	f.at(monday(30))
	wantPeriod(t, f.one(), monday(23), monday(30))
}

// TestClaimOfALostReplicaRunsOut: a replica that died while it sent leaves
// the summary to another.
func TestClaimOfALostReplicaRunsOut(t *testing.T) {
	f := newFixture(t)
	f.apply(f.plan("", "#ops", weekly))
	if _, err := f.pool.Exec(context.Background(), `UPDATE alert_summaries SET attempts = 1, next_attempt_at = period_end + interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	f.at(monday(9).Add(59 * time.Second))
	f.none()
	f.at(monday(9).Add(time.Minute))
	wantPeriod(t, f.one(), monday(2), monday(9))
}

func TestConfigurationChanges(t *testing.T) {
	f := newFixture(t)
	f.apply(f.plan("", "#ops", weekly))
	f.at(monday(9))
	f.one()

	// The same again, as at every reload, changes nothing; another channel
	// is used from the next one on.
	f.apply(f.plan("", "#ops", weekly))
	f.apply(f.plan("", "#sre", weekly))
	f.at(monday(16))
	if s := f.one(); s.Destination != "#sre" {
		t.Errorf("sent to %s, want #sre", s.Destination)
	}

	// A new recurrence goes on from the last summary.
	f.at(monday(16).Add(time.Hour))
	daily := schedule.Recurrence{TimeZone: "UTC", Days: 1, Time: "18:00"}
	f.apply(f.plan("", "#sre", daily))
	f.none()
	f.at(time.Date(2026, 3, 16, 18, 0, 0, 0, time.UTC))
	wantPeriod(t, f.one(), monday(16), time.Date(2026, 3, 16, 18, 0, 0, 0, time.UTC))

	// One that is removed stops.
	f.apply()
	f.at(monday(30))
	f.none()
}

// TestReloadWhileASummaryIsSent: what the attempt records must not undo the
// configuration that arrived meanwhile.
func TestReloadWhileASummaryIsSent(t *testing.T) {
	f := newFixture(t)
	f.apply(f.plan("", "#ops", weekly))
	f.at(monday(9))
	daily := schedule.Recurrence{TimeZone: "UTC", Days: 1, Time: "18:00"}
	s := summary.NewStore(f.pool, slog.New(slog.DiscardHandler), f.alerts, nil, senderFunc(func() error {
		return f.store.Apply(context.Background(), []summary.Plan{f.plan("", "#ops", daily)})
	}))
	s.SetClock(f.clock)
	if n, err := s.SendDue(context.Background()); err != nil || n != 1 {
		t.Fatalf("SendDue = %d, %v", n, err)
	}
	var due time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT next_attempt_at FROM alert_summaries`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 3, 9, 18, 0, 0, 0, time.UTC); !due.Equal(want) {
		t.Errorf("the next summary is due %v, want %v", due, want)
	}
}

type senderFunc func() error

func (f senderFunc) SendSummary(context.Context, string, notify.Summary, bool) error { return f() }
