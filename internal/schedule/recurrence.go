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
	// From the day before: a moment that the clocks skip comes late, and can
	// then lie on the day after its own.
	y, m, d := now.In(ro.loc).Date()
	for day := d - 1; ; day++ {
		if at, ok := ro.on(y, m, day); ok && at.After(now) {
			return ro.shift(at, -1), at, nil
		}
	}
}

// Following returns the moment after at. When at is not one of them, as after
// a change of the recurrence, that is the first one after it.
func (r Recurrence) Following(at time.Time) (time.Time, error) {
	ro, err := r.compile()
	if err != nil {
		return time.Time{}, err
	}
	_, next, err := r.First(at.Add(-time.Microsecond))
	if err != nil {
		return time.Time{}, err
	}
	if next.Equal(at) {
		return ro.shift(at, 1), nil
	}
	// Nothing lies between the two.
	return next, nil
}

// shift moves a moment by n periods of calendar days, counted from the day
// the moment was meant for. That is the day before the one it lies on when
// the clocks skipped it close to midnight: 23:30 on a Saturday can come at
// 00:30 on Sunday, and the next one is on a Saturday again.
func (r rota) shift(at time.Time, n int) time.Time {
	y, m, d := at.In(r.loc).Date()
	if meant, ok := r.on(y, m, d-1); ok && meant.Equal(at) {
		d--
	}
	return instant(r.loc, y, m, d+n*r.days, r.hour, r.minute)
}
