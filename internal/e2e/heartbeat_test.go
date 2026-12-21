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
	// Other events of the group, such as a notification or a step of its
	// policy, are written by other transactions and may fall between these,
	// so only their order is checked.
	got := b.timeline(res["alert_id"], 4)
	if !inOrder(got, "fired by source", "heartbeat_missed by system", "heartbeat_recovered by source", "resolved by source") {
		t.Errorf("timeline = %s, want fired, heartbeat_missed, heartbeat_recovered and resolved in that order", strings.Join(got, ", "))
	}
}

// inOrder reports whether every one of want is among events, in the order
// given, whatever else lies between them.
func inOrder(events []string, want ...string) bool {
	for _, e := range events {
		if len(want) > 0 && e == want[0] {
			want = want[1:]
		}
	}
	return len(want) == 0
}
