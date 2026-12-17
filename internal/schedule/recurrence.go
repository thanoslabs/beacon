package schedule

import "time"

// Recurrence is a moment that comes back every few days at the same time on
// the clock of a zone. It follows the arithmetic of handoffs: dates are
// counted and never hours, so a daylight saving change moves the moment and
// not the time on the clock.
type Recurrence struct {
	TimeZone string `json:"time_zone"`
	// Days is how many days apart the moments are.
	Days int `json:"days"`
	// Time is a time of day such as "09:00".
	Time string `json:"time"`
	// Day is a weekday such as "monday". It is set when Days is whole weeks.
	Day string `json:"day,omitempty"`
}

func (r Recurrence) compile() (rota, error) {
	return Definition{TimeZone: r.TimeZone, ShiftDays: r.Days, HandoffTime: r.Time, HandoffDay: r.Day}.compile(nil)
}

// First returns the first moment after now that fits, and the one that
// would have come before it.
func (r Recurrence) First(now time.Time) (previous, next time.Time, err error) {
	ro, err := r.compile()
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	next = ro.after(now)
	return ro.shift(next, -1), next, nil
}

// Following returns the moment after at, which is one of them.
func (r Recurrence) Following(at time.Time) (time.Time, error) {
	ro, err := r.compile()
	if err != nil {
		return time.Time{}, err
	}
	return ro.shift(at, 1), nil
}

// shift moves a moment by n periods of calendar days.
func (r rota) shift(at time.Time, n int) time.Time {
	y, m, d := at.In(r.loc).Date()
	return instant(r.loc, y, m, d+n*r.days, r.hour, r.minute)
}
