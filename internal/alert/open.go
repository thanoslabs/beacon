package alert

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Reader reads through a pool or a transaction.
type Reader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// FirstOpen looks through the open alerts whose labels hold every pair of
// contains, other than the alert except, oldest first, and returns the first
// for which match is true. ok is false when there is none. Inhibition asks
// it for a source: contains narrows the search in Postgres, and match
// decides.
func FirstOpen(ctx context.Context, q Reader, contains map[string]string, except string, match func(Alert) bool) (a Alert, ok bool, err error) {
	if contains == nil {
		contains = map[string]string{}
	}
	labels, err := json.Marshal(contains)
	if err != nil {
		return Alert{}, false, fmt.Errorf("encode labels: %w", err)
	}
	rows, err := q.Query(ctx, `SELECT `+alertColumns+` FROM alerts
		WHERE status <> 'resolved' AND labels @> $1 AND id::text <> $2
		ORDER BY started_at, id`, labels, except)
	if err != nil {
		return Alert{}, false, fmt.Errorf("read open alerts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return Alert{}, false, err
		}
		if match(a) {
			return a, true, nil
		}
	}
	return Alert{}, false, rows.Err()
}
