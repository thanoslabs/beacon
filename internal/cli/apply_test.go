package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/identity"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/schedule"
	"github.com/thanoslabs/beacon/internal/summary"
	"github.com/thanoslabs/beacon/internal/usergroup"
)

// rollout is a configuration with schedules in the order given, each with
// shifts of the length given, and a heartbeat expected at the interval
// given. Two replicas in the middle of a rollout run two of these.
func rollout(t *testing.T, shift, every string, names []string) config.Config {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, `sources:
  - name: backup
    type: heartbeat
    token: {env: BACKUP_TOKEN}
    heartbeat: {interval: %s, grace: 1m}
`, every)
	b.WriteString("teams:\n  - name: platform\n    members: [ada@example.com]\nschedules:\n")
	for _, n := range names {
		fmt.Fprintf(&b, `  - name: %s
    team: platform
    time_zone: Europe/London
    rotation:
      members: [ada@example.com, grace@example.com]
      shift_length: %s
      handoff: {time: "09:00"}
`, n, shift)
	}
	getenv := func(string) string { return "backup-token-0123456789abcdef0123" }
	cfg, err := config.Read(writeConfig(t, b.String()), config.LoadOptions{Getenv: getenv})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// replica is the part of a provisioner that writes the database.
func replica(pool *pgxpool.Pool) *provisioner {
	logger := slog.New(slog.DiscardHandler)
	schedules := schedule.NewStore(pool)
	return &provisioner{
		logger: logger, pool: pool, schedules: schedules,
		heartbeats: heartbeat.NewStore(pool),
		summaries:  summary.NewStore(pool, logger, nil, nil, nil),
		userGroups: usergroup.New(pool, logger, schedules, identity.NewStore(pool)),
	}
}

// TestReplicasApplyDifferentConfigurations: two replicas apply different
// configurations at the same moment, as in a rollout, which name the same
// schedules in opposite orders. Both complete, and what the database holds
// afterwards is the configuration that was applied last, in every table.
func TestReplicasApplyDifferentConfigurations(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO users (email) VALUES ('ada@example.com'), ('grace@example.com')`); err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range 8 {
		names = append(names, fmt.Sprintf("schedule-%d", i))
	}
	reversed := slices.Clone(names)
	slices.Reverse(reversed)
	old, next := rollout(t, "1d", "1h", names), rollout(t, "2d", "2h", reversed)
	first, second := replica(pool), replica(pool)
	st, err := first.storeInTurn(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	// The heartbeat has checked in, so it has a timer for the files to set.
	backup := heartbeat.Heartbeat{SourceID: st.rows.IDs[provision.Sources]["backup"], Interval: time.Hour, Grace: time.Minute}
	if err := first.heartbeats.CheckIn(ctx, backup, nil); err != nil {
		t.Fatal(err)
	}

	t.Run("at the same moment", func(t *testing.T) {
		for range 20 {
			errs := make(chan error, 2)
			go func() { _, err := first.storeInTurn(ctx, old); errs <- err }()
			go func() { _, err := second.storeInTurn(ctx, next); errs <- err }()
			for range 2 {
				if err := <-errs; err != nil {
					t.Fatalf("apply: %v", err)
				}
			}
		}
	})

	t.Run("the last one wins", func(t *testing.T) {
		// The applications are held at the lock, the old one first, and
		// let go together. Postgres grants an advisory lock to those who
		// wait for it in the order they asked, so the new one is last.
		release, held := make(chan struct{}), make(chan struct{})
		holding := make(chan error, 1)
		go func() {
			holding <- postgres.WithLock(ctx, pool, postgres.Lock{Key: applyLockKey}, func(context.Context) error {
				close(held)
				<-release
				return nil
			})
		}()
		<-held
		errs := make(chan error, 2)
		go func() { _, err := first.storeInTurn(ctx, old); errs <- err }()
		waitForLockWaiters(t, pool, 1)
		go func() { _, err := second.storeInTurn(ctx, next); errs <- err }()
		waitForLockWaiters(t, pool, 2)
		close(release)
		for range 3 {
			select {
			case err := <-errs:
				if err != nil {
					t.Fatalf("apply: %v", err)
				}
			case err := <-holding:
				if err != nil {
					t.Fatalf("hold: %v", err)
				}
			}
		}
		for _, s := range next.Schedules {
			want, err := json.Marshal(schedule.DefinitionOf(s))
			if err != nil {
				t.Fatal(err)
			}
			var same bool
			err = pool.QueryRow(ctx, `SELECT COALESCE(p.pending_definition, p.definition) = $2::jsonb
				FROM schedule_positions p JOIN schedules s ON s.id = p.schedule_id WHERE s.name = $1`, s.Name, want).Scan(&same)
			if err != nil {
				t.Fatal(err)
			}
			if !same {
				t.Errorf("schedule %s does not follow the configuration that was applied last", s.Name)
			}
		}
		var interval string
		var window time.Duration
		err := pool.QueryRow(ctx, `SELECT s.spec->'heartbeat'->>'interval', (EXTRACT(EPOCH FROM h.due_at - h.last_check_in_at) * 1000000)::bigint * 1000
			FROM heartbeats h JOIN sources s ON s.id = h.source_id WHERE s.name = 'backup' AND s.removed_at IS NULL`).Scan(&interval, &window)
		if err != nil {
			t.Fatal(err)
		}
		if interval != "2h" || window != 2*time.Hour+time.Minute {
			t.Errorf("the heartbeat is expected every %s, and due %s after its check-in; want the files applied last, 2h and 2h1m0s", interval, window)
		}
	})
}

// waitForLockWaiters waits until n sessions of the test's database wait for
// an advisory lock.
func waitForLockWaiters(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var waiting int
		err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks l JOIN pg_database d ON d.oid = l.database
			WHERE d.datname = current_database() AND l.locktype = 'advisory' AND NOT l.granted`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
	}
	t.Fatalf("timed out waiting for %d sessions to wait for the lock", n)
}
