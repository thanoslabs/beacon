package slack_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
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
			Labels:      map[string]string{"alertname": "DiskFull", "host": "db\n🔴 forged by a label " + strings.Repeat("&<>*_`", 200)},
			Annotations: map[string]string{"summary": "<!channel> @everyone <@U0ADA>\n🔴 forged by the title\r\n# big " + strings.Repeat("&<>*_`", 200)},
			StartedAt:   at.AddDate(0, 0, -300),
		})
		s.Silenced[string(rune('a'+i))] = true
		s.LatestNotes[string(rune('a'+i))] = alert.Note{Body: "<!channel> @everyone\n# note " + strings.Repeat("&<>*_`", 400), Author: alert.User("u", strings.Repeat("<@U0ADA>", 40))}
	}
	return s
}

// TestSendSummary: the fake refuses a message beyond the limits of Block
// Kit, so the largest summary there is must fit.
func TestSendSummary(t *testing.T) {
	fake := slacktest.New(t, botToken)
	if err := newChannel(fake.URL).SendSummary(context.Background(), hostileSummary("#alerts")); err != nil {
		t.Fatalf("SendSummary: %v", err)
	}
	posts := fake.Calls("chat.postMessage")
	if len(posts) != 1 || posts[0].Body["channel"] != "alerts" {
		t.Fatalf("chat.postMessage calls = %+v", posts)
	}
	if got, want := posts[0].Body["text"], "Alert summary for the escalation policy platform: 40 fired, 12 resolved, 25 still firing (5 snoozed)"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	body := fmt.Sprint(posts[0].Body)
	for _, want := range []string{"Mon 2 Mar 09:00 to Mon 9 Mar 2026 09:00 UTC", "Still firing, oldest first", "critical, for 300 days, snoozed, silenced", ":memo: &lt;@U0ADA&gt;", "… and 5 more", "<https://beacon.example.com/alerts|Open in Beacon>"} {
		if !strings.Contains(body, want) {
			t.Errorf("the message does not contain %q:\n%s", want, body)
		}
	}
	for _, bad := range []string{"<!channel>", "<@U0ADA>", "\n🔴 forged", "\n# big", "\r"} {
		if strings.Contains(body, bad) {
			t.Errorf("the message contains %q from an alert", bad)
		}
	}
	if strings.Contains(body, "button") {
		t.Errorf("a summary has no buttons:\n%s", body)
	}
}

func TestSendSummaryWithNothingOpen(t *testing.T) {
	fake := slacktest.New(t, botToken)
	s := hostileSummary("#alerts")
	s.Policy, s.URL, s.Overview = "", "", alert.Overview{}
	if err := newChannel(fake.URL).SendSummary(context.Background(), s); err != nil {
		t.Fatalf("SendSummary: %v", err)
	}
	body := fmt.Sprint(fake.Calls("chat.postMessage")[0].Body)
	if !strings.Contains(body, "Alert summary: 0 fired, 0 resolved, 0 still firing") || strings.Contains(body, "oldest first") {
		t.Errorf("message = %s", body)
	}
}
