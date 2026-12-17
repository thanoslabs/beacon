package cli

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// TestSummariesOfTheConfigurationAreSent runs the server with a summary of
// the whole instance and one of a policy, lets a week pass for both, and
// reads them in Slack.
func TestSummariesOfTheConfigurationAreSent(t *testing.T) {
	const token = "source-token-marker-7c2e41d0"
	const cfg = `sources: [{name: default, type: webhook, token: {env: BEACON_SOURCE_TOKEN}}]
integrations: [{name: slack, type: slack, slack: {bot_token: {env: BEACON_SLACK_BOT_TOKEN}, signing_secret: {env: BEACON_SLACK_SIGNING_SECRET}}}]
escalation_policies:
  - name: default
    steps: [{notify: [{integration: slack, channel: C0ALERTS}], timeout: 1h}]
  - name: quiet
    summary: {integration: slack, channel: C0ALERTS, period: 2d, time: "18:00", time_zone: Europe/London}
    steps: [{notify: [{integration: slack, channel: C0ALERTS}], timeout: 1h}]
routing: {group_wait: 0s, default: {escalation_policy: default}}
summary: {integration: slack, channel: C0ALERTS}
auth: {public_url: "https://beacon.example.com", bootstrap_admin: {password_hash: {env: BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH}}}
`
	fake := slacktest.New(t, "xoxb-test")
	dbURL := postgrestest.NewURL(t)
	srv := startServe(t, map[string]string{
		"BEACON_DATABASE_URL": dbURL, "BEACON_CONFIG": writeConfig(t, cfg), "BEACON_SOURCE_TOKEN": token, "BEACON_SLACK_API_URL": fake.URL,
		"BEACON_SLACK_BOT_TOKEN": "xoxb-test", "BEACON_SLACK_SIGNING_SECRET": "signing-secret",
		"BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH": "$2a$10$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W",
	})
	pool, err := pgxpool.New(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// The defaults: a week that ends on a Monday at 09:00 UTC. And those of
	// the policy: two days that end at 18:00 in London.
	var whole, ofPolicy bool
	if err := pool.QueryRow(t.Context(), `SELECT
		(SELECT to_char(period_end AT TIME ZONE 'UTC', 'FMDay HH24:MI') = 'Monday 09:00' AND next_attempt_at = period_end + interval '1 minute' AND period_end - period_start = interval '7 days'
			FROM alert_summaries WHERE escalation_policy_id IS NULL),
		(SELECT to_char(period_end AT TIME ZONE 'Europe/London', 'HH24:MI') = '18:00' AND (period_end AT TIME ZONE 'Europe/London')::date - (period_start AT TIME ZONE 'Europe/London')::date = 2
			FROM alert_summaries s JOIN escalation_policies p ON p.id = s.escalation_policy_id WHERE p.name = 'quiet')`).Scan(&whole, &ofPolicy); err != nil || !whole || !ofPolicy {
		t.Fatalf("the timers are not those of the configuration: %v, %v, %v", whole, ofPolicy, err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.baseURL+"/api/v1/ingest/default", strings.NewReader(`{"labels": {"alertname": "DiskFull", "severity": "critical"}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close() //nolint:errcheck,gosec // test cleanup
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("fire = %d", resp.StatusCode)
	}

	// The period of both ended a moment ago.
	if _, err := pool.Exec(t.Context(), `UPDATE alert_summaries SET period_start = now() - interval '7 days', period_end = now(), next_attempt_at = now()`); err != nil {
		t.Fatal(err)
	}
	var messages string
	waitFor(t, "both summaries", func() bool {
		messages = ""
		for _, call := range fake.Calls("chat.postMessage") {
			messages += fmt.Sprintln(call.Body)
		}
		return strings.Count(messages, "text:Alert summary") == 2
	})
	for _, want := range []string{"Alert summary: 1 fired, 0 resolved, 1 still firing", "Alert summary for the escalation policy quiet: 0 fired, 0 resolved, 0 still firing",
		"<https://beacon.example.com/alerts|Open in Beacon>"} {
		if !strings.Contains(messages, want) {
			t.Errorf("no message contains %q:\n%s", want, messages)
		}
	}
}
