package schedule

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// CalendarShift is a shift as a calendar shows it.
type CalendarShift struct {
	TimelineShift
	// ID stays the same while the shift changes: when someone else takes
	// it, when it begins or ends at another time of the day, when it goes
	// from the plan to the record. Two shifts never share one.
	ID string
	// Schedule is the name of the schedule.
	Schedule string
	// Name is what the person is called; see PublicName.
	Name string
}

// address matches a name that holds an email address.
var address = regexp.MustCompile(`\S@\S`)

// PublicName is what a person is called where no sign-in is asked for. It
// never holds an email address. Not every identity provider sends a name, and
// some send the address as one; the part of the address before the @ then
// still tells people apart.
func PublicName(displayName, email string) string {
	if name := strings.TrimSpace(displayName); name != "" && !address.MatchString(name) {
		return name
	}
	local, _, _ := strings.Cut(email, "@")
	return local
}

// sameDay is longer than any day on a clock. Two shifts that begin on one
// day are less than this apart.
const sameDay = 48 * time.Hour

// identify gives each rotation shift its identifier: the schedule, the day
// on which the shift begins on the schedule's clock, and, for the rare day
// on which several begin, which of them it is. The day is what stays when
// the plan becomes a record, when the person changes and when the handoff
// moves to another hour. The identifier of the row would not do: a shift
// that is planned has none.
//
// shifts are in the order of time, and have every shift of the days that
// matter.
func identify(scheduleID string, loc *time.Location, shifts []TimelineShift) {
	count := map[string]int{}
	for i := range shifts {
		id := scheduleID + "-" + shifts[i].StartsAt.In(loc).Format("20060102")
		count[id]++
		if n := count[id]; n > 1 {
			id += "." + strconv.Itoa(n)
		}
		shifts[i].id = id
	}
}

// numberPieces tells the pieces apart into which overrides cut a shift. The
// first piece has the identifier of the shift, so that an override in the
// middle of one shortens it and adds a second.
func numberPieces(pieces []TimelineShift) {
	count := map[string]int{}
	for i := range pieces {
		id := pieces[i].id
		count[id]++
		if n := count[id]; n > 1 {
			pieces[i].id += "-" + strconv.Itoa(n)
		}
	}
}

// overrideSpan returns the time that the overrides which reach into a
// period cover, together with the period itself.
func overrideSpan(ctx context.Context, q querier, scheduleID string, from, to time.Time) (lo, hi time.Time, err error) {
	err = q.QueryRow(ctx, `
		SELECT LEAST($2, min(starts_at)), GREATEST($3, max(COALESCE(cancelled_at, ends_at)))
		FROM schedule_overrides WHERE schedule_id = $1 AND starts_at < $3 AND COALESCE(cancelled_at, ends_at) > GREATEST($2, starts_at)`,
		scheduleID, from, to).Scan(&lo, &hi)
	if err != nil {
		return lo, hi, fmt.Errorf("read the period of the overrides: %w", err)
	}
	return lo, hi, nil
}

// scheduleZone returns the time zone that the files give a schedule.
func scheduleZone(ctx context.Context, q querier, scheduleID string) (*time.Location, error) {
	var zone string
	if err := q.QueryRow(ctx, `SELECT COALESCE(spec->>'time_zone', '') FROM schedules WHERE id = $1`, scheduleID).Scan(&zone); err != nil {
		return nil, fmt.Errorf("read the time zone of the schedule: %w", err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("the time zone of the schedule: %w", err)
	}
	return loc, nil
}

// ScheduleCalendar returns who was and will be on call for a schedule
// between from and to, as Timeline does. A schedule that has left the
// configuration has its record and nothing ahead.
func (s *Store) ScheduleCalendar(ctx context.Context, scheduleID string, from, to time.Time) ([]CalendarShift, error) {
	return s.calendar(ctx, from, to, "", `s.id = $1`, scheduleID)
}

// PersonCalendar returns when a user was and will be on call between from
// and to, on every schedule.
func (s *Store) PersonCalendar(ctx context.Context, userID string, from, to time.Time) ([]CalendarShift, error) {
	return s.calendar(ctx, from, to, userID, `
		EXISTS (SELECT 1 FROM schedule_positions p WHERE p.schedule_id = s.id)
		OR EXISTS (SELECT 1 FROM shifts f WHERE f.schedule_id = s.id AND f.user_id = $1 AND f.starts_at < $2 AND f.ends_at > $3)`,
		userID, to, from)
}

// calendar reads the shifts of the schedules that where selects, of one
// user or, when userID is empty, of everyone.
func (s *Store) calendar(ctx context.Context, from, to time.Time, userID, where string, args ...any) ([]CalendarShift, error) {
	var out []CalendarShift
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		out = nil
		var only string
		if userID != "" {
			err := tx.QueryRow(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&only)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("read user: %w", err)
			}
		}
		rows, err := tx.Query(ctx, `SELECT s.id::text, s.name FROM schedules s WHERE `+where+` ORDER BY s.name, s.id`, args...)
		if err != nil {
			return fmt.Errorf("read schedules: %w", err)
		}
		type row struct{ id, name string }
		schedules, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			return x, r.Scan(&x.id, &x.name)
		})
		if err != nil {
			return fmt.Errorf("read schedules: %w", err)
		}
		emails := map[string]bool{}
		for _, sched := range schedules {
			shifts, err := s.timeline(ctx, tx, sched.id, from, to)
			if err != nil {
				return fmt.Errorf("schedule %q: %w", sched.name, err)
			}
			for _, shift := range shifts {
				if userID == "" || shift.User == only {
					out = append(out, CalendarShift{TimelineShift: shift, ID: shift.id, Schedule: sched.name})
					emails[shift.User] = true
				}
			}
		}
		names, err := publicNames(ctx, tx, emails)
		if err != nil {
			return err
		}
		for i := range out {
			out[i].Name = names[out[i].User]
		}
		return nil
	})
	return out, err
}

// publicNames maps addresses to what their users are called.
func publicNames(ctx context.Context, q querier, emails map[string]bool) (map[string]string, error) {
	list := make([]string, 0, len(emails))
	for email := range emails {
		list = append(list, email)
	}
	rows, err := q.Query(ctx, `SELECT email, display_name FROM users WHERE email = ANY($1)`, list)
	if err != nil {
		return nil, fmt.Errorf("read users: %w", err)
	}
	out := map[string]string{}
	var email, name string
	if _, err := pgx.ForEachRow(rows, []any{&email, &name}, func() error {
		out[email] = PublicName(name, email)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read users: %w", err)
	}
	return out, nil
}
