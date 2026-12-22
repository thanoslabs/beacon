package maintenance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/silence"
)

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *maintenance.Store
	now   time.Time
	logs  *bytes.Buffer
	mux   *http.ServeMux
	// ada is a member who signed in; ci is an API token.
	ada, ci access.Principal
	as      access.Principal
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := postgrestest.NewMigrated(t)
	f := &fixture{t: t, pool: pool, store: maintenance.NewStore(pool), now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC), logs: &bytes.Buffer{}, mux: http.NewServeMux()}
	f.store.SetClock(func() time.Time { return f.now })
	ctx := context.Background()
	f.ada = access.Principal{Email: "ada@example.com", Name: "Ada", Role: access.RoleMember}
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, display_name, role) VALUES ($1, $2, 'member') RETURNING id::text`, f.ada.Email, f.ada.Name).Scan(&f.ada.UserID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	f.ci = access.Principal{Name: "ci", Role: access.RoleMember}
	if err := pool.QueryRow(ctx, `INSERT INTO api_tokens (name, token_hash, role) VALUES ('ci', 'hash', 'member') RETURNING id::text`).Scan(&f.ci.TokenID); err != nil {
		t.Fatalf("insert token: %v", err)
	}
	f.as = f.ada
	for _, route := range maintenance.NewHandler(slog.New(slog.NewJSONHandler(f.logs, nil)), f.store).Routes() {
		if route.Level != access.Member {
			t.Errorf("%s is open to %s, want members", route.Pattern, route.Level)
		}
		f.mux.Handle(route.Pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route.Handler.ServeHTTP(w, r.WithContext(access.WithPrincipal(r.Context(), f.as)))
		}))
	}
	return f
}

func (f *fixture) call(method, path, body string) (int, map[string]any) {
	f.t.Helper()
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			f.t.Fatalf("%s %s = %d %q, not a JSON object", method, path, rec.Code, rec.Body.String())
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		f.t.Errorf("%s %s: no Cache-Control: no-store", method, path)
	}
	return rec.Code, out
}

func host(h string) []silence.Matcher {
	return []silence.Matcher{{Label: "host", Operator: silence.Equal, Value: h}}
}

func TestCreateRefusesWhatIsNotAWindow(t *testing.T) {
	f := newFixture(t)
	now := f.now
	until := now.Add(-48 * time.Hour)
	for _, c := range []struct {
		name  string
		n     maintenance.New
		field string
	}{
		{"no matcher", maintenance.New{EndsAt: now.Add(time.Hour), Reason: "x"}, "matchers"},
		{"matches everything", maintenance.New{Matchers: []silence.Matcher{{Label: "host", Operator: silence.NotEqual, Value: "a"}}, EndsAt: now.Add(time.Hour), Reason: "x"}, "matchers"},
		{"no reason", maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), Reason: "  "}, "reason"},
		{"long reason", maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), Reason: strings.Repeat("x", 1001)}, "reason"},
		{"no end", maintenance.New{Matchers: host("a"), Reason: "x"}, "ends_at"},
		{"in the past", maintenance.New{Matchers: host("a"), StartsAt: now.Add(-2 * time.Hour), EndsAt: now.Add(-time.Hour), Reason: "x"}, "ends_at"},
		{"too long", maintenance.New{Matchers: host("a"), EndsAt: now.Add(400 * 24 * time.Hour), Reason: "x"}, "ends_at"},
		{"too far ahead", maintenance.New{Matchers: host("a"), StartsAt: now.Add(400 * 24 * time.Hour), EndsAt: now.Add(401 * 24 * time.Hour), Reason: "x"}, "starts_at"},
		{"unknown repeat", maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), Repeat: "monthly", Reason: "x"}, "repeat"},
		{"daily of a day", maintenance.New{Matchers: host("a"), EndsAt: now.Add(24 * time.Hour), Repeat: config.RepeatDaily, Reason: "x"}, "ends_at"},
		{"until without repeat", maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), RepeatUntil: &now, Reason: "x"}, "repeat_until"},
		{"over before it begins", maintenance.New{Matchers: host("a"), StartsAt: now.Add(-72 * time.Hour), EndsAt: now.Add(-71 * time.Hour), Repeat: config.RepeatDaily, RepeatUntil: &until, Reason: "x"}, "repeat_until"},
		{"bad zone", maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), TimeZone: "Mars/Olympus", Reason: "x"}, "time_zone"},
	} {
		_, err := f.store.Create(context.Background(), c.n, f.ada)
		var bad *maintenance.Error
		if !errors.As(err, &bad) || bad.Field != c.field {
			t.Errorf("%s: %v, want a problem with %s", c.name, err, c.field)
		}
	}
	if _, err := f.store.Create(context.Background(), maintenance.New{Matchers: host("a"), EndsAt: now.Add(time.Hour), Reason: "x"}, access.Principal{}); err == nil {
		t.Error("a window without an author was created")
	}
}

func TestLifeOfAWindow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	now := f.now
	var woken []string
	f.store.OnEnd(func(_ context.Context, _ postgres.Execer, key string) error {
		woken = append(woken, key)
		return nil
	})
	soon, err := f.store.Create(ctx, maintenance.New{Matchers: host("a"), StartsAt: now.Add(time.Hour), EndsAt: now.Add(2 * time.Hour), Reason: "later"}, f.ada)
	if err != nil {
		t.Fatal(err)
	}
	current, err := f.store.Create(ctx, maintenance.New{Matchers: host("b"), EndsAt: now.Add(3 * time.Hour), Reason: " now "}, f.ci)
	if err != nil {
		t.Fatal(err)
	}
	if current.Reason != "now" || current.CreatedByToken != "ci" || current.CreatedBy != "" || current.StateAt(now) != maintenance.Active {
		t.Errorf("current = %+v", current)
	}
	start := config.Timestamp(now.Add(30 * time.Minute))
	configured, _ := maintenance.Configured([]config.MaintenanceWindow{{Name: "files", Reason: "from the files", Match: map[string]string{"host": "c"}, StartsAt: &start, Duration: config.Duration(time.Hour)}})
	f.store.SetConfigured(configured)

	list, err := f.store.List(ctx, false)
	if err != nil || len(list) != 3 || list[0].ID != current.ID || list[1].Name != "files" || list[2].ID != soon.ID {
		t.Fatalf("List = %+v, %v; want the active one, then by next start", list, err)
	}
	active, err := f.store.Active(ctx, f.pool, now)
	if err != nil || len(active) != 1 || active[0].Window.ID != current.ID {
		t.Errorf("Active = %+v, %v", active, err)
	}

	f.now = now.Add(10 * time.Minute)
	ended, err := f.store.End(ctx, current.ID)
	if err != nil || ended.EndedAt == nil || !ended.EndedAt.Equal(f.now) || ended.StateAt(f.now) != maintenance.Ended {
		t.Fatalf("End = %+v, %v", ended, err)
	}
	if len(woken) != 1 || woken[0] != current.Key() {
		t.Errorf("woken = %v, want the window's key", woken)
	}
	// Ending again does not move the end.
	f.now = now.Add(20 * time.Minute)
	if again, err := f.store.End(ctx, current.ID); err != nil || !again.EndedAt.Equal(now.Add(10*time.Minute)) {
		t.Errorf("second End = %+v, %v", again, err)
	}
	if list, _ := f.store.List(ctx, false); len(list) != 2 {
		t.Errorf("List without the ended = %d windows, want 2", len(list))
	}
	if list, _ := f.store.List(ctx, true); len(list) != 3 || list[2].ID != current.ID {
		t.Errorf("List with the ended = %+v", list)
	}
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid", "files"} {
		if _, err := f.store.End(ctx, id); !errors.Is(err, maintenance.ErrNotFound) {
			t.Errorf("End(%q) = %v", id, err)
		}
		if _, err := f.store.Get(ctx, id); !errors.Is(err, maintenance.ErrNotFound) {
			t.Errorf("Get(%q) = %v", id, err)
		}
	}
}

// TestAPI goes through the four routes.
func TestAPI(t *testing.T) {
	f := newFixture(t)
	code, created := f.call("POST", "/api/v1/maintenance-windows", `{
		"matchers": [{"label": "service", "operator": "=", "value": "database"}],
		"starts_at": "2026-03-01T02:00:00Z", "duration": "2h", "repeat": "daily", "time_zone": "Europe/Berlin", "reason": "backups"}`)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, created)
	}
	id, _ := created["id"].(string)
	for field, want := range map[string]any{
		"name": nil, "provisioned": false, "starts_at": "2026-03-01T02:00:00Z", "ends_at": "2026-03-01T04:00:00Z", "repeat": "daily",
		"repeat_until": nil, "time_zone": "Europe/Berlin", "reason": "backups", "created_by": "ada@example.com", "created_by_token": nil,
		"created_at": "2026-03-01T12:00:00Z", "ended_at": nil, "state": "pending",
	} {
		if got := created[field]; got != want {
			t.Errorf("%s = %v, want %v", field, got, want)
		}
	}
	// 03:00 in Berlin is 02:00 UTC in March, before the clocks change.
	if occ, _ := created["occurrence"].(map[string]any); occ["starts_at"] != "2026-03-02T02:00:00Z" {
		t.Errorf("occurrence = %v, want the next day's", created["occurrence"])
	}
	if !strings.Contains(f.logs.String(), `"msg":"maintenance window created"`) || !strings.Contains(f.logs.String(), `"by_user":"`+f.ada.UserID) {
		t.Errorf("the creation was not logged with its author: %s", f.logs.String())
	}

	// A window that happens once and begins in the past begins now, and
	// lasts as long as it was asked to from then.
	code, once := f.call("POST", "/api/v1/maintenance-windows", `{
		"matchers": [{"label": "service", "operator": "=", "value": "web"}],
		"starts_at": "2026-03-01T11:00:00Z", "duration": "30m", "reason": "deploy"}`)
	if code != http.StatusCreated || once["starts_at"] != "2026-03-01T12:00:00Z" || once["ends_at"] != "2026-03-01T12:30:00Z" {
		t.Errorf("a window from the past = %d %v, want 12:00 to 12:30", code, once)
	}
	onceID, _ := once["id"].(string)
	if code, _ := f.call("DELETE", "/api/v1/maintenance-windows/"+onceID, ""); code != http.StatusNoContent {
		t.Errorf("end = %d", code)
	}

	if code, got := f.call("GET", "/api/v1/maintenance-windows/"+id, ""); code != http.StatusOK || got["id"] != id {
		t.Errorf("get = %d %v", code, got)
	}
	f.as = f.ci
	if code, list := f.call("GET", "/api/v1/maintenance-windows?limit=10", ""); code != http.StatusOK || len(list["maintenance_windows"].([]any)) != 1 {
		t.Errorf("list = %d %v", code, list)
	}
	if code, _ := f.call("DELETE", "/api/v1/maintenance-windows/"+id, ""); code != http.StatusNoContent {
		t.Errorf("end = %d", code)
	}
	if code, list := f.call("GET", "/api/v1/maintenance-windows", ""); code != http.StatusOK || len(list["maintenance_windows"].([]any)) != 0 {
		t.Errorf("list after the end = %d %v", code, list)
	}
	if code, list := f.call("GET", "/api/v1/maintenance-windows?ended=true", ""); code != http.StatusOK || len(list["maintenance_windows"].([]any)) != 2 {
		t.Errorf("list of the ended = %d %v", code, list)
	}
	if !strings.Contains(f.logs.String(), `"by_token":"`+f.ci.TokenID) {
		t.Error("the end was not logged with the token")
	}
}

func TestAPIRefusesBadRequests(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		method, path, body string
		code               int
		field              string
	}{
		{"POST", "/api/v1/maintenance-windows", `{`, 400, ""},
		{"POST", "/api/v1/maintenance-windows", `{"matchers": [{"label": "a", "operator": "=", "value": "b"}], "reason": "x", "duration": "2h", "nope": 1}`, 400, ""},
		{"POST", "/api/v1/maintenance-windows", `{"matchers": [{"label": "a", "operator": "=", "value": "b"}], "reason": "x", "duration": "2h", "ends_at": "2026-03-01T14:00:00Z"}`, 400, "duration"},
		{"POST", "/api/v1/maintenance-windows", `{"matchers": [{"label": "a", "operator": "=", "value": "b"}], "reason": "x", "duration": "soon"}`, 400, "duration"},
		{"POST", "/api/v1/maintenance-windows", `{"matchers": [{"label": "a", "operator": "=", "value": "b"}], "reason": "x", "duration": "2h", "repeat": ""}`, 400, "repeat"},
		{"POST", "/api/v1/maintenance-windows", `{"matchers": [{"label": "1a", "operator": "=", "value": "b"}], "reason": "x", "duration": "2h"}`, 400, "matchers[0].label"},
		{"GET", "/api/v1/maintenance-windows?ended=maybe", "", 400, "ended"},
		{"GET", "/api/v1/maintenance-windows?state=active", "", 400, "state"},
		{"GET", "/api/v1/maintenance-windows/not-a-uuid", "", 404, ""},
		{"DELETE", "/api/v1/maintenance-windows/00000000-0000-0000-0000-000000000000", "", 404, ""},
	} {
		code, body := f.call(c.method, c.path, c.body)
		if code != c.code || body["field"] != nilIfEmpty(c.field) {
			t.Errorf("%s %s %s = %d %v, want %d naming %q", c.method, c.path, c.body, code, body, c.code, c.field)
		}
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
