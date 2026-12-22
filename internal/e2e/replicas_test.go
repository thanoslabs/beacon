package e2e_test

import (
	"context"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thanoslabs/beacon/internal/auth/oidctest"
	"github.com/thanoslabs/beacon/internal/discord/discordtest"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// replicasConfiguration is an install for several replicas: a webhook
// source, a heartbeat, and a policy that tells one channel, then another
// three seconds later, and pages again a minute after someone took a group.
// The bootstrap admin makes the API token that acts on alerts.
const replicasConfiguration = `sources:
  - name: e2e
    type: webhook
    token: {env: BEACON_SOURCE_TOKEN}
  - name: backup
    type: heartbeat
    token: {env: BEACON_SOURCE_TOKEN}
    heartbeat: {interval: 10s, grace: 1s}
    labels: {severity: critical}
integrations:
  - name: slack
    type: slack
    slack:
      bot_token: {env: BEACON_SLACK_BOT_TOKEN}
      signing_secret: {file: signing-secret}
escalation_policies:
  - name: default
    repage_after: 1m
    steps:
      - notify:
          - channel: C0FIRST
            integration: slack
        timeout: 3s
      - notify:
          - channel: C0SECOND
            integration: slack
        timeout: 10m
routing:
  group_wait: 0s
  group_interval: 1s
  default:
    escalation_policy: default
auth:
  public_url: ` + oidctest.PublicURL + `
  bootstrap_admin:
    password_hash: {env: BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH}
`

// install is several replicas of one Beacon: one database, one Slack, and a
// directory of files for each replica, so that a rollout can change them one
// by one.
type install struct {
	t        *testing.T
	dbURL    string
	slack    *slacktest.Server
	discord  *discordtest.Server
	replicas []*beacon
	token    string
}

func newInstall(t *testing.T, n int) *install {
	t.Helper()
	in := &install{t: t, dbURL: postgrestest.NewURL(t), slack: slacktest.New(t, botToken), discord: discordtest.New(t, discordToken)}
	for _, c := range []string{"first", "second", "new"} {
		in.slack.AddChannel(c, "C0"+strings.ToUpper(c))
	}
	for range n {
		in.replicas = append(in.replicas, launchWith(t, in.dbURL, writeConfig(t, replicasConfiguration), in.slack, in.discord))
	}
	for _, b := range in.replicas {
		b.waitUntilServing()
	}
	admin := oidctest.Browser(t, strings.TrimPrefix(in.replicas[0].url, "http://"))
	b := in.replicas[0]
	if code, who := b.api(admin, "POST", "/auth/bootstrap", "", `{"password": "`+bootstrapPassword+`"}`); code != http.StatusOK || who["role"] != "admin" {
		t.Fatalf("bootstrap sign-in = %d %v", code, who)
	}
	code, created := b.api(admin, "POST", "/api/v1/tokens", "", `{"name": "responder", "role": "member"}`)
	in.token, _ = created["token"].(string)
	if code != http.StatusCreated || in.token == "" {
		t.Fatalf("create the member token = %d %v", code, created)
	}
	return in
}

// restart replaces replica i with a new process on the same files.
func (in *install) restart(i int) {
	in.t.Helper()
	in.replicas[i] = launchWith(in.t, in.dbURL, in.replicas[i].dir, in.slack, in.discord)
	in.replicas[i].waitUntilServing()
}

// act takes an action on an alert through the API of replica i, with the
// member token.
func (in *install) act(i int, alertID, action, body string) {
	in.t.Helper()
	b := in.replicas[i]
	client := oidctest.Browser(in.t, strings.TrimPrefix(b.url, "http://"))
	client.Jar = nil
	if code, res := b.api(client, "POST", "/api/v1/alerts/"+alertID+"/"+action, in.token, body); code != http.StatusOK {
		in.t.Fatalf("%s through replica %d = %d %v", action, i, code, res)
	}
}

// fire sends an alert to replica i and returns its identifier and group.
func (in *install) fire(i int, payload string) (alertID, groupID string) {
	in.t.Helper()
	b := in.replicas[i]
	code, res := b.webhook(payload)
	if code != http.StatusCreated {
		in.t.Fatalf("webhook to replica %d = %d %v", i, code, res)
	}
	if err := b.db.QueryRow(context.Background(), `SELECT group_id::text FROM alerts WHERE id = $1`, res["alert_id"]).Scan(&groupID); err != nil {
		in.t.Fatal(err)
	}
	return res["alert_id"], groupID
}

// count runs a query that counts, through the database.
func (in *install) count(query string, args ...any) int {
	in.t.Helper()
	var n int
	if err := in.replicas[0].db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		in.t.Fatalf("%s: %v", query, err)
	}
	return n
}

// events counts the events of a type in a group.
func (in *install) events(groupID, typ string) int {
	in.t.Helper()
	return in.count(`SELECT count(*) FROM alert_events WHERE alert_group_id = $1 AND type = $2`, groupID, typ)
}

// pages counts the pages of a group to a channel: the notifications of its
// escalation steps.
func (in *install) pages(groupID, channel string) int {
	in.t.Helper()
	return in.count(`SELECT count(*) FROM notifications WHERE alert_group_id = $1 AND reason = 'escalation_step' AND destination = $2`, groupID, channel)
}

// kill ends a replica as a crash or a lost machine does, without a clean
// stop.
func (b *beacon) kill() {
	b.t.Helper()
	if err := b.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		b.t.Fatalf("kill beacon: %v", err)
	}
	<-b.done
	_ = b.cmd.Wait()
}

func alertPayload(name, summary string) string {
	return `{"labels": {"alertname": "` + name + `", "severity": "critical"}, "annotations": {"summary": "` + summary + `"}}`
}

// reload gives replica i the files, as one step of a rolling change, and
// checks that it applied them.
func (in *install) reload(i int, yaml string, n int) {
	in.t.Helper()
	logs := in.replicas[i].reload(yaml, n)
	if got := strings.Count(logs, `"msg":"configuration reloaded"`); got != n || strings.Contains(logs, `"msg":"configuration reload failed`) {
		in.t.Fatalf("replica %d did not apply the files: %d reloads, want %d, and no failure:\n%s", i, got, n, logs)
	}
}

// eventTime returns when the first event of a type happened in a group.
func (in *install) eventTime(groupID, typ string) time.Time {
	in.t.Helper()
	var at time.Time
	err := in.replicas[0].db.QueryRow(context.Background(), `SELECT occurred_at FROM alert_events WHERE alert_group_id = $1 AND type = $2 ORDER BY id LIMIT 1`, groupID, typ).Scan(&at)
	if err != nil {
		in.t.Fatalf("read the %s event: %v", typ, err)
	}
	return at
}

// TestSeveralReplicas runs three replicas on one database, as an install for
// high availability does, and uses them from outside as their users would:
// each alert is paged once and escalated once, a re-page happens once, what
// one replica stored is acted on by the others when it is killed, a send
// that a killed replica left unfinished is made by another once its claim
// runs out, and a rolling change of the files loses nothing.
func TestSeveralReplicas(t *testing.T) {
	in := newInstall(t, 3)
	r := func(i int) *beacon { return in.replicas[i] }

	// 1. An alert at one replica. Its first step tells C0FIRST, and three
	// seconds later its second tells C0SECOND, once each, whichever replica
	// runs them.
	diskID, disk := in.fire(1, alertPayload("DiskFull", "Disk is full on db1"))
	r(0).find("the second step", inChannel("C0SECOND", "*Firing*", "Disk is full on db1"))
	r(0).waitFor("the second step to be recorded", func() bool { return in.events(disk, "escalated") == 2 })

	// 2. Another alert is snoozed for five seconds at a replica that is
	// killed once the snooze is stored. When it ends, the others page again,
	// once.
	loadID, load := in.fire(0, alertPayload("HighLoad", "Load is high on db2"))
	r(0).find("the page of the second alert", inChannel("C0FIRST", "*Firing*", "Load is high on db2"))
	r(0).waitFor("the first step of the second alert to be recorded", func() bool { return in.events(load, "escalated") >= 1 })
	in.act(1, loadID, "snooze", `{"duration": "5s"}`)
	r(1).kill()
	r(0).waitFor("the snooze to end", func() bool { return in.events(load, "snooze_ended") == 1 })
	r(0).waitFor("the page after the snooze", func() bool { return in.pages(load, "C0FIRST") == 2 })

	// 3. A heartbeat checks in at a replica that is killed once the check-in
	// is stored, and stops. Another replica notices, once.
	if code, res := r(2).webhookTo("backup", ""); code != http.StatusOK || res["result"] != "checked_in" {
		t.Fatalf("check-in = %d %v", code, res)
	}
	r(2).kill()
	r(0).find("the missed heartbeat", inChannel("C0FIRST", "*Firing*", "backup has not checked in since"))

	// 4. An alert at a replica that stops cleanly at once is paged, by it
	// before it stops or by the other.
	in.restart(1)
	_, stopped := in.fire(1, alertPayload("Unreachable", "db3 is unreachable"))
	if code := r(1).terminate(); code != 0 {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
	r(0).find("the page of the alert taken by the replica that stopped", inChannel("C0FIRST", "*Firing*", "db3 is unreachable"))
	in.restart(1)
	in.restart(2)

	// 5. Someone acknowledges the first alert: the escalation stops, and a
	// re-page is due a minute later.
	in.act(2, diskID, "acknowledge", "")
	r(0).find("the acknowledgement", inChannel("C0FIRST", "*Acknowledged*", "Disk is full on db1"))

	// 6. A rolling change of the files: the first step tells C0NEW from now
	// on. An alert in the middle of it is paged once, wherever the files of
	// the replica that runs its step send it, and one after it goes to
	// C0NEW.
	changed := strings.Replace(replicasConfiguration, "channel: C0FIRST", "channel: C0NEW", 1)
	in.reload(0, changed, 1)
	_, during := in.fire(2, alertPayload("Latency", "Latency is high"))
	r(0).waitFor("the page of the alert during the rollout", func() bool { return in.events(during, "escalated") >= 1 })
	in.reload(1, changed, 1)
	in.reload(2, changed, 1)
	_, after := in.fire(1, alertPayload("Errors", "Errors are high"))
	r(0).find("the page after the rollout", inChannel("C0NEW", "*Firing*", "Errors are high"))
	if n := in.events(disk, "repaged"); n != 0 {
		t.Fatalf("the first alert was re-paged before the rollout ended: the steps took longer than repage_after")
	}

	// 7. A replica is killed while Slack holds its request, before its own
	// send timeout could end it. Its claim on the notification runs out (the
	// send timeout and a margin, about 45 seconds), and another replica sends
	// it, once. The replica that holds the request is the only one running
	// when the alert comes.
	if code := r(1).terminate(); code != 0 {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
	if code := r(2).terminate(); code != 0 {
		t.Errorf("exit code after SIGTERM = %d", code)
	}
	arrived, release := in.slack.Hold("chat.postMessage", "The queue is stuck")
	defer release()
	_, stuck := in.fire(0, alertPayload("Stuck", "The queue is stuck"))
	select {
	case <-arrived:
	case <-time.After(30 * time.Second):
		t.Fatal("the page of the stuck queue never reached Slack")
	}
	r(0).kill()
	killed := time.Now()
	in.restart(1)
	in.restart(2)
	for deadline := killed.Add(90 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if in.count(`SELECT count(*) FROM notifications WHERE alert_group_id = $1 AND reason = 'escalation_step' AND destination = 'C0NEW' AND status = 'sent'`, stuck) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no replica sent the page that the killed replica left unfinished")
		}
	}
	if took := time.Since(killed); took < 30*time.Second {
		t.Errorf("the page was sent %s after the replica was killed, before its claim could run out", took)
	}
	in.restart(0)

	// 8. The re-page of the acknowledged alert, a minute after the
	// acknowledgement, happens once: the first step again, by the files
	// applied now.
	for deadline := time.Now().Add(90 * time.Second); in.events(disk, "repaged") == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the re-page")
		}
	}
	if gap := in.eventTime(disk, "repaged").Sub(in.eventTime(disk, "acknowledged")); gap < time.Minute {
		t.Errorf("re-paged %s after the acknowledgement, want a minute", gap)
	}
	r(0).waitFor("the step of the re-page to be recorded", func() bool { return in.events(disk, "escalated") == 3 })

	// Nothing was done twice.
	stuckMessages := 0
	for _, m := range in.slack.Messages() {
		if m.Channel == "C0NEW" && strings.Contains(m.JSON(), "The queue is stuck") {
			stuckMessages++
		}
	}
	for _, c := range []struct {
		what      string
		got, want int
	}{
		{"steps of the first alert (two, and one for the re-page)", in.events(disk, "escalated"), 3},
		{"re-pages of the first alert", in.events(disk, "repaged"), 1},
		{"pages of the first alert to C0FIRST", in.pages(disk, "C0FIRST"), 1},
		// The re-page came after the rollout, which applies to escalations
		// in progress.
		{"pages of the first alert to C0NEW", in.pages(disk, "C0NEW"), 1},
		{"pages of the first alert to C0SECOND", in.pages(disk, "C0SECOND"), 1},
		{"ends of the snooze", in.events(load, "snooze_ended"), 1},
		{"pages of the snoozed alert to C0FIRST", in.pages(load, "C0FIRST"), 2},
		{"alerts of the heartbeat", in.count(`SELECT count(*) FROM alerts a JOIN sources s ON s.id = a.source_id WHERE s.name = 'backup'`), 1},
		{"misses of the heartbeat", in.count(`SELECT count(*) FROM alert_events e JOIN alerts a ON a.id = e.alert_id JOIN sources s ON s.id = a.source_id
			WHERE s.name = 'backup' AND e.type = 'heartbeat_missed'`), 1},
		{"pages of the alert taken by the replica that stopped", in.pages(stopped, "C0FIRST"), 1},
		{"first pages of the alert during the rollout", in.count(`SELECT count(*) FROM alert_events WHERE alert_group_id = $1 AND type = 'escalated' AND data->>'step' = '1' AND data->>'pass' = '1'`, during), 1},
		{"pages of the alert after the rollout to C0FIRST", in.pages(after, "C0FIRST"), 0},
		{"messages in C0NEW for the page that the killed replica left unfinished", stuckMessages, 1},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", c.what, c.got, c.want)
		}
	}
}
