package progress_test

import (
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/progress"
)

func TestStalled(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	tracker := progress.NewTracker()
	tracker.SetClock(func() time.Time { return now })
	steps, groups := tracker.Worker("escalation steps"), tracker.Worker("group notifications")
	stalled := func() string { return strings.Join(tracker.Stalled(), ", ") }

	if got := stalled(); got != "escalation steps, group notifications" {
		t.Errorf("before any pass, stalled = %q, want both", got)
	}
	steps.Passed()
	groups.Passed()
	now = now.Add(progress.StalledAfter)
	if got := stalled(); got != "" {
		t.Errorf("at the limit, stalled = %q, want none", got)
	}
	groups.Passed()
	now = now.Add(time.Second)
	if got := stalled(); got != "escalation steps" {
		t.Errorf("past the limit, stalled = %q, want the one that stopped", got)
	}
	steps.Passed()
	if got := stalled(); got != "" {
		t.Errorf("after another pass, stalled = %q, want none", got)
	}
	(*progress.Worker)(nil).Passed() // must not panic
}
