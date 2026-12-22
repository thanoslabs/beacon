package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/ingest"
	"github.com/thanoslabs/beacon/internal/metrics/metricstest"
	"github.com/thanoslabs/beacon/internal/progress"
	"github.com/thanoslabs/beacon/internal/progress/progresstest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/routing"
)

const backupToken = "backup-token-0123456789abcdef"

// heartbeats is an install with two heartbeat sources, a nightly backup and
// a Watchdog, whose clock the test moves.
type heartbeats struct {
	*fixture
	t       *testing.T
	now     time.Time
	beats   *heartbeat.Store
	router  *routing.Router
	sources []ingest.Source
	reg     *prometheus.Registry
	// cfg is the configuration the sources come from.
	cfg config.Config
}

func (f *heartbeats) clock() time.Time { return f.now }

func newHeartbeats(t *testing.T) *heartbeats {
	t.Helper()
	f := &heartbeats{fixture: newFixture(t), t: t, now: time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC), reg: prometheus.NewRegistry()}
	f.store.SetClock(f.clock)
	policy := config.EscalationPolicy{Name: "default", Steps: []config.EscalationStep{{Notify: []config.Target{{User: "ada@example.com"}}, Timeout: config.Duration(time.Minute)}}}
	cfg := config.Config{
		Sources: []config.Source{
			{Name: "backup", Type: config.SourceTypeHeartbeat, Token: config.NewSecret(config.SecretRef{}, backupToken),
				Labels:    map[string]string{"team": "dba", "service": "postgres", "severity": "critical"},
				Heartbeat: &config.HeartbeatSource{Interval: config.Duration(24 * time.Hour), Grace: config.Duration(2 * time.Hour)}},
			{Name: "watchdog", Type: config.SourceTypeHeartbeat, Token: config.NewSecret(config.SecretRef{}, backupToken),
				Heartbeat: &config.HeartbeatSource{Interval: config.Duration(5 * time.Minute), Grace: config.Duration(time.Minute)}},
		},
		Teams: []config.Team{{Name: "dba"}}, EscalationPolicies: []config.EscalationPolicy{policy},
		Routing: &config.Routing{Default: config.RouteDefault{EscalationPolicy: "default"}, Rules: []config.RoutingRule{
			{Name: "database", Match: map[string]string{"team": "dba"}, Team: "dba", EscalationPolicy: "default"},
		}},
	}
	f.cfg = cfg
	rows, err := provision.Reconcile(context.Background(), f.pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.ids = rows.IDs[provision.Sources]
	for _, s := range cfg.Sources {
		f.sources = append(f.sources, ingest.Source{ID: f.ids[s.Name], Source: s})
	}
	f.router, err = routing.New(cfg.Routing, routing.Refs{Rules: rows.IDs[provision.RoutingRules], Teams: rows.IDs[provision.Teams], Policies: rows.IDs[provision.EscalationPolicies]})
	if err != nil {
		t.Fatal(err)
	}
	f.beats = heartbeat.NewStore(f.pool)
	f.beats.SetClock(f.clock)
	// The tests move the clock of the store in jumps. Whether Beacon
	// watched throughout is judged by Postgres's clock, which barely moves,
	// so it did unless a test says otherwise (lapse).
	if err := f.beats.Apply(context.Background(), ingest.Heartbeats(f.sources)); err != nil {
		t.Fatal(err)
	}
	f.handler = f.replica()
	f.handler.RegisterMetrics(f.reg)
	f.mux = http.NewServeMux()
	f.handler.Register(f.mux)
	return f
}

// replica returns a handler as another process on the same database has it.
func (f *heartbeats) replica() *ingest.Handler {
	h := ingest.New(slog.New(slog.DiscardHandler), f.store, f.sources)
	h.SetRouter(f.router)
	h.SetHeartbeats(f.beats, f.store)
	return h
}

func (f *heartbeats) checkIn(source string) result {
	f.t.Helper()
	res := f.post(f.t, source, backupToken, "")
	if res.code != http.StatusOK {
		f.t.Fatalf("check-in = %d %v", res.code, res.body)
	}
	return res
}

// after moves the clock and looks for missed heartbeats.
func (f *heartbeats) after(d time.Duration) int {
	f.t.Helper()
	f.now = f.now.Add(d)
	n, err := f.handler.MissHeartbeats(context.Background())
	if err != nil {
		f.t.Fatalf("MissHeartbeats: %v", err)
	}
	return n
}

// alertsOf returns the alerts of a source, oldest first.
func (f *heartbeats) alertsOf(source string) []alert.Alert {
	f.t.Helper()
	rows, err := f.pool.Query(context.Background(), `SELECT id::text FROM alerts WHERE source_id = $1 ORDER BY opened_at`, f.ids[source])
	if err != nil {
		f.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	var out []alert.Alert
	for _, id := range ids {
		a, err := f.store.Get(context.Background(), id)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// timeline writes the events of an alert as "type actor data", a line each.
func (f *heartbeats) timeline(alertID string) string {
	f.t.Helper()
	events, err := f.store.Timeline(context.Background(), alertID)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		line := string(e.Type) + " " + string(e.Actor.Type)
		if strings.HasPrefix(string(e.Type), "heartbeat") {
			data, _ := json.Marshal(e.Data)
			line += " " + string(data)
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// TestHeartbeatMissesAndRecovers follows a nightly backup that stops and
// comes back: quiet within the interval and its grace, one alert after it,
// routed by the labels of the source, and resolved by the next check-in.
func TestHeartbeatMissesAndRecovers(t *testing.T) {
	f := newHeartbeats(t)
	if res := f.checkIn("backup"); res.body["result"] != "checked_in" {
		t.Errorf("first check-in = %v", res.body)
	}
	if n := f.after(25 * time.Hour); n != 0 {
		t.Error("missed within the grace period")
	}
	f.checkIn("backup")
	if n := f.after(26*time.Hour - time.Second); n != 0 {
		t.Error("the second check-in did not start the timer again")
	}
	if n := f.after(time.Second); n != 1 {
		t.Fatalf("%d heartbeats missed after the interval and grace, want 1", n)
	}
	if n := f.after(100 * time.Hour); n != 0 {
		t.Error("one miss opened a second alert")
	}

	got := f.alertsOf("backup")
	if len(got) != 1 {
		t.Fatalf("%d alerts, want 1", len(got))
	}
	a := got[0]
	var rule, team, policy string
	err := f.pool.QueryRow(context.Background(), `SELECT r.name, t.name, p.name FROM alerts a JOIN alert_groups g ON g.id = a.group_id
		JOIN routing_rules r ON r.id = a.routing_rule_id JOIN teams t ON t.id = a.team_id JOIN escalation_policies p ON p.id = g.escalation_policy_id
		WHERE a.id = $1`, a.ID).Scan(&rule, &team, &policy)
	if err != nil || rule != "database" || team != "dba" || policy != "default" {
		t.Errorf("routed by %q to %q with %q, %v", rule, team, policy, err)
	}
	if a.Status != alert.StatusFiring || a.Severity != alert.SeverityCritical || a.Service != "postgres" || a.Labels["alertname"] != "backup" || a.Labels["heartbeat"] != "backup" {
		t.Errorf("alert = %+v", a)
	}
	if want := "backup has not checked in since 2026-03-02T03:00:00Z"; a.Annotations["summary"] != want {
		t.Errorf("summary = %q, want %q", a.Annotations["summary"], want)
	}
	if want := time.Date(2026, 3, 3, 5, 0, 0, 0, time.UTC); !a.StartedAt.Equal(want) {
		t.Errorf("started at %s, want when the check-in was due, %s", a.StartedAt, want)
	}

	res := f.checkIn("backup")
	if res.body["result"] != "resolved" || res.body["alert_id"] != a.ID {
		t.Errorf("the check-in after a miss = %v", res.body)
	}
	if got := f.alertsOf("backup")[0].Status; got != alert.StatusResolved {
		t.Errorf("after the recovery the alert is %s", got)
	}
	want := `fired source
heartbeat_missed system {"due_at":"2026-03-03T05:00:00Z","grace":"2h","interval":"1d","last_check_in_at":"2026-03-02T03:00:00Z"}
heartbeat_recovered source {"last_check_in_at":"2026-03-02T03:00:00Z"}
resolved source`
	if got := f.timeline(a.ID); got != want {
		t.Errorf("timeline:\n%s\nwant:\n%s", got, want)
	}

	// And it is watched as before.
	if n := f.after(26 * time.Hour); n != 1 || len(f.alertsOf("backup")) != 2 {
		t.Errorf("the next miss opened %d alerts", n)
	}
	metricstest.Expect(t, metricstest.Values(t, f.reg), map[string]float64{
		`beacon_heartbeat_check_ins_total{result="accepted",source="backup"}`: 3,
		`beacon_heartbeats_missed_total{source="backup"}`:                     2,
		`beacon_heartbeats_missed_total{source="watchdog"}`:                   0,
		`beacon_routing_unmatched_alerts_total{source="backup"}`:              0,
	})
}

// TestHeartbeatWaitsForItsFirstCheckIn: a heartbeat that was just
// configured has not been missed, however long nothing arrives.
func TestHeartbeatWaitsForItsFirstCheckIn(t *testing.T) {
	f := newHeartbeats(t)
	if n := f.after(1000 * time.Hour); n != 0 {
		t.Errorf("%d heartbeats that never checked in were missed", n)
	}
	f.checkIn("watchdog")
	if n := f.after(6 * time.Minute); n != 1 || len(f.alertsOf("watchdog")) != 1 {
		t.Errorf("%d missed after the first check-in, want the one that checked in", n)
	}
}

// TestHeartbeatResolvedByHand: someone resolves the alert while nothing
// checks in. Nothing new is opened until the heartbeat has come back, and
// its return is still on the timeline.
func TestHeartbeatResolvedByHand(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("watchdog")
	f.after(6 * time.Minute)
	a := f.alertsOf("watchdog")[0]
	if _, err := f.store.Apply(context.Background(), a.ID, alert.ActionResolve, alert.System(), alert.Options{}); err != nil {
		t.Fatal(err)
	}
	if n := f.after(time.Hour); n != 0 {
		t.Error("the same miss opened another alert")
	}
	if res := f.checkIn("watchdog"); res.body["result"] != "checked_in" {
		t.Errorf("check-in = %v", res.body)
	}
	if got := f.timeline(a.ID); !strings.HasSuffix(got, `heartbeat_recovered source {"last_check_in_at":"2026-03-01T02:00:00Z"}`) {
		t.Errorf("timeline:\n%s", got)
	}
}

// TestHeartbeatTakesAnyBody: what checks in need not know Beacon. Only a
// notification that its alert is over is not a check-in.
func TestHeartbeatTakesAnyBody(t *testing.T) {
	f := newHeartbeats(t)
	for _, body := range []string{"", "done", `{"status": "firing", "alerts": []}`, `[1]`, `{"status": 5}`} {
		if res := f.post(t, "watchdog", backupToken, body); res.code != http.StatusOK || res.body["result"] != "checked_in" {
			t.Errorf("%q = %d %v", body, res.code, res.body)
		}
	}
	f.now = f.now.Add(5 * time.Minute)
	if res := f.post(t, "watchdog", backupToken, `{"status": "resolved", "alerts": []}`); res.code != http.StatusOK || res.body["result"] != "ignored" {
		t.Errorf("a resolved notification = %d %v", res.code, res.body)
	}
	if n := f.after(time.Minute); n != 1 {
		t.Error("a resolved notification counted as a check-in")
	}
	if res := f.post(t, "watchdog", "wrong-token-0123456789", ""); res.code != http.StatusUnauthorized {
		t.Errorf("a wrong token = %d", res.code)
	}
}

// TestHeartbeatFollowsTheConfiguration: a reload measures a waiting
// heartbeat by its new interval, and one that left the files is forgotten.
func TestHeartbeatFollowsTheConfiguration(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("backup")
	f.checkIn("watchdog")
	f.sources[0].Heartbeat = &config.HeartbeatSource{Interval: config.Duration(time.Hour), Grace: config.Duration(time.Minute)}
	f.handler.SetSources(f.sources[:1])
	if err := f.beats.Apply(context.Background(), ingest.Heartbeats(f.sources[:1])); err != nil {
		t.Fatal(err)
	}
	if n := f.after(61 * time.Minute); n != 1 || len(f.alertsOf("backup")) != 1 {
		t.Errorf("%d missed by the new interval, want the backup", n)
	}

	// It returns, and waits for its first check-in again.
	f.handler.SetSources(f.sources)
	if err := f.beats.Apply(context.Background(), ingest.Heartbeats(f.sources)); err != nil {
		t.Fatal(err)
	}
	if n := f.after(time.Hour); n != 0 || len(f.alertsOf("watchdog")) != 0 {
		t.Error("a heartbeat that returned to the files was missed before it checked in")
	}
	// All leave. The backup, which is missed, is the one to remember.
	f.checkIn("watchdog")
	if err := f.beats.Apply(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := f.pool.QueryRow(context.Background(), `SELECT string_agg(source_id::text, ' ') FROM heartbeats`).Scan(&left); err != nil || left != f.ids["backup"] {
		t.Errorf("heartbeats remembered = %q, %v; want the backup alone", left, err)
	}
}

// TestMissedHeartbeatsSurviveARestartAndFireOnce: the timers are in
// Postgres. The process that took the check-ins is gone, several others
// look at the same moment, and each miss opens one alert with one event.
func TestMissedHeartbeatsSurviveARestartAndFireOnce(t *testing.T) {
	f := newHeartbeats(t)
	for range 5 {
		f.checkIn("backup")
		f.checkIn("watchdog")
		f.now = f.now.Add(48 * time.Hour)
		var wg sync.WaitGroup
		for range 6 {
			h := f.replica()
			wg.Go(func() {
				if _, err := h.MissHeartbeats(context.Background()); err != nil {
					t.Errorf("MissHeartbeats: %v", err)
				}
			})
		}
		wg.Wait()
		f.after(0)
	}
	for _, source := range []string{"backup", "watchdog"} {
		alerts := f.alertsOf(source)
		if len(alerts) != 5 {
			t.Errorf("%s: %d alerts for five misses", source, len(alerts))
		}
		for _, a := range alerts {
			if got := strings.Count(f.timeline(a.ID), "heartbeat_missed"); got != 1 {
				t.Errorf("%s: %d missed events on an alert, want 1", source, got)
			}
		}
	}
}

// brokenFor is an alert store that cannot open the alerts of one source.
type brokenFor struct {
	*alert.Store
	source string
}

func (b *brokenFor) FireIn(ctx context.Context, tx pgx.Tx, f alert.Firing) (alert.Alert, bool, error) {
	if f.SourceID == b.source {
		return alert.Alert{}, false, errors.New("broken")
	}
	return b.Store.FireIn(ctx, tx, f)
}

// TestAMissThatFailsIsTriedAgain: it does not hold up the others, is not
// counted, and opens its alert once the fault is gone.
func TestAMissThatFailsIsTriedAgain(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("backup")
	f.now = f.now.Add(25 * time.Hour)
	f.checkIn("watchdog")
	f.now = f.now.Add(time.Hour)
	f.handler.SetHeartbeats(f.beats, &brokenFor{Store: f.store, source: f.ids["backup"]})
	if n, err := f.handler.MissHeartbeats(context.Background()); err == nil || n != 1 || len(f.alertsOf("watchdog")) != 1 {
		t.Errorf("%d missed, %v; want the watchdog, and the error of the backup", n, err)
	}
	metricstest.Expect(t, metricstest.Values(t, f.reg), map[string]float64{`beacon_heartbeats_missed_total{source="backup"}`: 0})

	f.handler.SetHeartbeats(f.beats, f.store)
	if n := f.after(30 * time.Second); n != 1 || len(f.alertsOf("backup")) != 1 {
		t.Errorf("%d missed once the fault was gone, want the backup", n)
	}
}

// interrupted is an alert store that cannot open an alert, and lets
// something else happen while the miss holds the heartbeat.
type interrupted struct {
	*alert.Store
	meanwhile func()
}

func (i *interrupted) FireIn(context.Context, pgx.Tx, alert.Firing) (alert.Alert, bool, error) {
	i.meanwhile()
	return alert.Alert{}, false, errors.New("broken")
}

// TestACheckInDuringAFailingMissKeepsItsTimer: a check-in waits for the
// heartbeat while a miss is being handled, and the miss fails. Putting the
// miss back must not move the timer that the check-in has started.
func TestACheckInDuringAFailingMissKeepsItsTimer(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("backup")
	f.now = f.now.Add(26 * time.Hour)
	checkedIn := make(chan error, 1)
	f.handler.SetHeartbeats(f.beats, &interrupted{Store: f.store, meanwhile: func() {
		go func() {
			checkedIn <- f.beats.CheckIn(context.Background(), f.ids["backup"], nil)
		}()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			var waiting int
			err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
			if err != nil || waiting > 0 {
				return
			}
		}
	}})
	if _, err := f.handler.MissHeartbeats(context.Background()); err == nil {
		t.Fatal("the miss did not fail")
	}
	if err := <-checkedIn; err != nil {
		t.Fatal(err)
	}
	f.handler.SetHeartbeats(f.beats, f.store)
	if n := f.after(26*time.Hour - time.Second); n != 0 {
		t.Error("a heartbeat that had just checked in was missed")
	}
	if n := f.after(time.Second); n != 1 {
		t.Error("the heartbeat is no longer watched")
	}
}

// TestAHeartbeatThatReturnsCanBeMissedAgain: the source leaves the files
// while its alert is open and acknowledged, and returns. Its first check-in
// ends that miss, so that the next one opens an alert of its own rather than
// refresh one that somebody has already taken.
func TestAHeartbeatThatReturnsCanBeMissedAgain(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("backup")
	if n := f.after(26 * time.Hour); n != 1 {
		t.Fatalf("%d missed, want 1", n)
	}
	first := f.alertsOf("backup")[0]
	if _, err := f.store.Apply(context.Background(), first.ID, alert.ActionAcknowledge, alert.System(), alert.Options{}); err != nil {
		t.Fatal(err)
	}

	for _, sources := range [][]ingest.Source{f.sources[1:], f.sources} {
		f.handler.SetSources(sources)
		if err := f.beats.Apply(context.Background(), ingest.Heartbeats(sources)); err != nil {
			t.Fatal(err)
		}
	}
	// It is watched from its first check-in, as before it left.
	if n := f.after(48 * time.Hour); n != 0 {
		t.Errorf("%d missed before it checked in again, want none", n)
	}
	if res := f.checkIn("backup"); res.body["result"] != "resolved" || res.body["alert_id"] != first.ID {
		t.Errorf("the first check-in after the return = %v, want the open alert resolved", res.body)
	}
	if res := f.checkIn("backup"); res.body["result"] != "checked_in" {
		t.Errorf("the second check-in = %v", res.body)
	}
	if n := f.after(26 * time.Hour); n != 1 {
		t.Fatalf("%d missed after the return, want 1", n)
	}
	alerts := f.alertsOf("backup")
	if len(alerts) != 2 || alerts[0].Status != alert.StatusResolved || alerts[1].Status != alert.StatusFiring {
		t.Fatalf("alerts = %+v, want the first resolved and a second firing", alerts)
	}
	if got := f.timeline(alerts[1].ID); !strings.HasPrefix(got, "fired ") {
		t.Errorf("timeline of the second alert = %s, want it to begin with fired", got)
	}
}

// lockedClock is the clock of the fixture for a loop that runs beside the
// test.
type lockedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *lockedClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *lockedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestMissesThatAlwaysFailStallTheWorker(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("backup")
	clock := &lockedClock{now: f.now.Add(26 * time.Hour)}
	f.store.SetClock(clock.Now)
	f.beats.SetClock(clock.Now)
	breakIt, repair := progresstest.RefuseWrites("INSERT", "alerts")
	progresstest.StallsWhileWorkFails(t, f.pool, clock, breakIt, repair, func(ctx context.Context, w *progress.Worker) {
		f.handler.RunHeartbeats(ctx, 2*time.Millisecond, w)
	})
}

// process is a replica with files of its own.
type process struct {
	f       *heartbeats
	handler *ingest.Handler
	beats   *heartbeat.Store
	mux     *http.ServeMux
}

// start starts a process now, with these sources, as a replica that runs
// these files: their rows are reconciled and their heartbeats applied
// first.
func (f *heartbeats) start(sources []config.Source) *process {
	f.t.Helper()
	cfg := f.cfg
	cfg.Sources = sources
	rows, err := provision.Reconcile(context.Background(), f.pool, cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	var running []ingest.Source
	for _, s := range sources {
		running = append(running, ingest.Source{ID: rows.IDs[provision.Sources][s.Name], Source: s})
	}
	p := &process{f: f, beats: heartbeat.NewStore(f.pool), mux: http.NewServeMux()}
	p.beats.SetClock(f.clock)
	if err := p.beats.Apply(context.Background(), ingest.Heartbeats(running)); err != nil {
		f.t.Fatal(err)
	}
	p.handler = ingest.New(slog.New(slog.DiscardHandler), f.store, running)
	p.handler.SetRouter(f.router)
	p.handler.SetHeartbeats(p.beats, f.store)
	p.handler.Register(p.mux)
	return p
}

func (p *process) checkIn(source string) result {
	p.f.t.Helper()
	mux := p.f.mux
	defer func() { p.f.mux = mux }()
	p.f.mux = p.mux
	return p.f.checkIn(source)
}

func (p *process) misses() int {
	p.f.t.Helper()
	n, err := p.handler.MissHeartbeats(context.Background())
	if err != nil {
		p.f.t.Fatalf("MissHeartbeats: %v", err)
	}
	return n
}

// withHeartbeat returns the sources of the fixture with the heartbeat of
// one changed, and without the ones named in leave.
func (f *heartbeats) withHeartbeat(name string, interval, grace time.Duration, leave ...string) []config.Source {
	var out []config.Source
	for _, s := range f.cfg.Sources {
		if slices.Contains(leave, s.Name) {
			continue
		}
		if s.Name == name {
			s.Heartbeat = &config.HeartbeatSource{Interval: config.Duration(interval), Grace: config.Duration(grace)}
		}
		out = append(out, s)
	}
	return out
}

// dueAt returns the timer of a heartbeat.
func (f *heartbeats) dueAt(source string) time.Time {
	f.t.Helper()
	var due time.Time
	if err := f.pool.QueryRow(context.Background(), `SELECT due_at FROM heartbeats WHERE source_id = $1`, f.ids[source]).Scan(&due); err != nil {
		f.t.Fatal(err)
	}
	return due
}

// lapse makes it look as if no replica had looked for missed heartbeats
// for d, by Postgres's clock.
func (f *heartbeats) lapse(d time.Duration) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE heartbeat_watch SET last_watched_at = now() - $1::interval`, d); err != nil {
		f.t.Fatal(err)
	}
}

// TestHeartbeatsAfterAnOutage: every replica was down for an hour. The
// watchdog, whose check-in was expected in that hour, gets its interval and
// grace from the first look after the outage; the backup, whose check-in
// was not expected yet, keeps its timer and is missed on time. The lapse is
// logged and counted.
func TestHeartbeatsAfterAnOutage(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("watchdog")
	f.checkIn("backup")
	if n := f.after(0); n != 0 {
		t.Fatalf("%d missed at once", n)
	}
	backupDue := f.dueAt("backup")

	f.now = f.now.Add(time.Hour)
	f.lapse(time.Hour)
	if n := f.after(0); n != 0 {
		t.Errorf("%d heartbeats missed at the first look after the outage, want none", n)
	}
	if got, want := f.dueAt("watchdog"), f.now.Add(6*time.Minute); !got.Equal(want) {
		t.Errorf("the watchdog is due at %s, want its interval and grace after the outage, %s", got, want)
	}
	if got := f.dueAt("backup"); !got.Equal(backupDue) {
		t.Errorf("the backup is due at %s, want %s as before: its check-in was not expected during the outage", got, backupDue)
	}
	metricstest.Expect(t, metricstest.Values(t, f.reg), map[string]float64{`beacon_heartbeat_watch_lapses_total`: 1})
	if n := f.after(6*time.Minute - time.Second); n != 0 {
		t.Errorf("%d missed before the watchdog had its interval and grace", n)
	}
	if n := f.after(time.Second); n != 1 || len(f.alertsOf("watchdog")) != 1 {
		t.Errorf("%d missed once the watchdog had its interval and grace, want the watchdog", n)
	}
	f.now = backupDue.Add(-time.Second)
	if n := f.after(0); n != 0 || len(f.alertsOf("backup")) != 0 {
		t.Error("the backup was missed early")
	}
	if n := f.after(time.Second); n != 1 || len(f.alertsOf("backup")) != 1 {
		t.Errorf("%d missed when the backup was due, want the backup", n)
	}
	metricstest.Expect(t, metricstest.Values(t, f.reg), map[string]float64{`beacon_heartbeat_watch_lapses_total`: 1})
}

// TestClocksThatDisagreeDoNotMuteHeartbeats: two replicas whose clocks are a
// minute apart look in turn. Neither takes the other's look for a lapse, so
// an overdue heartbeat is missed and not given more time at every look.
func TestClocksThatDisagreeDoNotMuteHeartbeats(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("watchdog")
	ahead := f.start(f.cfg.Sources)
	behind := f.start(f.cfg.Sources)
	behind.beats.SetClock(func() time.Time { return f.now.Add(-time.Minute) })
	f.now = f.now.Add(5 * time.Minute)
	missed := 0
	for range 3 * 60 {
		f.now = f.now.Add(time.Second)
		missed += behind.misses() + ahead.misses()
	}
	if missed != 1 || len(f.alertsOf("watchdog")) != 1 {
		t.Errorf("%d missed, want the watchdog", missed)
	}
}

// TestAReloadKeepsTheTimeAnOutageGave: after an outage gave the watchdog its
// interval and grace again, a reload changes its window. The wait still
// counts from the end of the outage, by the new window.
func TestAReloadKeepsTheTimeAnOutageGave(t *testing.T) {
	f := newHeartbeats(t)
	f.checkIn("watchdog")
	f.now = f.now.Add(time.Hour)
	f.lapse(time.Hour)
	f.after(0)
	back := f.now
	sources := f.withHeartbeat("watchdog", 10*time.Minute, time.Minute)
	reloaded := f.start(sources)
	if got, want := f.dueAt("watchdog"), back.Add(11*time.Minute); !got.Equal(want) {
		t.Errorf("after the reload the watchdog is due at %s, want the new window from the end of the outage, %s", got, want)
	}
	if n := reloaded.misses(); n != 0 {
		t.Errorf("%d missed right after the reload, want none", n)
	}
}

// TestARollingRestartDelaysNothing: two replicas are replaced one after the
// other while the watchdog waits for its next check-in. A replica that has
// just started judges at once, so the watchdog is missed at the moment it
// is due, which comes after the last restart.
func TestARollingRestartDelaysNothing(t *testing.T) {
	f := newHeartbeats(t)
	replicas := []*process{f.start(f.cfg.Sources), f.start(f.cfg.Sources)}
	replicas[0].checkIn("watchdog")
	due := f.dueAt("watchdog")
	restarts := map[time.Duration]int{2 * time.Minute: 0, 3 * time.Minute: 1}
	missed := false
	for elapsed := time.Duration(0); elapsed <= 7*time.Minute && !missed; elapsed += 5 * time.Second {
		f.now = due.Add(-6*time.Minute + elapsed)
		if i, ok := restarts[elapsed]; ok {
			replicas[i] = f.start(f.cfg.Sources)
		}
		for _, p := range replicas {
			if p.misses() > 0 {
				missed = true
				if !f.now.Equal(due) {
					t.Errorf("the watchdog was missed at %s, want %s when it was due", f.now, due)
				}
			}
		}
	}
	if !missed {
		t.Error("the watchdog was never missed")
	}
}

// TestHeartbeatsDuringARollout: a rollout changes the interval of the
// backup and removes the watchdog. The old replica keeps running beside the
// new one, and takes check-ins for both. Each is judged by the files that
// were applied last: the backup by its new interval, and the watchdog not
// at all.
func TestHeartbeatsDuringARollout(t *testing.T) {
	f := newHeartbeats(t)
	old := f.start(f.cfg.Sources)
	old.checkIn("backup")
	old.checkIn("watchdog")
	next := f.start(f.withHeartbeat("backup", 48*time.Hour, 2*time.Hour, "watchdog"))

	// The old replica takes the next check-ins. It would expect the backup
	// a day later, and the watchdog five minutes later.
	f.now = f.now.Add(time.Hour)
	old.checkIn("backup")
	if res := old.checkIn("watchdog"); res.body["result"] != "ignored" || res.body["reason"] != "not a heartbeat in the configuration applied last" {
		t.Errorf("a check-in of the removed watchdog = %v, want it ignored with the reason", res.body)
	}
	f.now = f.now.Add(27 * time.Hour)
	for name, p := range map[string]*process{"old": old, "new": next} {
		if n := p.misses(); n != 0 {
			t.Errorf("the %s replica missed %d heartbeats, want none", name, n)
		}
	}
	f.now = f.now.Add(23 * time.Hour)
	if n := old.misses() + next.misses(); n != 1 || len(f.alertsOf("backup")) != 1 {
		t.Fatalf("%d missed after the new interval and grace, want the backup", n)
	}
	if len(f.alertsOf("watchdog")) != 0 {
		t.Error("the watchdog, which the rollout removed, was missed")
	}
	if got := f.timeline(f.alertsOf("backup")[0].ID); !strings.Contains(got, `"grace":"2h","interval":"2d"`) {
		t.Errorf("timeline:\n%s\nwant the miss judged by the new interval", got)
	}
}

// TestAStaleCheckInIsNotRemembered: the watchdog leaves the files, the old
// replica still takes a check-in for it, and the watchdog returns much
// later. It waits for its first check-in like a new heartbeat, rather than
// being missed at once by the check-in that the old replica took.
func TestAStaleCheckInIsNotRemembered(t *testing.T) {
	f := newHeartbeats(t)
	old := f.start(f.cfg.Sources)
	old.checkIn("watchdog")
	f.start(f.withHeartbeat("backup", 24*time.Hour, 2*time.Hour, "watchdog"))
	f.now = f.now.Add(time.Minute)
	if res := old.checkIn("watchdog"); res.body["result"] != "ignored" {
		t.Errorf("a check-in of the removed watchdog = %v, want it ignored", res.body)
	}
	var rows int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM heartbeats WHERE source_id = $1`, f.ids["watchdog"]).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d rows for the removed watchdog, %v; want none", rows, err)
	}

	f.now = f.now.Add(time.Hour)
	back := f.start(f.cfg.Sources)
	if n := back.misses() + old.misses(); n != 0 {
		t.Errorf("%d missed when the watchdog returned, want none before its first check-in", n)
	}
	back.checkIn("watchdog")
	f.now = f.now.Add(6 * time.Minute)
	if n := back.misses(); n != 1 {
		t.Errorf("%d missed after the first check-in since the return, want the watchdog", n)
	}
}
