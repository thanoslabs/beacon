package notify_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/silence"
)

// pagingFixture is an escalation fixture whose pipeline listens to
// silences, maintenance windows and inhibitions, and the alerts API that
// asks it which alerts are quiet, as beacon serve wires them.
type pagingFixture struct {
	*escalationFixture
	windows *maintenance.Store
	mux     *http.ServeMux
}

func newPagingFixture(t *testing.T) *pagingFixture {
	t.Helper()
	f := &pagingFixture{escalationFixture: newEscalationFixture(t), mux: http.NewServeMux()}
	f.windows = maintenance.NewStore(f.pool)
	f.windows.SetClock(f.clock.Now)
	f.p.SetWindows(f.windows)
	inhibitor := inhibit.New(f.pool)
	inhibitor.SetRules(hostDown(t))
	f.p.SetInhibitor(inhibitor)
	h := api.NewAlerts(slog.New(slog.DiscardHandler), f.alerts)
	h.SetClock(f.clock.Now)
	h.SetQuiet(f.p)
	previews := silence.NewHandler(slog.New(slog.DiscardHandler), f.silences)
	previews.SetAlerts(f.alerts)
	previews.SetAnswerer(h)
	for _, route := range append(h.Routes(), previews.Routes()...) {
		f.mux.Handle(route.Pattern, route.Handler)
	}
	return f
}

// paging lists the alertnames and hosts of GET /api/v1/alerts?paging=true,
// and says what the mood is.
func (f *pagingFixture) paging() (list []string, mood string) {
	f.t.Helper()
	get := func(path string, into any) {
		f.t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req.WithContext(access.WithPrincipal(req.Context(), f.author)))
		if rec.Code != http.StatusOK {
			f.t.Fatalf("%s = %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			f.t.Fatal(err)
		}
	}
	var alerts struct {
		Alerts []api.AlertBody `json:"alerts"`
	}
	get("/api/v1/alerts?paging=true", &alerts)
	for _, a := range alerts.Alerts {
		if !a.Paging {
			f.t.Errorf("paging=true answers %s/%s with paging false", a.Labels["alertname"], a.Labels["host"])
		}
		list = append(list, a.Labels["alertname"]+"/"+a.Labels["host"])
	}
	var m struct {
		Mood string `json:"mood"`
	}
	get("/api/v1/mood", &m)

	// The preview of a silence answers paging as the list does.
	req := httptest.NewRequest("POST", silence.PreviewPath, strings.NewReader(`{"matchers": [{"label": "alertname", "operator": "=~", "value": ".+"}]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req.WithContext(access.WithPrincipal(req.Context(), f.author)))
	var preview struct {
		Alerts []api.AlertBody `json:"alerts"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &preview) != nil {
		f.t.Fatalf("preview = %d %s", rec.Code, rec.Body)
	}
	var previewed []string
	for _, a := range preview.Alerts {
		if a.Paging {
			previewed = append(previewed, a.Labels["alertname"]+"/"+a.Labels["host"])
		}
	}
	if !slices.Equal(previewed, list) {
		f.t.Errorf("the preview of a silence answers paging for %v, the list %v", previewed, list)
	}
	return list, m.Mood
}

func (f *pagingFixture) wantPaging(why string, want ...string) {
	f.t.Helper()
	got, mood := f.paging()
	wantMood := "alarmed"
	if len(want) == 0 {
		wantMood = "calm"
	}
	if len(got) != len(want) || (len(got) > 0 && got[0] != want[0]) || mood != wantMood {
		f.t.Errorf("%s: paging %v and mood %s, want %v and %s", why, got, mood, want, wantMood)
	}
}

// TestQuietAlertsAreNotPaging: an alert is paging only while the next step
// of its escalation would page. A silence, a maintenance window or an
// inhibition that begins after a step makes it quiet at once, before the
// escalation finds out at its next step, and stays so once it has; and
// after a snooze runs out, it is paging again only once the first step of
// the new start has run.
func TestQuietAlertsAreNotPaging(t *testing.T) {
	t.Run("silence", func(t *testing.T) {
		f := newPagingFixture(t)
		f.open("db1")
		f.wantPaging("after the first step", "DiskFull/db1")
		s := f.silence("db1", time.Hour)
		f.wantPaging("silenced before the next step")
		f.after(5 * time.Minute)
		f.wantPaging("the next step waits for the silence")
		if _, err := f.silences.Expire(context.Background(), s.ID); err != nil {
			t.Fatal(err)
		}
		f.escalate()
		f.wantPaging("the silence was expired, and the step ran", "DiskFull/db1")
	})
	t.Run("maintenance window", func(t *testing.T) {
		f := newPagingFixture(t)
		f.open("db1")
		f.wantPaging("after the first step", "DiskFull/db1")
		_, err := f.windows.Create(context.Background(), maintenance.New{
			Matchers: []silence.Matcher{{Label: "host", Operator: silence.Equal, Value: "db1"}}, EndsAt: f.clock.Now().Add(time.Hour), Reason: "patching db1",
		}, f.author)
		if err != nil {
			t.Fatal(err)
		}
		f.wantPaging("in a window before the next step")
		f.after(5 * time.Minute)
		f.wantPaging("the next step waits for the window")
	})
	t.Run("inhibition", func(t *testing.T) {
		f := newPagingFixture(t)
		f.open("db1")
		f.wantPaging("after the first step", "DiskFull/db1")
		labels := map[string]string{"alertname": "HostDown", "host": "db1"}
		key, shared := alert.GroupKey("", []string{"alertname"}, labels)
		if _, _, err := f.alerts.Fire(context.Background(), alert.Firing{
			SourceID: f.sourceID, Fingerprint: "HostDown/db1", Severity: alert.SeverityCritical, Labels: labels,
			Group: alert.Grouping{Key: key, Labels: shared, Wait: 30 * time.Second, Interval: 5 * time.Minute, EscalationPolicyID: f.policyID},
		}); err != nil {
			t.Fatal(err)
		}
		f.wantPaging("the host is down, before any step about it")
		f.clock.Advance(5 * time.Minute)
		f.tick()
		f.escalate()
		f.wantPaging("the host's group was paged, and the disk's next step waits", "HostDown/db1")
	})
	t.Run("snooze that runs out", func(t *testing.T) {
		f := newPagingFixture(t)
		ctx := context.Background()
		g := f.open("db1")
		if _, err := f.alerts.ApplyToGroup(ctx, g, alert.ActionSnooze, alert.User(f.author.UserID, "Ada"), alert.Options{SnoozeUntil: f.clock.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		f.wantPaging("snoozed")
		f.clock.Advance(time.Hour)
		if n, err := f.alerts.ExpireSnoozes(ctx); n != 1 || err != nil {
			t.Fatalf("ExpireSnoozes = %d, %v", n, err)
		}
		f.wantPaging("the snooze ran out, and the first step has not run again")
		f.escalate()
		f.wantPaging("the first step ran again", "DiskFull/db1")
	})
}
