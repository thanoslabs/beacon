// Package heartbeat remembers when each heartbeat source last checked in and
// notices when one stops. It owns the heartbeats table. What a miss and a
// recovery do to alerts is the caller's, inside the transaction that changes
// the row. docs/heartbeats.md describes the rules.
package heartbeat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
)

// DefaultPollInterval is how often a process looks for heartbeats that have
// been missed.
const DefaultPollInterval = time.Second

// retryAfter is how long a miss that could not be handled waits before it is
// tried again, so that it does not hold up the others.
const retryAfter = 30 * time.Second

// Heartbeat is a heartbeat source of the active configuration.
type Heartbeat struct {
	// SourceID is the row of the source.
	SourceID string
	// Interval is how often a check-in is expected, and Grace how much later
	// than that it may come.
	Interval time.Duration
	Grace    time.Duration
}

func (h Heartbeat) window() time.Duration { return h.Interval + h.Grace }

// Miss is a heartbeat that did not check in in time.
type Miss struct {
	SourceID    string
	LastCheckIn time.Time
	// DueAt is when the next check-in was due, and Interval and Grace what
	// it was judged by: those of the configuration applied last.
	DueAt    time.Time
	Interval time.Duration
	Grace    time.Duration
}

// Recovery is the check-in that ends a miss.
type Recovery struct {
	// AlertID is the alert the miss opened, and GroupID its group. Someone
	// may have resolved it by hand already.
	AlertID string
	GroupID string
	// LastCheckIn is the check-in before this one, and CheckedInAt this one.
	LastCheckIn time.Time
	CheckedInAt time.Time
}

// Store keeps the state of heartbeats in Postgres.
type Store struct {
	db  *pgxpool.Pool
	now func() time.Time
	// started is when this process began to watch. Until a heartbeat has
	// had its interval and grace since then, this process does not judge it
	// missed: its sender may have tried to check in while Beacon was down.
	started time.Time
}

// NewStore returns a store that uses db, and takes now as the start of the
// process.
func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db, now: time.Now, started: time.Now()} }

// SetClock replaces the clock, so tests can move time. The process is then
// taken to have watched for ever, until SetStarted says otherwise.
func (s *Store) SetClock(now func() time.Time) { s.now, s.started = now, time.Time{} }

// SetStarted says when the process started, so tests can model a restart.
func (s *Store) SetStarted(at time.Time) { s.started = at }

// Apply makes the timers follow the configuration. A heartbeat that is
// waiting for its next check-in is measured by its new interval and grace,
// which are stored with it, so that every replica measures the check-ins
// that follow by them whatever files it runs. A source that is no longer a
// heartbeat is forgotten: if it returns, it waits for its first check-in
// like a new one.
//
// One that is missed at the moment keeps its row, because its alert is still
// open. If the source returns, its next check-in ends that miss. Without the
// row the alert would stay open, and the next miss would refresh it and page
// nobody.
func (s *Store) Apply(ctx context.Context, heartbeats []Heartbeat) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		// Never nil: pgx sends a nil slice as NULL, which matches nothing.
		ids := make([]string, 0, len(heartbeats))
		for _, h := range heartbeats {
			ids = append(ids, h.SourceID)
			_, err := tx.Exec(ctx, `UPDATE heartbeats SET check_in_interval = $2::interval, grace = $3::interval,
				due_at = CASE WHEN due_at IS NULL THEN NULL ELSE last_check_in_at + $2::interval + $3::interval END
				WHERE source_id = $1`, h.SourceID, h.Interval, h.Grace)
			if err != nil {
				return fmt.Errorf("set the timer of a heartbeat: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM heartbeats WHERE NOT (source_id = ANY($1::uuid[])) AND missed_alert_id IS NULL`, ids); err != nil {
			return fmt.Errorf("forget removed heartbeats: %w", err)
		}
		return nil
	})
}

// CheckIn records that h checked in now and starts its timer again. The
// timer is measured by the interval and grace stored with the heartbeat,
// which are those of the configuration applied last; h's own are used only
// for the first check-in. When the heartbeat had been missed, recovered is
// called in the same transaction.
func (s *Store) CheckIn(ctx context.Context, h Heartbeat, recovered func(ctx context.Context, tx pgx.Tx, r Recovery) error) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now()
		// The first check-in creates the row. Two at once take turns here.
		made, err := tx.Exec(ctx, `INSERT INTO heartbeats (source_id, last_check_in_at, due_at, check_in_interval, grace) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (source_id) DO NOTHING`, h.SourceID, now, now.Add(h.window()), h.Interval, h.Grace)
		if err != nil {
			return fmt.Errorf("record the first check-in: %w", err)
		}
		if made.RowsAffected() == 1 {
			return nil
		}
		// Locked from its own table alone, so that what a worker did while
		// this waited is seen.
		r := Recovery{CheckedInAt: now}
		var alertID *string
		err = tx.QueryRow(ctx, `SELECT last_check_in_at, missed_alert_id::text FROM heartbeats WHERE source_id = $1 FOR UPDATE`, h.SourceID).
			Scan(&r.LastCheckIn, &alertID)
		if err != nil {
			return fmt.Errorf("read heartbeat: %w", err)
		}
		_, err = tx.Exec(ctx, `UPDATE heartbeats SET last_check_in_at = $2, missed_alert_id = NULL,
			check_in_interval = COALESCE(check_in_interval, $3::interval), grace = COALESCE(grace, $4::interval),
			due_at = $2::timestamptz + COALESCE(check_in_interval, $3::interval) + COALESCE(grace, $4::interval)
			WHERE source_id = $1`, h.SourceID, now, h.Interval, h.Grace)
		if err != nil {
			return fmt.Errorf("record check-in: %w", err)
		}
		if alertID == nil {
			return nil
		}
		r.AlertID = *alertID
		if err := tx.QueryRow(ctx, `SELECT group_id::text FROM alerts WHERE id = $1`, r.AlertID).Scan(&r.GroupID); err != nil {
			return fmt.Errorf("read the alert of a missed heartbeat: %w", err)
		}
		return recovered(ctx, tx, r)
	})
}

// MissDue deals with every one of the heartbeats whose time has run out, and
// reports how many there were. For each, missed is called in the transaction
// that holds the row and stops its timer, and returns the alert it opened.
// So a miss opens one alert however many replicas call this at the same
// time, and a process that dies in the middle leaves it due.
//
// Only the sources in heartbeats are looked at: a replica that has not
// loaded a new source yet leaves it to the others. Nor is a heartbeat that
// the provisioned rows no longer have, as when a replica with older files
// took a check-in for a source that the configuration applied last has
// removed. Nor does a process judge
// a heartbeat before it has had its interval and grace since the process
// started: a replica that has watched longer will, and when every replica
// has just started, as after an outage, the sender gets a full interval and
// grace to check in. worker is told what became of each.
func (s *Store) MissDue(ctx context.Context, heartbeats []Heartbeat, worker *progress.Worker, missed func(ctx context.Context, tx pgx.Tx, m Miss) (alertID string, err error)) (n int, err error) {
	if len(heartbeats) == 0 {
		worker.Report(false, nil)
		return 0, nil
	}
	ids := make([]string, 0, len(heartbeats))
	for _, h := range heartbeats {
		ids = append(ids, h.SourceID)
	}
	var failures []error
	for ctx.Err() == nil {
		found, err := s.missOne(ctx, ids, missed)
		worker.Report(found, err)
		if !found {
			// Nothing is due, or the database cannot say.
			return n, errors.Join(append(failures, err)...)
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		n++
	}
	return n, ctx.Err()
}

func (s *Store) missOne(ctx context.Context, ids []string, missed func(ctx context.Context, tx pgx.Tx, m Miss) (string, error)) (found bool, err error) {
	var m Miss
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		var interval, grace int64
		now := s.now()
		err := tx.QueryRow(ctx, `SELECT source_id::text, last_check_in_at, due_at,
				(EXTRACT(EPOCH FROM COALESCE(check_in_interval, '0')) * 1000000)::bigint,
				(EXTRACT(EPOCH FROM COALESCE(grace, '0')) * 1000000)::bigint
			FROM heartbeats
			WHERE due_at <= $1 AND source_id = ANY($2::uuid[])
				AND $3::timestamptz + COALESCE(check_in_interval, '0') + COALESCE(grace, '0') <= $1
				AND EXISTS (SELECT 1 FROM sources s WHERE s.id = source_id AND s.removed_at IS NULL AND s.spec->>'type' = 'heartbeat')
			ORDER BY due_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now, ids, s.started).Scan(&m.SourceID, &m.LastCheckIn, &m.DueAt, &interval, &grace)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read missed heartbeat: %w", err)
		}
		found = true
		m.Interval, m.Grace = time.Duration(interval)*time.Microsecond, time.Duration(grace)*time.Microsecond
		alertID, err := missed(ctx, tx, m)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE heartbeats SET due_at = NULL, missed_alert_id = $2 WHERE source_id = $1`, m.SourceID, alertID)
		return err
	})
	if found && err != nil {
		// It is put back so that the others get their turn. If that fails
		// too, the database is gone and this pass ends. Only a timer that is
		// still due is moved: a check-in that waited for the row has
		// started one of its own.
		_, putBack := s.db.Exec(context.WithoutCancel(ctx), `UPDATE heartbeats SET due_at = $2 WHERE source_id = $1 AND due_at <= $3`,
			m.SourceID, s.now().Add(retryAfter), s.now())
		if putBack != nil {
			return false, errors.Join(err, putBack)
		}
	}
	return found, err
}
