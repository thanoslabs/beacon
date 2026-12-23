package maintenance

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/silence"
)

// ErrNotFound means that no window created through the API has the
// identifier.
var ErrNotFound = errors.New("no such maintenance window")

// maxListed bounds how many stored windows List returns.
const maxListed = 1000

// Store keeps the windows created through the API in Postgres, and knows the
// windows of the active configuration.
type Store struct {
	db  *pgxpool.Pool
	now func() time.Time
	// configured are the windows of the active configuration.
	configured atomic.Pointer[[]Window]
	// onEnd is told, in the transaction that ends a window early.
	onEnd []func(ctx context.Context, q postgres.Execer, key string) error
}

// NewStore returns a store that uses db, and knows no window of the files
// until SetConfigured is called.
func NewStore(db *pgxpool.Pool) *Store {
	s := &Store{db: db, now: time.Now}
	s.configured.Store(&[]Window{})
	return s
}

// SetClock replaces the clock, so tests can move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Now returns the time of the store's clock.
func (s *Store) Now() time.Time { return s.now() }

// SetConfigured replaces the windows of the files. It is safe while the
// store is used.
func (s *Store) SetConfigured(windows []Window) {
	windows = slices.Clone(windows)
	if windows == nil {
		windows = []Window{}
	}
	s.configured.Store(&windows)
}

// OnEnd registers fn to be called with the key of a window that is ended
// early, inside the transaction that ends it: what fn writes through q
// commits or rolls back with the end, and an error keeps the window as it
// was. Call it before the store is used.
func (s *Store) OnEnd(fn func(ctx context.Context, q postgres.Execer, key string) error) {
	s.onEnd = append(s.onEnd, fn)
}

// New is a window that someone asks for.
type New struct {
	Matchers []silence.Matcher
	// StartsAt is when the first occurrence begins. Zero means now.
	StartsAt time.Time
	// EndsAt is when the first occurrence ends; or Duration, counted from
	// the start once a start in the past was taken as now, gives it.
	EndsAt   time.Time
	Duration time.Duration
	// Repeat is config.RepeatDaily, config.RepeatWeekly or empty.
	Repeat      string
	RepeatUntil *time.Time
	// TimeZone is an IANA name. Empty means UTC.
	TimeZone string
	Reason   string
}

// Error is something wrong with a window that someone asked for. Field
// names the part at fault, in the form of the request.
type Error = silence.Error

func invalid(field, format string, args ...any) *Error {
	return &Error{Field: field, Msg: fmt.Sprintf(format, args...)}
}

// check validates a request for a window and returns the window it makes.
// All checks are here, and not in the handler, so that no other way of
// creating a window can skip them.
func (s *Store) check(n New, now time.Time) (Window, error) {
	matchers, err := silence.Compile(n.Matchers)
	if err != nil {
		return Window{}, err
	}
	reason := strings.TrimSpace(n.Reason)
	switch {
	case reason == "":
		return Window{}, invalid("reason", "is required: say why the alerts are kept quiet")
	case utf8.RuneCountInString(reason) > config.MaxMaintenanceReasonLength || !utf8.ValidString(reason) || strings.ContainsRune(reason, 0):
		return Window{}, invalid("reason", "must be text of at most %d characters", config.MaxMaintenanceReasonLength)
	}
	tz := n.TimeZone
	if tz == "" {
		tz = "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil || tz == "Local" {
		return Window{}, invalid("time_zone", "must be an IANA time zone such as Europe/London")
	}
	period := config.RepeatPeriod(n.Repeat)
	if n.Repeat != "" && period == 0 {
		return Window{}, invalid("repeat", `must be "daily" or "weekly", or null for a window that happens once`)
	}
	starts := n.StartsAt
	if starts.IsZero() || (period == 0 && starts.Before(now)) {
		// A window that happens once cannot be made for the past. One that
		// repeats may have begun earlier: its first occurrence sets the time
		// of day of the others.
		starts = now
	}
	if n.Duration > 0 {
		n.EndsAt = starts.Add(n.Duration)
	}
	switch {
	case n.EndsAt.IsZero():
		return Window{}, invalid("ends_at", "is required: when the window ends, or give a duration")
	case !n.EndsAt.After(starts):
		return Window{}, invalid("ends_at", "must be after starts_at")
	case starts.Sub(now) > config.MaxMaintenanceLength:
		return Window{}, invalid("starts_at", "must be within a year from now")
	case period == 0 && !n.EndsAt.After(now):
		return Window{}, invalid("ends_at", "must be in the future")
	case period == 0 && n.EndsAt.Sub(starts) > config.MaxMaintenanceLength:
		return Window{}, invalid("ends_at", "a maintenance window may last at most a year")
	case period > 0 && n.EndsAt.Sub(starts) >= time.Duration(period)*config.Day:
		return Window{}, invalid("ends_at", "an occurrence of a window that repeats %s must be shorter than %s", n.Repeat, config.Duration(time.Duration(period)*config.Day))
	}
	w := Window{Matchers: matchers, StartsAt: starts.UTC(), EndsAt: n.EndsAt.UTC(), Repeat: n.Repeat, TimeZone: tz, Reason: reason, CreatedAt: now.UTC()}
	if n.RepeatUntil != nil {
		until := n.RepeatUntil.UTC()
		switch {
		case period == 0:
			return Window{}, invalid("repeat_until", "applies to a window that repeats")
		case until.Before(starts):
			return Window{}, invalid("repeat_until", "must not be before starts_at")
		}
		w.RepeatUntil = &until
	}
	if _, ok := w.Next(now); !ok {
		return Window{}, invalid("repeat_until", "the window would have no occurrence left")
	}
	return w, nil
}

// Create stores a window that by asks for and returns it. An *Error says
// what is wrong with the request.
func (s *Store) Create(ctx context.Context, n New, by access.Principal) (Window, error) {
	now := s.now()
	w, err := s.check(n, now)
	if err != nil {
		return Window{}, err
	}
	if by.UserID == "" && by.TokenID == "" {
		return Window{}, errors.New("a maintenance window needs an author")
	}
	stored, err := json.Marshal(w.Matchers)
	if err != nil {
		return Window{}, fmt.Errorf("encode matchers: %w", err)
	}
	if by.UserID != "" {
		w.CreatedBy = by.Email
	} else {
		w.CreatedByToken = by.Name
	}
	err = s.db.QueryRow(ctx, `
		INSERT INTO maintenance_windows (matchers, starts_at, ends_at, repeat, repeat_until, time_zone, reason, created_by, created_by_token, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id::text`,
		stored, w.StartsAt, w.EndsAt, nullable(w.Repeat), w.RepeatUntil, w.TimeZone, w.Reason,
		nullable(by.UserID), nullableIf(by.UserID == "", by.TokenID), now).Scan(&w.ID)
	if err != nil {
		return Window{}, fmt.Errorf("create maintenance window: %w", err)
	}
	return w, nil
}

const columns = `m.id::text, m.matchers, m.starts_at, m.ends_at, COALESCE(m.repeat, ''), m.repeat_until, m.time_zone, m.reason,
	COALESCE(u.email, ''), COALESCE(t.name, ''), m.created_at, m.ended_at`

const from = ` FROM maintenance_windows m LEFT JOIN users u ON u.id = m.created_by LEFT JOIN api_tokens t ON t.id = m.created_by_token `

func scan(row pgx.Row) (Window, error) {
	var (
		w   Window
		raw []byte
	)
	err := row.Scan(&w.ID, &raw, &w.StartsAt, &w.EndsAt, &w.Repeat, &w.RepeatUntil, &w.TimeZone, &w.Reason,
		&w.CreatedBy, &w.CreatedByToken, &w.CreatedAt, &w.EndedAt)
	if err != nil {
		return Window{}, err
	}
	if w.Matchers, err = silence.DecodeMatchers(raw); err != nil {
		return Window{}, fmt.Errorf("maintenance window %s: %w", w.ID, err)
	}
	w.StartsAt, w.EndsAt, w.CreatedAt = w.StartsAt.UTC(), w.EndsAt.UTC(), w.CreatedAt.UTC()
	w.RepeatUntil, w.EndedAt = utc(w.RepeatUntil), utc(w.EndedAt)
	return w, nil
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// Get returns a window created through the API, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Window, error) {
	w, err := scan(s.db.QueryRow(ctx, `SELECT `+columns+from+`WHERE m.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return Window{}, ErrNotFound
	}
	if err != nil {
		return Window{}, fmt.Errorf("read maintenance window: %w", err)
	}
	return w, nil
}

// List returns the windows of the files and those created through the API
// that are active or pending: the active ones first, then by when their
// next occurrence begins. With ended, it returns the windows that have ended
// as well, after the others and the most recently created first. At most
// 1000 stored windows are returned.
func (s *Store) List(ctx context.Context, ended bool) ([]Window, error) {
	return s.ListIn(ctx, s.db, ended)
}

// ListIn is List, reading through q, which may be a transaction.
func (s *Store) ListIn(ctx context.Context, q silence.Querier, ended bool) ([]Window, error) {
	now := s.now()
	rows, err := q.Query(ctx, `SELECT `+columns+from+`
		WHERE $2 OR `+mayApply+`
		ORDER BY m.created_at DESC, m.id LIMIT $3`, now, ended, maxListed)
	if err != nil {
		return nil, fmt.Errorf("list maintenance windows: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Window, error) { return scan(row) })
	if err != nil {
		return nil, fmt.Errorf("list maintenance windows: %w", err)
	}
	all := append(slices.Clone(*s.configured.Load()), stored...)
	type entry struct {
		w     Window
		next  Occurrence
		state State
	}
	entries := make([]entry, 0, len(all))
	for _, w := range all {
		next, _ := w.Next(now)
		e := entry{w: w, next: next, state: w.StateAt(now)}
		if e.state == Ended && !ended {
			continue
		}
		entries = append(entries, e)
	}
	rank := map[State]int{Active: 0, Pending: 1, Ended: 2}
	slices.SortStableFunc(entries, func(a, b entry) int {
		if c := cmp.Compare(rank[a.state], rank[b.state]); c != 0 {
			return c
		}
		if a.state == Ended {
			return 0
		}
		return a.next.StartsAt.Compare(b.next.StartsAt)
	})
	out := make([]Window, len(entries))
	for i, e := range entries {
		out[i] = e.w
	}
	return out, nil
}

// mayApply is the condition on a stored window, at the time $1, that it may
// have an occurrence in force or to come. The occurrences themselves are
// worked out by Next.
const mayApply = `(m.ended_at IS NULL OR m.ended_at > $1) AND (
	(m.repeat IS NULL AND m.ends_at > $1) OR
	(m.repeat IS NOT NULL AND (m.repeat_until IS NULL OR m.repeat_until + (m.ends_at - m.starts_at) > $1)))`

// Active returns the occurrences in force at a time, of the windows of the
// files and of those created through the API, read through q, which may be
// a transaction. The one that ends first is at the top.
func (s *Store) Active(ctx context.Context, q silence.Querier, at time.Time) ([]Occurrence, error) {
	rows, err := q.Query(ctx, `SELECT `+columns+from+`WHERE m.starts_at <= $1 AND `+mayApply, at)
	if err != nil {
		return nil, fmt.Errorf("read active maintenance windows: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Window, error) { return scan(row) })
	if err != nil {
		return nil, fmt.Errorf("read active maintenance windows: %w", err)
	}
	var out []Occurrence
	for _, w := range append(slices.Clone(*s.configured.Load()), stored...) {
		if o, ok := w.Next(at); ok && !o.StartsAt.After(at) {
			out = append(out, o)
		}
	}
	slices.SortStableFunc(out, func(a, b Occurrence) int {
		if c := a.EndsAt.Compare(b.EndsAt); c != 0 {
			return c
		}
		return strings.Compare(a.Window.Key(), b.Window.Key())
	})
	return out, nil
}

// End ends a window created through the API now, with every occurrence it
// had to come, and returns it as it is afterwards. Ending a window that has
// ended already changes nothing and is not an error. It returns ErrNotFound
// when no window created through the API has the identifier.
func (s *Store) End(ctx context.Context, id string) (Window, error) {
	now := s.now()
	var out Window
	err := postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		out, err = scan(tx.QueryRow(ctx, `
			WITH m AS (
				UPDATE maintenance_windows SET ended_at = LEAST(COALESCE(ended_at, $2), $2)
				WHERE id = $1 RETURNING *)
			SELECT `+columns+` FROM m LEFT JOIN users u ON u.id = m.created_by LEFT JOIN api_tokens t ON t.id = m.created_by_token`, id, now))
		if err != nil {
			return err
		}
		for _, fn := range s.onEnd {
			if err := fn(ctx, tx, out.Key()); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) || notUUID(err) {
		return Window{}, ErrNotFound
	}
	if err != nil {
		return Window{}, fmt.Errorf("end maintenance window: %w", err)
	}
	return out, nil
}

// notUUID reports whether Postgres refused an identifier that is not a UUID.
func notUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22P02"
}

func nullable(s string) *string { return nullableIf(true, s) }

func nullableIf(cond bool, s string) *string {
	if !cond || s == "" {
		return nil
	}
	return &s
}

// Find returns, for each set of labels, the window in force now that matches
// them, the one that ends first, or nil. It is what the alerts API shows.
func (s *Store) Find(ctx context.Context, labels []map[string]string) ([]*api.MaintenanceRef, error) {
	active, err := s.Active(ctx, s.db, s.now())
	if err != nil {
		return nil, err
	}
	out := make([]*api.MaintenanceRef, len(labels))
	for i, l := range labels {
		for _, o := range active {
			if o.Window.Matches(l) {
				out[i] = &api.MaintenanceRef{ID: optional(o.Window.ID), Name: optional(o.Window.Name), Reason: o.Window.Reason, EndsAt: o.EndsAt}
				break
			}
		}
	}
	return out, nil
}

// Wake tells everything registered with OnEnd that the windows whose keys
// begin with prefix may have changed, in one transaction. The provisioner
// calls it for the windows of the files when it applies a configuration.
func (s *Store) Wake(ctx context.Context, prefix string) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		for _, fn := range s.onEnd {
			if err := fn(ctx, tx, prefix); err != nil {
				return err
			}
		}
		return nil
	})
}
