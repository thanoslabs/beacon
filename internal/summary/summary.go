// Package summary sends a recurring overview of alerts to the channels that
// the configuration names: how many fired and were resolved, and which are
// still open. See docs/summaries.md.
package summary

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/schedule"
)

// Plan is a summary as the configuration asks for it.
type Plan struct {
	// PolicyID is the escalation policy whose alerts it is about, or empty
	// for the whole instance.
	PolicyID      string
	IntegrationID string
	Destination   string
	Recurrence    schedule.Recurrence
}

const (
	// DefaultPollInterval is how often a process looks for due summaries.
	DefaultPollInterval = 10 * time.Second
	// settle is how long after the end of its period a summary is due. What
	// happened in the period is stamped before its transaction commits, and
	// by the clock of another replica, so at the end itself some of it
	// cannot be read yet.
	settle = time.Minute
	// sendTimeout bounds the work for one summary and recordTimeout what is
	// written about it. claimFor is how long a replica keeps it to itself:
	// if that replica dies, another sends it.
	sendTimeout   = 15 * time.Second
	recordTimeout = 10 * time.Second
	claimFor      = time.Minute
	// maxAttempts is after how many failures a summary is given up. With
	// the waits between them that is about four hours.
	maxAttempts = 8
	maxWait     = time.Hour
)

// Sender delivers a summary. *notify.Pipeline is one.
type Sender interface {
	SendSummary(ctx context.Context, integrationID string, s notify.Summary, lastAttempt bool) error
}

// Store keeps when each summary is due, and sends those that are.
type Store struct {
	db       *pgxpool.Pool
	logger   *slog.Logger
	alerts   *alert.Store
	silences notify.Silences
	sender   Sender
	now      func() time.Time
	// publicURL is where people reach Beacon, or empty. It follows the
	// configuration.
	publicURL atomic.Pointer[string]
}

// NewStore returns a store that reads alerts and silences and sends through
// sender. silences may be nil.
func NewStore(db *pgxpool.Pool, logger *slog.Logger, alerts *alert.Store, silences notify.Silences, sender Sender) *Store {
	s := &Store{db: db, logger: logger, alerts: alerts, silences: silences, sender: sender, now: time.Now}
	s.SetPublicURL("")
	return s
}

// SetClock replaces the clock, so tests can move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SetPublicURL says where people reach Beacon, for the link in a summary. It
// is safe while summaries are sent.
func (s *Store) SetPublicURL(u string) { s.publicURL.Store(&u) }

// Apply makes the summaries those of the configuration.
//
// A new one is first sent at the next moment its recurrence names, about the
// whole period before that. One whose recurrence changed is sent at the next
// moment of the new one, about everything since its last. One that is no
// longer configured is dropped, and starts afresh if it returns.
//
// One that was given up is sent again at once when its channel or
// integration changes: that is how such a failure is put right.
func (s *Store) Apply(ctx context.Context, plans []Plan) error {
	return postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		// Replicas that start together take turns.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('alert_summaries', 0))`); err != nil {
			return fmt.Errorf("lock the summaries: %w", err)
		}
		keep := []string{}
		for _, p := range plans {
			id, err := s.applyOne(ctx, tx, p)
			if err != nil {
				return err
			}
			keep = append(keep, id)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM alert_summaries WHERE NOT (id::text = ANY($1))`, keep); err != nil {
			return fmt.Errorf("drop summaries that are no longer configured: %w", err)
		}
		return nil
	})
}

func (s *Store) applyOne(ctx context.Context, tx pgx.Tx, p Plan) (id string, err error) {
	now := s.now()
	var policyID *string
	if p.PolicyID != "" {
		policyID = &p.PolicyID
	}
	var (
		current        schedule.Recurrence
		start          time.Time
		moved, givenUp bool
	)
	// A failure is on record and nobody is trying: it was given up.
	err = tx.QueryRow(ctx, `SELECT id::text, recurrence, period_start, (integration_id, destination) IS DISTINCT FROM ($2::uuid, $3::text), attempts = 0 AND last_error IS NOT NULL
		FROM alert_summaries WHERE escalation_policy_id IS NOT DISTINCT FROM $1 FOR UPDATE`, policyID, p.IntegrationID, p.Destination).
		Scan(&id, &current, &start, &moved, &givenUp)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read summary: %w", err)
	}
	exists := err == nil
	again := exists && moved && givenUp
	if exists && current == p.Recurrence && !again {
		_, err = tx.Exec(ctx, `UPDATE alert_summaries SET integration_id = $2::uuid, destination = $3, updated_at = $4
			WHERE id = $1 AND (integration_id, destination) IS DISTINCT FROM ($2::uuid, $3::text)`, id, p.IntegrationID, p.Destination, now)
		if err != nil {
			return "", fmt.Errorf("update summary: %w", err)
		}
		return id, nil
	}
	previous, next, err := p.Recurrence.First(now)
	if err != nil {
		return "", fmt.Errorf("find when the summary is due: %w", err)
	}
	if !exists {
		start = previous
	}
	if again && previous.After(start) {
		next = previous
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO alert_summaries (escalation_policy_id, integration_id, destination, recurrence, period_start, period_end, next_attempt_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $8, $7, $7)
		ON CONFLICT ((COALESCE(escalation_policy_id::text, ''))) DO UPDATE SET integration_id = EXCLUDED.integration_id, destination = EXCLUDED.destination,
			recurrence = EXCLUDED.recurrence, period_end = EXCLUDED.period_end, next_attempt_at = EXCLUDED.next_attempt_at,
			attempts = 0, updated_at = EXCLUDED.updated_at
		RETURNING id::text`, policyID, p.IntegrationID, p.Destination, p.Recurrence, start, next, now, next.Add(settle)).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("store summary: %w", err)
	}
	return id, nil
}

// Run sends summaries as they fall due, until ctx is cancelled. Several
// replicas may run it at once.
func (s *Store) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := s.SendDue(ctx); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "send due alert summaries", slog.Any("error", err))
		}
	}
}

// due is a summary that this process has taken to send.
type due struct {
	id            string
	policyID      string
	policy        string
	integrationID string
	destination   string
	recurrence    schedule.Recurrence
	start, end    time.Time
	attempts      int
}

// SendDue tries every summary that is due once, and reports how many it
// tried. A summary that a service refused is no error of this function: it is
// logged and tried again later.
func (s *Store) SendDue(ctx context.Context) (n int, err error) {
	for ctx.Err() == nil {
		d, found, err := s.claim(ctx)
		if err != nil || !found {
			return n, err
		}
		n++
		// A send that has begun is finished at shutdown: abandoning it
		// could send the summary twice.
		if err := s.send(context.WithoutCancel(ctx), d); err != nil {
			return n, err
		}
	}
	return n, ctx.Err()
}

// claim takes the next due summary and hides it from other replicas until
// the claim runs out.
//
// When Beacon was away for several periods, one summary is sent about all of
// them, up to the last moment that has passed.
func (s *Store) claim(ctx context.Context) (d due, found bool, err error) {
	now := s.now()
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT id::text, COALESCE(escalation_policy_id::text, ''), integration_id::text, destination, recurrence, period_start, period_end, attempts
			FROM alert_summaries WHERE next_attempt_at <= $1 ORDER BY next_attempt_at LIMIT 1 FOR UPDATE SKIP LOCKED`, now).
			Scan(&d.id, &d.policyID, &d.integrationID, &d.destination, &d.recurrence, &d.start, &d.end, &d.attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read due summary: %w", err)
		}
		if d.policyID != "" {
			if err := tx.QueryRow(ctx, `SELECT name FROM escalation_policies WHERE id = $1`, d.policyID).Scan(&d.policy); err != nil {
				return fmt.Errorf("read the policy of a summary: %w", err)
			}
		}
		for {
			next, err := d.recurrence.Following(d.end)
			if err != nil {
				return fmt.Errorf("find when the summary is due: %w", err)
			}
			if next.Add(settle).After(now) {
				break
			}
			d.end = next
		}
		d.attempts++
		found = true
		_, err = tx.Exec(ctx, `UPDATE alert_summaries SET attempts = $2, period_end = $3, next_attempt_at = $4, updated_at = $5 WHERE id = $1`,
			d.id, d.attempts, d.end, now.Add(claimFor), now)
		if err != nil {
			return fmt.Errorf("claim summary: %w", err)
		}
		return nil
	})
	return d, found && err == nil, err
}

// send makes one attempt and records what came of it.
func (s *Store) send(ctx context.Context, d due) error {
	last := d.attempts >= maxAttempts
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	sendErr := s.attempt(sendCtx, d, last)
	cancel()

	now := s.now()
	next, err := d.recurrence.Following(d.end)
	if err != nil {
		return fmt.Errorf("find when the summary is due: %w", err)
	}
	log := s.logger.With(slog.String("policy", d.policy), slog.Time("from", d.start), slog.Time("to", d.end), slog.Int("attempt", d.attempts))
	// What came of it is written even at shutdown, but not for ever.
	ctx, cancel = context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	// Only the claim that this attempt holds is settled: the configuration
	// may have changed the row meanwhile.
	const mine = ` WHERE id = $1 AND attempts = $2 AND period_end = $3`
	permanent, wait := notify.Classify(sendErr)
	switch {
	case sendErr == nil:
		log.InfoContext(ctx, "alert summary sent")
		var tag pgconn.CommandTag
		tag, err = s.db.Exec(ctx, `UPDATE alert_summaries SET period_start = $3, period_end = $4, next_attempt_at = $6, attempts = 0,
			last_sent_at = $5, last_error = NULL, updated_at = $5`+mine, d.id, d.attempts, d.end, next, now, next.Add(settle))
		if err == nil && tag.RowsAffected() == 0 {
			// The configuration gave the row another timer meanwhile. That
			// stays, but the period was sent and is not sent again.
			_, err = s.db.Exec(ctx, `UPDATE alert_summaries SET period_start = $3, last_sent_at = $4, last_error = NULL, updated_at = $4
				WHERE id = $1 AND period_start = $2 AND period_end > $3`, d.id, d.start, d.end, now)
		}
	case permanent || last:
		// The period is not closed: the next summary covers it too.
		log.ErrorContext(ctx, "alert summary given up; the next one covers its period too", slog.Any("error", sendErr))
		_, err = s.db.Exec(ctx, `UPDATE alert_summaries SET period_end = $4, next_attempt_at = $7, attempts = 0,
			last_error = $5, updated_at = $6`+mine, d.id, d.attempts, d.end, next, sendErr.Error(), now, next.Add(settle))
	default:
		wait = max(wait, min(time.Minute<<(d.attempts-1), maxWait))
		log.WarnContext(ctx, "alert summary not delivered; it is tried again", slog.Any("error", sendErr), slog.Duration("in", wait))
		_, err = s.db.Exec(ctx, `UPDATE alert_summaries SET next_attempt_at = $4, last_error = $5, updated_at = $6`+mine,
			d.id, d.attempts, d.end, now.Add(wait), sendErr.Error(), now)
	}
	if err != nil {
		// The claim runs out and the summary is tried again.
		return fmt.Errorf("record the attempt to send a summary: %w", err)
	}
	return nil
}

func (s *Store) attempt(ctx context.Context, d due, last bool) error {
	now := s.now()
	overview, err := s.alerts.Overview(ctx, d.policyID, d.start, d.end, notify.MaxSummaryAlerts)
	if err != nil {
		return err
	}
	out := notify.Summary{
		ID: "summary-" + d.id + "-" + d.end.UTC().Format("20060102T1504"), Destination: d.destination, Policy: d.policy,
		From: d.start, To: d.end, At: now, Overview: overview, Silenced: map[string]bool{},
	}
	if out.Location, err = time.LoadLocation(d.recurrence.TimeZone); err != nil {
		return err
	}
	if u := *s.publicURL.Load(); u != "" {
		out.URL = strings.TrimRight(u, "/") + "/alerts"
	}
	if s.silences != nil && len(overview.Oldest) > 0 {
		active, err := s.silences.Active(ctx, s.db, now)
		if err != nil {
			return err
		}
		for _, a := range overview.Oldest {
			for i := range active {
				if active[i].Silences(a.Labels) {
					out.Silenced[a.ID] = true
					break
				}
			}
		}
	}
	return s.sender.SendSummary(ctx, d.integrationID, out, last)
}
