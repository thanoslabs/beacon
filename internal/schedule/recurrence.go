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
	// From two days before: a moment that the clocks skip comes late, and can
	// then lie on the day after its own, or two after where a zone skipped a
	// whole day.
	y, m, d := now.In(ro.loc).Date()
	for day := d - 2; ; day++ {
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
// the moment was meant for (handoffDate, the rule of rotations), and always
// to another moment. The day meant can be before the one the moment lies on
// when the clocks skipped it close to midnight: 23:30 on a Saturday can come
// at 00:30 on Sunday, and the next one is on a Saturday again. Where a zone
// skipped a whole day, two days can share a moment, and the period that
// lands on it is passed over.
func (r rota) shift(at time.Time, n int) time.Time {
	y, m, d, ok := r.handoffDate(at)
	if !ok {
		y, m, d = at.In(r.loc).Date()
	}
	step := r.days
	if n < 0 {
		step, n = -step, -n
	}
	moment := at
	for day := d + step; n > 0; day += step {
		if h, ok := r.on(y, m, day); ok && (step > 0 && h.After(moment) || step < 0 && h.Before(moment)) {
			moment = h
			n--
		}
	}
	return moment
}
