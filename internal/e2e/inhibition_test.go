package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestInhibition: with a rule that a reload adds, an alert of a host that is
// down is stored and pages nobody, the timeline says what holds it back, and
// once the host's alert resolves, the alert that still fires pages.
func TestInhibition(t *testing.T) {
	b := start(t)
	logs := b.reload(configuration+`inhibition_rules:
  - name: host-down
    source:
      match: {alertname: HostDown}
    target:
      match_re: {severity: "critical|warning"}
    equal: [host]
`, 1)
	if !strings.Contains(logs, `"msg":"inhibition rule configured","rule":"host-down"`) {
		t.Fatalf("the rule is not in the logs:\n%s", logs)
	}
	const hostDown = `{"labels": {"alertname": "HostDown", "host": "db1", "severity": "critical"}}`
	if code, res := b.webhook(hostDown); code != http.StatusCreated {
		t.Fatalf("webhook = %d %v", code, res)
	}
	b.message("the host is down", contains("HostDown", "db1"))

	code, res := b.webhook(diskFull)
	if code != http.StatusCreated {
		t.Fatalf("webhook = %d %v", code, res)
	}
	if events := b.timeline(res["alert_id"], 2); strings.Join(events, ",") != "fired by source,notification_inhibited by system" {
		t.Fatalf("timeline = %v, want the inhibition to hold the page back", events)
	}
	for _, m := range b.slack.Messages() {
		if strings.Contains(m.JSON(), "DiskFull") {
			t.Fatalf("Slack was told about the inhibited alert: %s", m.JSON())
		}
	}

	if code, res := b.webhook(`{"status": "resolved", "labels": {"alertname": "HostDown", "host": "db1", "severity": "critical"}}`); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("resolve = %d %v", code, res)
	}
	b.waitFor("the disk after the host came back", func() bool {
		for _, m := range b.slack.Messages() {
			if contains("DiskFull", "db1", "*Firing*")(m) {
				return true
			}
		}
		return false
	})
}
