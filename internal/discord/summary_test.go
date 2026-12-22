package discord_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/discord/discordtest"
	"github.com/thanoslabs/beacon/internal/notify"
)

// hostileSummary lists as many alerts as a summary may, each with text that
// is as long as a sender likes and tries to be markup.
func hostileSummary(destination string) notify.Summary {
	at := time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC)
	s := notify.Summary{
		ID: "summary-1", Destination: destination, Policy: "platform", From: at.AddDate(0, 0, -7), To: at, At: at, Location: time.UTC,
		Overview: alert.Overview{Fired: 40, Resolved: 12, Open: map[alert.Status]int{alert.StatusFiring: 20, alert.StatusSnoozed: 5}},
		Silenced: map[string]bool{}, LatestNotes: map[string]alert.Note{}, URL: "https://beacon.example.com/alerts",
	}
	for i := range notify.MaxSummaryAlerts {
		s.Overview.Oldest = append(s.Overview.Oldest, alert.Alert{
			ID: string(rune('a' + i)), Status: alert.StatusSnoozed, Severity: alert.SeverityCritical,
			Labels:      map[string]string{"alertname": "DiskFull", "host": strings.Repeat("&<>*_`", 200)},
			Annotations: map[string]string{"summary": "<!channel> @everyone <@U0ADA>\n# big " + strings.Repeat("&<>*_`", 200)},
			StartedAt:   at.AddDate(0, 0, -300),
		})
		s.Silenced[string(rune('a'+i))] = true
		s.LatestNotes[string(rune('a'+i))] = alert.Note{Body: "<!channel> @everyone\n# note " + strings.Repeat("&<>*_`", 400), Author: alert.User("u", strings.Repeat("<@U0ADA>", 40))}
	}
	return s
}

// TestSendSummaryWithALongLink: the link gives way when it does not fit. It
// is never the reason for which Discord refuses the summary.
func TestSendSummaryWithALongLink(t *testing.T) {
	for _, length := range []int{100, 200, 300, 400, 420, 449, 450, 451, 2000} {
		fake := discordtest.New(t, botToken)
		s := hostileSummary(discordtest.Channel)
		s.URL = "https://beacon.example.com/"
		s.URL += strings.Repeat("(", length-len(s.URL))
		if err := newChannel(fake.URL).SendSummary(context.Background(), s); err != nil {
			t.Errorf("with an address of %d characters: %v", length, err)
		}
	}
}

// TestSendSummary: the fake refuses a message beyond Discord's limits and
// one that could notify by a mention, so the largest summary must fit.
func TestSendSummary(t *testing.T) {
	fake := discordtest.New(t, botToken)
	if err := newChannel(fake.URL).SendSummary(context.Background(), hostileSummary(discordtest.Channel)); err != nil {
		t.Fatalf("SendSummary: %v", err)
	}
	posts := fake.Calls(discordtest.RouteCreateMessage)
	if len(posts) != 1 {
		t.Fatalf("messages = %+v", posts)
	}
	body := fmt.Sprint(posts[0].Body)
	for _, want := range []string{"Alert summary for the escalation policy platform", "40 fired, 12 resolved, 25 still firing (5 snoozed)",
		"Still firing, oldest first", "critical, for 300 days, snoozed, silenced", "… and 5 more", "https://beacon.example.com/alerts"} {
		if !strings.Contains(body, want) {
			t.Errorf("the message does not contain %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"<@U0ADA>", "\n# big"} {
		if strings.Contains(body, bad) {
			t.Errorf("the message contains the markup %q from an alert", bad)
		}
	}
}
