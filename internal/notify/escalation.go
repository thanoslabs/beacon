package notify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
)

// This file is the escalation engine: it tells the targets of an escalation
// policy about an alert group, step by step, until someone responds.
// docs/escalation.md describes the rules; in short:
//
//   - A group is escalated from the moment of its first notification
//     (startEscalation). That runs the first step of its policy.
//   - Each step has a timeout. When it passes and an alert of the group is
//     still firing, the next step runs (EscalateDue). After the last step
//     the policy starts again, as often as it says, and then gives up.
//   - Escalation stops when no alert of the group is firing any more:
//     acknowledged, snoozed or resolved (Observe).
//   - A group is paged once. After its escalation has stopped, an alert that
//     joins the group pages nobody: the messages that exist are updated,
//     and that is all. A snooze that runs out starts the policy again,
//     because being asked again is what a snooze is for.
//   - A policy may opt in to paging again (RepageAfter): a group that is
//     still not resolved that long after its escalation stopped, because it
//     was acknowledged or its policy ran out, is paged from the first step
//     again (repage).
//
// Where a group is in its policy is a row in the escalations table, and its
// timer is a column of that row. Nothing is kept in the process.

// DefaultEscalationPollInterval is how often a process looks for escalation
// steps that are due.
const DefaultEscalationPollInterval = time.Second

// The events the engine writes on the timeline of a group.
const (
	// EventEscalated is written for every step that runs, with the policy,
	// the step, the pass, who was notified and who could not be.
	EventEscalated alert.EventType = "escalated"
	// EventEscalationExhausted is written when a policy has run all its
	// steps, as often as it repeats, and an alert is still firing.
	EventEscalationExhausted alert.EventType = "escalation_exhausted"
	// EventRepaged is written when a group that is still not resolved is
	// paged again under the policy's re-page setting, before the step that
	// pages it.
	EventRepaged alert.EventType = "repaged"
)

// The states of an escalation.
const (
	escalationActive       = "active"
	escalationAcknowledged = "acknowledged"
	escalationExhausted    = "exhausted"
	escalationResolved     = "resolved"
)

// Policy is an escalation policy as the pipeline runs it.
type Policy struct {
	// Name is the policy's name in the configuration.
	Name string
	// Repeat is how many more times all steps run after the first pass.
	Repeat int
	// Steps are run in order. A policy with none notifies nobody.
	Steps []Step
	// RepageAfter, when not zero, is how long after its escalation stopped a
	// group that is still not resolved is paged again from the first step.
	// The escalation stops when nobody needs to respond (acknowledged) or
	// when every step ran and nobody responded (exhausted). Zero pages a
	// group once.
	RepageAfter time.Duration
}

// Step notifies its targets, then waits Timeout for a response before the
// next step runs.
type Step struct {
	Targets []StepTarget
	Timeout time.Duration
}

// The kinds of target.
const (
	TargetChannel  = "channel"
	TargetSchedule = "schedule"
	TargetTeam     = "team"
	TargetUser     = "user"
)

// StepTarget is who a step notifies: a shared destination, or people.
type StepTarget struct {
	// Kind is one of the Target constants.
	Kind string
	// Name is what the configuration calls the target: the channel, the
	// name of the schedule or team, or the user's email address. It is what
	// the timeline shows.
	Name string
	// ID is the row of the schedule or the team.
	ID string
	// Via lists the integrations to notify through. A channel target has
	// one. For people it is every integration that reaches a person
	// directly, or the ones the configuration narrows it to.
	Via []Via
}

// Via is an integration that a target is notified through.
type Via struct {
	// IntegrationID is the row of the integration, and Name its name.
	IntegrationID string
	Name          string
	// Provider is the service behind the integration, such as "slack". It
	// is what a person is said not to be connected to.
	Provider string
}

// PlatformName returns what to call a service in a sentence for people:
// "Slack" for "slack". An integration whose service is not known is called
// by its own name.
func PlatformName(provider, integration string) string {
	switch provider {
	case "slack":
		return "Slack"
	case "discord":
		return "Discord"
	case "":
		return integration
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// NotConnected is how a person is shown who was to be paged through a
// service in which they have no linked account: by name, with the reason.
// They were not notified there, and whoever reads the timeline or a
// message about the group sees that they were meant to be.
func NotConnected(name, platform string) string {
	return name + " (" + platform + " not connected)"
}

// ChannelTarget returns the target for a shared destination.
func ChannelTarget(integrationID, integration, destination string) StepTarget {
	return StepTarget{Kind: TargetChannel, Name: destination, Via: []Via{{IntegrationID: integrationID, Name: integration}}}
}

// Person is a user whom a step notifies.
type Person struct {
	UserID string
	Email  string
	// Name is what to call the person: their display name, or their email
	// address when they have none.
	Name string
}

// nameOf returns what to call a person in an event, or nothing for a
// shared destination, which is nobody.
func nameOf(p Person) string {
	if p.Email == "" && p.Name == "" {
		return ""
	}
	return p.name()
}

func (p Person) name() string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

// People is what the engine needs to know about people: who a target
// stands for at this moment, and where an integration reaches a person.
// Every method reads through tx, the transaction of the step.
type People interface {
	// OnCall returns who is on call for a schedule now, taking overrides
	// into account. It is empty when nobody is.
	OnCall(ctx context.Context, tx pgx.Tx, scheduleID string) ([]Person, error)
	// TeamMembers returns the members of a team.
	TeamMembers(ctx context.Context, tx pgx.Tx, teamID string) ([]Person, error)
	// User returns the user with an email address, if there is one.
	User(ctx context.Context, tx pgx.Tx, email string) (Person, bool, error)
	// Address returns where the integration reaches the person directly,
	// such as their user ID in Slack. found is false when the person has no
	// linked account there.
	Address(ctx context.Context, tx pgx.Tx, integrationID, userID string) (address string, found bool, err error)
}

// SetPeople gives the pipeline the directory with which it resolves the
// schedule, team and user targets of a step. Call it before the pipeline is
// used. Without one, people targets notify nobody.
func (p *Pipeline) SetPeople(people People) { p.people.Store(&people) }

// Page is one escalation step that reached one person, through however many
// integrations.
type Page struct {
	UserID string
	// TeamID is the team of the alert group, or empty.
	TeamID string
	// Severity is the highest among the alerts that the message shows: one
	// that a silence keeps out of it does not count.
	Severity alert.Severity
}

// OnPage makes the pipeline call f for every page, once the step that sent
// it has committed. Call it before the pipeline is used.
func (p *Pipeline) OnPage(f func(Page)) { p.onPage.Store(&f) }

// The values of the result label of the step counter.
const (
	stepNotified = "notified"
	stepNobody   = "nobody"
)

// escalation is a row of the escalations table.
type escalation struct {
	groupID   string
	policyID  string
	status    string
	stepIndex int
	pass      int
	silenceID string
	// waiting are the keys of what else the escalation waits for.
	waiting []string
	// repages is how many times the group has been paged again.
	repages int
}

// startEscalation begins telling people about a group. It runs once per
// group, when the group's wait is over, inside the transaction that marks
// the group as notified: it creates the group's escalation and runs the
// first step of its policy.
//
// The first step runs whatever state the alerts are in, because the group
// has something to tell and nobody has been told. Whether more steps follow
// depends on whether an alert is still firing.
func (p *Pipeline) startEscalation(ctx context.Context, tx pgx.Tx, g alert.Group, alerts []alert.Alert) error {
	now := p.now()
	policy, known := (*p.policies.Load())[g.EscalationPolicyID]
	var why string
	switch {
	case g.EscalationPolicyID == "":
		why = "the group has no escalation policy: the configuration had no routing block when it opened"
	case !known:
		why = "the escalation policy of the group is no longer in the configuration"
	case len(policy.Steps) == 0:
		why = fmt.Sprintf("escalation policy %q has no steps", policy.Name)
	}
	if why != "" {
		p.logger.WarnContext(ctx, "an alert group notifies nobody", slog.String("group_id", g.ID), slog.String("reason", why))
		return alert.AppendEvent(ctx, tx, &alert.Event{GroupID: g.ID, Type: EventNotNotified, Actor: alert.System(), OccurredAt: now,
			Data: map[string]any{"reason": why}})
	}

	esc := escalation{groupID: g.ID, policyID: g.EscalationPolicyID, stepIndex: 0}
	if err := p.runStep(ctx, tx, g, alerts, policy, esc); err != nil {
		return err
	}
	status, next := escalationActive, ptr(now.Add(policy.Steps[0].Timeout))
	if !anyFiring(alerts) {
		status, next = escalationAcknowledged, p.repageAt(policy)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO escalations (alert_group_id, escalation_policy_id, status, step_index, pass, next_step_at, created_at, updated_at)
		VALUES ($1, $2, $3, 0, 0, $4, $5, $5)`, g.ID, g.EscalationPolicyID, status, next, now)
	if err != nil {
		return fmt.Errorf("create escalation: %w", err)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// repageAt returns when a group whose escalation stops now is to be paged
// again, or nil when its policy does not re-page.
func (p *Pipeline) repageAt(policy Policy) *time.Time {
	if policy.RepageAfter <= 0 {
		return nil
	}
	return ptr(p.now().Add(policy.RepageAfter))
}

// unresolved returns the alerts that a re-page is about: those firing and
// those acknowledged. A snoozed alert is left out, because its snooze says
// when it is to be asked about again.
func unresolved(alerts []alert.Alert) []alert.Alert {
	var out []alert.Alert
	for _, a := range alerts {
		if a.Status == alert.StatusFiring || a.Status == alert.StatusAcknowledged {
			out = append(out, a)
		}
	}
	return out
}

// anyFiring reports whether an alert is waiting for someone to respond.
func anyFiring(alerts []alert.Alert) bool {
	for _, a := range alerts {
		if a.Status == alert.StatusFiring {
			return true
		}
	}
	return false
}

// RunEscalations runs the steps of escalations as they fall due, until ctx
// is cancelled. Several replicas may run it at once; see EscalateDue.
func (p *Pipeline) RunEscalations(ctx context.Context, interval time.Duration, worker *progress.Worker) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := p.escalateDue(ctx, worker); err != nil && ctx.Err() == nil {
			p.logger.ErrorContext(ctx, "run due escalation steps", slog.Any("error", err))
		}
	}
}

// retryEscalationAfter is how long an escalation whose step could not be
// run waits before it is tried again, so that it does not hold up the
// others.
const retryEscalationAfter = 30 * time.Second

// EscalateDue deals with every escalation whose timer has run out, the
// next step's or a re-page's, and reports how many it dealt with. Each is handled in one transaction that
// holds its row and moves its timer, so a step runs once however many
// replicas call this at the same time, and a process that dies in the
// middle leaves the step due.
func (p *Pipeline) EscalateDue(ctx context.Context) (n int, err error) {
	return p.escalateDue(ctx, nil)
}

// escalateDue tells worker what became of each escalation.
func (p *Pipeline) escalateDue(ctx context.Context, worker *progress.Worker) (n int, err error) {
	if in := *p.inhibitor.Load(); in != nil && in.HasRules() {
		if err := p.wakeEscalationsOfResolved(ctx); err != nil {
			worker.Report(false, err)
			return 0, err
		}
	}
	for ctx.Err() == nil {
		found, err := p.escalateOne(ctx)
		worker.Report(found, err)
		if err != nil {
			return n, err
		}
		if !found {
			break
		}
		n++
	}
	return n, ctx.Err()
}

func (p *Pipeline) escalateOne(ctx context.Context) (found bool, err error) {
	var failed string
	err = postgres.InTx(ctx, p.db, func(ctx context.Context, tx pgx.Tx) error {
		// The row is read from its own table alone: a locking read that
		// waited sees the row as the other transaction left it, but would
		// pair it with joined rows as they were before.
		var esc escalation
		err := tx.QueryRow(ctx, `
			SELECT alert_group_id::text, escalation_policy_id::text, status, step_index, pass, COALESCE(silence_id::text, ''), waiting_for, repages
			FROM escalations WHERE next_step_at <= $1
			ORDER BY next_step_at LIMIT 1 FOR UPDATE SKIP LOCKED`, p.now()).
			Scan(&esc.groupID, &esc.policyID, &esc.status, &esc.stepIndex, &esc.pass, &esc.silenceID, &esc.waiting, &esc.repages)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read due escalation: %w", err)
		}
		found = true
		if err := p.escalate(ctx, tx, esc); err != nil {
			failed = esc.groupID
			return fmt.Errorf("escalate group %s: %w", esc.groupID, err)
		}
		return nil
	})
	if failed != "" {
		// Best effort: if this fails too, the escalation is simply tried
		// again. Only a timer that is still due is moved: an
		// acknowledgement that waited for the row has set one of its own.
		// A wait for a source that has resolved is forgotten, so that the
		// wakes cannot make it due again before the retry; the other waits
		// are kept.
		_, _ = p.db.Exec(context.WithoutCancel(ctx), `UPDATE escalations SET next_step_at = $2, waiting_for = `+alert.WithoutResolvedSources+`
			WHERE alert_group_id = $1 AND next_step_at <= $4`, failed, p.now().Add(retryEscalationAfter), alert.InhibitionKeyPrefix, p.now())
	}
	return found, err
}

// escalate decides what becomes of an escalation whose timer has run out,
// and does it: the next step, a wait for a silence, or the end.
func (p *Pipeline) escalate(ctx context.Context, tx pgx.Tx, esc escalation) error {
	now := p.now()
	g, alerts, err := p.alerts.GroupWithAlerts(ctx, tx, esc.groupID)
	if err != nil {
		return err
	}
	if g.Status == alert.GroupResolved {
		return p.endEscalation(ctx, tx, esc, escalationResolved, nil)
	}
	policy, known := (*p.policies.Load())[esc.policyID]
	if esc.status != escalationActive {
		return p.repage(ctx, tx, esc, g, alerts, policy, known)
	}
	// Nobody needs to respond any more. The observer has normally said so
	// already, at the moment of the change.
	var firing []alert.Alert
	for _, a := range alerts {
		if a.Status == alert.StatusFiring {
			firing = append(firing, a)
		}
	}
	if len(firing) == 0 {
		return p.endEscalation(ctx, tx, esc, escalationAcknowledged, p.repageAt(policy))
	}

	// A silence keeps Beacon quiet about an alert, and that includes asking
	// more people about it. While every firing alert is silenced the step
	// waits for the silence that ends first.
	if waiting, err := p.waitForQuiet(ctx, tx, esc, firing); waiting || err != nil {
		return err
	}

	if !known || len(policy.Steps) == 0 {
		return p.exhaust(ctx, tx, esc, "the escalation policy of the group is no longer in the configuration", policy)
	}
	// The policy may have fewer steps than when the last one ran: a reload
	// changes it for the escalations in progress too.
	esc.stepIndex++
	if esc.stepIndex >= len(policy.Steps) {
		esc.stepIndex, esc.pass = 0, esc.pass+1
	}
	if esc.pass > policy.Repeat {
		return p.exhaust(ctx, tx, esc, "", policy)
	}
	if err := p.runStep(ctx, tx, g, alerts, policy, esc); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE escalations SET step_index = $2, pass = $3, next_step_at = $4, silence_id = NULL, waiting_for = '{}', updated_at = $5 WHERE alert_group_id = $1`,
		g.ID, esc.stepIndex, esc.pass, now.Add(policy.Steps[esc.stepIndex].Timeout), now)
	if err != nil {
		return fmt.Errorf("move escalation: %w", err)
	}
	return nil
}

// waitForQuiet holds back the next page of an escalation while every one of
// alerts is kept quiet, by a silence or a maintenance window, until the
// first of what keeps them quiet ends, and says so on the timeline once for
// each. waiting is false when an alert is not quiet, and the page may go
// ahead.
func (p *Pipeline) waitForQuiet(ctx context.Context, tx pgx.Tx, esc escalation, alerts []alert.Alert) (waiting bool, err error) {
	now := p.now()
	quiet, err := p.quiet(ctx, tx, alerts, now)
	if err != nil || len(alerts) == 0 || len(quiet) < len(alerts) {
		return false, err
	}
	var wait waits
	for _, h := range quiet {
		wait.add(h)
	}
	if err := p.recordWaits(ctx, tx, esc.groupID, wait, esc.silenceID, esc.waiting, true); err != nil {
		return true, err
	}
	_, err = tx.Exec(ctx, `UPDATE escalations SET next_step_at = $2, silence_id = $3, waiting_for = $5, updated_at = $4 WHERE alert_group_id = $1`,
		esc.groupID, wait.until(now), nullable(wait.silenceID()), now, wait.keys())
	return true, err
}

// repage deals with an escalation that had stopped and whose re-page time
// has come. A group that is still not resolved is paged again from the
// first step of its policy, as if it were new: while an alert is firing the
// policy runs on step by step, and when every alert is acknowledged the
// first step is all, and the next re-page waits RepageAfter again.
//
// Nothing is paged when the policy no longer re-pages or has left the
// configuration: the timer is cleared, and the escalation stays as it was.
// Nothing is paged either while all that is left of the group is snoozed,
// but the timer runs on: an alert may join the group, and the snoozed one be
// resolved before its snooze ends, and the group must not be forgotten.
func (p *Pipeline) repage(ctx context.Context, tx pgx.Tx, esc escalation, g alert.Group, alerts []alert.Alert, policy Policy, known bool) error {
	now := p.now()
	open := unresolved(alerts)
	if !known || policy.RepageAfter <= 0 || len(policy.Steps) == 0 {
		return p.endEscalation(ctx, tx, esc, esc.status, nil)
	}
	if len(open) == 0 {
		return p.endEscalation(ctx, tx, esc, esc.status, p.repageAt(policy))
	}
	// A silence keeps Beacon from paging about an alert, again or not.
	if waiting, err := p.waitForQuiet(ctx, tx, esc, open); waiting || err != nil {
		return err
	}
	esc.repages++
	err := alert.AppendEvent(ctx, tx, &alert.Event{GroupID: g.ID, Type: EventRepaged, Actor: alert.System(), OccurredAt: now, Data: map[string]any{
		"policy":       policy.Name,
		"repage_after": config.Duration(policy.RepageAfter).String(),
		"repage":       esc.repages,
		// What the escalation had become: acknowledged or exhausted.
		"was": esc.status,
	}})
	if err != nil {
		return err
	}
	esc.stepIndex, esc.pass = 0, 0
	if err := p.runStep(ctx, tx, g, alerts, policy, esc); err != nil {
		return err
	}
	status, next := escalationActive, now.Add(policy.Steps[0].Timeout)
	if !anyFiring(alerts) {
		status, next = escalationAcknowledged, now.Add(policy.RepageAfter)
	}
	_, err = tx.Exec(ctx, `UPDATE escalations SET status = $2, step_index = 0, pass = 0, next_step_at = $3, silence_id = NULL, waiting_for = '{}', repages = $4, updated_at = $5
		WHERE alert_group_id = $1`, g.ID, status, next, esc.repages, now)
	if err != nil {
		return fmt.Errorf("re-page: %w", err)
	}
	return nil
}

// endEscalation stops an escalation. Its timer is cleared, or set to repage
// when the group is to be paged again.
func (p *Pipeline) endEscalation(ctx context.Context, tx pgx.Tx, esc escalation, status string, repage *time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE escalations SET status = $2, next_step_at = $4, silence_id = NULL, waiting_for = '{}', updated_at = $3 WHERE alert_group_id = $1`,
		esc.groupID, status, p.now(), repage)
	if err != nil {
		return fmt.Errorf("end escalation: %w", err)
	}
	return nil
}

// exhaust ends an escalation that has nothing left to run while an alert is
// still firing, and says so on the timeline. A policy that re-pages pages
// the group again RepageAfter later; one that has left the configuration
// does not.
func (p *Pipeline) exhaust(ctx context.Context, tx pgx.Tx, esc escalation, why string, policy Policy) error {
	data := map[string]any{}
	if why == "" {
		why = fmt.Sprintf("every step of escalation policy %q ran, %s, and nobody responded", policy.Name, times(policy.Repeat+1))
		data["policy"], data["passes"] = policy.Name, policy.Repeat+1
	}
	data["reason"] = why
	p.logger.WarnContext(ctx, "escalation ended without a response", slog.String("group_id", esc.groupID), slog.String("reason", why))
	if err := alert.AppendEvent(ctx, tx, &alert.Event{GroupID: esc.groupID, Type: EventEscalationExhausted, Actor: alert.System(), OccurredAt: p.now(), Data: data}); err != nil {
		return err
	}
	// Counted once the end is on record. A policy that the configuration
	// no longer has is counted under a fixed name.
	name := policy.Name
	if name == "" {
		name = metrics.Other
	}
	postgres.AfterCommit(ctx, func() { p.exhausted.WithLabelValues(name).Inc() })
	return p.endEscalation(ctx, tx, esc, escalationExhausted, p.repageAt(policy))
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// notified is one notification that a step queued, and skipped one that it
// could not, as the timeline shows them.
type notified struct {
	Target string `json:"target"`
	// User is the email address of the person, and Name what to call them.
	// Both are absent for a shared destination.
	User          string `json:"user,omitempty"`
	Name          string `json:"name,omitempty"`
	Integration   string `json:"integration"`
	IntegrationID string `json:"integration_id"`
	Destination   string `json:"destination"`
}

type skipped struct {
	Target        string `json:"target"`
	User          string `json:"user,omitempty"`
	Name          string `json:"name,omitempty"`
	Integration   string `json:"integration,omitempty"`
	IntegrationID string `json:"integration_id,omitempty"`
	Reason        string `json:"reason"`
	// NotConnected is the service in which the person has no linked
	// account, when that is why they were skipped, and ShownAs how they are
	// named wherever Beacon says who was paged: "Grace Hopper (Slack not
	// connected)".
	NotConnected string `json:"not_connected,omitempty"`
	ShownAs      string `json:"shown_as,omitempty"`
}

// runStep notifies the targets of one step and records the step on the
// timeline. alerts are all those of the group. A target that cannot be
// notified is skipped, logged and named in the event; it never stops the
// others.
func (p *Pipeline) runStep(ctx context.Context, tx pgx.Tx, g alert.Group, alerts []alert.Alert, policy Policy, esc escalation) error {
	step := policy.Steps[esc.stepIndex]
	channels := *p.channels.Load()
	var (
		sent    = []notified{}
		missed  = []skipped{}
		queued  = map[Target]bool{}
		paged   = map[string]bool{}
		people  People
		loadedP = p.people.Load()
	)
	if loadedP != nil {
		people = *loadedP
	}
	skip := func(s skipped) {
		missed = append(missed, s)
		p.logger.WarnContext(ctx, "escalation target not notified", slog.String("group_id", g.ID), slog.String("policy", policy.Name),
			slog.Int("step", esc.stepIndex+1), slog.String("target", s.Target), slog.String("user", s.User), slog.String("integration", s.Integration),
			slog.String("reason", s.Reason))
	}
	// deliver queues one notification, once per destination and step.
	deliver := func(label string, via Via, destination string, person Person) error {
		if _, delivers := channels[via.IntegrationID]; !delivers {
			skip(skipped{Target: label, User: person.Email, Name: nameOf(person), Integration: via.Name, IntegrationID: via.IntegrationID, Reason: "the integration does not deliver notifications"})
			return nil
		}
		t := Target{IntegrationID: via.IntegrationID, Destination: destination}
		if queued[t] {
			return nil
		}
		queued[t] = true
		if person.UserID != "" {
			paged[person.UserID] = true
		}
		sent = append(sent, notified{Target: label, User: person.Email, Name: nameOf(person), Integration: via.Name, IntegrationID: via.IntegrationID, Destination: destination})
		return p.Enqueue(ctx, tx, Notification{GroupID: g.ID, IntegrationID: via.IntegrationID, Destination: destination, Reason: ReasonEscalationStep, UserID: person.UserID})
	}

	for _, target := range step.Targets {
		label := target.Kind + " " + target.Name
		if target.Kind == TargetChannel {
			for _, via := range target.Via {
				if err := deliver(label, via, target.Name, Person{}); err != nil {
					return err
				}
			}
			continue
		}
		persons, none, err := resolve(ctx, tx, people, target)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", label, err)
		}
		if len(persons) == 0 {
			skip(skipped{Target: label, Reason: none})
			continue
		}
		if len(target.Via) == 0 {
			skip(skipped{Target: label, Reason: "no integration in the configuration can reach a person directly"})
			continue
		}
		for _, person := range persons {
			for _, via := range target.Via {
				if _, delivers := channels[via.IntegrationID]; !delivers {
					skip(skipped{Target: label, User: person.Email, Name: nameOf(person), Integration: via.Name, IntegrationID: via.IntegrationID, Reason: "the integration does not deliver notifications"})
					continue
				}
				address, found, err := people.Address(ctx, tx, via.IntegrationID, person.UserID)
				if err != nil {
					return fmt.Errorf("find where %s reaches %s: %w", via.Name, person.Email, err)
				}
				if !found {
					// Skipped for delivery, and still named: they were
					// meant to be paged.
					platform := PlatformName(via.Provider, via.Name)
					skip(skipped{Target: label, User: person.Email, Name: person.name(), Integration: via.Name, IntegrationID: via.IntegrationID,
						Reason: "the person has no linked account for this integration", NotConnected: platform, ShownAs: NotConnected(person.name(), platform)})
					continue
				}
				if err := deliver(label, via, address, person); err != nil {
					return err
				}
			}
		}
	}
	result := stepNotified
	if len(sent) == 0 {
		result = stepNobody
		p.logger.WarnContext(ctx, "an escalation step notified nobody", slog.String("group_id", g.ID), slog.String("policy", policy.Name), slog.Int("step", esc.stepIndex+1))
	}
	// The step is counted once the transaction that ran it has committed:
	// a step that is rolled back runs again, and is one step.
	number := strconv.Itoa(esc.stepIndex + 1)
	postgres.AfterCommit(ctx, func() { p.steps.WithLabelValues(policy.Name, number, result).Inc() })
	if onPage := p.onPage.Load(); onPage != nil && len(paged) > 0 {
		quiet, err := p.quiet(ctx, tx, alerts, p.now())
		if err != nil {
			return err
		}
		severity := WorstSeverity(shownAlerts(g, alerts, quiet))
		postgres.AfterCommit(ctx, func() {
			for userID := range paged {
				(*onPage)(Page{UserID: userID, TeamID: g.TeamID, Severity: severity})
			}
		})
	}
	return alert.AppendEvent(ctx, tx, &alert.Event{GroupID: g.ID, Type: EventEscalated, Actor: alert.System(), OccurredAt: p.now(), Data: map[string]any{
		"policy":   policy.Name,
		"step":     esc.stepIndex + 1,
		"steps":    len(policy.Steps),
		"pass":     esc.pass + 1,
		"passes":   policy.Repeat + 1,
		"timeout":  config.Duration(step.Timeout).String(),
		"notified": sent,
		"skipped":  missed,
	}})
}

// resolve returns the people a target stands for now. When there are none,
// none says why.
func resolve(ctx context.Context, tx pgx.Tx, people People, target StepTarget) (persons []Person, none string, err error) {
	if people == nil {
		return nil, "people cannot be resolved", nil
	}
	switch target.Kind {
	case TargetSchedule:
		persons, err = people.OnCall(ctx, tx, target.ID)
		// A gap in coverage is a state a team may have chosen. The step
		// says so and goes on.
		none = "the schedule has nobody on call: a gap in coverage"
	case TargetTeam:
		persons, err = people.TeamMembers(ctx, tx, target.ID)
		none = "the team has no members who are users"
	case TargetUser:
		person, found, userErr := people.User(ctx, tx, target.Name)
		if found {
			persons = []Person{person}
		}
		err, none = userErr, "no user has this email address"
	default:
		none = "the kind of target is not known"
	}
	return persons, none, err
}

// observeEscalation keeps an escalation in step with the alerts of its
// group, in the transaction of the change:
//
//   - When no alert of the group is firing any more, because the last one
//     was acknowledged, snoozed or resolved, by a person or by the source,
//     the escalation stops. Its timer is cleared, or, when the policy
//     re-pages and the group is not resolved, set to when the group is to be
//     paged again. Once someone has taken the group, further
//     acknowledgements do not push that back.
//   - When a snooze runs out in a group whose escalation had stopped that
//     way, the escalation starts again from its first step, at the next
//     look of the worker. The person who snoozed asked to be reminded.
//   - When a new alert joins such a group, nothing happens here. One page
//     per alert group: the group was taken, and the alert that joins is
//     shown in the messages that exist, which the group's timer updates
//     without notifying anyone. Only a policy that re-pages pages the group
//     again, when its re-page falls due (repage).
//
// Every case locks the escalation first, whatever its state, and reads the
// group in a statement after that. Changes to two alerts of one group then
// take turns here, and the later one sees what the earlier one did: without
// that, an acknowledgement could stop the escalation of a group in which a
// snooze was just running out, and nobody would be paged for that alert.
func (p *Pipeline) observeEscalation(ctx context.Context, tx pgx.Tx, ev alert.Event) error {
	switch ev.Type {
	case alert.EventAcknowledged, alert.EventSnoozed, alert.EventResolved, alert.EventSnoozeEnded:
	default:
		return nil
	}
	now := p.now()
	var (
		esc  = escalation{groupID: ev.GroupID}
		next *time.Time
	)
	err := tx.QueryRow(ctx, `SELECT escalation_policy_id::text, status, next_step_at FROM escalations WHERE alert_group_id = $1 FOR UPDATE`, ev.GroupID).
		Scan(&esc.policyID, &esc.status, &next)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read escalation: %w", err)
	}

	if ev.Type == alert.EventSnoozeEnded {
		if esc.status != escalationAcknowledged {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE escalations SET status = 'active', step_index = -1, pass = 0, next_step_at = $2, silence_id = NULL, waiting_for = '{}', updated_at = $2
			WHERE alert_group_id = $1`, ev.GroupID, now)
		if err != nil {
			return fmt.Errorf("restart escalation: %w", err)
		}
		return nil
	}

	var resolved, firing bool
	err = tx.QueryRow(ctx, `
		SELECT g.status = 'resolved', EXISTS (SELECT 1 FROM alerts a WHERE a.group_id = g.id AND a.status = 'firing')
		FROM alert_groups g WHERE g.id = $1`, ev.GroupID).Scan(&resolved, &firing)
	switch {
	case err != nil:
		return fmt.Errorf("read the state of the group: %w", err)
	case firing || esc.status == escalationResolved:
		return nil
	case resolved:
		return p.endEscalation(ctx, tx, esc, escalationResolved, nil)
	case esc.status == escalationAcknowledged && next != nil:
		// The re-page that waits keeps its time.
		return nil
	}
	return p.endEscalation(ctx, tx, esc, escalationAcknowledged, p.repageAt((*p.policies.Load())[esc.policyID]))
}

// WakeEscalationsWaitingFor makes the next step of every escalation that
// waits for the end of a silence due now. Call it through the transaction
// that ends the silence early.
//
// The escalations are locked in the order of their groups first, as every
// transaction that locks the escalations of several groups does (see
// alert.Store.ExpireSnoozes); an update alone locks them in whatever order
// it finds them.
func (p *Pipeline) WakeEscalationsWaitingFor(ctx context.Context, tx pgx.Tx, silenceID string) error {
	now := p.now()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM escalations WHERE silence_id = $1 AND next_step_at > $2 ORDER BY alert_group_id FOR UPDATE`, silenceID, now); err != nil {
		return fmt.Errorf("lock the escalations that wait for silence %s: %w", silenceID, err)
	}
	_, err := tx.Exec(ctx, `UPDATE escalations SET next_step_at = $2, updated_at = $2 WHERE silence_id = $1 AND next_step_at > $2`, silenceID, now)
	if err != nil {
		return fmt.Errorf("wake the escalations that wait for silence %s: %w", silenceID, err)
	}
	return nil
}

// wakeEscalationsOfResolved makes due every escalation that an inhibition
// held back and whose source has resolved since, as
// alert.Store.WakeGroupsWaitingOnResolved does for groups.
func (p *Pipeline) wakeEscalationsOfResolved(ctx context.Context) error {
	now := p.now()
	_, err := p.db.Exec(ctx, `UPDATE escalations e SET next_step_at = $2, updated_at = $2
		WHERE e.waiting_for <> '{}' AND e.next_step_at > $2
			AND EXISTS (SELECT 1 FROM unnest(e.waiting_for) k JOIN alerts a ON a.id::text = substr(k, length($1) + 1)
				WHERE starts_with(k, $1) AND a.status = 'resolved')`, inhibit.KeyPrefix, now)
	if err != nil {
		return fmt.Errorf("wake the escalations that wait for a resolved alert: %w", err)
	}
	return nil
}

// WakeEscalationsWaitingOn makes the next step of every escalation that
// waits for something whose key begins with prefix due now, as
// alert.Store.WakeGroupsWaitingOn does for groups. Call it through the
// transaction of the change.
func (p *Pipeline) WakeEscalationsWaitingOn(ctx context.Context, q postgres.Execer, prefix string) error {
	now := p.now()
	_, err := q.Exec(ctx, `UPDATE escalations SET next_step_at = $2, updated_at = $2
		WHERE waiting_for <> '{}' AND next_step_at > $2 AND EXISTS (SELECT 1 FROM unnest(waiting_for) k WHERE starts_with(k, $1))`, prefix, now)
	if err != nil {
		return fmt.Errorf("wake the escalations that wait for %s: %w", prefix, err)
	}
	return nil
}
