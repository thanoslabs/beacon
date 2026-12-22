package config

import (
	"strings"
	"time"
	"unicode/utf8"
)

// MaintenanceWindow is a planned quiet period: while it lasts, the alerts
// that it matches are received and shown, and page nobody. It may repeat
// every day or every week. docs/maintenance-windows.md describes it.
type MaintenanceWindow struct {
	Name string `yaml:"name" json:"name"`
	// Reason says why, for whoever sees an alert that the window keeps
	// quiet.
	Reason string `yaml:"reason" json:"reason"`
	// Match maps a label to the exact value it must have, and MatchRE to a
	// regular expression, anchored at both ends, as in a routing rule. An
	// alert must satisfy all of them.
	Match   map[string]string `yaml:"match" json:"match,omitempty"`
	MatchRE map[string]string `yaml:"match_re" json:"match_re,omitempty"`
	// StartsAt is when the first occurrence begins. It ends at EndsAt, or
	// Duration later: exactly one of them is set.
	StartsAt *Timestamp `yaml:"starts_at" json:"starts_at"`
	EndsAt   *Timestamp `yaml:"ends_at" json:"ends_at,omitempty"`
	Duration Duration   `yaml:"duration" json:"duration,omitempty"`
	// Repeat is daily or weekly, or empty for a window that happens once.
	// Each occurrence begins at the time of day of the first in TimeZone,
	// and ends at the time of day the first ended.
	Repeat string `yaml:"repeat" json:"repeat,omitempty"`
	// RepeatUntil, when set, is the last time at which an occurrence may
	// begin.
	RepeatUntil *Timestamp `yaml:"repeat_until" json:"repeat_until,omitempty"`
	// TimeZone is an IANA name. Empty means UTC.
	TimeZone string `yaml:"time_zone" json:"time_zone,omitempty"`

	Origin Origin `yaml:"-" json:"-"`
}

// The values of a maintenance window's repeat.
const (
	RepeatDaily  = "daily"
	RepeatWeekly = "weekly"
)

// RepeatPeriod returns how many days apart the occurrences of a window that
// repeats this way begin, or zero for one that does not.
func RepeatPeriod(repeat string) int {
	switch repeat {
	case RepeatDaily:
		return 1
	case RepeatWeekly:
		return 7
	}
	return 0
}

// The bounds of a maintenance window, from the files or from the API.
const (
	// MaxMaintenanceReasonLength bounds the reason, in characters.
	MaxMaintenanceReasonLength = 1000
	// MaxMaintenanceLength bounds an occurrence of a window that does not
	// repeat. A window that never ends is a problem nobody will see.
	MaxMaintenanceLength = 366 * Day
)

// Ends returns when the first occurrence ends: EndsAt, or StartsAt and
// Duration.
func (w MaintenanceWindow) Ends() time.Time {
	if w.EndsAt != nil {
		return time.Time(*w.EndsAt)
	}
	if w.StartsAt == nil {
		return time.Time{}
	}
	return time.Time(*w.StartsAt).Add(time.Duration(w.Duration))
}

// validate checks a window of the files.
func (w MaintenanceWindow) validate(o object) {
	reason := strings.TrimSpace(w.Reason)
	switch {
	case reason == "":
		o.errorf("reason", "is required: say why the alerts are kept quiet")
	case utf8.RuneCountInString(reason) > MaxMaintenanceReasonLength:
		o.errorf("reason", "must be at most %d characters", MaxMaintenanceReasonLength)
	}

	if len(w.Match) == 0 && len(w.MatchRE) == 0 {
		o.errorf("match", "a maintenance window needs match, match_re or both")
	}
	// As for a silence: a window must not match an alert that has none of
	// the labels it names, or it covers most alerts by accident.
	selective := false
	for name, value := range w.Match {
		if !labelNameRE.MatchString(name) {
			o.errorf("match", "%q is not a label name", name)
		}
		if len(value) > MaxMatcherLength {
			o.errorf("match."+name, "is longer than %d characters", MaxMatcherLength)
		}
		if _, both := w.MatchRE[name]; both {
			o.errorf("match."+name, "the label is in match and in match_re; use one of them")
		}
		selective = selective || value != ""
	}
	for name, expr := range w.MatchRE {
		if !labelNameRE.MatchString(name) {
			o.errorf("match_re", "%q is not a label name", name)
		}
		re, err := CompileMatcher(expr)
		if err != nil {
			o.errorf("match_re."+name, "%s", err)
			continue
		}
		selective = selective || !re.MatchString("")
	}
	if !selective && (len(w.Match) > 0 || len(w.MatchRE) > 0) {
		o.errorf("match", "at least one matcher must not match an empty value; otherwise the window covers alerts that lack every label it names")
	}

	period := RepeatPeriod(w.Repeat)
	if w.Repeat != "" && period == 0 {
		o.errorf("repeat", "%q is not daily or weekly; leave it out for a window that happens once", w.Repeat)
	}
	if w.TimeZone != "" {
		if _, err := time.LoadLocation(w.TimeZone); err != nil || w.TimeZone == "Local" {
			o.errorf("time_zone", "%q is not an IANA time zone such as Europe/London", w.TimeZone)
		}
	}

	if w.StartsAt == nil {
		o.errorf("starts_at", "is required: when the window begins, in RFC 3339 form such as 2026-01-06T02:00:00Z")
		return
	}
	start := time.Time(*w.StartsAt)
	switch {
	case w.EndsAt != nil && w.Duration != 0:
		o.errorf("duration", "give ends_at or duration, not both")
		return
	case w.EndsAt == nil && w.Duration == 0:
		o.errorf("ends_at", "is required: when the window ends, or give a duration")
		return
	case w.EndsAt != nil && !time.Time(*w.EndsAt).After(start):
		o.errorf("ends_at", "must be after starts_at")
		return
	case w.EndsAt == nil && w.Duration < 0:
		o.errorf("duration", "must be longer than zero")
		return
	}
	length := w.Ends().Sub(start)
	field := "ends_at"
	if w.EndsAt == nil {
		field = "duration"
	}
	switch {
	case period == 0 && length > MaxMaintenanceLength:
		o.errorf(field, "a maintenance window may last at most a year")
	case period > 0 && length >= time.Duration(period)*Day:
		o.errorf(field, "an occurrence of a window that repeats %s must be shorter than %s", w.Repeat, Duration(time.Duration(period)*Day))
	}
	if w.RepeatUntil != nil {
		switch {
		case period == 0:
			o.errorf("repeat_until", "applies to a window that repeats")
		case time.Time(*w.RepeatUntil).Before(start):
			o.errorf("repeat_until", "must not be before starts_at")
		}
	}
}
