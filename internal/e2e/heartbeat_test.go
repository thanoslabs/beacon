package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestHeartbeat follows a heartbeat source from outside: it arrives with a
// reload, checks in once, stops, is told about in Slack, and resolves its
// alert by checking in again.
func TestHeartbeat(t *testing.T) {
	b := start(t)
	b.reload(strings.Replace(configuration, "sources:\n", `sources:
  - name: backup
    type: heartbeat
    token: {env: BEACON_SOURCE_TOKEN}
    heartbeat: {interval: 10s, grace: 1s}
    labels: {severity: critical}
`, 1), 1)

	if code, res := b.webhookTo("backup", ""); code != http.StatusOK || res["result"] != "checked_in" {
		t.Fatalf("check-in = %d %v", code, res)
	}
	b.message("the missed heartbeat in Slack", contains("*Firing* · critical", "backup has not checked in since"))

	code, res := b.webhookTo("backup", "")
	if code != http.StatusOK || res["result"] != "resolved" {
		t.Fatalf("the check-in after the miss = %d %v, want the alert resolved", code, res)
	}
	b.message("the recovery in Slack", contains("*Resolved*", "Resolved by the source"))
	got := strings.Join(b.timeline(res["alert_id"], 7), ", ")
	for _, want := range []string{"fired by source, heartbeat_missed by system", "heartbeat_recovered by source, resolved by source"} {
		if !strings.Contains(got, want) {
			t.Errorf("timeline = %s, want %s in it", got, want)
		}
	}
}
