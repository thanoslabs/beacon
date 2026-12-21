package postgres_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
)

// TestLockWaitIsBounded: while another process holds the lock, a second one
// says that it waits, and gives up after its timeout without running.
func TestLockWaitIsBounded(t *testing.T) {
	pool := postgrestest.New(t)
	ctx := context.Background()
	release, held := make(chan struct{}), make(chan struct{})
	holding := make(chan error, 1)
	go func() {
		holding <- postgres.WithLock(ctx, pool, postgres.Lock{Key: "test"}, func(context.Context) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	var waited atomic.Bool
	ran := false
	err := postgres.WithLock(ctx, pool, postgres.Lock{Key: "test", Timeout: 300 * time.Millisecond, Notice: 50 * time.Millisecond, Waiting: func() { waited.Store(true) }},
		func(context.Context) error { ran = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "was not granted within 300ms") {
		t.Errorf("err = %v, want the lock not granted within the timeout", err)
	}
	if ran {
		t.Error("ran without the lock")
	}
	if !waited.Load() {
		t.Error("did not say that it waited")
	}
	close(release)
	if err := <-holding; err != nil {
		t.Errorf("the holder: %v", err)
	}
	// Once it is free, it is granted at once, with nothing said, however
	// long the work then takes.
	waited.Store(false)
	err = postgres.WithLock(ctx, pool, postgres.Lock{Key: "test", Timeout: time.Second, Notice: 50 * time.Millisecond, Waiting: func() { waited.Store(true) }},
		func(context.Context) error { time.Sleep(200 * time.Millisecond); return nil })
	if err != nil || waited.Load() {
		t.Errorf("a free lock: err %v, said it waited %v", err, waited.Load())
	}
}

// TestALostLockIsReported: the connection that holds the lock is ended
// while the work runs. The work may have run beside another holder, and
// the caller is told.
func TestALostLockIsReported(t *testing.T) {
	pool := postgrestest.New(t)
	ctx := context.Background()
	err := postgres.WithLock(ctx, pool, postgres.Lock{Key: "test"}, func(ctx context.Context) error {
		var ended bool
		return pool.QueryRow(ctx, `SELECT pg_terminate_backend(l.pid) FROM pg_locks l JOIN pg_database d ON d.oid = l.database
			WHERE d.datname = current_database() AND l.locktype = 'advisory' AND l.granted`).Scan(&ended)
	})
	if !errors.Is(err, postgres.ErrLockLost) {
		t.Errorf("err = %v, want ErrLockLost", err)
	}
	// And the lock is free again.
	if err := postgres.WithLock(ctx, pool, postgres.Lock{Key: "test", Timeout: time.Second}, func(context.Context) error { return nil }); err != nil {
		t.Errorf("after the loss: %v", err)
	}
}
