package alert

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
)

// ErrNotFound is returned when no alert or group has the given identifier.
var ErrNotFound = errors.New("alert not found")

// ErrSnoozeUntil is returned when a snooze is asked to end in the past.
var ErrSnoozeUntil = errors.New("a snooze must end in the future")

// Observer is told about every state change, inside the transaction that
// makes it. What it writes through tx commits or rolls back with the change,
// which is how a notification is queued exactly when the state changes. An
// error aborts the change.
type Observer func(ctx context.Context, tx pgx.Tx, ev Event, a Alert) error

// Store keeps alerts and their timeline in Postgres. Every state change goes
// through Next, and is written together with its timeline event.
type Store struct {
	db        *pgxpool.Pool
	now       func() time.Time
	observers []Observer
}

// NewStore returns a store that uses db.
func NewStore(db *pgxpool.Pool) *Store {
	return &Store{db: db, now: time.Now}
}

// SetClock replaces the clock, so tests can move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Observe registers o. Call it before the store is used.
func (s *Store) Observe(o Observer) { s.observers = append(s.observers, o) }

// Firing describes an alert that a source reports as firing.
type Firing struct {
	SourceID    string
	Fingerprint string
	Severity    Severity
	Labels      map[string]string
	Annotations map[string]string
	// Links are web addresses that belong to the alert, by name.
	Links map[string]string
	// StartsAt is when the source says the alert began. Zero means now.
	StartsAt time.Time
	// RoutingRuleID, TeamID and Service are what routing decided for the
	// alert. Each may be empty. Like Group, they are kept as they were when
	// the alert was opened: a repeated delivery does not route it again.
	RoutingRuleID string
	TeamID        string
	Service       string
	// Group says which group the alert joins if it is new. An alert that is
	// already open stays in the group it has.
	Group Grouping
}

// Options carries the details some actions need.
type Options struct {
	// SnoozeUntil is when a snooze ends. Required for ActionSnooze.
	SnoozeUntil time.Time
	// ResolvedAt is when the alert was resolved, when the source says so.
	// Zero means now, and so does a time in the future.
	ResolvedAt time.Time
}

const alertColumns = `id::text, source_id::text, group_id::text, fingerprint, status, severity,
	labels, annotations, links, started_at, last_received_at, acknowledged_at, snoozed_until, resolved_at,
	COALESCE(routing_rule_id::text, ''), COALESCE(team_id::text, ''), COALESCE(service, ''), opened_at, first_response_at`

func scanAlert(row interface{ Scan(...any) error }) (Alert, error) {
	var a Alert
	err := row.Scan(&a.ID, &a.SourceID, &a.GroupID, &a.Fingerprint, &a.Status, &a.Severity,
		&a.Labels, &a.Annotations, &a.Links, &a.StartedAt, &a.LastReceivedAt, &a.AcknowledgedAt, &a.SnoozedUntil, &a.ResolvedAt,
		&a.RoutingRuleID, &a.TeamID, &a.Service, &a.OpenedAt, &a.FirstResponseAt)
	return a, err
}

func collectAlerts(rows pgx.Rows, err error) ([]Alert, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Alert, error) { return scanAlert(r) })
}

// Fire records that a source reports an alert as firing. If the source already
// has an open alert with the fingerprint, that alert is refreshed and created
// is false. Otherwise a new alert is opened in StatusFiring, in the group
// that f.Group names.
func (s *Store) Fire(ctx context.Context, f Firing) (a Alert, created bool, err error) {
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		a, created, err = s.FireIn(ctx, tx, f)
		return err
	})
	return a, created, err
}

// FireIn does what Fire does inside a transaction of the caller's, so that
// the alert commits with the change that caused it. ctx and tx are the ones
// postgres.InTx handed out.
func (s *Store) FireIn(ctx context.Context, tx pgx.Tx, f Firing) (a Alert, created bool, err error) {
	if !f.Severity.Valid() {
		return Alert{}, false, fmt.Errorf("unknown severity %q", f.Severity)
	}
	if err := lockFingerprint(ctx, tx, f.SourceID, f.Fingerprint); err != nil {
		return Alert{}, false, err
	}
	now := s.now()
	a, err = scanAlert(tx.QueryRow(ctx, `
		UPDATE alerts SET severity = $3, labels = $4, annotations = $5, last_received_at = $6, links = $7
		WHERE source_id = $1 AND fingerprint = $2 AND status <> 'resolved'
		RETURNING `+alertColumns,
		f.SourceID, f.Fingerprint, f.Severity, nonNil(f.Labels), nonNil(f.Annotations), now, nonNil(f.Links)))
	if !errors.Is(err, pgx.ErrNoRows) {
		return a, false, err
	}

	groupID, err := s.joinGroup(ctx, tx, f, now)
	if err != nil {
		return Alert{}, false, err
	}
	startedAt := f.StartsAt
	if startedAt.IsZero() {
		startedAt = now
	}
	a, err = scanAlert(tx.QueryRow(ctx, `
		INSERT INTO alerts (source_id, fingerprint, severity, labels, annotations, group_id, started_at, last_received_at, links,
			routing_rule_id, team_id, service, opened_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $8)
		RETURNING `+alertColumns,
		f.SourceID, f.Fingerprint, f.Severity, nonNil(f.Labels), nonNil(f.Annotations), groupID, startedAt, now, nonNil(f.Links),
		nullable(f.RoutingRuleID), nullable(f.TeamID), nullable(f.Service)))
	if err != nil {
		return Alert{}, false, fmt.Errorf("create alert: %w", err)
	}
	return a, true, s.record(ctx, tx, a, EventFired, Source(f.SourceID), now, nil, false)
}

// ResolveFromSource resolves the source's open alert with the fingerprint.
// found is false, with no error, when there is none: a source may send a
// resolve for an alert that was already resolved by hand.
func (s *Store) ResolveFromSource(ctx context.Context, sourceID, fingerprint string, resolvedAt time.Time) (a Alert, found bool, err error) {
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		a, found, err = s.ResolveFromSourceIn(ctx, tx, sourceID, fingerprint, resolvedAt)
		return err
	})
	return a, found, err
}

// ResolveFromSourceIn does what ResolveFromSource does inside a transaction
// of the caller's, the way FireIn does.
func (s *Store) ResolveFromSourceIn(ctx context.Context, tx pgx.Tx, sourceID, fingerprint string, resolvedAt time.Time) (a Alert, found bool, err error) {
	if err := lockFingerprint(ctx, tx, sourceID, fingerprint); err != nil {
		return Alert{}, false, err
	}
	a, err = scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM alerts
		WHERE source_id = $1 AND fingerprint = $2 AND status <> 'resolved' FOR UPDATE`, sourceID, fingerprint))
	if errors.Is(err, pgx.ErrNoRows) {
		return Alert{}, false, nil
	}
	if err != nil {
		return Alert{}, false, err
	}
	a, err = s.transition(ctx, tx, a, ActionResolve, Source(sourceID), Options{ResolvedAt: resolvedAt})
	return a, true, err
}

// Apply takes action on one alert. It returns a *TransitionError when the
// alert's current state does not allow the action.
func (s *Store) Apply(ctx context.Context, alertID string, action Action, actor Actor, opts Options) (a Alert, err error) {
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		a, err = scanAlert(tx.QueryRow(ctx, `SELECT `+alertColumns+` FROM alerts WHERE id = $1 FOR UPDATE`, alertID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		a, err = s.transition(ctx, tx, a, action, actor, opts)
		return err
	})
	return a, err
}

// ApplyToGroup takes action on every alert of a group whose state allows it,
// and returns the alerts it changed. When no alert could change, it returns
// the *TransitionError of the first one, so the caller can say why.
func (s *Store) ApplyToGroup(ctx context.Context, groupID string, action Action, actor Actor, opts Options) (changed []Alert, err error) {
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		changed = nil
		alerts, err := collectAlerts(tx.Query(ctx, `SELECT `+alertColumns+` FROM alerts WHERE group_id = $1 ORDER BY id FOR UPDATE`, groupID))
		if err != nil {
			return err
		}
		if len(alerts) == 0 {
			return ErrNotFound
		}
		var refused error
		for _, a := range alerts {
			a, err := s.transition(ctx, tx, a, action, actor, opts)
			var te *TransitionError
			switch {
			case errors.As(err, &te):
				if refused == nil {
					refused = err
				}
			case err != nil:
				return err
			default:
				changed = append(changed, a)
			}
		}
		if len(changed) == 0 {
			return refused
		}
		return nil
	})
	return changed, err
}

// ExpireSnoozes returns every alert whose snooze has run out to firing, and
// reports how many it moved. It is safe to call from several replicas at once:
// rows another caller is working on are skipped.
//
// The alerts are changed group by group, in the order of the groups'
// identifiers. The observers of each change lock what belongs to its group,
// such as the escalation, so two replicas that took alerts of the same
// groups take those locks in the same order and wait for each other instead
// of deadlocking. The query still picks the snoozes that ended first: with
// SKIP LOCKED it never waits, so its order decides only which alerts a run
// takes when more than a batch are due, not the order of any lock that
// waits.
func (s *Store) ExpireSnoozes(ctx context.Context) (n int, err error) {
	err = postgres.InTx(ctx, s.db, func(ctx context.Context, tx pgx.Tx) error {
		due, err := collectAlerts(tx.Query(ctx, `SELECT `+alertColumns+` FROM alerts
			WHERE status = 'snoozed' AND snoozed_until <= $1
			ORDER BY snoozed_until LIMIT 100 FOR UPDATE SKIP LOCKED`, s.now()))
		if err != nil {
			return err
		}
		slices.SortFunc(due, func(a, b Alert) int {
			return cmp.Or(strings.Compare(a.GroupID, b.GroupID), strings.Compare(a.ID, b.ID))
		})
		for _, a := range due {
			if _, err := s.transition(ctx, tx, a, ActionEndSnooze, System(), Options{}); err != nil {
				return err
			}
		}
		n = len(due)
		return nil
	})
	return n, err
}

// RunSnoozeExpiry calls ExpireSnoozes every interval until ctx is cancelled.
func (s *Store) RunSnoozeExpiry(ctx context.Context, logger *slog.Logger, interval time.Duration, worker *progress.Worker) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		n, err := s.ExpireSnoozes(ctx)
		worker.Report(false, err)
		switch {
		case err != nil && ctx.Err() == nil:
			logger.ErrorContext(ctx, "expire snoozes", slog.Any("error", err))
		case n > 0:
			logger.InfoContext(ctx, "snoozes ended", slog.Int("alerts", n))
		}
	}
}

// OpenCount is how many alerts that are not resolved share a team, a
// severity and a status.
type OpenCount struct {
	// TeamID is empty for alerts without a team.
	TeamID   string
	Severity Severity
	Status   Status
	Count    int
}

// CountOpen counts the alerts that are not resolved, by team, severity and
// status. It is what the metrics read.
func (s *Store) CountOpen(ctx context.Context) ([]OpenCount, error) {
	rows, err := s.db.Query(ctx, `SELECT COALESCE(team_id::text, ''), severity, status, count(*) FROM alerts
		WHERE status <> 'resolved' GROUP BY team_id, severity, status`)
	if err != nil {
		return nil, fmt.Errorf("count open alerts: %w", err)
	}
	counts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c OpenCount, err error) {
		return c, r.Scan(&c.TeamID, &c.Severity, &c.Status, &c.Count)
	})
	if err != nil {
		return nil, fmt.Errorf("count open alerts: %w", err)
	}
	return counts, nil
}

// Get returns one alert.
func (s *Store) Get(ctx context.Context, alertID string) (Alert, error) {
	a, err := scanAlert(s.db.QueryRow(ctx, `SELECT `+alertColumns+` FROM alerts WHERE id = $1`, alertID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Alert{}, ErrNotFound
	}
	return a, err
}

// GroupAlerts returns the alerts of a group, oldest first.
func (s *Store) GroupAlerts(ctx context.Context, groupID string) ([]Alert, error) {
	return collectAlerts(s.db.Query(ctx, `SELECT `+alertColumns+` FROM alerts WHERE group_id = $1 ORDER BY started_at, id`, groupID))
}

const eventColumns = `e.id, COALESCE(e.alert_id::text, ''), e.alert_group_id::text, e.type, e.actor_type,
	COALESCE(e.actor_id::text, ''), COALESCE(e.actor_provider, ''), COALESCE(e.actor_external_id, ''),
	e.occurred_at, e.data`

func collectEvents(rows pgx.Rows, err error) ([]Event, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Event, error) {
		var e Event
		err := r.Scan(&e.ID, &e.AlertID, &e.GroupID, &e.Type, &e.Actor.Type,
			&e.Actor.ID, &e.Actor.Provider, &e.Actor.ExternalID, &e.OccurredAt, &e.Data)
		e.Actor.Name, _ = e.Data[dataActorName].(string)
		return e, err
	})
}

// Timeline returns the events of an alert in the order they happened,
// including the events about its group, such as notifications.
func (s *Store) Timeline(ctx context.Context, alertID string) ([]Event, error) {
	return collectEvents(s.db.Query(ctx, `SELECT `+eventColumns+` FROM alert_events e
		JOIN alerts a ON a.id = $1
		WHERE e.alert_id = a.id OR (e.alert_id IS NULL AND e.alert_group_id = a.group_id)
		ORDER BY e.id`, alertID))
}

// GroupTimeline returns every event of a group and of its alerts, in the
// order they happened.
func (s *Store) GroupTimeline(ctx context.Context, groupID string) ([]Event, error) {
	return collectEvents(s.db.Query(ctx, `SELECT `+eventColumns+` FROM alert_events e
		WHERE e.alert_group_id = $1 ORDER BY e.id`, groupID))
}

// dataActorName is the key in an event's data that holds the actor's display
// name.
const dataActorName = "actor_name"

// AppendEvent writes ev to the timeline through tx and sets its identifier.
// It is exported for the packages that record their own events, such as
// notifications. Observers are not told about events written this way.
func AppendEvent(ctx context.Context, tx pgx.Tx, ev *Event) error {
	data := map[string]any{}
	for k, v := range ev.Data {
		data[k] = v
	}
	if ev.Actor.Name != "" {
		data[dataActorName] = ev.Actor.Name
	}
	err := tx.QueryRow(ctx, `
		INSERT INTO alert_events (alert_id, alert_group_id, type, actor_type, actor_id, actor_provider, actor_external_id, occurred_at, data)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		nullable(ev.AlertID), ev.GroupID, ev.Type, ev.Actor.Type, nullable(ev.Actor.ID),
		nullable(ev.Actor.Provider), nullable(ev.Actor.ExternalID), ev.OccurredAt, data).Scan(&ev.ID)
	if err != nil {
		return fmt.Errorf("record %s event: %w", ev.Type, err)
	}
	return nil
}

// transition applies action to a, which the caller has locked, and records
// the event.
func (s *Store) transition(ctx context.Context, tx pgx.Tx, a Alert, action Action, actor Actor, opts Options) (Alert, error) {
	to, err := Next(a.Status, action)
	if err != nil {
		return a, err
	}
	now := s.now()
	data := map[string]any{"from": a.Status, "to": to}

	var snoozedUntil, resolvedAt *time.Time
	switch to {
	case StatusSnoozed:
		if !opts.SnoozeUntil.After(now) {
			return a, ErrSnoozeUntil
		}
		snoozedUntil = &opts.SnoozeUntil
		data["until"] = opts.SnoozeUntil.UTC().Format(time.RFC3339)
	case StatusResolved:
		resolvedAt = &now
		// A source's clock may run ahead of Beacon's. An alert is never
		// resolved in the future.
		if !opts.ResolvedAt.IsZero() && opts.ResolvedAt.Before(now) {
			resolvedAt = &opts.ResolvedAt
		}
	}
	// Only a Beacon user can be referenced; a chat identity stays on the event.
	var acknowledgedBy *string
	if actor.Type == ActorUser {
		acknowledgedBy = nullable(actor.ID)
	}

	from := a
	a, err = scanAlert(tx.QueryRow(ctx, `
		UPDATE alerts SET status = $2, snoozed_until = $3, resolved_at = $4,
			acknowledged_at = CASE $2 WHEN 'acknowledged' THEN $5::timestamptz WHEN 'firing' THEN NULL ELSE acknowledged_at END,
			acknowledged_by = CASE $2 WHEN 'acknowledged' THEN $6::uuid WHEN 'firing' THEN NULL ELSE acknowledged_by END,
			first_response_at = CASE WHEN $2 IN ('acknowledged', 'snoozed') THEN COALESCE(first_response_at, $5::timestamptz) ELSE first_response_at END
		WHERE id = $1
		RETURNING `+alertColumns, a.ID, to, snoozedUntil, resolvedAt, now, acknowledgedBy))
	if err != nil {
		return from, fmt.Errorf("%s alert: %w", action, err)
	}
	if to == StatusResolved {
		if err := s.afterResolve(ctx, tx, a.GroupID, actor.Type == ActorSource, now); err != nil {
			return from, err
		}
	}
	// The first time a person takes the alert, by acknowledging or snoozing
	// it, is told to the observers as such. It happens once per alert: the
	// row is locked, and the column is never cleared.
	first := from.FirstResponseAt == nil && a.FirstResponseAt != nil
	return a, s.record(ctx, tx, a, eventFor[action], actor, now, data, first)
}

// record writes a state-change event and tells the observers.
func (s *Store) record(ctx context.Context, tx pgx.Tx, a Alert, typ EventType, actor Actor, at time.Time, data map[string]any, firstResponse bool) error {
	ev := Event{AlertID: a.ID, GroupID: a.GroupID, Type: typ, Actor: actor, OccurredAt: at, Data: data, FirstResponse: firstResponse}
	if err := AppendEvent(ctx, tx, &ev); err != nil {
		return err
	}
	for _, o := range s.observers {
		if err := o(ctx, tx, ev, a); err != nil {
			return fmt.Errorf("after %s event: %w", typ, err)
		}
	}
	return nil
}

// lockFingerprint serialises the transactions that open or resolve the alert
// with this fingerprint, so concurrent deliveries of one alert cannot both
// find it missing. The lock is released when the transaction ends.
func lockFingerprint(ctx context.Context, tx pgx.Tx, sourceID, fingerprint string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, sourceID+"/"+fingerprint)
	return err
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
