package maintenance

import (
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/config"
)

func at(t *testing.T, zone, s string) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestOnce(t *testing.T) {
	start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	w := Window{ID: "x", StartsAt: start, EndsAt: start.Add(2 * time.Hour)}
	for _, c := range []struct {
		at    time.Time
		state State
	}{
		{start.Add(-time.Minute), Pending},
		{start, Active},
		{start.Add(2*time.Hour - time.Second), Active},
		{start.Add(2 * time.Hour), Ended},
	} {
		if got := w.StateAt(c.at); got != c.state {
			t.Errorf("at %v: %s, want %s", c.at, got, c.state)
		}
	}
	// Ended early.
	ended := start.Add(30 * time.Minute)
	w.EndedAt = &ended
	if o, ok := w.Next(start.Add(10 * time.Minute)); !ok || !o.EndsAt.Equal(ended) {
		t.Errorf("Next = %+v %v, want the occurrence cut at %v", o, ok, ended)
	}
	if got := w.StateAt(ended); got != Ended {
		t.Errorf("after it was ended: %s", got)
	}
}

func TestDaily(t *testing.T) {
	first := at(t, "UTC", "2026-03-01 02:00")
	w := Window{ID: "x", StartsAt: first, EndsAt: first.Add(2 * time.Hour), Repeat: config.RepeatDaily, TimeZone: "UTC"}
	for _, c := range []struct {
		at, start string
		state     State
	}{
		{"2026-02-28 12:00", "2026-03-01 02:00", Pending},
		{"2026-03-01 03:00", "2026-03-01 02:00", Active},
		{"2026-03-01 04:00", "2026-03-02 02:00", Pending},
		{"2026-03-10 01:59", "2026-03-10 02:00", Pending},
		{"2026-03-10 03:59", "2026-03-10 02:00", Active},
	} {
		o, ok := w.Next(at(t, "UTC", c.at))
		if !ok || !o.StartsAt.Equal(at(t, "UTC", c.start)) || !o.EndsAt.Equal(o.StartsAt.Add(2*time.Hour)) {
			t.Errorf("at %s: %+v %v, want the occurrence from %s", c.at, o, ok, c.start)
		}
		if got := w.StateAt(at(t, "UTC", c.at)); got != c.state {
			t.Errorf("at %s: %s, want %s", c.at, got, c.state)
		}
	}
	// An occurrence that runs past midnight is found from the next day.
	late := at(t, "UTC", "2026-03-01 23:00")
	w = Window{ID: "x", StartsAt: late, EndsAt: late.Add(3 * time.Hour), Repeat: config.RepeatDaily, TimeZone: "UTC"}
	if o, ok := w.Next(at(t, "UTC", "2026-03-05 01:00")); !ok || !o.StartsAt.Equal(at(t, "UTC", "2026-03-04 23:00")) {
		t.Errorf("past midnight: %+v %v", o, ok)
	}
	// repeat_until is the last time an occurrence may begin.
	until := at(t, "UTC", "2026-03-03 02:00")
	w = Window{ID: "x", StartsAt: first, EndsAt: first.Add(2 * time.Hour), Repeat: config.RepeatDaily, TimeZone: "UTC", RepeatUntil: &until}
	if o, ok := w.Next(at(t, "UTC", "2026-03-03 03:00")); !ok || !o.StartsAt.Equal(until) {
		t.Errorf("the last occurrence: %+v %v", o, ok)
	}
	if _, ok := w.Next(at(t, "UTC", "2026-03-03 04:00")); ok {
		t.Error("an occurrence after repeat_until")
	}
}

func TestWeekly(t *testing.T) {
	// Tuesdays, 22:00 to 02:00.
	first := at(t, "UTC", "2026-03-03 22:00")
	w := Window{ID: "x", StartsAt: first, EndsAt: first.Add(4 * time.Hour), Repeat: config.RepeatWeekly, TimeZone: "UTC"}
	for _, c := range []struct{ at, start string }{
		{"2026-03-04 01:00", "2026-03-03 22:00"},
		{"2026-03-04 02:00", "2026-03-10 22:00"},
		{"2026-03-08 12:00", "2026-03-10 22:00"},
		{"2026-03-11 01:59", "2026-03-10 22:00"},
	} {
		if o, ok := w.Next(at(t, "UTC", c.at)); !ok || !o.StartsAt.Equal(at(t, "UTC", c.start)) {
			t.Errorf("at %s: %+v %v, want %s", c.at, o, ok, c.start)
		}
	}
}

// TestDaylightSaving: an occurrence keeps its time of day in its zone when
// the clocks change, in both directions, north and south.
func TestDaylightSaving(t *testing.T) {
	for _, c := range []struct {
		zone, first, during, want string
	}{
		// Berlin goes forward on 29 March 2026 and back on 25 October.
		{"Europe/Berlin", "2026-03-20 02:30", "2026-03-30 02:45", "2026-03-30 02:30"},
		{"Europe/Berlin", "2026-10-20 02:30", "2026-10-26 02:45", "2026-10-26 02:30"},
		// Sydney goes back on 5 April 2026 and forward on 4 October.
		{"Australia/Sydney", "2026-04-01 03:30", "2026-04-06 03:45", "2026-04-06 03:30"},
		{"Australia/Sydney", "2026-10-01 03:30", "2026-10-05 03:45", "2026-10-05 03:30"},
	} {
		first := at(t, c.zone, c.first)
		w := Window{ID: "x", StartsAt: first, EndsAt: first.Add(time.Hour), Repeat: config.RepeatDaily, TimeZone: c.zone}
		o, ok := w.Next(at(t, c.zone, c.during))
		if !ok || !o.StartsAt.Equal(at(t, c.zone, c.want)) || o.EndsAt.Sub(o.StartsAt) != time.Hour {
			t.Errorf("%s from %s, at %s: %v to %v (%v), want from %s local", c.zone, c.first, c.during, o.StartsAt, o.EndsAt, ok, c.want)
		}
		if w.StateAt(at(t, c.zone, c.during)) != Active {
			t.Errorf("%s at %s: not active", c.zone, c.during)
		}
	}
	var (
		first time.Time
		w     Window
	)
	// An occurrence that spans the change of the clock ends at the time of
	// day the first ended: a window from 01:00 to 04:00 lasts four hours on
	// the night the clocks go back and two on the night they go forward.
	for _, c := range []struct {
		zone, first, during, start, end string
		length                          time.Duration
	}{
		{"Europe/Berlin", "2026-10-20 01:00", "2026-10-25 00:00", "2026-10-25 01:00", "2026-10-25 04:00", 4 * time.Hour},
		{"Europe/Berlin", "2026-03-20 01:00", "2026-03-29 00:00", "2026-03-29 01:00", "2026-03-29 04:00", 2 * time.Hour},
		{"Australia/Sydney", "2026-04-01 01:00", "2026-04-05 00:00", "2026-04-05 01:00", "2026-04-05 04:00", 4 * time.Hour},
		{"Australia/Sydney", "2026-10-01 01:00", "2026-10-04 00:00", "2026-10-04 01:00", "2026-10-04 04:00", 2 * time.Hour},
	} {
		first := at(t, c.zone, c.first)
		w := Window{ID: "x", StartsAt: first, EndsAt: first.Add(3 * time.Hour), Repeat: config.RepeatDaily, TimeZone: c.zone}
		o, ok := w.Next(at(t, c.zone, c.during))
		if !ok || !o.StartsAt.Equal(at(t, c.zone, c.start)) || !o.EndsAt.Equal(at(t, c.zone, c.end)) || o.EndsAt.Sub(o.StartsAt) != c.length {
			t.Errorf("%s on %s: %v to %v (%v), want %s to %s local, %v", c.zone, c.start, o.StartsAt, o.EndsAt, ok, c.start, c.end, c.length)
		}
	}
	// A window over midnight keeps ending the next day.
	first = at(t, "Europe/Berlin", "2026-10-20 23:00")
	w = Window{ID: "x", StartsAt: first, EndsAt: first.Add(5 * time.Hour), Repeat: config.RepeatWeekly, TimeZone: "Europe/Berlin"}
	if o, ok := w.Next(at(t, "Europe/Berlin", "2026-10-27 12:00")); !ok || !o.EndsAt.Equal(at(t, "Europe/Berlin", "2026-10-28 04:00")) {
		t.Errorf("over midnight: %+v %v, want the end at 04:00 the next day", o, ok)
	}

	// On the day the clocks go forward, an occurrence at an hour that does
	// not exist begins at the time Go makes of it, and still begins.
	first = at(t, "Europe/Berlin", "2026-03-20 02:30")
	w = Window{ID: "x", StartsAt: first, EndsAt: first.Add(time.Hour), Repeat: config.RepeatDaily, TimeZone: "Europe/Berlin"}
	if o, ok := w.Next(at(t, "Europe/Berlin", "2026-03-29 01:00")); !ok || o.StartsAt.Day() != 29 {
		t.Errorf("on the day the clocks go forward: %+v %v", o, ok)
	}
}

func TestConfigured(t *testing.T) {
	start := config.Timestamp(time.Date(2026, 1, 6, 2, 0, 0, 0, time.UTC))
	got, err := Configured([]config.MaintenanceWindow{{
		Name: "db", Reason: "patching", Match: map[string]string{"service": "db", "env": "prod"}, MatchRE: map[string]string{"host": "db[0-9]+"},
		StartsAt: &start, Duration: config.Duration(2 * time.Hour), Repeat: config.RepeatWeekly,
	}})
	if err != nil || len(got) != 1 {
		t.Fatalf("Configured = %v, %v", got, err)
	}
	w := got[0]
	if w.Key() != "maintenance:config:db" || !w.Provisioned() || w.TimeZone != "UTC" || !w.EndsAt.Equal(time.Time(start).Add(2*time.Hour)) || len(w.Matchers) != 3 {
		t.Errorf("window = %+v", w)
	}
	if !w.Matches(map[string]string{"service": "db", "env": "prod", "host": "db12"}) || w.Matches(map[string]string{"service": "db", "env": "prod", "host": "web1"}) {
		t.Error("the matchers do not match as match and match_re do")
	}
}
