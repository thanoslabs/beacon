package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/api/apitest"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// openAPIConfig has something of every kind, so that every route has
// something to answer.
const openAPIConfig = `sources:
  - name: default
    type: webhook
    token: {env: BEACON_SOURCE_TOKEN}
    labels: {env: test}
  - name: backup
    type: heartbeat
    token: {env: BEACON_SOURCE_TOKEN}
    heartbeat: {interval: 1d, grace: 2h}
integrations:
  - name: slack
    type: slack
    slack: {bot_token: {env: BEACON_SLACK_BOT_TOKEN}, signing_secret: {env: BEACON_SLACK_SIGNING_SECRET}}
  - name: tickets
    type: webhook
    webhook: {url: "http://127.0.0.1:1/hook?token=x", signing_secret: {env: BEACON_HOOK_SIGNING_SECRET}, headers: {X-Team: platform}}
teams:
  - name: platform
    display_name: Platform
    members: [ada@example.com]
    groups: [platform-engineers]
schedules:
  - name: primary
    team: platform
    time_zone: Europe/London
    rotation: {members: [ada@example.com, bootstrap-admin@beacon.invalid], shift_length: 1w, handoff: {day: monday, time: "09:00"}}
    slack_user_group: {integration: slack, id: S0PRIMARY}
escalation_policies:
  - name: default
    repeat: 1
    steps:
      - notify:
          - channel: C0ALERTS
            integration: slack
          - schedule: primary
          - team: platform
          - user: ada@example.com
            via: [slack]
          - integration: tickets
        timeout: 5m
routing:
  group_wait: 0s
  group_interval: 1s
  default: {team: platform, escalation_policy: default}
  rules:
    - name: database
      match: {team: dba}
      match_re: {severity: "critical|page"}
      service: postgres
      escalation_policy: default
inhibition_rules:
  - name: host-down
    source: {match: {alertname: HostDown}}
    target: {match: {alertname: DiskFull}}
    equal: [host]
auth:
  public_url: http://127.0.0.1:18080
  bootstrap_admin: {password_hash: {env: BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH}}
`

// notChecked are the operations of which this test checks no successful
// answer, each with the reason. Everything else must be seen to succeed.
var notChecked = map[string]string{
	"GET /auth/login":    "a success is a redirect to an identity provider, which this test does not have; internal/e2e signs in through Dex",
	"GET /auth/callback": "as for /auth/login",
	"POST /api/v1/me/identities/{integration}/link-code": "needs a person who signed in through an identity provider; TestLinkCodeAPI in internal/identity checks its answer against the description",
	"POST /api/v1/me/calendar-feeds":                     "as for the link code; internal/calendar checks its answer, and that of a feed",
	"GET /api/v1/calendar-feeds/{token}":                 "as for the route that issues one",
	"DELETE /api/v1/me/identities/{integration}":         "as for the link code",
}

// TestAnswersMatchTheOpenAPIDescription uses every route of the real server
// and checks each answer against the OpenAPI description: the status must
// be described, and the body must have the fields the schema says and no
// others. With TestRoutes, which holds the routes and the description to the
// same list, this is what keeps the description from drifting.
func TestAnswersMatchTheOpenAPIDescription(t *testing.T) {
	const (
		sourceToken   = "source-token-marker-7c2e41d0"
		signingSecret = "signing-secret-marker-e07b"
		password      = "openapi-test-password"
	)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 10)
	if err != nil {
		t.Fatal(err)
	}
	fake := slacktest.New(t, "xoxb-bot-token-marker-55d1")
	path := writeConfig(t, openAPIConfig)
	dbURL := postgrestest.NewURL(t)
	srv := startServe(t, map[string]string{
		"BEACON_DATABASE_URL": dbURL, "BEACON_CONFIG": path, "BEACON_SOURCE_TOKEN": sourceToken,
		"BEACON_SLACK_BOT_TOKEN": "xoxb-bot-token-marker-55d1", "BEACON_SLACK_SIGNING_SECRET": signingSecret, "BEACON_SLACK_API_URL": fake.URL,
		"BEACON_HOOK_SIGNING_SECRET": "hook-signing-secret-marker-4d1a", "BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH": string(hash),
	})
	spec := apitest.Load(t)
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// call sends a request, checks the answer against the description, and
	// returns the status and the decoded body.
	call := func(method, target, token, body string, headers ...string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(method, srv.baseURL+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		defer resp.Body.Close() //nolint:errcheck // test cleanup
		raw, _ := io.ReadAll(resp.Body)
		op, ok := spec.Match(method, target)
		if !ok {
			t.Fatalf("%s %s is not in the OpenAPI description", method, target)
		}
		if err := spec.Check(op, resp.StatusCode, resp.Header.Get("Content-Type"), raw); err != nil {
			t.Error(err)
		}
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		return resp.StatusCode, decoded
	}
	// want fails the test when a step of the walk did not go as planned,
	// which would leave later answers unchecked.
	want := func(what string, got int, body map[string]any, status int) map[string]any {
		t.Helper()
		if got != status {
			t.Fatalf("%s = %d %v, want %d", what, got, body, status)
		}
		return body
	}

	// Machines.
	for _, target := range []string{"/healthz", "/readyz", "/metrics", "/api/v1/openapi.json", "/api/v1/openapi.yaml", "/auth/methods"} {
		code, body := call("GET", target, "", "")
		want("GET "+target, code, body, http.StatusOK)
	}
	fire := func(host string) string {
		t.Helper()
		code, body := call("POST", "/api/v1/ingest/default", sourceToken, `{"labels": {"alertname": "DiskFull", "host": "`+host+`", "severity": "critical"}, "annotations": {"summary": "Disk is full"}}`)
		return want("fire", code, body, http.StatusCreated)["alert_id"].(string)
	}
	one, two, three := fire("db1"), fire("db2"), fire("db3")
	// The group is told about before anyone acts, so that the timelines
	// below hold notification and escalation events too.
	waitFor(t, "the group to be told about", func() bool { return len(fake.Messages()) > 0 })
	code, body := call("POST", "/api/v1/ingest/default", sourceToken, `{"status": "resolved", "labels": {"alertname": "DiskFull", "host": "db3", "severity": "critical"}}`)
	want("resolve from the source", code, body, http.StatusOK)
	code, body = call("POST", "/api/v1/ingest/backup", sourceToken, "")
	want("check in", code, body, http.StatusOK)
	call("POST", "/api/v1/ingest/default", sourceToken, `{"labels": {}}`)
	call("POST", "/api/v1/ingest/default", "wrong-token", `{}`)
	// What a chat service sends: signed by Slack, and of a kind Beacon has
	// no use for, which it still has to accept.
	interaction := url.Values{"payload": {`{"type": "view_submission"}`}}.Encode()
	timestamp, signature := slacktest.Sign(signingSecret, time.Now(), []byte(interaction))
	code, body = call("POST", "/api/v1/integrations/slack/interactions", "", interaction, "Content-Type", "application/x-www-form-urlencoded", "X-Slack-Request-Timestamp", timestamp, "X-Slack-Signature", signature)
	want("a signed interaction", code, body, http.StatusOK)
	call("POST", "/api/v1/integrations/slack/interactions", "", interaction, "Content-Type", "application/x-www-form-urlencoded")

	// Without a credential every other route answers the same error.
	call("GET", "/api/v1/alerts", "", "")
	call("GET", "/auth/login", "", "")
	call("POST", "/auth/bootstrap", "", `{"password": "wrong"}`)
	code, body = call("POST", "/auth/bootstrap", "", `{"password": "`+password+`"}`)
	want("bootstrap sign-in", code, body, http.StatusOK)

	// Access: the session, tokens, chat accounts.
	code, body = call("GET", "/api/v1/me", "", "")
	want("me", code, body, http.StatusOK)
	code, body = call("POST", "/api/v1/tokens", "", `{"name": "ci", "role": "member", "expires_in": "30d"}`)
	created := want("create a token", code, body, http.StatusCreated)
	member := created["token"].(string)
	call("POST", "/api/v1/tokens", "", `{"name": "", "role": "owner"}`)
	call("GET", "/api/v1/tokens", member, "")
	code, body = call("GET", "/api/v1/tokens?limit=1", "", "")
	want("list tokens", code, body, http.StatusOK)
	code, body = call("GET", "/api/v1/me", member, "")
	want("me, as a token", code, body, http.StatusOK)
	code, body = call("GET", "/api/v1/me/identities", "", "")
	want("identities", code, body, http.StatusOK)
	call("POST", "/api/v1/me/identities/slack/link-code", "", "")
	call("DELETE", "/api/v1/me/identities/nope", "", "")
	code, body = call("GET", "/api/v1/me/calendar-feeds", "", "")
	want("calendar feeds", code, body, http.StatusOK)
	call("POST", "/api/v1/me/calendar-feeds", "", `{}`)
	call("GET", "/api/v1/calendar-feeds/nope", "", "")

	// Alerts.
	for _, target := range []string{"/api/v1/alerts", "/api/v1/alerts?status=open&severity=critical&limit=1", "/api/v1/alerts/" + one, "/api/v1/alerts/" + one + "/timeline", "/api/v1/alerts/" + three + "/timeline?limit=1"} {
		code, body := call("GET", target, member, "")
		want("GET "+target, code, body, http.StatusOK)
	}
	code, body = call("GET", "/api/v1/mood", member, "")
	want("GET /api/v1/mood", code, body, http.StatusOK)
	call("GET", "/api/v1/mood?x=1", member, "")
	call("GET", "/api/v1/alerts?status=nope", member, "")
	call("GET", "/api/v1/alerts/not-an-id", member, "")
	code, body = call("POST", "/api/v1/alerts/"+one+"/acknowledge", member, "")
	acked := want("acknowledge", code, body, http.StatusOK)
	call("POST", "/api/v1/alerts/"+one+"/acknowledge", member, "")
	code, body = call("POST", "/api/v1/alerts/"+one+"/snooze", "", `{"duration": "1h"}`)
	want("snooze", code, body, http.StatusOK)
	call("POST", "/api/v1/alerts/"+one+"/snooze", "", `{}`)
	code, body = call("POST", "/api/v1/alerts/"+one+"/resolve", "", "")
	want("resolve", code, body, http.StatusOK)
	group := "/api/v1/alert-groups/" + acked["group_id"].(string)
	code, body = call("GET", group, member, "")
	want("group", code, body, http.StatusOK)
	code, body = call("POST", group+"/acknowledge", member, "")
	want("acknowledge the group", code, body, http.StatusOK)
	code, body = call("POST", group+"/snooze", member, `{"until": "`+time.Now().Add(time.Hour).Format(time.RFC3339)+`"}`)
	want("snooze the group", code, body, http.StatusOK)
	code, body = call("POST", group+"/resolve", member, "")
	want("resolve the group", code, body, http.StatusOK)
	call("POST", group+"/resolve", member, "")
	call("GET", "/api/v1/alert-groups/11111111-2222-4333-8444-555555555555", member, "")
	// The timeline of an alert that was told about, with its notification
	// and escalation events.
	code, body = call("GET", "/api/v1/alerts/"+two+"/timeline", member, "")
	want("timeline", code, body, http.StatusOK)

	// Notes: on an alert by the admin, on its group by the token, which
	// only their authors change.
	code, body = call("POST", "/api/v1/alerts/"+two+"/notes", "", `{"body": "rebooting db1"}`)
	note := want("add a note", code, body, http.StatusCreated)
	noteID := note["id"].(string)
	code, body = call("POST", "/api/v1/alert-groups/"+acked["group_id"].(string)+"/notes", member, `{"body": "the whole rack"}`)
	groupNoteID := want("add a note to a group", code, body, http.StatusCreated)["id"].(string)
	call("POST", "/api/v1/alerts/"+two+"/notes", "", `{"body": ""}`)
	call("POST", "/api/v1/alerts/"+two+"/notes", "", `{"text": "x"}`)
	call("POST", "/api/v1/alerts/not-an-id/notes", "", `{"body": "x"}`)
	code, body = call("GET", "/api/v1/alerts/"+two+"/notes", member, "")
	if want("notes of an alert", code, body, http.StatusOK); len(body["notes"].([]any)) != 2 {
		t.Errorf("notes of the alert = %v, want its own and its group's", body)
	}
	code, body = call("GET", "/api/v1/alert-groups/"+acked["group_id"].(string)+"/notes", "", "")
	want("notes of a group", code, body, http.StatusOK)
	call("GET", "/api/v1/alert-groups/nope/notes", "", "")
	code, body = call("PATCH", "/api/v1/notes/"+noteID, member, `{"body": "not mine"}`)
	want("edit somebody else's note", code, body, http.StatusForbidden)
	code, body = call("PATCH", "/api/v1/notes/"+noteID, "", `{"body": "rebooted db1"}`)
	want("edit a note", code, body, http.StatusOK)
	code, body = call("DELETE", "/api/v1/notes/"+noteID, member, "")
	want("delete somebody else's note", code, body, http.StatusForbidden)
	code, _ = call("DELETE", "/api/v1/notes/"+noteID, "", "")
	if code != http.StatusNoContent {
		t.Errorf("delete a note = %d, want 204", code)
	}
	call("DELETE", "/api/v1/notes/"+noteID, "", "")
	// An admin deletes anybody's note, and purges what the timeline kept.
	if code, _ = call("DELETE", "/api/v1/notes/"+groupNoteID, "", ""); code != http.StatusNoContent {
		t.Errorf("an admin deletes somebody else's note = %d, want 204", code)
	}
	code, body = call("POST", "/api/v1/notes/"+noteID+"/purge", member, "")
	want("a member purges a note", code, body, http.StatusForbidden)
	if code, _ = call("POST", "/api/v1/notes/"+noteID+"/purge", "", ""); code != http.StatusNoContent {
		t.Errorf("purge a note = %d, want 204", code)
	}
	call("POST", "/api/v1/notes/"+noteID+"/purge", "", "")

	// What the configuration defines, as a member and as an admin.
	for _, target := range []string{
		"/api/v1/sources", "/api/v1/sources/default", "/api/v1/sources/backup", "/api/v1/integrations", "/api/v1/integrations/slack", "/api/v1/integrations/tickets",
		"/api/v1/escalation-policies", "/api/v1/escalation-policies/default", "/api/v1/routing", "/api/v1/inhibition-rules", "/api/v1/inhibition-rules/host-down", "/api/v1/teams", "/api/v1/teams/platform",
		"/api/v1/teams/platform/on-call", "/api/v1/users", "/api/v1/users?role=admin&limit=1",
		"/api/v1/schedules", "/api/v1/schedules/primary", "/api/v1/schedules/primary/shifts", "/api/v1/schedules/primary/overrides?past=true",
	} {
		for _, token := range []string{member, ""} {
			code, body := call("GET", target, token, "")
			want("GET "+target, code, body, http.StatusOK)
		}
	}
	// Search, as a member and as an admin, finds alerts, notes and what the
	// files define, and answers no credential to either.
	for _, query := range []string{"db", "rebooted", "platform", "default", "slack", "tickets", "host-down", "primary", "ada", "token", "marker", "x"} {
		var answers []string
		for _, token := range []string{member, ""} {
			code, body := call("GET", "/api/v1/search?q="+url.QueryEscape(query), token, "")
			want("search "+query, code, body, http.StatusOK)
			raw, _ := json.Marshal(body)
			for _, secret := range []string{sourceToken, signingSecret, "xoxb-bot-token-marker-55d1", "hook-signing-secret-marker-4d1a", "token=x", member} {
				if strings.Contains(string(raw), secret) {
					t.Errorf("search %q answers a credential: %s", query, raw)
				}
			}
			answers = append(answers, string(raw))
		}
		if answers[0] != answers[1] {
			t.Errorf("search %q answers a member and an admin differently:\n%s\n%s", query, answers[0], answers[1])
		}
	}
	code, body = call("GET", "/api/v1/search?q=platform", member, "")
	if results, _ := body["results"].([]any); code != http.StatusOK || len(results) == 0 {
		t.Errorf("search found nothing: %v", body)
	}
	call("GET", "/api/v1/search", member, "")
	call("GET", "/api/v1/search?q=x&limit=99", member, "")
	for _, target := range []string{"/api/v1/sources/nope", "/api/v1/inhibition-rules/nope", "/api/v1/teams/nope", "/api/v1/teams/nope/on-call", "/api/v1/schedules/nope", "/api/v1/users?limit=0", "/api/v1/schedules/primary/shifts?from=yesterday"} {
		call("GET", target, member, "")
	}

	// Silences and overrides.
	const matchers = `"matchers": [{"label": "alertname", "operator": "=", "value": "DiskFull"}]`
	code, body = call("POST", "/api/v1/silences/preview", member, `{`+matchers+`}`)
	want("preview", code, body, http.StatusOK)
	code, body = call("POST", "/api/v1/silences", member, `{`+matchers+`, "duration": "1h", "comment": "replacing the disk"}`)
	silence := want("create a silence", code, body, http.StatusCreated)["id"].(string)
	call("POST", "/api/v1/silences", "", `{"matchers": []}`)
	code, body = call("POST", "/api/v1/silences", "", `{`+matchers+`, "duration": "1h", "comment": "by a person"}`)
	want("create a silence in the browser", code, body, http.StatusCreated)
	for _, target := range []string{"/api/v1/silences", "/api/v1/silences?expired=true&limit=1", "/api/v1/silences/" + silence} {
		code, body := call("GET", target, member, "")
		want("GET "+target, code, body, http.StatusOK)
	}
	code, body = call("DELETE", "/api/v1/silences/"+silence, member, "")
	want("expire a silence", code, body, http.StatusNoContent)
	call("DELETE", "/api/v1/silences/nope", member, "")
	// Maintenance windows, and an alert that one keeps quiet.
	code, body = call("POST", "/api/v1/maintenance-windows", member, `{`+matchers+`, "duration": "1h", "reason": "replacing the disk"}`)
	window := want("create a maintenance window", code, body, http.StatusCreated)["id"].(string)
	call("POST", "/api/v1/maintenance-windows", member, `{"matchers": []}`)
	code, body = call("POST", "/api/v1/maintenance-windows", "", `{`+matchers+`, "starts_at": "2026-01-06T02:00:00Z", "duration": "2h", "repeat": "weekly", "time_zone": "Europe/Berlin", "reason": "every week"}`)
	want("create a maintenance window that repeats", code, body, http.StatusCreated)
	quiet := fire("db9")
	for _, target := range []string{"/api/v1/maintenance-windows", "/api/v1/maintenance-windows?ended=true&limit=1", "/api/v1/maintenance-windows/" + window, "/api/v1/alerts?status=open"} {
		code, body := call("GET", target, member, "")
		want("GET "+target, code, body, http.StatusOK)
	}
	code, body = call("GET", "/api/v1/alerts/"+quiet, member, "")
	if want("an alert in maintenance", code, body, http.StatusOK)["maintenance"] == nil {
		t.Errorf("the alert does not say that it is in maintenance: %v", body)
	}
	code, body = call("POST", "/api/v1/silences/preview", member, `{`+matchers+`}`)
	if alerts, _ := want("preview in maintenance", code, body, http.StatusOK)["alerts"].([]any); len(alerts) == 0 || alerts[0].(map[string]any)["maintenance"] == nil {
		t.Errorf("the preview does not say that the alert is in maintenance: %v", body)
	}
	// An alert that a broader one inhibits.
	code, body = call("POST", "/api/v1/ingest/default", sourceToken, `{"labels": {"alertname": "HostDown", "host": "db8", "severity": "critical"}}`)
	want("fire a host that is down", code, body, http.StatusCreated)
	inhibited := fire("db8")
	code, body = call("GET", "/api/v1/alerts/"+inhibited, member, "")
	if want("an inhibited alert", code, body, http.StatusOK)["inhibited_by"] == nil {
		t.Errorf("the alert does not say what inhibits it: %v", body)
	}
	code, body = call("DELETE", "/api/v1/maintenance-windows/"+window, member, "")
	want("end a maintenance window", code, body, http.StatusNoContent)
	call("DELETE", "/api/v1/maintenance-windows/nope", member, "")
	code, body = call("POST", "/api/v1/schedules/primary/overrides", member, `{"user": "bootstrap-admin@beacon.invalid", "duration": "8h", "reason": "covering"}`)
	override := want("create an override", code, body, http.StatusCreated)["id"].(string)
	call("POST", "/api/v1/schedules/primary/overrides", member, `{"user": "nobody@example.com", "duration": "8h"}`)
	for _, target := range []string{"/api/v1/schedules/primary/overrides", "/api/v1/schedules/primary", "/api/v1/teams/platform/on-call", "/api/v1/schedules/primary/shifts"} {
		code, body := call("GET", target, member, "")
		want("GET "+target+" during an override", code, body, http.StatusOK)
	}
	code, body = call("DELETE", "/api/v1/schedules/primary/overrides/"+override, member, "")
	want("remove an override", code, body, http.StatusNoContent)

	// Swaps. The person of the session offers a shift, and then takes one
	// from the other member of the rotation for it. That member never signs
	// in here, so their offer is written for them.
	const swaps = "/api/v1/schedules/primary/swaps"
	pool, err := pgxpool.New(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (email) VALUES ('ada@example.com')`); err != nil {
		t.Fatal(err)
	}
	ahead := url.Values{"from": {time.Now().UTC().Format(time.RFC3339)}, "to": {time.Now().UTC().AddDate(0, 0, 60).Format(time.RFC3339)}}
	code, body = call("GET", "/api/v1/schedules/primary/shifts?"+ahead.Encode(), "", "")
	// The first shift of each person that has not begun: only such a shift
	// can be swapped. The list also holds the shift in progress, and may
	// hold more than one piece of the present.
	next := map[string]map[string]any{}
	shifts := want("the shifts ahead", code, body, http.StatusOK)["shifts"].([]any)
	soon := time.Now().Add(time.Minute)
	for _, s := range shifts {
		shift := s.(map[string]any)
		user, _ := shift["user"].(string)
		starts, err := time.Parse(time.RFC3339, shift["starts_at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if user != "" && starts.After(soon) && next[user] == nil {
			next[user] = shift
		}
	}
	own, adas := next["bootstrap-admin@beacon.invalid"], next["ada@example.com"]
	if own == nil || adas == nil {
		t.Fatalf("the rotation has no shift ahead for both: %v", shifts)
	}
	const between = `{"starts_at": %q, "ends_at": %q`
	period := fmt.Sprintf(between, own["starts_at"], own["ends_at"])
	code, body = call("POST", swaps, "", period+`, "offered_to": "ada@example.com", "return_within": `+period+`}, "reason": "a concert"}`)
	offer := want("offer a shift", code, body, http.StatusCreated)["id"].(string)
	call("POST", swaps, "", period+`}`)
	call("POST", swaps, member, period+`}`)
	code, body = call("DELETE", swaps+"/"+offer, "", "")
	want("withdraw an offer", code, body, http.StatusNoContent)
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO shift_swaps (schedule_id, offered_by, starts_at, ends_at, return_from, return_until, created_at)
		SELECT s.id, u.id, $1, $2, now(), now() + interval '1 year', now() FROM schedules s, users u WHERE s.name = 'primary' AND u.email = 'ada@example.com' RETURNING id::text`,
		adas["starts_at"], adas["ends_at"]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	code, body = call("POST", swaps+"/"+id+"/accept", "", `{"return": `+period+`}}`)
	want("accept a shift", code, body, http.StatusOK)
	call("POST", swaps+"/"+id+"/accept", "", "")
	for _, target := range []string{swaps, swaps + "?past=true", "/api/v1/schedules/primary/overrides", "/api/v1/schedules/primary/shifts?" + ahead.Encode()} {
		code, body := call("GET", target, member, "")
		want("GET "+target+" with a swap", code, body, http.StatusOK)
	}

	// Admin routes: refused to a member, a reload that fails and one that
	// works, and the end of a token and of the session.
	call("POST", "/api/v1/config/reload", member, "")
	file := filepath.Join(path, "beacon.yaml")
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		file = path
	}
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(good), "escalation_policy: default}\n  rules", "escalation_policy: missing}\n  rules", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body = call("POST", "/api/v1/config/reload", "", "")
	want("a reload of a broken configuration", code, body, http.StatusUnprocessableEntity)
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	code, body = call("POST", "/api/v1/config/reload", "", "")
	want("reload", code, body, http.StatusOK)
	code, body = call("DELETE", "/api/v1/tokens/"+created["id"].(string), "", "")
	want("revoke a token", code, body, http.StatusNoContent)
	call("DELETE", "/api/v1/tokens/nope", "", "")
	code, body = call("POST", "/auth/logout", "", "")
	want("sign out", code, body, http.StatusNoContent)
	call("GET", "/api/v1/me", "", "")

	// Every operation was seen to succeed, but for the ones listed above.
	for _, key := range spec.Unseen() {
		if _, excused := notChecked[key]; !excused {
			t.Errorf("no successful answer of %s was checked against the OpenAPI description; use it in this test", key)
		}
	}
	for key := range notChecked {
		if !strings.Contains(fmt.Sprint(spec.Unseen()), key) {
			t.Errorf("%s is listed as not checked, and was", key)
		}
	}
}
