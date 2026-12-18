package alert

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Overview says what happened to alerts over a period, and which of them
// are still open.
type Overview struct {
	// Fired and Resolved are how many alerts were opened and resolved in
	// the period. An alert that did both is in both.
	Fired, Resolved int
	// Open counts the alerts that are not resolved now, whenever they began,
	// by status.
	Open map[Status]int
	// Oldest are the open alerts that began first, oldest first.
	Oldest []Alert
}

// Overview reads what happened from one moment up to another, and at most
// limit of the open alerts. policyID limits it to the groups of one
// escalation policy; empty means every alert.
//
// A resolution counts at the time Beacon recorded it. The time the source
// gives for it can be earlier, and then lie in a period that has been
// reported already.
func (s *Store) Overview(ctx context.Context, policyID string, from, to time.Time, limit int) (Overview, error) {
	out := Overview{Open: map[Status]int{}}
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, fmt.Errorf("read the overview of alerts: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // nothing was written
	const ofPolicy = `($1 = '' OR group_id IN (SELECT id FROM alert_groups WHERE escalation_policy_id::text = $1))`
	err = tx.QueryRow(ctx, `SELECT count(*) FROM alerts WHERE opened_at >= $2 AND opened_at < $3 AND `+ofPolicy, policyID, from, to).Scan(&out.Fired)
	if err != nil {
		return out, fmt.Errorf("count the alerts that fired: %w", err)
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM alert_events e JOIN alert_groups g ON g.id = e.alert_group_id
		WHERE e.type = $4 AND e.occurred_at >= $2 AND e.occurred_at < $3 AND ($1 = '' OR g.escalation_policy_id::text = $1)`,
		policyID, from, to, EventResolved).Scan(&out.Resolved)
	if err != nil {
		return out, fmt.Errorf("count the alerts that were resolved: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT status, count(*) FROM alerts WHERE status <> 'resolved' AND `+ofPolicy+` GROUP BY status`, policyID)
	if err != nil {
		return out, fmt.Errorf("count the open alerts: %w", err)
	}
	var (
		status Status
		n      int
	)
	if _, err := pgx.ForEachRow(rows, []any{&status, &n}, func() error {
		out.Open[status] = n
		return nil
	}); err != nil {
		return out, fmt.Errorf("count the open alerts: %w", err)
	}
	out.Oldest, err = collectAlerts(tx.Query(ctx, `SELECT `+alertColumns+` FROM alerts
		WHERE status <> 'resolved' AND `+ofPolicy+` ORDER BY started_at, id LIMIT $2`, policyID, limit))
	if err != nil {
		return out, fmt.Errorf("list the open alerts: %w", err)
	}
	return out, nil
}
