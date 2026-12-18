// Package calendar lets people subscribe to on-call shifts in the calendar
// they already use. A feed is an iCalendar file at an address that cannot be
// guessed; the shifts in it are those of package schedule. See
// docs/calendar-feeds.md.
package calendar

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/logging"
	"github.com/thanoslabs/beacon/internal/schedule"
)

// Feed is a calendar feed of a person.
type Feed struct {
	Token string
	// UserID and Person are its owner, and Person what they are called.
	UserID string
	Person string
	// ScheduleID and Schedule are the schedule it shows. Both are empty for
	// the shifts of its owner on every schedule.
	ScheduleID string
	Schedule   string
	CreatedAt  time.Time
}

var (
	// ErrNoFeed means that no feed has the token.
	ErrNoFeed = errors.New("no such calendar feed")
	// ErrNoSchedule means that the configuration has no schedule with the
	// name.
	ErrNoSchedule = errors.New("no such schedule")
	// ErrNotAPerson means that the user is an account and not somebody who
	// signed in through the identity provider.
	ErrNotAPerson = errors.New("not a person")
)

// Store keeps the calendar feeds in Postgres.
type Store struct {
	db  *pgxpool.Pool
	now func() time.Time
}

// NewStore returns a store that uses db.
func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db, now: time.Now} }

// SetClock replaces the clock, so tests can move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// newToken returns 256 random bits behind the prefix by which the log knows
// to leave them out.
func newToken() string {
	b := make([]byte, 32)
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(b)
	return logging.PathSecretPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// tokenRE matches what newToken makes. Nothing else is looked up.
var tokenRE = regexp.MustCompile(`^` + logging.PathSecretPrefix + `[A-Za-z0-9_-]{43}$`)

// Issue gives a person a feed with a new token: of the schedule with a name,
// or with no name of their own shifts. The token that the feed had before
// stops working.
//
// A schedule that has left the configuration gets no new feed, but a feed
// that the person already has of it can still get a new token: it goes on
// showing the record, and all of the schedule again if that returns, so its
// owner must be able to stop an address that got out.
func (s *Store) Issue(ctx context.Context, userID, scheduleName string) (Feed, error) {
	f := Feed{Token: newToken(), UserID: userID, Schedule: scheduleName, CreatedAt: s.now().UTC()}
	var person bool
	err := s.db.QueryRow(ctx, `SELECT oidc_subject IS NOT NULL AND disabled_at IS NULL FROM users WHERE id = $1`, userID).Scan(&person)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Feed{}, fmt.Errorf("read user: %w", err)
	}
	if !person {
		return Feed{}, ErrNotAPerson
	}
	var scheduleID *string
	if scheduleName != "" {
		err := s.db.QueryRow(ctx, `SELECT id::text FROM schedules s WHERE name = $1
			AND (removed_at IS NULL OR EXISTS (SELECT 1 FROM calendar_feeds f WHERE f.schedule_id = s.id AND f.user_id = $2))`, scheduleName, userID).Scan(&scheduleID)
		if errors.Is(err, pgx.ErrNoRows) {
			return Feed{}, ErrNoSchedule
		}
		if err != nil {
			return Feed{}, fmt.Errorf("read schedule: %w", err)
		}
		f.ScheduleID = *scheduleID
	}
	_, err = s.db.Exec(ctx, `
		INSERT INTO calendar_feeds (token, user_id, schedule_id, created_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, (COALESCE(schedule_id::text, ''))) DO UPDATE SET token = EXCLUDED.token, created_at = EXCLUDED.created_at`,
		f.Token, userID, scheduleID, f.CreatedAt)
	if err != nil {
		return Feed{}, fmt.Errorf("store calendar feed: %w", err)
	}
	return f, nil
}

const feedColumns = `f.token, f.user_id::text, u.display_name, u.email, COALESCE(f.schedule_id::text, ''), COALESCE(s.name, ''), f.created_at`

const feedTables = `calendar_feeds f JOIN users u ON u.id = f.user_id LEFT JOIN schedules s ON s.id = f.schedule_id`

func scanFeed(row pgx.Row) (Feed, error) {
	var (
		f           Feed
		name, email string
	)
	err := row.Scan(&f.Token, &f.UserID, &name, &email, &f.ScheduleID, &f.Schedule, &f.CreatedAt)
	f.Person = schedule.PublicName(name, email)
	f.CreatedAt = f.CreatedAt.UTC()
	return f, err
}

// Feeds lists the feeds of a person: that of their own shifts first, and
// then those of schedules, by name.
func (s *Store) Feeds(ctx context.Context, userID string) ([]Feed, error) {
	rows, err := s.db.Query(ctx, `SELECT `+feedColumns+` FROM `+feedTables+` WHERE f.user_id = $1 ORDER BY s.name NULLS FIRST, f.created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("list calendar feeds: %w", err)
	}
	feeds, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Feed, error) { return scanFeed(r) })
	if err != nil {
		return nil, fmt.Errorf("list calendar feeds: %w", err)
	}
	return feeds, nil
}

// Find returns the feed with a token, or ErrNoFeed. The feeds of a user who
// was disabled are gone with them.
func (s *Store) Find(ctx context.Context, token string) (Feed, error) {
	f, err := scanFeed(s.db.QueryRow(ctx, `SELECT `+feedColumns+` FROM `+feedTables+` WHERE f.token = $1 AND u.disabled_at IS NULL`, token))
	if errors.Is(err, pgx.ErrNoRows) {
		return Feed{}, ErrNoFeed
	}
	if err != nil {
		return Feed{}, fmt.Errorf("read calendar feed: %w", err)
	}
	return f, nil
}
