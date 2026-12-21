package e2e_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestMaintenanceWindowOfTheFiles: a window that a reload adds keeps the
// alert it matches from paging, the timeline says so, and the reload that
// removes the window lets the alert page at once rather than at the end the
// window had.
func TestMaintenanceWindowOfTheFiles(t *testing.T) {
	b := start(t)
	begun := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	withWindow := configuration + `maintenance_windows:
  - name: disk-swap
    reason: swapping the disk
    match: {host: db1}
    starts_at: ` + begun + `
    duration: 2h
`
	logs := b.reload(withWindow, 1)
	if !strings.Contains(logs, `"msg":"maintenance window configured","window":"disk-swap"`) {
		t.Fatalf("the window is not in the logs:\n%s", logs)
	}
	code, res := b.webhook(diskFull)
	if code != http.StatusCreated {
		t.Fatalf("webhook = %d %v", code, res)
	}
	alertID := res["alert_id"]
	if events := b.timeline(alertID, 2); strings.Join(events, ",") != "fired by source,notification_in_maintenance by system" {
		t.Fatalf("timeline = %v, want the window to hold the page back", events)
	}
	var waiting []string
	if err := b.db.QueryRow(context.Background(), `SELECT g.waiting_for FROM alert_groups g JOIN alerts a ON a.group_id = g.id WHERE a.id = $1`, alertID).Scan(&waiting); err != nil ||
		strings.Join(waiting, ",") != "maintenance:config:disk-swap" {
		t.Fatalf("the group waits for %v, %v", waiting, err)
	}
	if msgs := b.slack.Messages(); len(msgs) != 0 {
		t.Fatalf("Slack has %d messages during the window", len(msgs))
	}

	b.reload(configuration, 2)
	b.message("the alert after the window left the files", contains("*Firing*", "db1"))
}
