package email_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/email/mailpittest"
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
		s.LatestNotes[string(rune('a'+i))] = alert.Note{Body: "<script>alert(1)</script>\r\nBcc: x@example.invalid " + strings.Repeat("&", 400), Author: alert.User("u", "Grace")}
	}
	return s
}

func TestSendSummary(t *testing.T) {
	server := mailpittest.New(t)
	ch := toMailpit(server, mailpittest.Password)
	to := mailpittest.Address(t, "ops")
	if err := ch.SendSummary(context.Background(), hostileSummary(to)); err != nil {
		t.Fatalf("SendSummary: %v", err)
	}
	m := server.Wait(t, to, 1)[0]
	if m.Subject != "[SUMMARY] Alert summary for the escalation policy platform" {
		t.Errorf("subject = %q", m.Subject)
	}
	for _, want := range []string{"Mon 2 Mar 09:00 to Mon 9 Mar 2026 09:00 UTC", "40 fired, 12 resolved, 25 still firing (5 snoozed)",
		"Still firing, oldest first:", "critical, for 300 days, snoozed, silenced. Latest note: Grace: <script>alert(1)</script> Bcc: x@example.invalid &&", "… and 5 more", "Open in Beacon: https://beacon.example.com/alerts",
		"because the configuration asks for a summary of alerts"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the text does not contain %q:\n%s", want, m.Text)
		}
	}
	if strings.Contains(m.HTML, "<!channel>") || strings.Contains(m.HTML, "<@U0ADA>") || strings.Contains(m.HTML, "<script>") {
		t.Errorf("the HTML form holds markup from an alert:\n%s", m.HTML)
	}
	// A summary answers no earlier message: it is about no group.
	if len(m.Headers["In-Reply-To"]) != 0 || len(m.Headers["References"]) != 0 {
		t.Errorf("the summary answers another message: %v", m.Headers)
	}
}
