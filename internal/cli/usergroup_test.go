package cli

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// TestSlackUserGroupFollowsTheConfiguration runs the server with two
// schedules that name one user group. Both people are found in Slack by
// their email address and put into the group, and somebody whose
// schedule names no group is not.
func TestSlackUserGroupFollowsTheConfiguration(t *testing.T) {
	const cfg = `integrations: [{name: slack, type: slack, slack: {bot_token: {env: BEACON_SLACK_BOT_TOKEN}, signing_secret: {env: BEACON_SLACK_SIGNING_SECRET}}}]
teams: [{name: database}]
schedules:
  - name: primary
    team: database
    time_zone: UTC
    rotation: {members: [ada@example.com], shift_length: 1d, handoff: {time: "09:00"}}
    slack_user_group: {integration: slack, id: S0DATABASE}
  - name: secondary
    team: database
    time_zone: UTC
    rotation: {members: [grace@example.com], shift_length: 1d, handoff: {time: "09:00"}}
    slack_user_group: {integration: slack, id: S0DATABASE}
  - name: other
    team: database
    time_zone: UTC
    rotation: {members: [linus@example.com], shift_length: 1d, handoff: {time: "09:00"}}
`
	fake := slacktest.New(t, "xoxb-test")
	fake.AddUserGroup("S0DATABASE", "U0SOMEBODY")
	pool := postgrestest.NewMigrated(t)
	for name, id := range map[string]string{"ada": "U0ADA", "grace": "U0GRACE", "linus": "U0LINUS"} {
		fake.AddUser(name+"@example.com", id)
		if _, err := pool.Exec(t.Context(), `INSERT INTO users (email, oidc_issuer, oidc_subject) VALUES ($1, 'https://id.example.com', $1)`, name+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	srv := startServe(t, map[string]string{
		"BEACON_DATABASE_URL": pool.Config().ConnString(), "BEACON_CONFIG": writeConfig(t, cfg), "BEACON_SLACK_API_URL": fake.URL,
		"BEACON_SLACK_BOT_TOKEN": "xoxb-test", "BEACON_SLACK_SIGNING_SECRET": "signing-secret",
	})
	waitFor(t, "the members of the group", func() bool {
		return slices.Equal(fake.UserGroup("S0DATABASE"), []string{"U0ADA", "U0GRACE"})
	})
	waitFor(t, "the metric", func() bool {
		resp, err := http.Get(srv.baseURL + "/metrics")
		if err != nil {
			return false
		}
		body := new(strings.Builder)
		_ = resp.Write(body)
		resp.Body.Close() //nolint:errcheck,gosec // test cleanup
		return strings.Contains(body.String(), `beacon_slack_user_group_updates_total{integration="slack",result="success"} 1`)
	})
}
