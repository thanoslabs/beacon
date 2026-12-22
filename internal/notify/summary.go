package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
)

// Summary is a recurring overview of alerts, for one shared destination. It
// is not about an alert group, asks nobody to respond and is never edited.
type Summary struct {
	// ID is the same in every attempt to deliver this summary and differs
	// from that of the one before.
	ID          string
	Destination string
	// Policy is the escalation policy whose alerts it is about, or empty
	// for every alert.
	Policy string
	// From and To are the period, and Location the zone to write it in.
	From, To time.Time
	Location *time.Location
	// At is when the open alerts were read.
	At       time.Time
	Overview alert.Overview
	// Silenced are the identifiers of the listed alerts that a silence
	// matches.
	Silenced map[string]bool
	// InMaintenance are the identifiers of the listed alerts that a
	// maintenance window in force matches.
	InMaintenance map[string]bool
	// Inhibited are the identifiers of the listed alerts that a broader
	// open alert inhibits.
	Inhibited map[string]bool
	// LatestNotes holds the newest note on each listed alert, or on its
	// group, by the alert's identifier.
	LatestNotes map[string]alert.Note
	// URL is where Beacon lists its alerts, or empty.
	URL string
}

// MaxSummaryAlerts is how many open alerts a summary lists. The rest are
// counted.
const MaxSummaryAlerts = 20

// Summarizer is a Channel that can deliver a summary.
type Summarizer interface {
	SendSummary(ctx context.Context, s Summary) error
}

// SendSummary delivers a summary through an integration and counts the
// attempt like that of a notification. lastAttempt says that a failure is
// not tried again.
func (p *Pipeline) SendSummary(ctx context.Context, integrationID string, s Summary, lastAttempt bool) (err error) {
	ch, ok := (*p.channels.Load())[integrationID]
	if !ok {
		// Another replica may have read the configuration that has it.
		return errors.New("no channel is configured for the integration")
	}
	summarizer, ok := ch.(Summarizer)
	if !ok {
		return Permanent(errors.New("the integration cannot deliver a summary"))
	}
	name, typ := p.integration(integrationID)
	start := time.Now()
	defer func() {
		// A channel that panics must not take the worker down with it.
		if r := recover(); r != nil {
			err = fmt.Errorf("channel panicked: %v", r)
		}
		p.sendDuration.WithLabelValues(typ).Observe(time.Since(start).Seconds())
		outcome := OutcomeSuccess
		if err != nil {
			outcome = OutcomeRetryableError
			permanent, _ := Classify(err)
			if permanent {
				outcome = OutcomePermanentError
			}
			if permanent || lastAttempt {
				p.failed.WithLabelValues(name, typ).Inc()
			}
		}
		p.attempts.WithLabelValues(name, typ, outcome).Inc()
	}()
	return summarizer.SendSummary(ctx, s)
}

// Title names the summary. It holds nothing that came from an alert.
func (s Summary) Title() string {
	if s.Policy == "" {
		return "Alert summary"
	}
	return "Alert summary for the escalation policy " + s.Policy
}

// Period is the period as a person writes it, with its zone.
func (s Summary) Period() string {
	loc := s.Location
	if loc == nil {
		loc = time.UTC
	}
	from, to := s.From.In(loc), s.To.In(loc)
	layout := "Mon 2 Jan 15:04"
	if from.Year() != to.Year() {
		layout = "Mon 2 Jan 2006 15:04"
	}
	return from.Format(layout) + " to " + to.Format("Mon 2 Jan 2006 15:04 MST")
}

// StillFiring is how many alerts are not resolved. An alert that someone
// acknowledged or snoozed is still firing at its source, and is the one most
// easily forgotten.
func (s Summary) StillFiring() int {
	n := 0
	for _, count := range s.Overview.Open {
		n += count
	}
	return n
}

// Counts is the line of numbers.
func (s Summary) Counts() string {
	line := fmt.Sprintf("%d fired, %d resolved, %d still firing", s.Overview.Fired, s.Overview.Resolved, s.StillFiring())
	var parts []string
	for _, status := range []alert.Status{alert.StatusAcknowledged, alert.StatusSnoozed} {
		if n := s.Overview.Open[status]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, status))
		}
	}
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	return line
}

// Notes says of a listed alert what its title does not: its severity, for
// how long it has fired, and whether it is silenced or in maintenance.
func (s Summary) Notes(a alert.Alert) string {
	out := string(a.Severity) + ", for " + age(s.At.Sub(a.StartedAt))
	if a.Status != alert.StatusFiring {
		out += ", " + string(a.Status)
	}
	if s.Silenced[a.ID] {
		out += ", silenced"
	}
	if s.InMaintenance[a.ID] {
		out += ", in maintenance"
	}
	if s.Inhibited[a.ID] {
		out += ", inhibited"
	}
	return out
}

// LatestNote is the newest note about a listed alert, as "author: text"
// on one line, or empty. It comes from people and is not escaped.
func (s Summary) LatestNote(a alert.Alert) string {
	n, ok := s.LatestNotes[a.ID]
	if !ok {
		return ""
	}
	author := n.Author.Name
	if author == "" {
		author = "someone"
	}
	return strings.Join(strings.Fields(author+": "+n.Body), " ")
}

// More is the line for the open alerts that are not listed, or empty.
func (s Summary) More() string {
	if n := s.StillFiring() - len(s.Overview.Oldest); n > 0 {
		return fmt.Sprintf("… and %d more", n)
	}
	return ""
}

// age writes a duration in the unit a person would use.
func age(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", d/(24*time.Hour))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", d/time.Hour)
	default:
		return fmt.Sprintf("%d min", max(d, 0)/time.Minute)
	}
}
