package deadman_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/deadman"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
)

// runWithPeers starts a replica called name that tells the others through
// pool, and returns it with a function that stops it as a clean shutdown
// does.
func runWithPeers(t *testing.T, pool *pgxpool.Pool, name string, cfg *config.DeadMansSwitch) (*replica, func()) {
	t.Helper()
	r := &replica{reg: prometheus.NewRegistry()}
	r.Switch = deadman.New(slog.New(slog.NewTextHandler(&r.log, nil)), r, r)
	r.SetPeers(deadman.NewPeerStore(pool, name))
	r.RegisterMetrics(r.reg)
	r.Configure(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.Run(ctx) })
	stop := sync.OnceFunc(func() { cancel(); running.Wait() })
	t.Cleanup(stop)
	return r, stop
}

// TestOneBrokenReplicaStopsThePings: of two replicas, one cannot deliver.
// Neither pings until it has recovered, and the healthy one says why.
func TestOneBrokenReplicaStopsThePings(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	s := newService(t)
	healthy, _ := runWithPeers(t, pool, "a :8080", s.config())
	broken, _ := runWithPeers(t, pool, "b :8080", s.config())
	s.more(t, "pings while both are healthy")

	broken.stalled.Store(true)
	eventually(t, "the healthy replica to hear of it", func() bool {
		return strings.Contains(healthy.log.String(), `another replica is not healthy" reason="replica b :8080 is not healthy: no progress by: escalation steps"`)
	})
	s.none(t, "while one replica is broken")

	broken.stalled.Store(false)
	s.more(t, "pings once it has recovered")
	if !strings.Contains(healthy.log.String(), "every replica is healthy") {
		t.Errorf("log = %s, want the recovery", healthy.log.String())
	}
}

// TestAReplicaThatLeavesCleanlyDoesNotBlock: a replica that stops as it
// should removes its record, and the others go on pinging.
func TestAReplicaThatLeavesCleanlyDoesNotBlock(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	s := newService(t)
	runWithPeers(t, pool, "a :8080", s.config())
	leaving, stop := runWithPeers(t, pool, "b :8080", s.config())
	eventually(t, "both to ping", func() bool { return leaving.count(t, "success") > 0 })
	stop()
	var left int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM replica_health WHERE replica = 'b :8080'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("records of the replica that left = %d, %v; want none", left, err)
	}
	s.more(t, "pings of the replica that stayed")
}

// TestAReplicaThatStoppedIsNotHealthy: a replica that has said nothing for a
// while has stopped without a goodbye, or cannot reach Postgres. Its last
// word does not count: it holds back the pings until it is forgotten, or
// until it is back under the same name, as a restarted process is.
func TestAReplicaThatStoppedIsNotHealthy(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	a, b := deadman.NewPeerStore(pool, "a :8080"), deadman.NewPeerStore(pool, "b :8080")
	a.SetClock(clock)
	b.SetClock(clock)
	report := func(p *deadman.PeerStore) string {
		t.Helper()
		other, err := p.Report(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return other
	}
	report(b)
	if got := report(a); got != "" {
		t.Errorf("with both healthy: %q", got)
	}
	now = now.Add(deadman.StaleAfter - time.Second)
	if got := report(a); got != "" {
		t.Errorf("before the other is stale: %q", got)
	}
	now = now.Add(2 * time.Second)
	if got, want := report(a), "replica b :8080 has not said for 1m1s whether it is healthy"; got != want {
		t.Errorf("once the other is stale: %q, want %q", got, want)
	}
	// It is back, as a restarted process is.
	report(b)
	if got := report(a); got != "" {
		t.Errorf("once the other is back: %q", got)
	}
	now = now.Add(deadman.ForgetAfter + time.Second)
	report(a)
	if got := report(a); got != "" {
		t.Errorf("once the other is forgotten: %q", got)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM replica_health WHERE replica = 'b :8080'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("records of the forgotten replica = %d, %v; want none", left, err)
	}
}
