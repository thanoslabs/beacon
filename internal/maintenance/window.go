// Package maintenance holds maintenance windows: planned quiet periods in
// which the alerts that a window matches are received and shown, and page
// nobody. A window is defined in the configuration files, or created through
// the API as runtime state; it may repeat every day or every week.
// docs/maintenance-windows.md describes them.
//
// A window acts where silences act, in the notification pipeline: nothing is
// written on an alert that a window matches, so a window that begins, ends or
// is ended early needs no pass over the alerts.
package maintenance

import (
	"fmt"
	"slices"
	"time"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/silence"
)

// State says where a window is in its life.
type State string

// The states. They follow from the occurrences and the time; nothing stores
// them.
const (
	// Pending is a window whose next occurrence has not begun.
	Pending State = "pending"
	// Active is a window during one of its occurrences.
	Active State = "active"
	// Ended is a window that has no occurrence left, by itself or because
	// someone ended it.
	Ended State = "ended"
)

// Window is a maintenance window, from the files or from the API.
type Window struct {
	// ID is the identifier of a window created through the API, and empty
	// for one of the files.
	ID string
	// Name is the name of a window of the files, and empty for one created
	// through the API.
	Name     string
	Matchers []silence.Matcher
	// StartsAt and EndsAt are the first occurrence.
	StartsAt time.Time
	EndsAt   time.Time
	// Repeat is config.RepeatDaily, config.RepeatWeekly or empty.
	Repeat string
	// RepeatUntil, when set, is the last time an occurrence may begin.
	RepeatUntil *time.Time
	// TimeZone is the IANA zone in which the occurrences of a window that
	// repeats keep their time of day.
	TimeZone string
	Reason   string
	// CreatedBy is the email address of the user who created the window,
	// and CreatedByToken the name of the API token it was created with. Both
	// are empty for a window of the files.
	CreatedBy      string
	CreatedByToken string
	CreatedAt      time.Time
	// EndedAt is when someone ended the window early, or nil.
	EndedAt *time.Time
}

// Provisioned reports whether the window comes from the configuration files.
func (w Window) Provisioned() bool { return w.ID == "" }

// KeyPrefix begins the key of every window, and ConfiguredPrefix that of
// every window of the files.
const (
	KeyPrefix        = "maintenance:"
	ConfiguredPrefix = KeyPrefix + "config:"
)

// Key names the window among everything a group may wait for. It is what
// alert_groups.waiting_for and escalations.waiting_for hold.
func (w Window) Key() string {
	if w.Provisioned() {
		return ConfiguredPrefix + w.Name
	}
	return KeyPrefix + w.ID
}

// Matches reports whether the window matches an alert with these labels. It
// does not look at the time.
func (w Window) Matches(labels map[string]string) bool {
	return silence.MatchAll(w.Matchers, labels)
}

// Occurrence is one period of a window.
type Occurrence struct {
	Window   Window
	StartsAt time.Time
	EndsAt   time.Time
}

// location returns the zone of the window's occurrences.
func (w Window) location() *time.Location {
	if w.TimeZone == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(w.TimeZone)
	if err != nil {
		// It was checked when the window was made.
		return time.UTC
	}
	return loc
}

// Next returns the occurrence in force at a time, or when there is none the
// next to begin. ok is false when the window has no occurrence left.
//
// The occurrences of a window that repeats begin on calendar days of its
// zone, at the time of day of the first, and last as long as the first: the
// time of day stays the same across a change of the clocks.
func (w Window) Next(at time.Time) (o Occurrence, ok bool) {
	start, end := w.StartsAt, w.EndsAt
	if period := config.RepeatPeriod(w.Repeat); period > 0 {
		length := w.EndsAt.Sub(w.StartsAt)
		loc := w.location()
		first := w.StartsAt.In(loc)
		// Each occurrence ends at the time of day the first ended, as many
		// days after its start: a window from 01:00 to 04:00 ends at 04:00
		// on the night the clocks change too, an hour longer or shorter.
		last := w.EndsAt.In(loc)
		days := civilDays(first, last)
		// The occurrence that began in the period before that of at may
		// still be in force, so the search starts there. It looks at no
		// more than three occurrences.
		k := max(floorDiv(civilDays(first, at.In(loc)), period)-1, 0)
		for ; ; k++ {
			start = time.Date(first.Year(), first.Month(), first.Day()+k*period, first.Hour(), first.Minute(), first.Second(), first.Nanosecond(), loc)
			if w.RepeatUntil != nil && start.After(*w.RepeatUntil) {
				return Occurrence{}, false
			}
			end = time.Date(first.Year(), first.Month(), first.Day()+k*period+days, last.Hour(), last.Minute(), last.Second(), last.Nanosecond(), loc)
			if !end.After(start) {
				// A time of day that the clock skipped can put the end
				// before the start; the occurrence then keeps the length
				// of the first.
				end = start.Add(length)
			}
			if end.After(at) {
				break
			}
		}
	}
	if w.EndedAt != nil {
		if !start.Before(*w.EndedAt) {
			return Occurrence{}, false
		}
		if w.EndedAt.Before(end) {
			end = *w.EndedAt
		}
	}
	if !end.After(at) {
		return Occurrence{}, false
	}
	return Occurrence{Window: w, StartsAt: start.UTC(), EndsAt: end.UTC()}, true
}

// StateAt returns the state of the window at a time.
func (w Window) StateAt(at time.Time) State {
	o, ok := w.Next(at)
	switch {
	case !ok:
		return Ended
	case o.StartsAt.After(at):
		return Pending
	}
	return Active
}

// civilDays returns how many calendar days b is after a, each read in its
// own zone.
func civilDays(a, b time.Time) int {
	da := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	db := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(db.Sub(da) / config.Day)
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// Configured returns the windows of the files as the pipeline uses them.
// They were validated, so an error is a fault of the program.
func Configured(windows []config.MaintenanceWindow) ([]Window, error) {
	out := make([]Window, 0, len(windows))
	for _, cw := range windows {
		var matchers []silence.Matcher
		for _, name := range sortedKeys(cw.Match) {
			matchers = append(matchers, silence.Matcher{Label: name, Operator: silence.Equal, Value: cw.Match[name]})
		}
		for _, name := range sortedKeys(cw.MatchRE) {
			matchers = append(matchers, silence.Matcher{Label: name, Operator: silence.Matches, Value: cw.MatchRE[name]})
		}
		compiled, err := silence.Compile(matchers)
		if err != nil {
			return nil, fmt.Errorf("maintenance window %s: %w", cw.Name, err)
		}
		if cw.StartsAt == nil {
			return nil, fmt.Errorf("maintenance window %s has no start", cw.Name)
		}
		w := Window{
			Name: cw.Name, Matchers: compiled, StartsAt: time.Time(*cw.StartsAt).UTC(), EndsAt: cw.Ends().UTC(),
			Repeat: cw.Repeat, TimeZone: cw.TimeZone, Reason: cw.Reason,
		}
		if w.TimeZone == "" {
			w.TimeZone = "UTC"
		}
		if cw.RepeatUntil != nil {
			until := time.Time(*cw.RepeatUntil).UTC()
			w.RepeatUntil = &until
		}
		out = append(out, w)
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
