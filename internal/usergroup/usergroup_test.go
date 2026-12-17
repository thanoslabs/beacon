package usergroup_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/identity"
	"github.com/thanoslabs/beacon/internal/metrics/metricstest"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/provision/provisiontest"
	"github.com/thanoslabs/beacon/internal/schedule"
	"github.com/thanoslabs/beacon/internal/slack"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
	"github.com/thanoslabs/beacon/internal/usergroup"
)

const (
	botToken = "xoxb-test-bot-token-marker-93ab"
	group    = "S0ONCALL"
	method   = "usergroups.users.update"
)

// begin is the moment of a handoff. Ada and Grace take turns on "primary",
// a day each from 09:00 UTC, and Linus is alone on "secondary".
var begin = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

type fixture struct {
	t             *testing.T
	pool          *pgxpool.Pool
	slack         *slacktest.Server
	schedules     *schedule.Store
	syncer        *usergroup.Syncer
	registry      *prometheus.Registry
	logs          *bytes.Buffer
	integrationID string
	scheduleIDs   map[string]string
	users         map[string]string

	mu  sync.Mutex
	now time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, pool: postgrestest.NewMigrated(t), slack: slacktest.New(t, botToken), logs: &bytes.Buffer{}, users: map[string]string{}, registry: prometheus.NewRegistry(), now: begin}
	f.slack.AddUserGroup(group, "U0SOMEBODY")
	for _, name := range []string{"ada", "grace", "linus"} {
		var id string
		if err := f.pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id::text`, name+"@example.com").Scan(&id); err != nil {
			t.Fatal(err)
		}
		f.users[name] = id
		f.slack.AddUser(name+"@example.com", "U0"+strings.ToUpper(name))
	}
	rota := func(name string, members ...string) config.Schedule {
		return config.Schedule{Name: name, Team: "platform", TimeZone: "UTC", Rotation: config.Rotation{
			Members: members, ShiftLength: config.Duration(config.Day), Handoff: config.Handoff{Time: "09:00"},
		}}
	}
	cfg := config.Config{Teams: []config.Team{{Name: "platform"}}, Schedules: []config.Schedule{rota("primary", "ada@example.com", "grace@example.com"), rota("secondary", "linus@example.com"), rota("empty", "nobody@example.com")}}
	rows, err := provision.Reconcile(ctx, f.pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.scheduleIDs = rows.IDs[provision.Schedules]
	f.integrationID = provisiontest.Row(t, f.pool, provision.Integrations, "slack")
	f.schedules = schedule.NewStore(f.pool)
	f.schedules.SetClock(f.clock)
	var provisioned []schedule.Provisioned
	for _, s := range cfg.Schedules {
		provisioned = append(provisioned, schedule.Provisioned{ID: f.scheduleIDs[s.Name], Schedule: s})
	}
	if _, err := f.schedules.Apply(ctx, provisioned); err != nil {
		t.Fatal(err)
	}
	f.syncer = f.replica(slog.New(slog.NewJSONHandler(f.logs, nil)))
	f.syncer.RegisterMetrics(f.registry)
	return f
}

// replica is another process on the same database, with no groups yet.
func (f *fixture) replica(logger *slog.Logger) *usergroup.Syncer {
	s := usergroup.New(f.pool, logger, f.schedules, identity.NewStore(f.pool))
	s.SetClock(f.clock)
	return s
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) at(now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = now
}

func (f *fixture) after(d time.Duration) { f.at(f.clock().Add(d)) }

func (f *fixture) link(names ...string) {
	f.t.Helper()
	for _, name := range names {
		if err := identity.NewStore(f.pool).Link(context.Background(), f.pool, f.users[name], f.integrationID, identity.ProviderSlack, "U0"+strings.ToUpper(name), identity.OriginEmail); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) plan(schedules ...string) []usergroup.Group {
	g := usergroup.Group{IntegrationID: f.integrationID, Integration: "slack", ID: group, Client: slack.NewClient(f.slack.URL, config.NewSecret(config.SecretRef{}, botToken))}
	for _, name := range schedules {
		g.ScheduleIDs = append(g.ScheduleIDs, f.scheduleIDs[name])
	}
	return []usergroup.Group{g}
}

func (f *fixture) apply(groups []usergroup.Group) {
	f.t.Helper()
	if err := f.syncer.Apply(context.Background(), groups); err != nil {
		f.t.Fatalf("Apply: %v", err)
	}
}

// expect syncs and compares the members of the group and how many requests
// Slack has had in all.
func (f *fixture) expect(what string, requests int, members ...string) {
	f.t.Helper()
	if err := f.syncer.Sync(context.Background()); err != nil {
		f.t.Fatalf("%s: Sync: %v", what, err)
	}
	if got := f.slack.UserGroup(group); !slices.Equal(got, members) {
		f.t.Errorf("%s: the group has %v, want %v", what, got, members)
	}
	if got := len(f.slack.Calls(method)); got != requests {
		f.t.Errorf("%s: Slack had %d requests, want %d", what, got, requests)
	}
}

func (f *fixture) counted(success, failure, nobody float64) {
	f.t.Helper()
	metricstest.Expect(f.t, metricstest.Values(f.t, f.registry), map[string]float64{
		`beacon_slack_user_group_updates_total{integration="slack",result="success"}`: success,
		`beacon_slack_user_group_updates_total{integration="slack",result="failure"}`: failure,
		`beacon_slack_user_group_updates_total{integration="slack",result="nobody"}`:  nobody,
	})
}

// TestGroupFollowsWhoIsOnCall: at a handoff, when an override starts, when
// it ends and when it is cancelled. Between those Slack is not asked.
func TestGroupFollowsWhoIsOnCall(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace", "linus")
	f.apply(f.plan("primary"))
	f.expect("at the start", 1, "U0ADA")
	f.after(time.Hour)
	f.expect("an hour later", 1, "U0ADA")
	// A restart or a reload of the same configuration asks nothing either.
	f.apply(f.plan("primary"))
	f.expect("after a reload", 1, "U0ADA")

	handoff := time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC)
	f.at(handoff.Add(-time.Second))
	f.expect("before the handoff", 1, "U0ADA")
	f.at(handoff)
	f.expect("at the handoff", 2, "U0GRACE")

	override := func(from, to time.Duration) schedule.Override {
		o, err := f.schedules.CreateOverride(context.Background(), schedule.NewOverride{Schedule: "primary", User: "linus@example.com", StartsAt: handoff.Add(from), EndsAt: handoff.Add(to)},
			access.Principal{UserID: f.users["linus"]})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	override(time.Hour, 2*time.Hour)
	second := override(3*time.Hour, 5*time.Hour)
	f.expect("before the override", 2, "U0GRACE")
	f.at(handoff.Add(time.Hour))
	f.expect("during the override", 3, "U0LINUS")
	f.at(handoff.Add(2 * time.Hour))
	f.expect("after the override", 4, "U0GRACE")
	f.at(handoff.Add(3 * time.Hour))
	f.expect("during the second override", 5, "U0LINUS")
	if _, err := f.schedules.CancelOverride(context.Background(), "primary", second.ID); err != nil {
		t.Fatal(err)
	}
	f.after(time.Second)
	f.expect("after it was cancelled", 6, "U0GRACE")
	f.counted(6, 0, 0)
}

// TestSeveralSchedulesShareAGroup: everyone on call for one of them is in it.
func TestSeveralSchedulesShareAGroup(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "linus")
	f.apply(f.plan("primary", "secondary", "empty"))
	f.expect("both on call", 1, "U0ADA", "U0LINUS")
	// Grace is on call next, and has no linked account: she is left out.
	f.at(time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC))
	f.expect("one is not linked", 2, "U0LINUS")
	if logs := f.logs.String(); strings.Count(logs, "has no linked Slack account") != 1 || !strings.Contains(logs, `"user":"grace@example.com"`) || strings.Contains(logs, "left as it is") {
		t.Errorf("logs:\n%s", logs)
	}
	f.counted(2, 0, 0)
}

// TestGroupIsLeftAloneWhenNobodyCanBeSet: Slack allows no empty group.
func TestGroupIsLeftAloneWhenNobodyCanBeSet(t *testing.T) {
	f := newFixture(t)
	f.link("ada")
	f.apply(f.plan("primary"))
	f.expect("Ada is linked", 1, "U0ADA")
	f.at(time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC))
	for range 3 {
		f.expect("Grace is not", 1, "U0ADA")
		f.after(10 * time.Second)
	}
	if logs := f.logs.String(); strings.Count(logs, "has no linked Slack account") != 1 || strings.Count(logs, "left as it is") != 1 || !strings.Contains(logs, `"level":"WARN"`) {
		t.Errorf("the warning is not in the log once:\n%s", logs)
	}
	f.counted(1, 0, 1)
	// She is put into the group as soon as her account is found.
	f.link("grace")
	f.expect("Grace is linked", 2, "U0GRACE")

	f.apply(f.plan("empty"))
	f.expect("nobody is on call", 2, "U0GRACE")
	f.counted(2, 0, 2)
}

// TestNobodyIsLeftToPutIn: two schedules share the group, and the one whose
// person was in it passes to somebody who cannot be, or to nobody. Who was
// left out before does not change, and still the warning is due.
func TestNobodyIsLeftToPutIn(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "linus")
	f.apply(f.plan("primary", "secondary"))
	f.at(begin.AddDate(0, 0, 1))
	f.expect("Grace is left out", 1, "U0LINUS")
	if _, err := f.schedules.CreateOverride(context.Background(), schedule.NewOverride{Schedule: "secondary", User: "grace@example.com", StartsAt: f.clock(), EndsAt: f.clock().Add(time.Hour)},
		access.Principal{UserID: f.users["linus"]}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.expect("Grace has both", 1, "U0LINUS")
	}
	if logs := f.logs.String(); strings.Count(logs, "left as it is") != 1 || strings.Count(logs, "has no linked Slack account") != 1 {
		t.Errorf("logs:\n%s", logs)
	}
	f.counted(1, 0, 1)
	f.after(time.Hour)
	f.expect("Linus is back", 1, "U0LINUS")
}

// scripted is a Slack that answers as a test says. It keeps every request.
type scripted struct {
	mu     sync.Mutex
	sent   [][]string
	answer func(userIDs []string) error
}

func (c *scripted) SetUserGroup(_ context.Context, _ string, userIDs []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, userIDs)
	return c.answer(userIDs)
}

// asked syncs and compares all the requests there have been.
func (f *fixture) asked(c *scripted, what string, want ...string) {
	f.t.Helper()
	if err := f.syncer.Sync(context.Background()); err != nil {
		f.t.Fatalf("%s: Sync: %v", what, err)
	}
	var got []string
	for _, users := range c.sent {
		got = append(got, strings.Join(users, "+"))
	}
	if !slices.Equal(got, want) {
		f.t.Errorf("%s: Slack was asked for %v, want %v", what, got, want)
	}
}

func (f *fixture) planWith(c usergroup.Client, schedules ...string) []usergroup.Group {
	groups := f.plan(schedules...)
	groups[0].Client = c
	return groups
}

// TestOldRequestDoesNotHaveTheLastWord: a request that timed out may be
// carried out after the one that came next. Once that one has succeeded the
// members are sent one more time, and then no more.
func TestOldRequestDoesNotHaveTheLastWord(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	c := &scripted{answer: func([]string) error { return context.DeadlineExceeded }}
	f.at(begin.AddDate(0, 0, 1).Add(-5 * time.Second))
	f.apply(f.planWith(c, "primary"))
	f.asked(c, "the request for Ada times out", "U0ADA")
	c.answer = func([]string) error { return nil }
	f.after(10 * time.Second)
	f.asked(c, "Grace has taken over", "U0ADA", "U0GRACE")
	f.after(119 * time.Second)
	f.asked(c, "a little later", "U0ADA", "U0GRACE")
	f.after(time.Second)
	f.asked(c, "once more", "U0ADA", "U0GRACE", "U0GRACE")
	f.after(time.Hour)
	f.asked(c, "and that is all", "U0ADA", "U0GRACE", "U0GRACE")
	f.counted(2, 1, 0)
}

// TestExtraSendFollowsWhoIsOnCall: somebody else takes over while the members
// are still to be sent once more. The old request can undo that change too,
// so the new members are sent once more in their place.
func TestExtraSendFollowsWhoIsOnCall(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	c := &scripted{answer: func([]string) error { return context.DeadlineExceeded }}
	f.at(begin.AddDate(0, 0, 1).Add(-5 * time.Second))
	f.apply(f.planWith(c, "primary"))
	f.asked(c, "the request for Ada times out", "U0ADA")
	c.answer = func([]string) error { return nil }
	f.after(10 * time.Second)
	f.asked(c, "Grace has taken over", "U0ADA", "U0GRACE")
	f.after(time.Minute)
	if _, err := f.schedules.CreateOverride(context.Background(), schedule.NewOverride{Schedule: "primary", User: "ada@example.com", StartsAt: f.clock(), EndsAt: f.clock().Add(3 * time.Hour)},
		access.Principal{UserID: f.users["ada"]}); err != nil {
		t.Fatal(err)
	}
	f.asked(c, "Ada covers", "U0ADA", "U0GRACE", "U0ADA")
	f.after(119 * time.Second)
	f.asked(c, "a little later", "U0ADA", "U0GRACE", "U0ADA")
	f.after(time.Second)
	f.asked(c, "once more", "U0ADA", "U0GRACE", "U0ADA", "U0ADA")
	f.after(time.Hour)
	f.asked(c, "and that is all", "U0ADA", "U0GRACE", "U0ADA", "U0ADA")
}

// TestReplicaThatStalls: one replica claims the group, and hangs until
// another has set it.
func TestReplicaThatStalls(t *testing.T) {
	t.Run("before it asks Slack", func(t *testing.T) {
		f := newFixture(t)
		f.link("ada", "grace")
		c := &scripted{answer: func([]string) error { return nil }}
		f.apply(f.planWith(c, "primary"))
		// The second time the clock is read is after the claim.
		reads := 0
		f.syncer.SetClock(func() time.Time {
			if reads++; reads > 1 {
				return f.clock().Add(3 * time.Minute)
			}
			return f.clock()
		})
		f.asked(c, "it woke up too late")
		f.counted(0, 0, 0)
		f.syncer.SetClock(f.clock)
		f.after(2 * time.Minute)
		f.asked(c, "the claim has run out", "U0ADA")
	})
	t.Run("while it asks Slack", func(t *testing.T) {
		f := newFixture(t)
		f.link("ada", "grace")
		other, theirs := f.replica(slog.New(slog.DiscardHandler)), &scripted{answer: func([]string) error { return nil }}
		if err := other.Apply(context.Background(), f.planWith(theirs, "primary")); err != nil {
			t.Fatal(err)
		}
		c := &scripted{}
		c.answer = func([]string) error {
			// Meanwhile the claim runs out, Grace takes over, and the other
			// replica puts her into the group.
			f.at(begin.AddDate(0, 0, 1))
			if err := other.Sync(context.Background()); err != nil {
				t.Error(err)
			}
			c.answer = theirs.answer
			return nil
		}
		f.apply(f.planWith(c, "primary"))
		f.asked(c, "Ada, too late", "U0ADA")
		if len(theirs.sent) != 1 || theirs.sent[0][0] != "U0GRACE" {
			t.Fatalf("the other replica asked for %v", theirs.sent)
		}
		f.counted(0, 0, 0)
		f.asked(c, "Grace is sent again", "U0ADA", "U0GRACE")
		f.after(2 * time.Minute)
		f.asked(c, "and once more to be sure", "U0ADA", "U0GRACE", "U0GRACE")
		f.after(time.Hour)
		f.asked(c, "and that is all", "U0ADA", "U0GRACE", "U0GRACE")
		f.counted(2, 0, 0)
	})
}

// TestRefusedPersonDoesNotHoldUpTheNext: Slack does not take the person on
// call. Whoever is on call after them is put in at once.
func TestRefusedPersonDoesNotHoldUpTheNext(t *testing.T) {
	for _, code := range []string{"invalid_users", "invalid_user", "failed_for_some_users", "single_channel_guests_cannot_be_added"} {
		f := newFixture(t)
		f.link("ada", "grace")
		f.slack.Fail(method, slacktest.Failure{Error: code})
		f.at(begin.AddDate(0, 0, 1).Add(-time.Minute))
		f.apply(f.plan("primary"))
		f.expect(code+": Ada is refused", 1, "U0SOMEBODY")
		f.after(59 * time.Second)
		f.expect(code+": and not tried again soon", 1, "U0SOMEBODY")
		f.after(time.Second)
		f.expect(code+": Grace takes over", 2, "U0GRACE")
		f.counted(1, 1, 0)
	}
	// What is wrong with the app is wrong for everybody.
	f := newFixture(t)
	f.link("ada", "grace")
	f.slack.Fail(method, slacktest.Failure{Error: "missing_scope"})
	f.at(begin.AddDate(0, 0, 1).Add(-time.Minute))
	f.apply(f.plan("primary"))
	f.expect("the scope is missing", 1, "U0SOMEBODY")
	f.after(time.Minute)
	f.expect("Grace takes over", 1, "U0SOMEBODY")
	f.after(9 * time.Minute)
	f.expect("ten minutes later", 2, "U0GRACE")
}

func TestFailedUpdateIsTriedAgain(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	f.slack.Fail(method, slacktest.Failure{Status: 503}, slacktest.Failure{Status: 429, RetryAfter: "45"}, slacktest.Failure{Error: "permission_denied"})
	f.apply(f.plan("primary"))
	f.expect("Slack is away", 1, "U0SOMEBODY")
	f.after(9 * time.Second)
	f.expect("too early", 1, "U0SOMEBODY")
	f.after(time.Second)
	f.expect("the second attempt", 2, "U0SOMEBODY")
	f.after(44 * time.Second)
	f.expect("earlier than Slack asked", 2, "U0SOMEBODY")
	f.after(time.Second)
	f.expect("the third attempt", 3, "U0SOMEBODY")
	f.after(9 * time.Minute)
	f.expect("somebody has to act first", 3, "U0SOMEBODY")
	f.counted(0, 3, 0)
	if logs := f.logs.String(); !strings.Contains(logs, "permission_denied") || strings.Contains(logs, botToken) {
		t.Errorf("logs:\n%s", logs)
	}
	// A reload tries at once.
	f.apply(f.plan("primary"))
	f.expect("after a reload", 4, "U0ADA")
	f.counted(1, 3, 0)
}

// TestUncertainUpdateIsRepeated: an answer that got lost may belong to a
// change that was made, so Beacon must not trust what it knew before.
func TestUncertainUpdateIsRepeated(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	f.apply(f.plan("primary"))
	f.expect("at the start", 1, "U0ADA")
	// Grace covers a minute, and Slack puts her into the group but the
	// answer is an error.
	if _, err := f.schedules.CreateOverride(context.Background(), schedule.NewOverride{Schedule: "primary", User: "grace@example.com", StartsAt: f.clock(), EndsAt: f.clock().Add(time.Minute)},
		access.Principal{UserID: f.users["ada"]}); err != nil {
		t.Fatal(err)
	}
	f.slack.Fail(method, slacktest.Failure{Status: 502})
	f.slack.AddUserGroup(group, "U0GRACE")
	f.expect("the answer is lost", 2, "U0GRACE")
	f.after(time.Minute)
	f.expect("Ada is back", 3, "U0ADA")
}

func TestReplicasUpdateAGroupOnce(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	replicas := make([]*usergroup.Syncer, 4)
	var wg sync.WaitGroup
	for i := range replicas {
		replicas[i] = f.replica(slog.New(slog.DiscardHandler))
		wg.Go(func() {
			if err := replicas[i].Apply(context.Background(), f.plan("primary")); err != nil {
				t.Errorf("Apply: %v", err)
			}
		})
	}
	wg.Wait()
	for day := range 4 {
		f.at(begin.AddDate(0, 0, day))
		for _, r := range replicas {
			wg.Go(func() {
				for range 3 {
					if err := r.Sync(context.Background()); err != nil {
						t.Errorf("Sync: %v", err)
					}
				}
			})
		}
		wg.Wait()
		want := []string{[]string{"U0ADA", "U0GRACE"}[day%2]}
		if got := f.slack.UserGroup(group); !slices.Equal(got, want) {
			t.Errorf("day %d: the group has %v, want %v", day, got, want)
		}
		if got := len(f.slack.Calls(method)); got != day+1 {
			t.Errorf("day %d: Slack had %d requests, want %d", day, got, day+1)
		}
	}
}

// TestClaimOfALostReplicaRunsOut: a replica that died while it asked Slack
// leaves the group to the others.
func TestClaimOfALostReplicaRunsOut(t *testing.T) {
	f := newFixture(t)
	f.link("ada")
	f.apply(f.plan("primary"))
	if _, err := f.pool.Exec(context.Background(), `UPDATE slack_user_groups SET claimed_until = $1, attempts = 1`, f.clock().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Neither a reload nor the next look takes it away from the other.
	f.apply(f.plan("primary"))
	f.expect("claimed", 0, "U0SOMEBODY")
	f.after(time.Minute)
	f.expect("the claim has run out", 1, "U0ADA")
}

// TestGroupThatLeftTheConfiguration stays as it is, and is set again when it
// returns.
func TestGroupThatLeftTheConfiguration(t *testing.T) {
	f := newFixture(t)
	f.link("ada", "grace")
	f.apply(f.plan("primary"))
	f.expect("at the start", 1, "U0ADA")
	f.apply(nil)
	f.at(begin.AddDate(0, 0, 1))
	f.expect("no longer configured", 1, "U0ADA")
	f.apply(f.plan("primary"))
	f.expect("configured again", 2, "U0GRACE")
}
