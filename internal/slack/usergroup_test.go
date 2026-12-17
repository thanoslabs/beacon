package slack

import (
	"slices"
	"strings"
	"testing"

	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

func TestSetUserGroup(t *testing.T) {
	const token = "xoxb-test-bot-token-marker-93ab"
	fake := slacktest.New(t, token)
	fake.AddUser("ada@example.com", "U0ADA")
	fake.AddUser("grace@example.com", "U0GRACE")
	fake.AddUserGroup("S0ONCALL", "U0GRACE")
	client := NewClient(fake.URL, config.NewSecret(config.SecretRef{}, token))

	if err := client.SetUserGroup(t.Context(), "S0ONCALL", []string{"U0ADA", "U0GRACE"}); err != nil {
		t.Fatal(err)
	}
	if got := fake.UserGroup("S0ONCALL"); !slices.Equal(got, []string{"U0ADA", "U0GRACE"}) {
		t.Errorf("members = %v", got)
	}

	for name, tc := range map[string]struct {
		group, user string
		failure     string
		want        string
	}{
		"no such group":         {group: "S0OTHER", user: "U0ADA", want: "no user group with this ID"},
		"not a member":          {group: "S0ONCALL", user: "U0STRANGER", want: "invalid_users"},
		"the scope is missing":  {group: "S0ONCALL", user: "U0ADA", failure: "missing_scope", want: "usergroups:write"},
		"only admins may":       {group: "S0ONCALL", user: "U0ADA", failure: "permission_denied", want: "allow everyone"},
		"the plan has no group": {group: "S0ONCALL", user: "U0ADA", failure: "plan_upgrade_required", want: "paid plan"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.failure != "" {
				fake.Fail("usergroups.users.update", slacktest.Failure{Error: tc.failure})
			}
			err := client.SetUserGroup(t.Context(), tc.group, []string{tc.user})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), token) {
				t.Errorf("error = %v, want one with %q", err, tc.want)
			}
			if permanent, _ := notify.Classify(err); !permanent {
				t.Errorf("%v is not permanent", err)
			}
		})
	}
}
