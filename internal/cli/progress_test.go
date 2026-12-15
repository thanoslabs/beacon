package cli

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/ingest"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/progress"
	"github.com/thanoslabs/beacon/internal/schedule"
)

// TestWorkersReportProgress runs the loops that an alert depends on: each
// completes passes while the database answers, and none while it does not,
// however busy it is failing.
func TestWorkersReportProgress(t *testing.T) {
	pool := postgrestest.NewMigrated(t)
	logger := slog.New(slog.DiscardHandler)
	alerts := alert.NewStore(pool)
	pipeline := notify.New(pool, alerts, logger, notify.Config{PollInterval: 5 * time.Millisecond})
	receiver := ingest.New(logger, alerts, []ingest.Source{{
		ID:     "00000000-0000-0000-0000-000000000001",
		Source: config.Source{Name: "beat", Type: config.SourceTypeHeartbeat, Heartbeat: &config.HeartbeatSource{}},
	}})
	receiver.SetHeartbeats(heartbeat.NewStore(pool), alerts)
	schedules := schedule.NewStore(pool)

	var mu sync.Mutex
	now := time.Now()
	tracker := progress.NewTracker()
	tracker.SetClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()
	const every = 5 * time.Millisecond
	for name, loop := range map[string]func(*progress.Worker){
		"deliveries":  func(w *progress.Worker) { pipeline.Run(ctx, w) },
		"groups":      func(w *progress.Worker) { pipeline.RunGroups(ctx, every, w) },
		"escalations": func(w *progress.Worker) { pipeline.RunEscalations(ctx, every, w) },
		"heartbeats":  func(w *progress.Worker) { receiver.RunHeartbeats(ctx, every, w) },
		"snoozes":     func(w *progress.Worker) { alerts.RunSnoozeExpiry(ctx, logger, every, w) },
		"handoffs":    func(w *progress.Worker) { schedules.Run(ctx, logger, every, w) },
	} {
		w := tracker.Worker(name)
		running.Go(func() { loop(w) })
	}
	for deadline := time.Now().Add(20 * time.Second); len(tracker.Stalled()) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no progress by %s", strings.Join(tracker.Stalled(), ", "))
		}
	}

	pool.Close()
	// What was under way when the pool closed has ended by now.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	now = now.Add(progress.StalledAfter + time.Second)
	mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	if got := len(tracker.Stalled()); got != 6 {
		t.Errorf("without a database %d workers are stalled (%s), want all 6", got, strings.Join(tracker.Stalled(), ", "))
	}
}
