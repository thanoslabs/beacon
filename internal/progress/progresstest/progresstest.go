// Package progresstest checks that a background worker notices when its own
// work fails although the database answers.
package progresstest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/progress"
)

// Clock is the clock that the code under test and the worker share.
type Clock interface {
	Now() time.Time
	Advance(d time.Duration)
}

// RefuseWrites returns the statements that make every write of one kind
// (INSERT or UPDATE) to a table fail, and that end it.
func RefuseWrites(kind, table string) (breakIt, repair string) {
	return fmt.Sprintf(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused by the test'; END $$;
			CREATE TRIGGER refuse BEFORE %s ON %s FOR EACH ROW EXECUTE FUNCTION refuse()`, kind, table),
		`DROP FUNCTION refuse CASCADE`
}

// StallsWhileWorkFails runs loop with work waiting for it, after breakIt has
// made that work fail, and moves the clock. The worker must be stalled
// within fifteen minutes, however many looks find nothing in between, and
// must recover once repair has run.
func StallsWhileWorkFails(t *testing.T, pool *pgxpool.Pool, clock Clock, breakIt, repair string, loop func(ctx context.Context, w *progress.Worker)) {
	t.Helper()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(breakIt)
	tracker := progress.NewTracker()
	tracker.SetClock(clock.Now)
	w := tracker.Worker("worker")
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()
	running.Go(func() { loop(ctx, w) })

	// Until it has looked once, every worker is stalled; that is not what is
	// asked here.
	start := clock.Now()
	passes := func(limit time.Duration, what string, done func() bool) {
		t.Helper()
		for from := clock.Now(); !done(); clock.Advance(5 * time.Second) {
			if clock.Now().Sub(from) > limit {
				t.Fatalf("%s: not after %s of the clock", what, limit)
			}
			// Time for a few looks at each step of the clock.
			time.Sleep(20 * time.Millisecond)
		}
	}
	passes(15*time.Minute, "stalled while its work fails", func() bool {
		return clock.Now().Sub(start) > time.Minute && len(tracker.Stalled()) == 1
	})
	exec(repair)
	passes(15*time.Minute, "recovered once its work succeeds", func() bool { return len(tracker.Stalled()) == 0 })
}
