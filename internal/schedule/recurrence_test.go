package schedule_test

import (
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/schedule"
)

// TestRecurrence: a moment comes back on the same weekday at the same time on
// the clock, also across a clock change in either direction.
func TestRecurrence(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		name string
		r    schedule.Recurrence
		now  string
		want [3]string // previous, first, following
	}{
		{"weekly", schedule.Recurrence{TimeZone: "UTC", Days: 7, Time: "09:00", Day: "monday"}, "2026-12-17T10:00:00Z",
			[3]string{"2026-12-14T09:00:00Z", "2026-12-21T09:00:00Z", "2026-12-28T09:00:00Z"}},
		{"at the moment itself, the next one", schedule.Recurrence{TimeZone: "UTC", Days: 7, Time: "09:00", Day: "monday"}, "2026-12-21T09:00:00Z",
			[3]string{"2026-12-21T09:00:00Z", "2026-12-28T09:00:00Z", "2027-01-04T09:00:00Z"}},
		{"clocks go forward in the north", schedule.Recurrence{TimeZone: "Europe/London", Days: 7, Time: "09:00", Day: "monday"}, "2026-03-24T00:00:00Z",
			[3]string{"2026-03-23T09:00:00Z", "2026-03-30T08:00:00Z", "2026-04-06T08:00:00Z"}},
		{"clocks go back in the north", schedule.Recurrence{TimeZone: "Europe/London", Days: 1, Time: "09:00"}, "2026-10-24T09:00:00Z",
			[3]string{"2026-10-24T08:00:00Z", "2026-10-25T09:00:00Z", "2026-10-26T09:00:00Z"}},
		{"clocks go forward in the south", schedule.Recurrence{TimeZone: "Australia/Sydney", Days: 14, Time: "09:00", Day: "friday"}, "2026-09-26T00:00:00Z",
			[3]string{"2026-09-17T23:00:00Z", "2026-10-01T23:00:00Z", "2026-10-15T22:00:00Z"}},
		{"clocks go back in the south", schedule.Recurrence{TimeZone: "Australia/Sydney", Days: 1, Time: "09:00"}, "2026-04-04T00:00:00Z",
			[3]string{"2026-04-03T22:00:00Z", "2026-04-04T23:00:00Z", "2026-04-05T23:00:00Z"}},
		// In Nuuk the clocks skip from 23:00 to midnight on the last
		// Saturday of March, so 23:30 comes at 00:30 on Sunday.
		{"a moment that is skipped into the next day, weekly", schedule.Recurrence{TimeZone: "America/Nuuk", Days: 7, Time: "23:30", Day: "saturday"}, "2027-03-25T12:00:00Z",
			[3]string{"2027-03-21T01:30:00Z", "2027-03-28T01:30:00Z", "2027-04-04T00:30:00Z"}},
		{"a moment that is skipped into the next day, daily", schedule.Recurrence{TimeZone: "America/Nuuk", Days: 1, Time: "23:30"}, "2027-03-27T12:00:00Z",
			[3]string{"2027-03-27T01:30:00Z", "2027-03-28T01:30:00Z", "2027-03-29T00:30:00Z"}},
		{"between midnight and such a moment", schedule.Recurrence{TimeZone: "America/Nuuk", Days: 7, Time: "23:30", Day: "saturday"}, "2027-03-28T01:10:00Z",
			[3]string{"2027-03-21T01:30:00Z", "2027-03-28T01:30:00Z", "2027-04-04T00:30:00Z"}},
		{"after such a moment", schedule.Recurrence{TimeZone: "America/Nuuk", Days: 7, Time: "23:30", Day: "saturday"}, "2027-03-29T00:00:00Z",
			[3]string{"2027-03-28T01:30:00Z", "2027-04-04T00:30:00Z", "2027-04-11T00:30:00Z"}},
	} {
		previous, first, err := tc.r.First(at(tc.now))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		following, err := tc.r.Following(first)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for i, got := range []time.Time{previous, first, following} {
			if !got.Equal(at(tc.want[i])) {
				t.Errorf("%s: moment %d is %s, want %s", tc.name, i, got.UTC().Format(time.RFC3339), tc.want[i])
			}
		}
	}
}
