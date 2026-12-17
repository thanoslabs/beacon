package calendar_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api/apitest"
	"github.com/thanoslabs/beacon/internal/calendar"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/schedule"
)

// now is a Sunday. The schedule of the fixture hands over daily at 09:00.
var now = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	handler *calendar.Handler
	mux     *http.ServeMux
	spec    *apitest.Spec
	logs    *bytes.Buffer
	// ada and grace are people, and admin is the bootstrap admin.
	ada, grace, admin string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, pool: postgrestest.NewMigrated(t), mux: http.NewServeMux(), spec: apitest.Load(t), logs: &bytes.Buffer{}}
	for email, id := range map[string]*string{"ada@example.com": &f.ada, "grace@example.com": &f.grace, "bootstrap-admin@beacon.invalid": &f.admin} {
		name := map[string]string{"ada@example.com": "Ada Lovelace", "grace@example.com": "Grace Hopper"}[email]
		if err := f.pool.QueryRow(ctx, `INSERT INTO users (email, display_name, oidc_issuer, oidc_subject)
			VALUES ($1, $2, CASE WHEN $2 <> '' THEN 'https://idp.example.com' END, CASE WHEN $2 <> '' THEN $1 END) RETURNING id::text`, email, name).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{Teams: []config.Team{{Name: "platform"}}, Schedules: []config.Schedule{{Name: "primary", Team: "platform", TimeZone: "UTC",
		Rotation: config.Rotation{Members: []string{"ada@example.com", "grace@example.com"}, ShiftLength: config.Duration(config.Day), Handoff: config.Handoff{Time: "09:00"}}}}}
	rows, err := provision.Reconcile(ctx, f.pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return now }
	schedules := schedule.NewStore(f.pool)
	schedules.SetClock(clock)
	if _, err := schedules.Apply(ctx, []schedule.Provisioned{{ID: rows.IDs[provision.Schedules]["primary"], Schedule: cfg.Schedules[0]}}); err != nil {
		t.Fatal(err)
	}
	if _, err := schedules.CreateOverride(ctx, schedule.NewOverride{Schedule: "primary", User: "grace@example.com", StartsAt: now.Add(time.Hour), EndsAt: now.Add(2 * time.Hour), Reason: "a doctor's appointment"},
		access.Principal{UserID: f.ada}); err != nil {
		t.Fatal(err)
	}
	store := calendar.NewStore(f.pool)
	store.SetClock(clock)
	f.handler = calendar.NewHandler(slog.New(slog.NewJSONHandler(f.logs, nil)), store, schedules)
	f.handler.Configure("https://beacon.example.com", nil)
	for _, route := range f.handler.Routes() {
		f.mux.Handle(route.Pattern, route.Handler)
	}
	return f
}

// call sends a request as p, checks the answer against the OpenAPI
// description and returns it.
func (f *fixture) call(p access.Principal, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	f.mux.ServeHTTP(rec, req.WithContext(access.WithPrincipal(req.Context(), p)))
	op, ok := f.spec.Match(method, path)
	if !ok {
		f.t.Fatalf("%s %s is not in the OpenAPI description", method, path)
	}
	if err := f.spec.Check(op, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes()); err != nil {
		f.t.Error(err)
	}
	return rec
}

// issue asks for an address as a user and returns its path.
func (f *fixture) issue(userID, body string) string {
	f.t.Helper()
	rec := f.call(access.Principal{UserID: userID}, http.MethodPost, calendar.Path, body)
	var feed struct{ URL string }
	if err := json.Unmarshal(rec.Body.Bytes(), &feed); err != nil || rec.Code != http.StatusCreated {
		f.t.Fatalf("issue %s = %d %s", body, rec.Code, rec.Body)
	}
	if !regexp.MustCompile(`^https://beacon\.example\.com/api/v1/calendar-feeds/bcal_[A-Za-z0-9_-]{43}\.ics$`).MatchString(feed.URL) {
		f.t.Fatalf("address = %q", feed.URL)
	}
	return strings.TrimPrefix(feed.URL, "https://beacon.example.com")
}

// read reads a feed as a calendar does, which is nobody.
func (f *fixture) read(path string) (int, string) {
	f.t.Helper()
	rec := f.call(access.Principal{}, http.MethodGet, path, "")
	return rec.Code, strings.ReplaceAll(rec.Body.String(), "\r\n ", "")
}

func TestFeeds(t *testing.T) {
	f := newFixture(t)
	own, primary := f.issue(f.grace, `{}`), f.issue(f.grace, `{"schedule": "primary"}`)

	code, body := f.read(own)
	if code != http.StatusOK || !strings.Contains(body, "X-WR-CALNAME:On call: Grace Hopper\r\n") || !strings.Contains(body, "SUMMARY:On call: primary\r\n") || strings.Contains(body, "Ada") {
		t.Errorf("Grace's feed = %d\n%s", code, body)
	}
	code, body = f.read(primary)
	if code != http.StatusOK || !strings.Contains(body, "X-WR-CALNAME:On call: primary\r\n") || !strings.Contains(body, "SUMMARY:Ada Lovelace on call: primary\r\n") ||
		!strings.Contains(body, "SUMMARY:Grace Hopper on call: primary\r\n") || !strings.Contains(body, "URL:https://beacon.example.com/schedules/primary\r\n") {
		t.Errorf("the feed of the schedule = %d\n%s", code, body)
	}
	// A stranger who learned the address reads who is on call, and neither
	// an address nor why somebody needed cover.
	if strings.Contains(body, "example.com\r\n") || strings.Contains(body, "doctor") {
		t.Errorf("the feed says more than who is on call:\n%s", body)
	}
	if rec := f.call(access.Principal{}, http.MethodGet, primary, ""); rec.Header().Get("Content-Type") != "text/calendar; charset=utf-8" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", rec.Header())
	}
	// The address works without its ending too.
	if code, _ := f.read(strings.TrimSuffix(primary, ".ics")); code != http.StatusOK {
		t.Errorf("without .ics = %d", code)
	}

	// Grace sees both, her own first, as often as she likes; Ada has none.
	list := f.call(access.Principal{UserID: f.grace}, http.MethodGet, calendar.Path, "").Body.String()
	if i, j := strings.Index(list, own), strings.Index(list, primary); i < 0 || j < i || !strings.Contains(list, `"schedule":null`) {
		t.Errorf("Grace's feeds = %s", list)
	}
	if list := f.call(access.Principal{UserID: f.ada}, http.MethodGet, calendar.Path, "").Body.String(); list != `{"calendar_feeds":[]}`+"\n" {
		t.Errorf("Ada's feeds = %s", list)
	}
	if list := f.call(access.Principal{TokenID: "x"}, http.MethodGet, calendar.Path, "").Body.String(); list != `{"calendar_feeds":[]}`+"\n" {
		t.Errorf("the feeds of an API token = %s", list)
	}

	// A new address ends the old one, and only that one, and nobody else's.
	theirs := f.issue(f.ada, `{"schedule": "primary"}`)
	renewed := f.issue(f.grace, `{"schedule": "primary"}`)
	for path, want := range map[string]int{own: 200, primary: 404, renewed: 200, theirs: 200} {
		if code, body := f.read(path); code != want {
			t.Errorf("%s = %d %s, want %d", path, code, body, want)
		}
	}
	// So it is for her own shifts, where there is no schedule to tell by.
	again := f.issue(f.grace, `{"schedule": null}`)
	if code, _ := f.read(own); code != http.StatusNotFound || again == own {
		t.Errorf("the old address of her own shifts = %d", code)
	}

	// A user who is disabled has no feeds any more.
	if _, err := f.pool.Exec(context.Background(), `UPDATE users SET disabled_at = now() WHERE id = $1`, f.ada); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.read(theirs); code != http.StatusNotFound {
		t.Errorf("the feed of a disabled user = %d", code)
	}
	if strings.Contains(f.logs.String(), "bcal_") {
		t.Errorf("the log has an address:\n%s", f.logs)
	}
}

// TestAFeedNeverShowsAnAddress: some identity providers send no name, and
// some send the address as the name.
func TestAFeedNeverShowsAnAddress(t *testing.T) {
	f := newFixture(t)
	for name, want := range map[string]string{"": "ada", "ada@example.com": "ada"} {
		if _, err := f.pool.Exec(context.Background(), `UPDATE users SET display_name = $1 WHERE id = $2`, name, f.ada); err != nil {
			t.Fatal(err)
		}
		_, primary := f.read(f.issue(f.ada, `{"schedule": "primary"}`))
		_, own := f.read(f.issue(f.ada, `{}`))
		if !strings.Contains(primary, "SUMMARY:"+want+" on call: primary\r\n") || !strings.Contains(own, "X-WR-CALNAME:On call: "+want+"\r\n") {
			t.Errorf("with the name %q the feeds are\n%s\n%s", name, primary, own)
		}
		if strings.Contains(primary+own, "@example.com") {
			t.Errorf("with the name %q a feed has an address:\n%s\n%s", name, primary, own)
		}
	}
}

// TestFeedOfARemovedSchedule: the address of a schedule that has left the
// configuration still answers, so its owner must be able to end it.
func TestFeedOfARemovedSchedule(t *testing.T) {
	f := newFixture(t)
	old := f.issue(f.ada, `{"schedule": "primary"}`)
	if _, err := f.pool.Exec(context.Background(), `UPDATE schedules SET removed_at = now() WHERE name = 'primary'`); err != nil {
		t.Fatal(err)
	}
	renewed := f.issue(f.ada, `{"schedule": "primary"}`)
	if code, _ := f.read(old); code != http.StatusNotFound {
		t.Errorf("the old address = %d, want 404", code)
	}
	if code, _ := f.read(renewed); code != http.StatusOK {
		t.Errorf("the new address = %d, want 200", code)
	}
	// Somebody who has no feed of it gets none.
	if rec := f.call(access.Principal{UserID: f.grace}, http.MethodPost, calendar.Path, `{"schedule": "primary"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a first feed of a removed schedule = %d %s, want 400", rec.Code, rec.Body)
	}
}

func TestWhoCannotHaveAFeed(t *testing.T) {
	f := newFixture(t)
	for _, tt := range []struct {
		name string
		p    access.Principal
		body string
		code int
		want string
	}{
		{"an API token", access.Principal{TokenID: "x"}, `{}`, http.StatusForbidden, "an API token is not a person"},
		{"the bootstrap admin", access.Principal{UserID: f.admin}, `{}`, http.StatusForbidden, "not a person who signed in"},
		{"no such schedule", access.Principal{UserID: f.ada}, `{"schedule": "nope"}`, http.StatusBadRequest, `"field":"schedule"`},
		{"an empty name", access.Principal{UserID: f.ada}, `{"schedule": ""}`, http.StatusBadRequest, `"field":"schedule"`},
		{"an unknown field", access.Principal{UserID: f.ada}, `{"user": "grace"}`, http.StatusBadRequest, "must be JSON"},
		{"no body", access.Principal{UserID: f.ada}, ``, http.StatusBadRequest, "must be JSON"},
	} {
		if rec := f.call(tt.p, http.MethodPost, calendar.Path, tt.body); rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.want) {
			t.Errorf("%s = %d %s, want %d and %q", tt.name, rec.Code, rec.Body, tt.code, tt.want)
		}
	}
	for _, token := range []string{"bcal_", "bcal_x.ics", "nope", "bcal_%00", "%25"} {
		if code, body := f.read("/api/v1/calendar-feeds/" + token); code != http.StatusNotFound {
			t.Errorf("the feed %q = %d %s", token, code, body)
		}
	}
}

// TestWindow sets how far ahead a feed goes: ninety days, unless the
// configuration says otherwise.
func TestWindow(t *testing.T) {
	f := newFixture(t)
	path := f.issue(f.ada, `{"schedule": "primary"}`)
	last := func() string {
		_, body := f.read(path)
		starts := regexp.MustCompile(`DTSTART:(\d{8})T090000Z`).FindAllStringSubmatch(body, -1)
		if len(starts) == 0 {
			t.Fatalf("no shift:\n%s", body)
		}
		return starts[len(starts)-1][1]
	}
	if got, want := last(), now.AddDate(0, 0, 90).Format("20060102"); got != want {
		t.Errorf("by default the last shift begins on %s, want %s", got, want)
	}
	f.handler.Configure("", &config.CalendarFeeds{Ahead: config.Duration(config.Week)})
	if got, want := last(), now.AddDate(0, 0, 7).Format("20060102"); got != want {
		t.Errorf("with a week the last shift begins on %s, want %s", got, want)
	}
}
