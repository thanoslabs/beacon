package notify_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
)

// summarizer is a channel that can deliver summaries.
type summarizer struct {
	channelFunc
	send func(notify.Summary) error
}

func (s summarizer) SendSummary(_ context.Context, sum notify.Summary) error { return s.send(sum) }

func TestSendSummary(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	var answer error
	p := f.pipeline(fastConfig(), summarizer{undelivered, func(notify.Summary) error { return answer }})
	if err := p.SendSummary(ctx, f.integrationID, notify.Summary{}, false); err != nil {
		t.Errorf("SendSummary: %v", err)
	}
	answer = errors.New("no route to host")
	if err := p.SendSummary(ctx, f.integrationID, notify.Summary{}, false); !errors.Is(err, answer) {
		t.Errorf("SendSummary = %v, want the error of the channel", err)
	}

	// Another replica may know an integration that this one has not read yet.
	err := p.SendSummary(ctx, "0b0c5c1e-0000-4000-8000-000000000000", notify.Summary{}, false)
	if permanent, _ := notify.Classify(err); err == nil || permanent {
		t.Errorf("SendSummary through an unknown integration = %v, want an error that is tried again", err)
	}
	p = f.pipeline(fastConfig(), undelivered)
	err = p.SendSummary(ctx, f.integrationID, notify.Summary{}, false)
	if permanent, _ := notify.Classify(err); !permanent {
		t.Errorf("SendSummary through a channel without summaries = %v, want a permanent error", err)
	}
	p = f.pipeline(fastConfig(), summarizer{undelivered, func(notify.Summary) error { panic("boom") }})
	if err := p.SendSummary(ctx, f.integrationID, notify.Summary{}, false); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("SendSummary through a channel that panics = %v", err)
	}
}

func TestSummaryText(t *testing.T) {
	at := time.Date(2026, 3, 9, 14, 0, 0, 0, time.UTC)
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	s := notify.Summary{
		From: at.AddDate(0, 0, -7).Add(time.Hour), To: at, At: at, Location: newYork,
		Overview: alert.Overview{Fired: 3, Resolved: 1, Open: map[alert.Status]int{alert.StatusFiring: 2, alert.StatusSnoozed: 1}, Oldest: make([]alert.Alert, 2)},
		Silenced: map[string]bool{"a": true},
	}
	// The zone changed its clocks between the two.
	if got, want := s.Period(), "Mon 2 Mar 10:00 to Mon 9 Mar 2026 10:00 EDT"; got != want {
		t.Errorf("Period = %q, want %q", got, want)
	}
	if got, want := s.Counts(), "3 fired, 1 resolved, 3 still firing (1 snoozed)"; got != want {
		t.Errorf("Counts = %q, want %q", got, want)
	}
	if got, want := s.More(), "… and 1 more"; got != want {
		t.Errorf("More = %q, want %q", got, want)
	}
	for _, tt := range []struct {
		a    alert.Alert
		want string
	}{
		{alert.Alert{ID: "a", Status: alert.StatusFiring, Severity: alert.SeverityCritical, StartedAt: at.Add(-73 * time.Hour)}, "critical, for 3 days, silenced"},
		{alert.Alert{ID: "b", Status: alert.StatusSnoozed, Severity: alert.SeverityWarning, StartedAt: at.Add(-5 * time.Hour)}, "warning, for 5 hours, snoozed"},
		{alert.Alert{ID: "c", Status: alert.StatusFiring, Severity: alert.SeverityInfo, StartedAt: at.Add(time.Second)}, "info, for 0 min"},
	} {
		if got := s.Notes(tt.a); got != tt.want {
			t.Errorf("Notes = %q, want %q", got, tt.want)
		}
	}
}
