package notify

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
	"github.com/thanoslabs/beacon/internal/silence"
)

// DefaultGroupPollInterval is how often a process looks for groups whose
// notification is due.
const DefaultGroupPollInterval = time.Second

// This file decides when a notification about an alert group is queued.
// docs/notifications.md describes the rules; in short:
//
//   - What sources report (alerts that join a group, alerts that resolve) is
//     batched. A group has a time at which its next notification is due, kept
//     in Postgres by the alert store; NotifyDueGroups queues what has fallen
//     due. The first notification of a group waits for its group_wait, and
//     later ones keep its group_interval apart.
//   - What people do (acknowledge, snooze, resolve) and the end of a snooze
//     is told at once, by Observe, to every destination that has already
//     been told about the group.

// RunGroups queues the notifications of groups as they fall due, until ctx is
// cancelled. Several replicas may run it at once; see NotifyDueGroups.
func (p *Pipeline) RunGroups(ctx context.Context, interval time.Duration, worker *progress.Worker) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := p.notifyDueGroups(ctx, worker); err != nil && ctx.Err() == nil {
			p.logger.ErrorContext(ctx, "notify about due groups", slog.Any("error", err))
		}
	}
}

// NotifyDueGroups queues a notification for every group whose notification
// is due, and reports for how many it did. Each due group is handled in one
// transaction that also marks it as notified, so a group is notified once
// however many replicas call this at the same time, and a crash leaves it
// due.
func (p *Pipeline) NotifyDueGroups(ctx context.Context) (n int, err error) {
	return p.notifyDueGroups(ctx, nil)
}

// notifyDueGroups tells worker what became of each group.
func (p *Pipeline) notifyDueGroups(ctx context.Context, worker *progress.Worker) (n int, err error) {
	if in := *p.inhibitor.Load(); in != nil && in.HasRules() {
		if err := p.alerts.WakeGroupsWaitingOnResolved(ctx, p.db, inhibit.KeyPrefix); err != nil {
			worker.Report(false, err)
			return 0, err
		}
	}
	for ctx.Err() == nil {
		found, err := p.alerts.NotifyDueGroup(ctx, p.notifyGroup)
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

// Silences is what the pipeline needs from the store of silences.
type Silences interface {
	// Active returns the silences in force at a time, read through q.
	Active(ctx context.Context, q silence.Querier, at time.Time) ([]silence.Silence, error)
}

// Windows is what the pipeline needs from the store of maintenance windows.
type Windows interface {
	// Active returns the occurrences in force at a time, the one that ends
	// first at the top, read through q.
	Active(ctx context.Context, q silence.Querier, at time.Time) ([]maintenance.Occurrence, error)
}

// Inhibitor is what the pipeline needs to know which alerts a broader one
// inhibits.
type Inhibitor interface {
	// Inhibited returns, for each of alerts that is inhibited, what
	// inhibits it, read through q.
	Inhibited(ctx context.Context, q alert.Reader, alerts []alert.Alert) (map[string]inhibit.Inhibition, error)
	// HasRules reports whether any rule is in force. Without one nothing
	// waits for an inhibition: the reload that removed the last rule woke
	// whatever did.
	HasRules() bool
}

// InhibitionRecheck is how long a group or an escalation that an inhibition
// holds back waits before it is looked at again regardless. What wakes it is
// its source resolving: every look for due groups and due steps first makes
// due whatever waits for an inhibition whose source has resolved
// (alert.Store.WakeGroupsWaitingOnResolved, wakeEscalationsOfResolved), so
// nothing that resolves is missed, whichever transaction commits first. This
// is a safety net, not the mechanism.
const InhibitionRecheck = 5 * time.Minute

// EventInhibited is written on the timeline of a group when an inhibition
// keeps its notification back, with the rule and the source alert.
const EventInhibited alert.EventType = "notification_inhibited"

// EventSilenced is written on the timeline of a group when a silence keeps
// its notification back, with the silence and when it ends.
const EventSilenced alert.EventType = "notification_silenced"

// EventInMaintenance is written on the timeline of a group when a
// maintenance window keeps its notification back, with the window, its
// reason and when its occurrence ends.
const EventInMaintenance alert.EventType = "notification_in_maintenance"

// The values of the reason label of the counter of held notifications.
const (
	heldSilence     = "silence"
	heldMaintenance = "maintenance"
	heldInhibition  = "inhibition"
)

// held says what keeps an alert quiet: among the silences that match it the
// one that ends first, every maintenance window in force that matches it,
// the one whose occurrence ends first at the top, and the inhibition that
// holds it back. At least one is set.
type held struct {
	silence     *silence.Silence
	maintenance []*maintenance.Occurrence
	inhibition  *inhibit.Inhibition
}

// Quiet returns the identifiers of the alerts of alerts that a silence, a
// maintenance window or an inhibition keeps quiet now. It is the question
// an escalation step asks before it pages (waitForQuiet), so the API asks
// it too: an alert that the next step would wait for is not paging.
func (p *Pipeline) Quiet(ctx context.Context, alerts []alert.Alert) (map[string]bool, error) {
	check, err := p.QuietNow(ctx)
	if err != nil {
		return nil, err
	}
	return check(ctx, alerts)
}

// QuietNow reads the silences and maintenance windows in force now, once,
// and returns what answers Quiet for any number of batches of alerts with
// them: what one request of the API asks, however many batches it reads.
// Only the inhibitions, which depend on the alerts, are read per batch.
func (p *Pipeline) QuietNow(ctx context.Context) (func(context.Context, []alert.Alert) (map[string]bool, error), error) {
	at := p.now()
	silences, windows, err := p.quietSources(ctx, p.db, at)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, alerts []alert.Alert) (map[string]bool, error) {
		found, err := p.matchQuiet(ctx, p.db, alerts, silences, windows)
		if err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(found))
		for id := range found {
			out[id] = true
		}
		return out, nil
	}, nil
}

// quiet returns, for each alert that something keeps quiet, what does. It
// reads through q, which may be a transaction.
func (p *Pipeline) quiet(ctx context.Context, q silence.Querier, alerts []alert.Alert, at time.Time) (map[string]held, error) {
	if len(alerts) == 0 {
		return nil, nil
	}
	silences, windows, err := p.quietSources(ctx, q, at)
	if err != nil {
		return nil, err
	}
	return p.matchQuiet(ctx, q, alerts, silences, windows)
}

// quietSources reads the silences and the occurrences of maintenance
// windows in force at at.
func (p *Pipeline) quietSources(ctx context.Context, q silence.Querier, at time.Time) (silences []silence.Silence, windows []maintenance.Occurrence, err error) {
	if s := *p.silences.Load(); s != nil {
		if silences, err = s.Active(ctx, q, at); err != nil {
			return nil, nil, err
		}
	}
	if w := *p.windows.Load(); w != nil {
		if windows, err = w.Active(ctx, q, at); err != nil {
			return nil, nil, err
		}
	}
	return silences, windows, nil
}

// matchQuiet returns, for each alert that the silences, the windows or an
// inhibition keep quiet, what does.
func (p *Pipeline) matchQuiet(ctx context.Context, q silence.Querier, alerts []alert.Alert, silences []silence.Silence, windows []maintenance.Occurrence) (map[string]held, error) {
	if len(alerts) == 0 {
		return nil, nil
	}
	var inhibited map[string]inhibit.Inhibition
	if i := *p.inhibitor.Load(); i != nil {
		var err error
		if inhibited, err = i.Inhibited(ctx, q, alerts); err != nil {
			return nil, err
		}
	}
	if len(silences) == 0 && len(windows) == 0 && len(inhibited) == 0 {
		return nil, nil
	}
	out := map[string]held{}
	for _, a := range alerts {
		var h held
		// Both lists have the one that ends first at the top.
		for i := range silences {
			if silences[i].Silences(a.Labels) {
				h.silence = &silences[i]
				break
			}
		}
		for i := range windows {
			if windows[i].Window.Matches(a.Labels) {
				h.maintenance = append(h.maintenance, &windows[i])
			}
		}
		if in, ok := inhibited[a.ID]; ok {
			h.inhibition = &in
		}
		if h.silence != nil || len(h.maintenance) > 0 || h.inhibition != nil {
			out[a.ID] = h
		}
	}
	return out, nil
}

// waits is what a group's notification, or an escalation's next step, waits
// for: of everything that keeps its alerts quiet, the silence that ends
// first, and every maintenance window, by key. Each window is remembered, so
// that ending any of them early wakes what waits, and each gets its event.
type waits struct {
	silence     *silence.Silence
	maintenance map[string]*maintenance.Occurrence
	inhibitions map[string]*inhibit.Inhibition
}

// add takes what keeps one alert quiet into account.
func (w *waits) add(h held) {
	if s := h.silence; s != nil && (w.silence == nil || s.EndsAt.Before(w.silence.EndsAt)) {
		w.silence = s
	}
	for _, m := range h.maintenance {
		if w.maintenance == nil {
			w.maintenance = map[string]*maintenance.Occurrence{}
		}
		w.maintenance[m.Window.Key()] = m
	}
	if in := h.inhibition; in != nil {
		if w.inhibitions == nil {
			w.inhibitions = map[string]*inhibit.Inhibition{}
		}
		w.inhibitions[in.Key()] = in
	}
}

// until returns when the first of what is waited for ends, or zero. An
// inhibition has no end: it is looked at again InhibitionRecheck after now.
func (w waits) until(now time.Time) time.Time {
	var t time.Time
	if len(w.inhibitions) > 0 {
		t = now.Add(InhibitionRecheck)
	}
	if w.silence != nil && (t.IsZero() || w.silence.EndsAt.Before(t)) {
		t = w.silence.EndsAt
	}
	for _, m := range w.maintenance {
		if t.IsZero() || m.EndsAt.Before(t) {
			t = m.EndsAt
		}
	}
	return t
}

func (w waits) silenceID() string {
	if w.silence == nil {
		return ""
	}
	return w.silence.ID
}

// keys returns what is waited for besides a silence, as the group or the
// escalation remembers it.
func (w waits) keys() []string {
	keys := make([]string, 0, len(w.maintenance)+len(w.inhibitions))
	for key := range w.maintenance {
		keys = append(keys, key)
	}
	for key := range w.inhibitions {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// recordWaits says on the timeline of the group what it waits for that it did
// not wait for before, given the silence and the keys it waited for, and
// counts it once the transaction has committed. escalation says that it is
// the escalation that waits.
func (p *Pipeline) recordWaits(ctx context.Context, tx pgx.Tx, groupID string, w waits, silenceID string, keys []string, escalation bool) error {
	now := p.now()
	if s := w.silence; s != nil && s.ID != silenceID {
		data := map[string]any{"silence_id": s.ID, "until": s.EndsAt.UTC().Format(time.RFC3339)}
		if escalation {
			data["escalation"] = true
		}
		if err := alert.AppendEvent(ctx, tx, &alert.Event{GroupID: groupID, Type: EventSilenced, Actor: alert.System(), OccurredAt: now, Data: data}); err != nil {
			return err
		}
		postgres.AfterCommit(ctx, func() { p.held.WithLabelValues(heldSilence).Inc() })
	}
	for _, key := range w.keys() {
		if slices.Contains(keys, key) {
			continue
		}
		if in, ok := w.inhibitions[key]; ok {
			data := map[string]any{"rule": in.Rule, "source_alert_id": in.Source.ID}
			if name := in.Source.Labels["alertname"]; name != "" {
				data["source_alertname"] = name
			}
			if escalation {
				data["escalation"] = true
			}
			if err := alert.AppendEvent(ctx, tx, &alert.Event{GroupID: groupID, Type: EventInhibited, Actor: alert.System(), OccurredAt: now, Data: data}); err != nil {
				return err
			}
			postgres.AfterCommit(ctx, func() { p.held.WithLabelValues(heldInhibition).Inc() })
			continue
		}
		m := w.maintenance[key]
		data := map[string]any{"reason": m.Window.Reason, "until": m.EndsAt.UTC().Format(time.RFC3339)}
		if m.Window.Provisioned() {
			data["window"] = m.Window.Name
		} else {
			data["window_id"] = m.Window.ID
		}
		if escalation {
			data["escalation"] = true
		}
		if err := alert.AppendEvent(ctx, tx, &alert.Event{GroupID: groupID, Type: EventInMaintenance, Actor: alert.System(), OccurredAt: now, Data: data}); err != nil {
			return err
		}
		postgres.AfterCommit(ctx, func() { p.held.WithLabelValues(heldMaintenance).Inc() })
	}
	return nil
}

// hidden reports whether an alert is kept out of notifications: a silence
// or a maintenance window keeps it quiet, and no notification has shown it.
// An alert that people were told about before it was quieted stays in the
// group's message, so that the message does not keep showing it as it was.
func hidden(g alert.Group, a alert.Alert, quiet map[string]held) bool {
	_, quieted := quiet[a.ID]
	_, shown := g.NotifiedAlerts[a.ID]
	return quieted && !shown
}

// notifyGroup decides what a due group gets, with silences and maintenance
// windows taken into account, and queues it.
//
//   - A group that has had no notification gets its first when at least one
//     of its open alerts is not quiet.
//   - A group that has had one gets an update when there is news: an alert
//     that is not hidden and has not been shown, or has not been shown as it
//     is now. An alert that joins or resolves while quiet is no news.
//   - Whenever something keeps an open alert of the group quiet, the group
//     is due again when the first of it ends, to see what there is to tell
//     then.
func (p *Pipeline) notifyGroup(ctx context.Context, tx pgx.Tx, g alert.Group, alerts []alert.Alert) (alert.Outcome, error) {
	now := p.now()
	quiet, err := p.quiet(ctx, tx, alerts, now)
	if err != nil {
		return alert.Outcome{}, err
	}
	var (
		out   alert.Outcome
		loud  bool
		news  bool
		shown = map[string]string{}
		wait  waits
	)
	for _, a := range alerts {
		open := a.Status != alert.StatusResolved
		if h, quieted := quiet[a.ID]; quieted && open {
			wait.add(h)
		}
		if hidden(g, a, quiet) {
			continue
		}
		loud = loud || open
		shown[a.ID] = alert.ShownAs(a)
		news = news || g.NotifiedAlerts[a.ID] != shown[a.ID]
	}
	out.RetryAt, out.SilenceID, out.Waiting = wait.until(now), wait.silenceID(), wait.keys()
	// What newly keeps an alert quiet goes on the timeline whether or not
	// the others are told about, so that every quiet alert has its record.
	if err := p.recordWaits(ctx, tx, g.ID, wait, g.SilenceID, g.Waiting, false); err != nil {
		return alert.Outcome{}, err
	}

	switch {
	case g.NotifiedAt == nil && loud:
		err = p.startEscalation(ctx, tx, g, alerts)
	case g.NotifiedAt != nil && news:
		reason := ReasonGroupUpdate
		if g.Status == alert.GroupResolved {
			reason = ReasonResolved
		}
		err = p.enqueueUpdate(ctx, tx, g.ID, reason)
	default:
		// Nothing to tell.
		return out, nil
	}
	out.Notified, out.Shown = true, shown
	return out, err
}

// unsilenced returns the alerts of a group that a message about it shows:
// all but the hidden ones. When every alert is hidden, which happens when
// someone acts on a group whose alerts have all been silenced since, the
// message shows them all rather than nothing.
func (p *Pipeline) unsilenced(ctx context.Context, g alert.Group, alerts []alert.Alert) ([]alert.Alert, error) {
	quiet, err := p.quiet(ctx, p.db, alerts, p.now())
	if err != nil {
		return alerts, err
	}
	return shownAlerts(g, alerts, quiet), nil
}

// shownAlerts leaves the hidden alerts out, as unsilenced describes.
func shownAlerts(g alert.Group, alerts []alert.Alert, quiet map[string]held) []alert.Alert {
	shown := make([]alert.Alert, 0, len(alerts))
	for _, a := range alerts {
		if !hidden(g, a, quiet) {
			shown = append(shown, a)
		}
	}
	if len(shown) == 0 {
		return alerts
	}
	return shown
}

// EventNotNotified is written on the timeline of a group whose first
// notification went to nobody because it has no escalation policy to run,
// with the reason.
const EventNotNotified alert.EventType = "not_notified"

// immediate holds the changes of state that are told at once when a person
// or Beacon itself made them.
var immediate = map[alert.EventType]bool{
	alert.EventAcknowledged: true,
	alert.EventSnoozed:      true,
	alert.EventSnoozeEnded:  true,
	alert.EventResolved:     true,
}

// noteEvents are the changes of notes. They refresh only the messages that
// are edited in place in a shared destination (Editor): a note is not news
// worth a new email, a new webhook delivery or a direct message, and those
// show the notes in their next update.
var noteEvents = map[alert.EventType]bool{
	alert.EventNoteAdded:   true,
	alert.EventNoteEdited:  true,
	alert.EventNoteDeleted: true,
	alert.EventNotePurged:  true,
}

// Observe is an alert observer. It stops and restarts the escalation of a
// group as the state of its alerts changes, and it queues an update when a
// person, or Beacon itself, changes the state of an alert, and when somebody
// adds, edits or deletes a note. Register it with
// alert.Store.Observe.
//
// It queues nothing for what a source reports: that is batched by the
// group's timer. It queues nothing for a group that has not been notified
// yet either: there is no message to update, and the first one will show the
// state as it is by then.
func (p *Pipeline) Observe(ctx context.Context, tx pgx.Tx, ev alert.Event, _ alert.Alert) error {
	// Escalation follows every change of state, whoever made it.
	if err := p.observeEscalation(ctx, tx, ev); err != nil {
		return err
	}
	note := noteEvents[ev.Type]
	if (!immediate[ev.Type] && !note) || ev.Actor.Type == alert.ActorSource {
		return nil
	}
	var notified, resolved bool
	err := tx.QueryRow(ctx, `SELECT notified_at IS NOT NULL, status = 'resolved' FROM alert_groups WHERE id = $1`, ev.GroupID).Scan(&notified, &resolved)
	if err != nil {
		return fmt.Errorf("read alert group: %w", err)
	}
	if !notified {
		return nil
	}
	if note {
		return p.enqueueEdit(ctx, tx, ev.GroupID)
	}
	reason := ReasonGroupUpdate
	if resolved {
		reason = ReasonResolved
	}
	return p.enqueueUpdate(ctx, tx, ev.GroupID, reason)
}

// Editor is implemented by a channel whose update edits the message it
// delivered before, rather than deliver a new one. Only such a channel is
// told about a change that is not worth a new message, such as a note.
type Editor interface {
	EditsInPlace() bool
}

// enqueueEdit queues an update about the group to every shared destination
// of a channel that edits in place and has been told about the group. A
// destination with a notification still waiting gets none, as in
// enqueueUpdate, and the waiting one keeps its reason: a note changes no
// state.
func (p *Pipeline) enqueueEdit(ctx context.Context, tx pgx.Tx, groupID string) error {
	editors := []string{}
	// The interface is asked of the registered channel itself: a channel
	// wrapped in another type (for metrics, say) loses its in-place edits
	// unless the wrapper implements Editor too.
	for id, ch := range *p.channels.Load() {
		if e, ok := ch.(Editor); ok && e.EditsInPlace() {
			editors = append(editors, id)
		}
	}
	if len(editors) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM notifications
		WHERE alert_group_id = $1 AND status = 'pending' AND attempts = 0 FOR UPDATE`, groupID)
	if err != nil {
		return fmt.Errorf("lock waiting notifications: %w", err)
	}
	now := p.now()
	_, err = tx.Exec(ctx, `
		INSERT INTO notifications (alert_group_id, integration_id, destination, reason, next_attempt_at, created_at)
		SELECT n.alert_group_id, n.integration_id, n.destination, $2, $3::timestamptz, $3::timestamptz
		FROM notifications n
		WHERE n.alert_group_id = $1 AND n.integration_id::text = ANY($4)
			AND NOT EXISTS (
				SELECT 1 FROM notifications u
				WHERE u.alert_group_id = n.alert_group_id AND u.integration_id = n.integration_id
					AND u.destination = n.destination AND u.user_id IS NOT NULL)
			AND NOT EXISTS (
				SELECT 1 FROM notifications w
				WHERE w.alert_group_id = n.alert_group_id AND w.integration_id = n.integration_id
					AND w.destination = n.destination AND w.status = 'pending' AND w.attempts = 0)
		GROUP BY n.alert_group_id, n.integration_id, n.destination`,
		groupID, ReasonGroupUpdate, now, editors)
	if err != nil {
		return fmt.Errorf("queue edit: %w", err)
	}
	return nil
}

// enqueueUpdate queues a notification about the group to every destination
// that has been told about it before. An update to a person stays an update
// to that person: it carries the user of the notification it follows, so a
// channel can tell a person from a shared destination.
//
// A message is built when it is delivered, so a notification that is still
// waiting in the queue will show this change anyway. Such a destination gets
// no second notification: acknowledging a group of fifty alerts is fifty
// state changes and one update. The waiting notifications are locked first,
// which keeps a worker from claiming one between the check and the commit of
// the change it has to show.
//
// TestNotifyingAGroupDoesNotBlockItsObservers (lockorder_test.go) repeats
// the first statement and the insert by hand, to stop between them: change
// it with them.
func (p *Pipeline) enqueueUpdate(ctx context.Context, tx pgx.Tx, groupID string, reason Reason) error {
	now := p.now()
	_, err := tx.Exec(ctx, `SELECT 1 FROM notifications
		WHERE alert_group_id = $1 AND status = 'pending' AND attempts = 0 FOR UPDATE`, groupID)
	if err != nil {
		return fmt.Errorf("lock waiting notifications: %w", err)
	}
	// A waiting update takes the newer reason. The first notification of a
	// group keeps its own.
	_, err = tx.Exec(ctx, `UPDATE notifications SET reason = $2
		WHERE alert_group_id = $1 AND status = 'pending' AND attempts = 0 AND reason <> $3`, groupID, reason, ReasonEscalationStep)
	if err != nil {
		return fmt.Errorf("update waiting notifications: %w", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO notifications (alert_group_id, integration_id, destination, reason, next_attempt_at, created_at, user_id)
		SELECT n.alert_group_id, n.integration_id, n.destination, $2, $3::timestamptz, $3::timestamptz,
			(array_agg(n.user_id) FILTER (WHERE n.user_id IS NOT NULL))[1]
		FROM notifications n
		WHERE n.alert_group_id = $1 AND NOT EXISTS (
			SELECT 1 FROM notifications w
			WHERE w.alert_group_id = n.alert_group_id AND w.integration_id = n.integration_id
				AND w.destination = n.destination AND w.status = 'pending' AND w.attempts = 0)
		GROUP BY n.alert_group_id, n.integration_id, n.destination`,
		groupID, reason, now)
	if err != nil {
		return fmt.Errorf("queue update: %w", err)
	}
	return nil
}
