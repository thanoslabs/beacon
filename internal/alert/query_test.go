package alert

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
)

// TestPagingUsesTheIndexOfOpenAlerts: the web interface asks for the alerts
// that are paging every few seconds in every tab, so the list must walk the
// index of open alerts, whatever the size of the history. With the plans
// that read the whole table turned off, Postgres still picks between the
// two indexes on started_at, and only a literal status lets it take the
// smaller one.
func TestPagingUsesTheIndexOfOpenAlerts(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	ctx := context.Background()
	yes, no := true, false
	plan := func(f Filter) string {
		t.Helper()
		query, args := listQuery(f)
		var lines []string
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, "EXPLAIN "+query, args...)
			if err != nil {
				return err
			}
			lines, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	if got := plan(Filter{Paging: &yes, Limit: 1}); !strings.Contains(got, "alerts_open_started_at_idx") {
		t.Errorf("paging=true does not use the index of open alerts:\n%s", got)
	}
	// The open alerts, as the mood asks, too.
	if got := plan(Filter{Statuses: []Status{StatusFiring, StatusAcknowledged, StatusSnoozed}, Limit: 1}); !strings.Contains(got, "alerts_open_started_at_idx") {
		t.Errorf("status=open does not use the index of open alerts:\n%s", got)
	}
	// paging=false is every other alert, and may read them all.
	if got := plan(Filter{Paging: &no, Limit: 1}); got == "" {
		t.Error("no plan for paging=false")
	}
}
