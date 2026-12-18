package schedule_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/schedule"
)

// calendar returns the shifts of the primary schedule as a feed has them:
// identifier to "who start..end".
func (f *fixture) calendar(from, to time.Time) map[string]string {
	f.t.Helper()
	shifts, err := f.store.ScheduleCalendar(context.Background(), f.ids["primary"], from, to)
	if err != nil {
		f.t.Fatalf("ScheduleCalendar: %v", err)
	}
	return f.byID(shifts)
}

func (f *fixture) byID(shifts []schedule.CalendarShift) map[string]string {
	f.t.Helper()
	out := map[string]string{}
	for _, s := range shifts {
		if _, twice := out[s.ID]; twice || s.ID == "" {
			f.t.Errorf("the identifier %q is used twice or is empty: %+v", s.ID, shifts)
		}
		out[s.ID] = strings.TrimSuffix(s.User, "@example.com") + " " + s.StartsAt.Format("Jan 2 15:04") + ".." + s.EndsAt.Format("Jan 2 15:04")
	}
	return out
}

func lines(m map[string]string) []string {
	var out []string
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, id+" "+m[id])
	}
	return out
}

// TestCalendarIdentifiersAreStable changes a schedule in the ways people do
// and lets time pass. The event of a shift must stay the same event.
func TestCalendarIdentifiersAreStable(t *testing.T) {
	f := started(t)
	from, to := day(1, 0, 0), day(9, 0, 0)
	id := func(d string) string { return f.ids["primary"] + "-202601" + d }
	equal(t, "the plan", lines(f.calendar(from, to)), []string{
		id("01") + " ada Jan 1 12:00..Jan 3 09:00",
		id("03") + " grace Jan 3 09:00..Jan 4 09:00",
		id("04") + " linus Jan 4 09:00..Jan 5 09:00",
		id("05") + " ada Jan 5 09:00..Jan 6 09:00",
		id("06") + " grace Jan 6 09:00..Jan 7 09:00",
		id("07") + " linus Jan 7 09:00..Jan 8 09:00",
		id("08") + " ada Jan 8 09:00..Jan 9 09:00",
	})

	// The handoff moves to another hour, and other people take the turns.
	changed := rota("primary", "UTC", grace, ada)
	changed.Rotation.Handoff.Time = "17:30"
	f.apply(changed)
	// Ken covers the middle of one shift and the beginning of another.
	middle := f.override("ken@example.com", day(6, 20, 0), day(6, 22, 0))
	start := f.override("ken@example.com", day(7, 12, 0), day(7, 20, 0))
	want := []string{
		id("01") + " ada Jan 1 12:00..Jan 3 09:00",
		id("03") + " grace Jan 3 09:00..Jan 4 09:00",
		id("04") + " ada Jan 4 09:00..Jan 5 17:30",
		id("05") + " grace Jan 5 17:30..Jan 6 17:30",
		id("06") + " ada Jan 6 17:30..Jan 6 20:00",
		id("06") + "-2 ada Jan 6 22:00..Jan 7 12:00",
		id("07") + " grace Jan 7 20:00..Jan 8 17:30",
		id("08") + " ada Jan 8 17:30..Jan 9 17:30",
		middle.ID + " ken Jan 6 20:00..Jan 6 22:00",
		start.ID + " ken Jan 7 12:00..Jan 7 20:00",
	}
	slices.Sort(want)
	equal(t, "the changed plan", lines(f.calendar(from, to)), want)

	// All of it happens, and the record has the same events as the plan.
	for at := day(3, 10, 0); at.Before(day(10, 0, 0)); at = at.Add(90 * time.Minute) {
		f.advance(at)
	}
	equal(t, "the record", lines(f.calendar(from, to)), want)

	// The window moves on with time. What is still in it is unchanged,
	// wherever the window cuts.
	whole := f.calendar(from, to)
	for at := from; at.Before(to); at = at.Add(5 * time.Hour) {
		for id, shift := range f.calendar(at, to) {
			if whole[id] != shift {
				t.Errorf("from %s, %s is %q, and was %q", at, id, shift, whole[id])
			}
		}
	}

	// The schedule leaves the files: its record stays, and nothing is ahead.
	ids := f.ids
	f.apply()
	f.ids = ids
	for id, shift := range f.calendar(from, to.AddDate(0, 1, 0)) {
		if w := whole[id]; w != "" && w != shift {
			t.Errorf("after the schedule ended, %s is %q, and was %q", id, shift, w)
		}
	}
	shifts, err := f.store.ScheduleCalendar(context.Background(), f.ids["primary"], from, to.AddDate(0, 1, 0))
	if err != nil || len(shifts) == 0 {
		t.Fatalf("after the schedule ended: %v, %v", shifts, err)
	}
	if last := shifts[len(shifts)-1]; last.EndsAt.After(f.clock.Now()) || last.Planned {
		t.Errorf("the schedule ended and still has a shift ahead: %+v", last)
	}
}

// TestCalendarOfOverridesOutsideTheWindow has a long override with a short
// one on top, before and after the window. Which piece of the long one is in
// the window, and where it ends, must not depend on the window.
func TestCalendarOfOverridesOutsideTheWindow(t *testing.T) {
	f := started(t)
	long := f.override("ken@example.com", day(4, 0, 0), day(30, 0, 0))
	f.override(linus, day(6, 0, 0), day(7, 0, 0))
	f.override(linus, day(20, 0, 0), day(21, 0, 0))
	got := f.calendar(day(10, 0, 0), day(12, 0, 0))
	want := map[string]string{long.ID + "-2": "ken Jan 7 00:00..Jan 20 00:00"}
	if !maps.Equal(got, want) {
		t.Errorf("calendar = %v, want %v", got, want)
	}
}

// TestCalendarOfAShortDay has two shifts that begin on one day, because the
// first member to become a user took their place an hour before a handoff.
func TestCalendarOfAShortDay(t *testing.T) {
	f := newFixture(t)
	f.apply(rota("primary", "UTC", ada, grace))
	f.users(ada, grace)
	f.advance(day(3, 8, 0))
	f.advance(day(3, 10, 0))
	id := f.ids["primary"] + "-20260103"
	for _, from := range []time.Time{day(1, 0, 0), day(3, 9, 30)} {
		got := f.calendar(from, day(4, 0, 0))
		if got[id+".2"] != "grace Jan 3 09:00..Jan 4 09:00" {
			t.Errorf("from %s: %v", from, got)
		}
	}
}

// TestCalendarOfAShortDayBeforeALongShift has two shifts that begin on one
// day, of which the second lasts a week. The window moves over them until
// only the second is left, days after the first has gone.
func TestCalendarOfAShortDayBeforeALongShift(t *testing.T) {
	f := newFixture(t)
	f.clock.Set(day(3, 12, 0))
	f.apply(rota("primary", "UTC", ada, grace))
	f.users(ada, grace)
	// The 5th is a Monday. The rotation becomes weekly at the first handoff.
	f.advance(day(5, 8, 0))
	weekly := rota("primary", "UTC", ada, grace)
	weekly.Rotation.ShiftLength = config.Duration(config.Week)
	weekly.Rotation.Handoff.Day = "monday"
	f.apply(weekly)
	f.advance(day(5, 10, 0))
	id := f.ids["primary"] + "-20260105"
	check := func(what string) {
		t.Helper()
		for from := day(5, 8, 30); from.Before(day(12, 9, 0)); from = from.Add(7 * time.Hour) {
			got := f.calendar(from, day(12, 9, 0))
			if got[id+".2"] != "grace Jan 5 09:00..Jan 12 09:00" {
				t.Errorf("%s, from %s: %v", what, from, got)
			}
		}
	}
	check("in progress")
	f.advance(day(12, 10, 0))
	check("on record")
}

func TestPublicName(t *testing.T) {
	for _, tt := range []struct{ name, email, want string }{
		{"Ada Lovelace", "ada@example.com", "Ada Lovelace"},
		{"", "ada@example.com", "ada"},
		{"  ", "ada@example.com", "ada"},
		{"ada@example.com", "ada@example.com", "ada"},
		{"ada@corp.example", "a.lovelace@example.com", "a.lovelace"},
		{"Ada <ada@example.com>", "ada@example.com", "ada"},
		{"Ada @ night", "ada@example.com", "Ada @ night"},
	} {
		if got := schedule.PublicName(tt.name, tt.email); got != tt.want {
			t.Errorf("PublicName(%q, %q) = %q, want %q", tt.name, tt.email, got, tt.want)
		}
	}
}

// BenchmarkProject runs a daily rotation ahead for as long as a feed does.
func BenchmarkProject(b *testing.B) {
	s := schedule.State{Member: ada, ShiftStart: day(1, 9, 0), NextHandoff: day(2, 9, 0),
		Definition: schedule.Definition{TimeZone: "Europe/London", Members: []string{ada, grace}, ShiftDays: 1, HandoffTime: "09:00"}}
	for b.Loop() {
		if _, err := s.Project(day(91, 9, 0), func(string) bool { return true }); err != nil {
			b.Fatal(err)
		}
	}
}

// TestPersonCalendar has the shifts of one person on every schedule: in the
// rotation, as cover, and on a schedule that is gone.
func TestPersonCalendar(t *testing.T) {
	f := newFixture(t)
	f.users(ada, grace, linus)
	if _, err := f.pool.Exec(context.Background(), `UPDATE users SET display_name = 'Grace Hopper' WHERE email = $1`, grace); err != nil {
		t.Fatal(err)
	}
	f.apply(rota("primary", "UTC", ada, grace), rota("old", "UTC", grace), rota("other", "UTC", linus))
	f.clock.Set(day(1, 18, 0))
	f.apply(rota("primary", "UTC", ada, grace), rota("other", "UTC", linus))
	if _, err := f.store.CreateOverride(context.Background(), schedule.NewOverride{Schedule: "other", User: grace, StartsAt: day(2, 0, 0), EndsAt: day(2, 6, 0)}, f.as(ada)); err != nil {
		t.Fatal(err)
	}
	shifts, err := f.store.PersonCalendar(context.Background(), f.userID(grace), day(1, 0, 0), day(6, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range shifts {
		if s.Name != "Grace Hopper" {
			t.Errorf("the shift names %q", s.Name)
		}
		got = append(got, s.Schedule+" "+s.StartsAt.Format("Jan 2 15:04")+".."+s.EndsAt.Format("Jan 2 15:04"))
	}
	equal(t, "Grace's shifts", got, []string{
		"old Jan 1 12:00..Jan 1 18:00",
		"other Jan 2 00:00..Jan 2 06:00",
		"primary Jan 3 09:00..Jan 4 09:00",
		"primary Jan 5 09:00..Jan 6 09:00",
	})
}
