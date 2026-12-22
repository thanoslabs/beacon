package heartbeat_test

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
)

// migrationsBefore returns the embedded migrations that come before the one
// whose name ends with suffix.
func migrationsBefore(t *testing.T, suffix string) fs.FS {
	t.Helper()
	all := postgres.Migrations()
	entries, err := fs.ReadDir(all, ".")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), suffix) {
			return before
		}
		data, err := fs.ReadFile(all, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before[e.Name()] = &fstest.MapFile{Data: data}
	}
	t.Fatalf("no migration ends with %s", suffix)
	return nil
}

// TestAnUpgradeForgetsNoHeartbeat: heartbeats that checked in before
// heartbeat_settings existed keep their timers through the upgrade and the
// first Apply after it. The migration fills the settings from the sources
// as they were provisioned, and Apply keeps a heartbeat that has none.
func TestAnUpgradeForgetsNoHeartbeat(t *testing.T) {
	ctx := context.Background()
	pool := postgrestest.New(t)
	run := func(fsys fs.FS) {
		t.Helper()
		m, err := postgres.NewMigrator(pool, fsys)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = m.Close() }()
		if _, err := m.Migrate(ctx); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}
	run(migrationsBefore(t, "_create_heartbeat_settings.sql"))

	interval, grace := 9*24*time.Hour+3*time.Hour+4*time.Minute+5*time.Second, 2*time.Hour
	cfg := config.Config{Sources: []config.Source{
		{Name: "backup", Type: config.SourceTypeHeartbeat, Token: config.NewSecret(config.SecretRef{}, "backup-token-0123456789abcdef"),
			Heartbeat: &config.HeartbeatSource{Interval: config.Duration(interval), Grace: config.Duration(grace)}},
		{Name: "watchdog", Type: config.SourceTypeHeartbeat, Token: config.NewSecret(config.SecretRef{}, "watchdog-token-0123456789abcdef"),
			Heartbeat: &config.HeartbeatSource{Interval: config.Duration(5 * time.Minute), Grace: config.Duration(time.Minute)}},
	}}
	rows, err := provision.Reconcile(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ids := rows.IDs[provision.Sources]
	checkedIn := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)
	for name, window := range map[string]time.Duration{"backup": interval + grace, "watchdog": 6 * time.Minute} {
		_, err := pool.Exec(ctx, `INSERT INTO heartbeats (source_id, last_check_in_at, due_at) VALUES ($1, $2, $3)`, ids[name], checkedIn, checkedIn.Add(window))
		if err != nil {
			t.Fatal(err)
		}
	}

	run(postgres.Migrations())
	var gotInterval, gotGrace float64
	err = pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM check_in_interval), EXTRACT(EPOCH FROM grace) FROM heartbeat_settings WHERE source_id = $1`, ids["backup"]).
		Scan(&gotInterval, &gotGrace)
	if err != nil || time.Duration(gotInterval)*time.Second != interval || time.Duration(gotGrace)*time.Second != grace {
		t.Errorf("settings of the backup after the upgrade = %vs and %vs, %v; want %s and %s", gotInterval, gotGrace, err, interval, grace)
	}
	// Seconds, not calendar days, which would be an hour off across a
	// change of clocks.
	var days int
	if err := pool.QueryRow(ctx, `SELECT EXTRACT(DAY FROM check_in_interval)::int FROM heartbeat_settings WHERE source_id = $1`, ids["backup"]).Scan(&days); err != nil || days != 0 {
		t.Errorf("the interval of the backup has %d calendar days, %v; want it in seconds", days, err)
	}

	// Whatever the migration filled in, a heartbeat without settings keeps
	// its row and its timer when the configuration is applied.
	if _, err := pool.Exec(ctx, `DELETE FROM heartbeat_settings WHERE source_id = $1`, ids["watchdog"]); err != nil {
		t.Fatal(err)
	}
	beats := heartbeat.NewStore(pool)
	if err := beats.Apply(ctx, []heartbeat.Heartbeat{
		{SourceID: ids["backup"], Interval: interval, Grace: grace},
		{SourceID: ids["watchdog"], Interval: 5 * time.Minute, Grace: time.Minute},
	}); err != nil {
		t.Fatal(err)
	}
	for name, window := range map[string]time.Duration{"backup": interval + grace, "watchdog": 6 * time.Minute} {
		var due time.Time
		if err := pool.QueryRow(ctx, `SELECT due_at FROM heartbeats WHERE source_id = $1`, ids[name]).Scan(&due); err != nil {
			t.Errorf("%s after the first Apply: %v", name, err)
			continue
		}
		if want := checkedIn.Add(window); !due.Equal(want) {
			t.Errorf("%s is due at %s after the first Apply, want %s", name, due, want)
		}
	}
}
