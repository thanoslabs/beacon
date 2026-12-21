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

// Open returns the open alerts whose labels hold every pair of contains
// and for which match is true, oldest first. Inhibition asks it for the
// sources of a rule: contains narrows the search in Postgres, and match
// decides.
func Open(ctx context.Context, q Reader, contains map[string]string, match func(Alert) bool) ([]Alert, error) {
	if contains == nil {
		contains = map[string]string{}
	}
	labels, err := json.Marshal(contains)
	if err != nil {
		return nil, fmt.Errorf("encode labels: %w", err)
	}
	rows, err := q.Query(ctx, `SELECT `+alertColumns+` FROM alerts
		WHERE status <> 'resolved' AND labels @> $1
		ORDER BY started_at, id`, labels)
	if err != nil {
		return nil, fmt.Errorf("read open alerts: %w", err)
	}
	defer rows.Close()
	var out []Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		if match(a) {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}
