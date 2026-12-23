package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/provision/provisiontest"
	"github.com/thanoslabs/beacon/internal/search"
	"github.com/thanoslabs/beacon/internal/silence"
)

// fixture is search over a real database that holds something of every
// kind, and things that search must never answer.
type fixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	alerts  *alert.Store
	handler *search.Handler
	mux     *http.ServeMux
	source  string
	now     time.Time
	// member, admin and token are who asks.
	member, admin, token access.Principal
}

// secretMarkers are in the configuration and the database where search must
// not look. None may appear in any answer.
var secretMarkers = []string{"hunter2", "hooks.internal", "deploy-bot", "ghost@example.com", "S0SECRETGROUP", "removed-note-text"}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, pool: postgrestest.NewMigrated(t), mux: http.NewServeMux(), now: time.Now().UTC().Truncate(time.Second)}
	f.alerts = alert.NewStore(f.pool)
	f.alerts.SetClock(func() time.Time { return f.now })
	f.source = provisiontest.Row(t, f.pool, provision.Sources, "prometheus")
	platform := provisiontest.Row(t, f.pool, provision.Teams, "platform")

	user := func(email, name string, disabled bool) string {
		t.Helper()
		var id string
		if err := f.pool.QueryRow(ctx, `INSERT INTO users (email, display_name, disabled_at) VALUES ($1, $2, CASE WHEN $3 THEN now() END) RETURNING id::text`, email, name, disabled).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ada := user("ada@example.com", "Ada Lovelace", false)
	grace := user("grace@example.com", "Grace Hopper", false)
	user("linus@example.com", "Linus Disabled", true)
	if _, err := f.pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, origin) VALUES ($1, $2, 'config')`, platform, ada); err != nil {
		t.Fatal(err)
	}
	// An API token, which only admins may list, and whose name search must
	// not answer to anyone.
	if _, err := f.pool.Exec(ctx, `INSERT INTO api_tokens (name, token_hash, role) VALUES ('deploy-bot', 'hash', 'admin')`); err != nil {
		t.Fatal(err)
	}
	f.member = access.Principal{UserID: grace, Email: "grace@example.com", Name: "Grace Hopper", Role: access.RoleMember}
	f.admin = access.Principal{UserID: ada, Email: "ada@example.com", Name: "Ada Lovelace", Role: access.RoleAdmin}
	f.token = access.Principal{TokenID: "0b9c2f4e-51d6-4a8e-9f0a-3c2b1d4e5f60", Name: "ci", Role: access.RoleMember}

	windows := maintenance.NewStore(f.pool)
	windows.SetConfigured([]maintenance.Window{{
		Name: "db-upgrade", Reason: "Upgrading Postgres", StartsAt: f.now.Add(time.Hour), EndsAt: f.now.Add(3 * time.Hour),
		Matchers: []silence.Matcher{{Label: "service", Operator: silence.Equal, Value: "postgres"}},
	}})
	f.handler = search.NewHandler(slog.New(slog.DiscardHandler), f.pool, f.alerts, windows)
	f.handler.SetConfig(config.Config{
		Sources: []config.Source{{Name: "prometheus", Type: "alertmanager", Token: config.NewSecret(config.SecretRef{Env: "SOURCE_TOKEN"}, "hunter2")}},
		Integrations: []config.Integration{
			{Name: "slack", Type: "slack", Slack: &config.SlackIntegration{BotToken: config.NewSecret(config.SecretRef{Env: "SLACK_TOKEN"}, "xoxb-hunter2")}},
			{Name: "tickets", Type: "webhook", Webhook: &config.WebhookIntegration{URL: "https://hooks.internal/t/hunter2?token=hunter2"}},
		},
		// ghost@example.com has no user: only admins see that address, on
		// the team, and search answers it to nobody.
		Teams:     []config.Team{{Name: "platform", DisplayName: "Platform Engineering", Members: []string{"ada@example.com", "ghost@example.com"}}},
		Schedules: []config.Schedule{{Name: "platform-primary", Team: "platform", TimeZone: "Europe/London", SlackUserGroup: &config.SlackUserGroup{Integration: "slack", ID: "S0SECRETGROUP"}}},
		EscalationPolicies: []config.EscalationPolicy{
			{Name: "platform-default", Steps: []config.EscalationStep{{Notify: []config.Target{{Schedule: "platform-primary"}}}}},
		},
		Routing: &config.Routing{
			Default: config.RouteDefault{EscalationPolicy: "platform-default"},
			Rules:   []config.RoutingRule{{Name: "databases", Service: "postgres", Team: "platform", EscalationPolicy: "platform-default"}},
		},
		InhibitionRules: []config.InhibitionRule{{Name: "host-down"}},
	})
	for _, route := range f.handler.Routes() {
		if route.Level != access.Member {
			t.Errorf("%s is open to %s, want members", route.Pattern, route.Level)
		}
		f.mux.Handle(route.Pattern, route.Handler)
	}
	return f
}

func (f *fixture) fire(name, host string, annotations map[string]string) alert.Alert {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	a, _, err := f.alerts.Fire(context.Background(), alert.Firing{
		SourceID: f.source, Fingerprint: name + "/" + host, Severity: alert.SeverityCritical,
		Labels: map[string]string{"alertname": name, "host": host}, Annotations: annotations,
		Group: alert.Grouping{Key: name + "/" + host, Labels: map[string]string{"alertname": name}},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func (f *fixture) note(a alert.Alert, onGroup bool, body string) alert.Note {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	n := alert.NewNote{AlertID: a.ID, Body: body, Author: alert.User(f.member.UserID, f.member.Name)}
	if onGroup {
		n = alert.NewNote{GroupID: a.GroupID, Body: body, Author: alert.User(f.member.UserID, f.member.Name)}
	}
	note, err := f.alerts.AddNote(context.Background(), n)
	if err != nil {
		f.t.Fatal(err)
	}
	return note
}

type answer struct {
	Results  []search.Result `json:"results"`
	Complete bool            `json:"complete"`
	Error    string          `json:"error"`
	Field    string          `json:"field"`
	raw      string
}

func (f *fixture) search(p access.Principal, query string) (int, answer) {
	f.t.Helper()
	req := httptest.NewRequest("GET", search.Path+"?"+query, nil)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req.WithContext(access.WithPrincipal(req.Context(), p)))
	var out answer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		f.t.Fatalf("search %s answered %d %q, not JSON", query, rec.Code, rec.Body)
	}
	out.raw = rec.Body.String()
	if rec.Header().Get("Cache-Control") != "no-store" {
		f.t.Errorf("search %s may be cached", query)
	}
	return rec.Code, out
}

// found lists the results as "kind:title".
func found(a answer) string {
	var out []string
	for _, r := range a.Results {
		out = append(out, string(r.Kind)+":"+r.Title)
	}
	return strings.Join(out, ", ")
}

func q(text string) string { return url.Values{"q": {text}}.Encode() }

func TestSearchFindsEveryKind(t *testing.T) {
	f := newFixture(t)
	disk := f.fire("DiskFull", "db1", map[string]string{"summary": "The disk of db1 is full"})
	f.fire("HighLoad", "web1", nil)
	f.note(disk, false, "Rebooting db1 after the platform upgrade")
	f.note(disk, true, "The whole platform rack lost power")

	tests := []struct{ query, want string }{
		// An alert by its title, a label, an annotation, its source.
		{"diskfull", "alert:DiskFull"},
		{"web1", "alert:HighLoad"},
		{"is full", "alert:DiskFull"},
		{"prometheus", "alert:HighLoad, alert:DiskFull, source:prometheus"},
		// Notes, newest first, on the alert and on its group.
		{"rack", "note:The whole platform rack lost power"},
		// People by name and address; a disabled account is left out.
		{"hopper", "user:Grace Hopper"},
		{"ada@", "user:Ada Lovelace"},
		{"linus", ""},
		// What the configuration defines, best match first.
		{"platform", "note:The whole platform rack lost power, note:Rebooting db1 after the platform upgrade, team:Platform Engineering, schedule:platform-primary, escalation_policy:platform-default, routing_rule:databases"},
		{"postgres", "routing_rule:databases, maintenance_window:db-upgrade"},
		{"host-down", "inhibition_rule:host-down"},
		{"slack", "integration:slack"},
		{"webhook", "integration:tickets"},
		// What ILIKE gives a meaning is taken as it is.
		{"%", ""},
		{"_", ""},
	}
	for _, tt := range tests {
		code, got := f.search(f.member, q(tt.query))
		if code != http.StatusOK || !got.Complete {
			t.Errorf("search %q = %d, complete %v: %s", tt.query, code, got.Complete, got.raw)
		}
		if found(got) != tt.want {
			t.Errorf("search %q =\n  %s\nwant\n  %s", tt.query, found(got), tt.want)
		}
	}

	// A result says where to open it.
	_, got := f.search(f.member, q("rack"))
	if r := got.Results[0]; r.AlertID == nil || *r.AlertID != disk.ID || r.Detail == nil || *r.Detail != "On DiskFull, by Grace Hopper" {
		t.Errorf("a note on the group = %+v, want it to open at the group's alert", r)
	}
	_, got = f.search(f.member, q("diskfull"))
	if r := got.Results[0]; r.ID != disk.ID || *r.AlertID != disk.ID || *r.Status != alert.StatusFiring || *r.Detail != "The disk of db1 is full" {
		t.Errorf("an alert = %+v", r)
	}
	_, got = f.search(f.member, q("ada"))
	if r := got.Results[0]; r.Team == nil || *r.Team != "platform" || *r.Detail != "ada@example.com" {
		t.Errorf("a user = %+v, want their team and address", r)
	}
}

// TestSearchAnswersEveryoneAlike: search answers what the routes it draws
// from answer a member, and the same to an admin and to a token, so that no
// role learns through it what it could not read otherwise. It never answers
// a credential, a reference to one, an API token, the address of a team
// member that no user has, or the text of a deleted note.
func TestSearchAnswersEveryoneAlike(t *testing.T) {
	f := newFixture(t)
	a := f.fire("DiskFull", "db1", nil)
	gone := f.note(a, false, "removed-note-text")
	if err := f.alerts.DeleteNote(context.Background(), gone.ID, alert.User(f.member.UserID, f.member.Name), false); err != nil {
		t.Fatal(err)
	}
	queries := append([]string{"platform", "slack", "tickets", "prometheus", "example.com", "token", "ghost", "a", "e", "s", "t"}, secretMarkers...)
	for _, query := range queries {
		_, asMember := f.search(f.member, q(query))
		_, asAdmin := f.search(f.admin, q(query))
		_, asToken := f.search(f.token, q(query))
		if asMember.raw != asAdmin.raw || asMember.raw != asToken.raw {
			t.Errorf("search %q answers differently by role:\nmember %s\nadmin  %s\ntoken  %s", query, asMember.raw, asAdmin.raw, asToken.raw)
		}
		for _, marker := range secretMarkers {
			if strings.Contains(strings.ToLower(asAdmin.raw), strings.ToLower(marker)) {
				t.Errorf("search %q answers %q, which it must never answer: %s", query, marker, asAdmin.raw)
			}
		}
	}
}

func TestSearchIsBounded(t *testing.T) {
	f := newFixture(t)
	for i := range 8 {
		f.fire("DiskFull", fmt.Sprintf("db%d", i), nil)
	}
	_, got := f.search(f.member, q("diskfull"))
	if len(got.Results) != search.DefaultLimit {
		t.Errorf("search = %d results, want %d", len(got.Results), search.DefaultLimit)
	}
	_, got = f.search(f.member, q("diskfull")+"&limit=20")
	if len(got.Results) != 8 {
		t.Errorf("search with limit 20 = %d results, want 8", len(got.Results))
	}

	for _, tt := range []struct{ query, field string }{
		{"", "q"},
		{q("   "), "q"},
		{q(strings.Repeat("x", search.MaxQueryLength+1)), "q"},
		{q("x") + "&limit=0", "limit"},
		{q("x") + "&limit=21", "limit"},
		{q("x") + "&limit=many", "limit"},
		{q("x") + "&kind=alert", "kind"},
	} {
		if code, got := f.search(f.member, tt.query); code != http.StatusBadRequest || got.Field != tt.field || got.Error == "" {
			t.Errorf("search %q = %d %s, want 400 naming %s", tt.query, code, got.raw, tt.field)
		}
	}

	if _, got := f.search(f.member, q("nothing-has-this")); !strings.Contains(got.raw, `"results":[]`) {
		t.Errorf("a search that finds nothing = %s, want an empty list", got.raw)
	}
	if code, got := f.search(f.member, q("disk\x00full")); code != http.StatusBadRequest || got.Field != "q" {
		t.Errorf("search with a NUL = %d %s, want 400 naming q", code, got.raw)
	}
}

// TestSearchTakesBackslashAsItIs: a backslash is the escape of ILIKE, and
// search takes it as a character like % and _.
func TestSearchTakesBackslashAsItIs(t *testing.T) {
	f := newFixture(t)
	f.fire("BackupFailed", "files1", map[string]string{"summary": `Writing C:\backups\nightly failed`})
	f.fire("BackupSlow", "files2", map[string]string{"summary": "Writing C:/backups/nightly is slow"})
	for _, tt := range []struct{ query, want string }{
		{`\`, "alert:BackupFailed"},
		{`C:\backups`, "alert:BackupFailed"},
		{`\%`, ""},
		{`backups`, "alert:BackupSlow, alert:BackupFailed"},
	} {
		if code, got := f.search(f.member, q(tt.query)); code != http.StatusOK || found(got) != tt.want {
			t.Errorf("search %q = %d %s, want %s", tt.query, code, found(got), tt.want)
		}
	}
}

// hold takes an exclusive lock on table until the test ends: every read of
// it waits, as behind a slow scan.
func (f *fixture) hold(table string) {
	f.t.Helper()
	tx, err := f.pool.Begin(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		f.t.Fatal(err)
	}
}

// running counts the statements of other sessions that are still running
// and read the notes the way search does.
func (f *fixture) running() int {
	f.t.Helper()
	var n int
	err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid() AND state = 'active' AND query LIKE '%FROM alert_notes n%'`).Scan(&n)
	if err != nil {
		f.t.Fatal(err)
	}
	return n
}

// TestASlowKindIsLeftOutAndStopped: a kind that runs out of time is left
// out, the others are answered all the same, and Postgres stops the
// statement rather than work on for nobody.
func TestASlowKindIsLeftOutAndStopped(t *testing.T) {
	f := newFixture(t)
	f.fire("PlatformDown", "lb1", nil)
	f.hold("alert_notes")
	f.handler.SetTimeout(300 * time.Millisecond)

	began := time.Now()
	code, got := f.search(f.member, q("platform"))
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the search took %v, past its timeout", took)
	}
	want := "alert:PlatformDown, team:Platform Engineering, schedule:platform-primary, escalation_policy:platform-default, routing_rule:databases"
	if code != http.StatusOK || got.Complete || found(got) != want {
		t.Errorf("search with the notes held = %d complete %v\n  %s\nwant\n  %s", code, got.Complete, found(got), want)
	}
	if n := f.running(); n != 0 {
		t.Errorf("%d searches of the notes still run in Postgres after the answer", n)
	}
}

// records keeps the levels of what is logged.
type records struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (r *records) Enabled(context.Context, slog.Level) bool { return true }
func (r *records) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.levels = append(r.levels, rec.Level)
	return nil
}
func (r *records) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *records) WithGroup(string) slog.Handler      { return r }

// TestAClientThatLeavesIsNoFailure: a search whose client goes away while
// Postgres works is neither answered 500 nor logged as an error.
func TestAClientThatLeavesIsNoFailure(t *testing.T) {
	f := newFixture(t)
	logged := &records{}
	h := search.NewHandler(slog.New(logged), f.pool, f.alerts, maintenance.NewStore(f.pool))
	f.hold("alert_notes")

	ctx, cancel := context.WithCancel(access.WithPrincipal(context.Background(), f.member))
	defer cancel()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Routes()[0].Handler.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", search.Path+"?"+q("platform"), nil))
	}()
	// The client leaves once the search of the notes waits in Postgres.
	for f.running() == 0 {
		select {
		case <-done:
			t.Fatalf("the search ended before it read the notes: %d %s", rec.Code, rec.Body)
		case <-time.After(10 * time.Millisecond):
		}
	}
	left := time.Now()
	cancel()
	<-done
	// The answer does not wait for Postgres, whose statement timeout ends
	// the read without dropping the connection.
	if took := time.Since(left); took > time.Second {
		t.Errorf("the search answered %v after its client left", took)
	}
	if rec.Code == http.StatusInternalServerError || rec.Code != 499 {
		t.Errorf("a search whose client left = %d %s, want 499", rec.Code, rec.Body)
	}
	logged.mu.Lock()
	defer logged.mu.Unlock()
	for _, level := range logged.levels {
		if level >= slog.LevelWarn {
			t.Errorf("a search whose client left logged at %v", level)
		}
	}
}

// TestSearchHoldsAtMostItsConnections: searches together never hold more
// connections of the pool than they may, however many run at once, so that
// ingest and escalation keep theirs. A kind that waits past the deadline
// is left out.
func TestSearchHoldsAtMostItsConnections(t *testing.T) {
	f := newFixture(t)
	f.fire("PlatformDown", "lb1", nil)
	f.handler.SetConnections(2)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if code, got := f.search(f.member, q("platform")); code != http.StatusOK || !got.Complete {
				t.Errorf("search = %d complete %v, want 200 complete", code, got.Complete)
			}
		})
	}
	wg.Wait()
	if most := f.handler.MostHeld(); most < 1 || most > 2 {
		t.Errorf("searches held %d connections at once, want 1 or 2", most)
	}

	// With one connection, and the notes held past the timeout, the kinds
	// that wait behind the notes are left out rather than answered late.
	f.handler.SetConnections(1)
	f.handler.SetTimeout(300 * time.Millisecond)
	f.hold("alert_notes")
	began := time.Now()
	code, got := f.search(f.member, q("platform"))
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the search took %v, past its timeout", took)
	}
	if code != http.StatusOK || got.Complete {
		t.Errorf("search with one connection and the notes held = %d complete %v, want 200 incomplete", code, got.Complete)
	}
	if most := f.handler.MostHeld(); most > 2 {
		t.Errorf("searches held %d connections at once", most)
	}
}
