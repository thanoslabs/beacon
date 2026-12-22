package deadman_test

import (
	"context"
	"log/slog"
	"slices"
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
func runWithPeers(t *testing.T, pool *pgxpool.Pool, name string, cfg *config.DeadMansSwitch, before ...func(*replica)) (*replica, func()) {
	t.Helper()
	r := &replica{reg: prometheus.NewRegistry()}
	for _, f := range before {
		f(r)
	}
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

// TestAStartingReplicaDoesNotStopThePings: a replica that has just started
// and is not healthy yet, as when it waits for its workers' first pass,
// tells the others nothing, so a rollout does not silence the switch.
func TestAStartingReplicaDoesNotStopThePings(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	s := newService(t)
	runWithPeers(t, pool, "a :8080", s.config())
	s.more(t, "pings of the running replica")
	runWithPeers(t, pool, "b :8080", s.config(), func(r *replica) { r.stalled.Store(true) })
	s.more(t, "pings while another replica starts")
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM replica_health WHERE replica = 'b :8080'`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("records of the starting replica = %d, %v; want none", rows, err)
	}
}

// TestAReplicaThatStoppedDoesNotBlock: a replica that has said nothing for a
// while has stopped without a goodbye, or cannot reach Postgres. It gets no
// traffic and claims no work, so what it said last no longer counts, even
// that it was unhealthy; it is named, and its record is removed later.
func TestAReplicaThatStoppedDoesNotBlock(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	ctx := context.Background()
	a, b := deadman.NewPeerStore(pool, "a :8080"), deadman.NewPeerStore(pool, "b :8080")
	report := func(p *deadman.PeerStore, reason string) deadman.Others {
		t.Helper()
		others, err := p.Report(ctx, reason)
		if err != nil {
			t.Fatal(err)
		}
		return others
	}
	backdate := func(by time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE replica_health SET seen_at = now() - $1::interval WHERE replica = 'b :8080'`, by); err != nil {
			t.Fatal(err)
		}
	}
	report(b, "no progress by: escalation steps")
	if got, want := report(a, ""), "replica b :8080 is not healthy: no progress by: escalation steps"; got.Unhealthy != want || len(got.Stale) != 0 {
		t.Errorf("with the other unhealthy: %+v, want %q", got, want)
	}
	backdate(deadman.StaleAfter - 5*time.Second)
	if got := report(a, ""); got.Unhealthy == "" {
		t.Errorf("before the other is stale: %+v, want it unhealthy", got)
	}
	backdate(deadman.StaleAfter + time.Second)
	if got := report(a, ""); got.Unhealthy != "" || !slices.Equal(got.Stale, []string{"b :8080"}) {
		t.Errorf("once the other is stale: %+v, want it named and not counted", got)
	}
	backdate(deadman.ForgetAfter + time.Second)
	if got := report(a, ""); got.Unhealthy != "" || len(got.Stale) != 0 {
		t.Errorf("once the other is forgotten: %+v", got)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM replica_health WHERE replica = 'b :8080'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("records of the forgotten replica = %d, %v; want none", left, err)
	}
}
