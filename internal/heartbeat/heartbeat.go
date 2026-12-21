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

// WatchLapse is how long Beacon may go without looking for missed
// heartbeats, by Postgres's clock, before it takes itself to have been down.
// A look after such a lapse gives every heartbeat whose check-in was
// expected by then its interval and grace again, because its sender may
// have tried while nobody was there to take it. Replicas look once a second,
// and every watchEvery during a long pass, so while one of several is
// running, a restart of another lapses nothing.
const WatchLapse = 15 * time.Second

// watchEvery is how often a pass that takes long records that it is still
// looking.
const watchEvery = WatchLapse / 3

// ErrNotWatched is returned by CheckIn for a source that the configuration
// applied last does not have as a heartbeat. A replica that runs older
// files took the check-in; nothing is recorded.
var ErrNotWatched = errors.New("the configuration applied last has no such heartbeat")

// Heartbeat is a heartbeat source of the active configuration.
type Heartbeat struct {
	// SourceID is the row of the source.
	SourceID string
	// Interval is how often a check-in is expected, and Grace how much later
	// than that it may come.
	Interval time.Duration
	Grace    time.Duration
}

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
	db     *pgxpool.Pool
	now    func() time.Time
	lapsed func()
}

// NewStore returns a store that uses db.
func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db, now: time.Now, lapsed: func() {}} }

// SetClock replaces the clock, so tests can move time. Whether Beacon
// watched throughout is judged by Postgres's clock, which it does not move.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// OnLapse calls f after each look that found that nobody had looked for
// WatchLapse, once its transaction has committed.
func (s *Store) OnLapse(f func()) { s.lapsed = f }

// micros reads an interval column as a whole number of microseconds.
func micros(column string) string {
	return "(EXTRACT(EPOCH FROM " + column + ") * 1000000)::bigint"
}

// Apply stores the interval and grace of every heartbeat of the
// configuration in heartbeat_settings, which is what every replica measures
// check-ins by, whatever files it runs. A heartbeat whose window changed and
// that is waiting for its next check-in is measured by the new one at once.
// A source that is no longer a heartbeat is forgotten: if it returns, it
// waits for its first check-in like a new one: a replica with older files
// records none meanwhile, because CheckIn finds no settings.
//
// One that is missed at the moment keeps its row, because its alert is still
// open. If the source returns, its next check-in ends that miss. Without the
// row the alert would stay open, and the next miss would refresh it and page
// nobody.
func (s *Store) Apply(ctx context.Context, heartbeats []Heartbeat) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		// The settings first and then the heartbeats, each in the order of
		// their keys, as CheckIn and the look after a lapse take them.
		rows, err := tx.Query(ctx, `SELECT source_id::text, `+micros("check_in_interval")+`, `+micros("grace")+`
			FROM heartbeat_settings ORDER BY source_id FOR UPDATE`)
		if err != nil {
			return fmt.Errorf("lock heartbeat settings: %w", err)
		}
		type window struct{ interval, grace int64 }
		stored := map[string]window{}
		for rows.Next() {
			var id string
			var w window
			if err := rows.Scan(&id, &w.interval, &w.grace); err != nil {
				return fmt.Errorf("read heartbeat settings: %w", err)
			}
			stored[id] = w
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read heartbeat settings: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM heartbeats ORDER BY source_id FOR UPDATE`); err != nil {
			return fmt.Errorf("lock heartbeats: %w", err)
		}
		// Never nil: pgx sends a nil slice as NULL, which matches nothing.
		ids := make([]string, 0, len(heartbeats))
		for _, h := range heartbeats {
			ids = append(ids, h.SourceID)
			was, known := stored[h.SourceID]
			if known && was == (window{h.Interval.Microseconds(), h.Grace.Microseconds()}) {
				continue
			}
			_, err := tx.Exec(ctx, `INSERT INTO heartbeat_settings (source_id, check_in_interval, grace) VALUES ($1, $2::interval, $3::interval)
				ON CONFLICT (source_id) DO UPDATE SET check_in_interval = EXCLUDED.check_in_interval, grace = EXCLUDED.grace`,
				h.SourceID, h.Interval, h.Grace)
			if err != nil {
				return fmt.Errorf("store the settings of a heartbeat: %w", err)
			}
			if !known {
				// A heartbeat without settings has no row unless it was
				// stored before this table existed, and then it keeps its
				// timer.
				continue
			}
			// The wait began at the last check-in, or later when a look
			// after a lapse gave the heartbeat its time again; it lasts the
			// new window from then.
			_, err = tx.Exec(ctx, `UPDATE heartbeats SET due_at = GREATEST(last_check_in_at, due_at - $2::interval) + $3::interval
				WHERE source_id = $1 AND due_at IS NOT NULL`,
				h.SourceID, time.Duration(was.interval+was.grace)*time.Microsecond, h.Interval+h.Grace)
			if err != nil {
				return fmt.Errorf("set the timer of a heartbeat: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM heartbeat_settings WHERE NOT (source_id = ANY($1::uuid[]))`, ids); err != nil {
			return fmt.Errorf("forget the settings of removed heartbeats: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM heartbeats WHERE NOT (source_id = ANY($1::uuid[])) AND missed_alert_id IS NULL`, ids); err != nil {
			return fmt.Errorf("forget removed heartbeats: %w", err)
		}
		return nil
	})
}

// CheckIn records that the heartbeat of sourceID checked in now and starts
// its timer again, measured by the interval and grace that the
// configuration applied last stored. It returns ErrNotWatched when that
// configuration has no such heartbeat. When the heartbeat had been missed,
// recovered is called in the same transaction.
func (s *Store) CheckIn(ctx context.Context, sourceID string, recovered func(ctx context.Context, tx pgx.Tx, r Recovery) error) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now()
		// Held until the commit, so that Apply cannot forget the heartbeat
		// or change its window while the check-in is recorded.
		var interval, grace int64
		err := tx.QueryRow(ctx, `SELECT `+micros("check_in_interval")+`, `+micros("grace")+`
			FROM heartbeat_settings WHERE source_id = $1 FOR SHARE`, sourceID).Scan(&interval, &grace)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotWatched
		}
		if err != nil {
			return fmt.Errorf("read the settings of a heartbeat: %w", err)
		}
		due := now.Add(time.Duration(interval+grace) * time.Microsecond)
		// The first check-in creates the row. Two at once take turns here.
		made, err := tx.Exec(ctx, `INSERT INTO heartbeats (source_id, last_check_in_at, due_at) VALUES ($1, $2, $3)
			ON CONFLICT (source_id) DO NOTHING`, sourceID, now, due)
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
		err = tx.QueryRow(ctx, `SELECT last_check_in_at, missed_alert_id::text FROM heartbeats WHERE source_id = $1 FOR UPDATE`, sourceID).
			Scan(&r.LastCheckIn, &alertID)
		if err != nil {
			return fmt.Errorf("read heartbeat: %w", err)
		}
		_, err = tx.Exec(ctx, `UPDATE heartbeats SET last_check_in_at = $2, missed_alert_id = NULL, due_at = $3 WHERE source_id = $1`,
			sourceID, now, due)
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

// watch records that this process looks for missed heartbeats now. When
// nobody has looked for longer than WatchLapse by Postgres's clock, Beacon
// was down, or could not reach Postgres, and a check-in sent in that time
// was lost: every heartbeat whose check-in was expected by now and that is
// not missed yet then gets its interval and grace from now.
func (s *Store) watch(ctx context.Context) error {
	lapsed := false
	err := postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		now := s.now()
		// clock_timestamp, not now: a look that waited for the row must
		// compare with the time it got it, and never write an earlier one.
		err := tx.QueryRow(ctx, `SELECT last_watched_at < clock_timestamp() - $1::interval FROM heartbeat_watch FOR UPDATE`, WatchLapse).Scan(&lapsed)
		if errors.Is(err, pgx.ErrNoRows) {
			// The migration writes the row; this is only in case it is gone.
			_, err := tx.Exec(ctx, `INSERT INTO heartbeat_watch (last_watched_at) VALUES (clock_timestamp())
				ON CONFLICT (only_row) DO UPDATE SET last_watched_at = EXCLUDED.last_watched_at`)
			return err
		}
		if err != nil {
			return fmt.Errorf("read when heartbeats were last watched: %w", err)
		}
		if lapsed {
			// In the order of their keys, as Apply locks them.
			_, err := tx.Exec(ctx, `WITH lapsed AS (
					SELECT h.source_id, $1::timestamptz + s.check_in_interval + s.grace AS due_at
					FROM heartbeats h JOIN heartbeat_settings s USING (source_id)
					WHERE h.due_at IS NOT NULL AND h.last_check_in_at + s.check_in_interval <= $1
					ORDER BY h.source_id FOR UPDATE OF h)
				UPDATE heartbeats h SET due_at = GREATEST(h.due_at, lapsed.due_at) FROM lapsed WHERE h.source_id = lapsed.source_id`, now)
			if err != nil {
				return fmt.Errorf("give heartbeats their time after a lapse: %w", err)
			}
		}
		_, err = tx.Exec(ctx, `UPDATE heartbeat_watch SET last_watched_at = GREATEST(last_watched_at, clock_timestamp())`)
		return err
	})
	if err == nil && lapsed {
		s.lapsed()
	}
	return err
}

// MissDue deals with every one of the heartbeats whose time has run out, and
// reports how many there were. For each, missed is called in the transaction
// that holds the row and stops its timer, and returns the alert it opened.
// So a miss opens one alert however many replicas call this at the same
// time, and a process that dies in the middle leaves it due.
//
// Only the sources in heartbeats are looked at: a replica that has not
// loaded a new source yet leaves it to the others. Nor is a heartbeat that
// the configuration applied last no longer has. Each look first records
// itself, and after a lapse gives heartbeats their time again (watch).
// worker is told what became of each.
func (s *Store) MissDue(ctx context.Context, heartbeats []Heartbeat, worker *progress.Worker, missed func(ctx context.Context, tx pgx.Tx, m Miss) (alertID string, err error)) (n int, err error) {
	if len(heartbeats) == 0 {
		worker.Report(false, nil)
		return 0, nil
	}
	ids := make([]string, 0, len(heartbeats))
	for _, h := range heartbeats {
		ids = append(ids, h.SourceID)
	}
	if err := s.watch(ctx); err != nil {
		worker.Report(false, err)
		return 0, err
	}
	// time.Now and not s.now on purpose: this is how long the pass has
	// taken, which a test that moves the clock of the store does not change.
	watched := time.Now()
	var failures []error
	for ctx.Err() == nil {
		// A long pass says that it is still looking, so that other replicas,
		// or this one's next pass, do not take it for a lapse.
		if time.Since(watched) >= watchEvery {
			if err := s.watch(ctx); err != nil {
				worker.Report(false, err)
				return n, errors.Join(append(failures, err)...)
			}
			watched = time.Now()
		}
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
		now := s.now()
		err := tx.QueryRow(ctx, `SELECT source_id::text, last_check_in_at, due_at FROM heartbeats
			WHERE due_at <= $1 AND source_id = ANY($2::uuid[])
				AND EXISTS (SELECT 1 FROM heartbeat_settings s WHERE s.source_id = heartbeats.source_id)
			ORDER BY due_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now, ids).Scan(&m.SourceID, &m.LastCheckIn, &m.DueAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read missed heartbeat: %w", err)
		}
		var interval, grace int64
		err = tx.QueryRow(ctx, `SELECT `+micros("check_in_interval")+`, `+micros("grace")+` FROM heartbeat_settings WHERE source_id = $1`, m.SourceID).
			Scan(&interval, &grace)
		if err != nil {
			return fmt.Errorf("read the settings of a missed heartbeat: %w", err)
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
