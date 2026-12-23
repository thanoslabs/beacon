package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
)

// The routes of alerts and of their groups.
const (
	AlertsPath = "/api/v1/alerts"
	GroupsPath = "/api/v1/alert-groups"
	MoodPath   = "/api/v1/mood"
)

// MaxSnooze bounds how long an alert may be snoozed through the API. A
// snooze that never ends is an alert nobody will see again.
const MaxSnooze = 30 * config.Day

// AlertStore is what the alerts API needs from the alert store.
type AlertStore interface {
	List(ctx context.Context, f alert.Filter) ([]alert.View, error)
	View(ctx context.Context, alertID string) (alert.View, error)
	Views(ctx context.Context, groupID string) ([]alert.View, error)
	GroupView(ctx context.Context, groupID string) (alert.GroupView, error)
	Events(ctx context.Context, alertID string, after int64, limit int) ([]alert.Event, bool, error)
	Apply(ctx context.Context, alertID string, action alert.Action, actor alert.Actor, opts alert.Options) (alert.Alert, error)
	ApplyToGroup(ctx context.Context, groupID string, action alert.Action, actor alert.Actor, opts alert.Options) ([]alert.Alert, error)
}

// Alerts serves the alerts API.
type Alerts struct {
	logger *slog.Logger
	store  AlertStore
	now    func() time.Time
	// maintenance says which alerts are in maintenance. It holds nil until
	// SetMaintenance is called, and then none is.
	maintenance Maintenance
	// inhibitions says which alerts a broader one inhibits. It holds nil
	// until SetInhibitions is called, and then none is.
	inhibitions Inhibitions
	// quiet says which alerts the next escalation step would wait for. It
	// holds nil until SetQuiet is called, and then none is.
	quiet Quiet
}

// Quiet is what the alerts API asks of the notification pipeline: which
// alerts a silence, a maintenance window or an inhibition keeps quiet now
// (notify.Pipeline.QuietNow). Such an alert is not paging, because the next
// step of its escalation waits. QuietNow reads the silences and windows
// once, and the check it returns answers for batch after batch of one
// request.
type Quiet interface {
	QuietNow(ctx context.Context) (func(ctx context.Context, alerts []alert.Alert) (map[string]bool, error), error)
}

// SetQuiet makes paging leave out the alerts that q keeps quiet. Call it
// before the handler is used.
func (h *Alerts) SetQuiet(q Quiet) { h.quiet = q }

// InhibitionRef is what inhibits an alert, as the API answers: the rule and
// the open alert that matched its source.
type InhibitionRef struct {
	AlertID   string  `json:"alert_id"`
	Alertname *string `json:"alertname"`
	Rule      string  `json:"rule"`
}

// Inhibitions is what the alerts API needs from inhibition.
type Inhibitions interface {
	// Find returns, for each alert, what inhibits it now, or nil.
	Find(ctx context.Context, alerts []alert.Alert) ([]*InhibitionRef, error)
}

// SetInhibitions makes the answers say which alerts are inhibited. Call it
// before the handler is used.
func (h *Alerts) SetInhibitions(i Inhibitions) { h.inhibitions = i }

// MaintenanceRef is the maintenance window that keeps an alert quiet, as
// the API answers: by identifier when it was created through the API, by
// name when it is defined in the files.
type MaintenanceRef struct {
	ID     *string   `json:"id"`
	Name   *string   `json:"name"`
	Reason string    `json:"reason"`
	EndsAt time.Time `json:"ends_at"`
}

// Maintenance is what the alerts API needs from maintenance windows.
type Maintenance interface {
	// Find returns, for each set of labels, the window in force now that
	// matches them, the one that ends first, or nil.
	Find(ctx context.Context, labels []map[string]string) ([]*MaintenanceRef, error)
}

// SetMaintenance makes the answers say which alerts are in maintenance.
// Call it before the handler is used.
func (h *Alerts) SetMaintenance(m Maintenance) { h.maintenance = m }

// Mark says in each open alert of bodies whether a maintenance window keeps
// it quiet now, and whether a broader alert inhibits it.
func (h *Alerts) Mark(ctx context.Context, bodies []AlertBody) error {
	if err := h.markInhibited(ctx, bodies); err != nil {
		return err
	}
	if h.maintenance == nil || len(bodies) == 0 {
		return nil
	}
	var (
		labels []map[string]string
		at     []int
	)
	for i, b := range bodies {
		if b.Status != alert.StatusResolved {
			labels, at = append(labels, b.Labels), append(at, i)
		}
	}
	if len(labels) == 0 {
		return nil
	}
	found, err := h.maintenance.Find(ctx, labels)
	if err != nil {
		return err
	}
	for j, i := range at {
		bodies[i].Maintenance = found[j]
	}
	return nil
}

// markInhibited says in each open alert of bodies what inhibits it.
func (h *Alerts) markInhibited(ctx context.Context, bodies []AlertBody) error {
	if h.inhibitions == nil || len(bodies) == 0 {
		return nil
	}
	var (
		alerts []alert.Alert
		at     []int
	)
	for i, b := range bodies {
		if b.Status != alert.StatusResolved {
			alerts, at = append(alerts, alert.Alert{ID: b.ID, Labels: b.Labels, Status: b.Status}), append(at, i)
		}
	}
	if len(alerts) == 0 {
		return nil
	}
	found, err := h.inhibitions.Find(ctx, alerts)
	if err != nil {
		return err
	}
	for j, i := range at {
		bodies[i].InhibitedBy = found[j]
	}
	return nil
}

// settler turns Paging off for the views that something keeps quiet now:
// the store knows only what the escalation recorded when its step was last
// due, and a silence, a window or an inhibition can have begun since. One
// serves one request: it asks the pipeline for the silences and windows the
// first time an alert is paging, and keeps them for every later batch.
type settler struct {
	quiet Quiet
	check func(ctx context.Context, alerts []alert.Alert) (map[string]bool, error)
}

func (h *Alerts) settler() *settler { return &settler{quiet: h.quiet} }

func (s *settler) settle(ctx context.Context, views []alert.View) error {
	if s.quiet == nil {
		return nil
	}
	var paging []alert.Alert
	for _, v := range views {
		if v.Paging {
			paging = append(paging, v.Alert)
		}
	}
	if len(paging) == 0 {
		return nil
	}
	if s.check == nil {
		check, err := s.quiet.QuietNow(ctx)
		if err != nil {
			return err
		}
		s.check = check
	}
	quiet, err := s.check(ctx, paging)
	if err != nil {
		return err
	}
	for i := range views {
		if quiet[views[i].ID] {
			views[i].Paging = false
		}
	}
	return nil
}

// Bodies returns alerts as the API answers them, with paging settled: what
// another route that answers alerts, such as the preview of a silence, uses.
func (h *Alerts) Bodies(ctx context.Context, views ...alert.View) ([]AlertBody, error) {
	if err := h.settler().settle(ctx, views); err != nil {
		return nil, err
	}
	return h.build(ctx, views)
}

// build returns alerts whose Paging is settled as the API answers them.
func (h *Alerts) build(ctx context.Context, views []alert.View) ([]AlertBody, error) {
	out := make([]AlertBody, 0, len(views))
	for _, v := range views {
		out = append(out, AlertOf(v))
	}
	return out, h.Mark(ctx, out)
}

// body returns one alert as the API answers it.
func (h *Alerts) body(ctx context.Context, v alert.View) (AlertBody, error) {
	out, err := h.Bodies(ctx, v)
	if err != nil {
		return AlertBody{}, err
	}
	return out[0], nil
}

// NewAlerts returns a handler that reads and changes alerts through store.
func NewAlerts(logger *slog.Logger, store AlertStore) *Alerts {
	return &Alerts{logger: logger, store: store, now: time.Now}
}

// SetClock replaces the clock, so tests can move time.
func (h *Alerts) SetClock(now func() time.Time) { h.now = now }

// Routes are the routes of alerts. All are open to members: seeing alerts
// and responding to them is what being on call is. Whoever acts is recorded
// on the timeline, as in chat.
func (h *Alerts) Routes() []access.Route {
	routes := []access.Route{
		{Pattern: "GET " + AlertsPath, Level: access.Member, Handler: http.HandlerFunc(h.list)},
		{Pattern: "GET " + AlertsPath + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.get)},
		{Pattern: "GET " + AlertsPath + "/{id}/timeline", Level: access.Member, Handler: http.HandlerFunc(h.timeline)},
		{Pattern: "GET " + GroupsPath + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.group)},
		{Pattern: "GET " + MoodPath, Level: access.Member, Handler: http.HandlerFunc(h.mood)},
	}
	for _, action := range []alert.Action{alert.ActionAcknowledge, alert.ActionSnooze, alert.ActionResolve} {
		routes = append(routes,
			access.Route{Pattern: "POST " + AlertsPath + "/{id}/" + string(action), Level: access.Member, Handler: h.act(action, false)},
			access.Route{Pattern: "POST " + GroupsPath + "/{id}/" + string(action), Level: access.Member, Handler: h.act(action, true)},
		)
	}
	return routes
}

// AlertBody is an alert, as the API answers.
type AlertBody struct {
	ID          string            `json:"id"`
	GroupID     string            `json:"group_id"`
	Source      string            `json:"source"`
	Fingerprint string            `json:"fingerprint"`
	Status      alert.Status      `json:"status"`
	Severity    alert.Severity    `json:"severity"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	// Links are the web addresses the source sent with the alert, by name.
	Links map[string]string `json:"links"`
	// Team, Service and RoutingRule are what routing assigned, or null.
	Team           *string    `json:"team"`
	Service        *string    `json:"service"`
	RoutingRule    *string    `json:"routing_rule"`
	StartedAt      time.Time  `json:"started_at"`
	LastReceivedAt time.Time  `json:"last_received_at"`
	AcknowledgedAt *time.Time `json:"acknowledged_at"`
	SnoozedUntil   *time.Time `json:"snoozed_until"`
	ResolvedAt     *time.Time `json:"resolved_at"`
	// Actions are what can be done to the alert in its state.
	Actions []alert.Action `json:"actions"`
	// Maintenance is the maintenance window that keeps the alert quiet now,
	// or null. A resolved alert is never in maintenance.
	Maintenance *MaintenanceRef `json:"maintenance"`
	// InhibitedBy is what inhibits the alert now, or null. A resolved alert
	// is never inhibited.
	InhibitedBy *InhibitionRef `json:"inhibited_by"`
	// Paging says that Beacon is paging someone about the alert and nobody
	// has responded yet (alert.View.Paging).
	Paging bool `json:"paging"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// actionsOf lists what the state machine allows for an alert.
func actionsOf(status alert.Status) []alert.Action {
	out := []alert.Action{}
	for _, action := range []alert.Action{alert.ActionAcknowledge, alert.ActionSnooze, alert.ActionResolve} {
		if _, err := alert.Next(status, action); err == nil {
			out = append(out, action)
		}
	}
	return out
}

// AlertOf returns an alert as the API answers it.
func AlertOf(v alert.View) AlertBody {
	return AlertBody{
		ID: v.ID, GroupID: v.GroupID, Source: v.Source, Fingerprint: v.Fingerprint, Status: v.Status, Severity: v.Severity,
		Labels: nonNil(v.Labels), Annotations: nonNil(v.Annotations), Links: nonNil(v.Links),
		Team: optional(v.Team), Service: optional(v.Service), RoutingRule: optional(v.RoutingRule),
		StartedAt: v.StartedAt.UTC(), LastReceivedAt: v.LastReceivedAt.UTC(),
		AcknowledgedAt: utc(v.AcknowledgedAt), SnoozedUntil: utc(v.SnoozedUntil), ResolvedAt: utc(v.ResolvedAt),
		Actions: actionsOf(v.Status), Paging: v.Paging,
	}
}

// alertCursor is where a list of alerts continues.
type alertCursor struct {
	StartedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

// many reads a filter that may be given several times or as a list with
// commas: ?status=firing&status=acknowledged or ?status=firing,acknowledged.
func many(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func (h *Alerts) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for name := range q {
		switch name {
		case "status", "severity", "team", "service", "source", "group", "paging", "limit", "cursor":
		default:
			Fail(h.logger, w, r, http.StatusBadRequest, name, "is not a filter of this list; the filters are status, severity, team, service, source, group and paging")
			return
		}
	}
	f := alert.Filter{Team: q.Get("team"), Service: q.Get("service"), Source: q.Get("source"), GroupID: q.Get("group")}
	for _, s := range many(q["status"]) {
		switch status := alert.Status(s); status {
		case alert.StatusFiring, alert.StatusAcknowledged, alert.StatusSnoozed, alert.StatusResolved:
			f.Statuses = append(f.Statuses, status)
		case "open":
			// Everything that is not resolved.
			f.Statuses = append(f.Statuses, alert.StatusFiring, alert.StatusAcknowledged, alert.StatusSnoozed)
		default:
			Fail(h.logger, w, r, http.StatusBadRequest, "status", "must be firing, acknowledged, snoozed, resolved or open")
			return
		}
	}
	for _, s := range many(q["severity"]) {
		severity := alert.Severity(s)
		if !severity.Valid() {
			Fail(h.logger, w, r, http.StatusBadRequest, "severity", "must be critical, warning or info")
			return
		}
		f.Severities = append(f.Severities, severity)
	}
	switch q.Get("paging") {
	case "":
	case "true", "false":
		paging := q.Get("paging") == "true"
		f.Paging = &paging
	default:
		Fail(h.logger, w, r, http.StatusBadRequest, "paging", "must be true or false")
		return
	}
	if f.GroupID != "" && !IsUUID(f.GroupID) {
		Fail(h.logger, w, r, http.StatusBadRequest, "group", "must be the identifier of an alert group")
		return
	}
	limit, problem, ok := Limit(q)
	if !ok {
		Fail(h.logger, w, r, http.StatusBadRequest, "limit", problem)
		return
	}
	var c alertCursor
	present, err := ParseCursor(q.Get("cursor"), &c)
	if err != nil || (present && !IsUUID(c.ID)) {
		Fail(h.logger, w, r, http.StatusBadRequest, "cursor", ErrCursor.Error())
		return
	}
	if present {
		f.After = &alert.Position{StartedAt: c.StartedAt, ID: c.ID}
	}
	// One more than asked for, to know whether there is more.
	views, resume, err := h.collect(r.Context(), f, limit+1)
	if err != nil {
		Internal(h.logger, w, r, "list alerts", err)
		return
	}
	body := struct {
		Alerts     []AlertBody `json:"alerts"`
		NextCursor string      `json:"next_cursor,omitempty"`
	}{}
	switch {
	case len(views) > limit:
		last := views[limit-1]
		body.NextCursor = Cursor(alertCursor{StartedAt: last.StartedAt, ID: last.ID})
		views = views[:limit]
	case resume != nil:
		body.NextCursor = Cursor(alertCursor{StartedAt: resume.StartedAt, ID: resume.ID})
	}
	if body.Alerts, err = h.build(r.Context(), views); err != nil {
		Internal(h.logger, w, r, "list alerts", err)
		return
	}
	Write(h.logger, w, r, http.StatusOK, body)
}

// maxBatches bounds the batches of batchSize alerts (or more, for a larger
// page) that collect reads for one answer, and so the questions it asks
// the pipeline. Tests change them.
var maxBatches, batchSize = 10, 50

// collect returns at most want alerts that pass f, in the order of the
// list, with Paging settled. A filter on paging is decided after settle:
// the store's filter on what the escalation recorded comes first, for
// paging=true, and the alerts that are quiet now are left out after, so a
// list may be read in several batches. The order is total, so the cursor
// of the last alert answered is still where the list goes on.
//
// At most maxBatches are read. When they are not enough, resume is the
// position of the last alert read, where the list goes on: the page is
// then shorter than asked, and may be empty, but it is never endless.
func (h *Alerts) collect(ctx context.Context, f alert.Filter, want int) (out []alert.View, resume *alert.Position, err error) {
	settled := h.settler()
	wantPaging := f.Paging
	if wantPaging == nil {
		f.Limit = want
		views, err := h.store.List(ctx, f)
		if err != nil {
			return nil, nil, err
		}
		return views, nil, settled.settle(ctx, views)
	}
	if !*wantPaging {
		// An alert that is quiet is not paging, whatever the escalation
		// says, so the store cannot filter: every alert is a candidate.
		f.Paging = nil
	}
	f.Limit = max(want, batchSize)
	for range maxBatches {
		views, err := h.store.List(ctx, f)
		if err != nil {
			return nil, nil, err
		}
		if err := settled.settle(ctx, views); err != nil {
			return nil, nil, err
		}
		for _, v := range views {
			if v.Paging == *wantPaging {
				out = append(out, v)
				if len(out) == want {
					return out, nil, nil
				}
			}
		}
		if len(views) < f.Limit {
			return out, nil, nil
		}
		last := views[len(views)-1]
		f.After = &alert.Position{StartedAt: last.StartedAt, ID: last.ID}
	}
	return out, f.After, nil
}

// Mood is how Beacon feels about the alerts, which the web interface shows
// as a face: asleep when no alert is open, alarmed while one is paging, and
// calm otherwise.
type Mood string

// The moods.
const (
	MoodAsleep  Mood = "asleep"
	MoodCalm    Mood = "calm"
	MoodAlarmed Mood = "alarmed"
)

// mood answers the mood in one request, which the web interface asks every
// few seconds in every tab: the alerts the escalations say are paging, in
// at most maxBatches batches, until one is not kept quiet, and else
// whether any alert is open, both through the indexes of open alerts. The
// silences and windows are read once for the request.
func (h *Alerts) mood(w http.ResponseWriter, r *http.Request) {
	for name := range r.URL.Query() {
		Fail(h.logger, w, r, http.StatusBadRequest, name, "is not a parameter of the mood; it has none")
		return
	}
	yes := true
	// collect stops at the first alert that is paging. When it reads all
	// its batches without one, every alert it read is kept quiet, and the
	// mood is calm: a face that shows an incident for hours because many
	// silenced alerts hide a real one is worse than a calm face, and a
	// page beyond the batches still goes out on its channels and shows in
	// the list.
	paging, _, err := h.collect(r.Context(), alert.Filter{Paging: &yes}, 1)
	if err != nil {
		Internal(h.logger, w, r, "read the mood", err)
		return
	}
	mood := MoodAlarmed
	if len(paging) == 0 {
		open, err := h.store.List(r.Context(), alert.Filter{Statuses: []alert.Status{alert.StatusFiring, alert.StatusAcknowledged, alert.StatusSnoozed}, Limit: 1})
		if err != nil {
			Internal(h.logger, w, r, "read the mood", err)
			return
		}
		mood = MoodCalm
		if len(open) == 0 {
			mood = MoodAsleep
		}
	}
	Write(h.logger, w, r, http.StatusOK, struct {
		Mood Mood `json:"mood"`
	}{mood})
}

func (h *Alerts) get(w http.ResponseWriter, r *http.Request) {
	v, err := h.store.View(r.Context(), r.PathValue("id"))
	if errors.Is(err, alert.ErrNotFound) {
		Fail(h.logger, w, r, http.StatusNotFound, "", "no such alert")
		return
	}
	if err != nil {
		Internal(h.logger, w, r, "read alert", err)
		return
	}
	body, err := h.body(r.Context(), v)
	if err != nil {
		Internal(h.logger, w, r, "read alert", err)
		return
	}
	Write(h.logger, w, r, http.StatusOK, body)
}

// eventBody is an entry of a timeline, as the API answers.
type eventBody struct {
	ID int64 `json:"id"`
	// AlertID is null for an event about the whole group, such as a
	// notification.
	AlertID    *string         `json:"alert_id"`
	GroupID    string          `json:"group_id"`
	Type       alert.EventType `json:"type"`
	OccurredAt time.Time       `json:"occurred_at"`
	Actor      actorBody       `json:"actor"`
	// Data holds details specific to the type.
	Data map[string]any `json:"data"`
}

// actorBody is who or what caused an event.
type actorBody struct {
	Type alert.ActorType `json:"type"`
	// ID is the Beacon identifier of the user, token or source, or null.
	ID *string `json:"id"`
	// Name is what to call the actor, or null.
	Name *string `json:"name"`
	// Provider and ExternalID name the account in a chat service that a
	// person acted from, or are null.
	Provider   *string `json:"provider"`
	ExternalID *string `json:"external_id"`
}

func eventOf(e alert.Event) eventBody {
	data := map[string]any{}
	for k, v := range e.Data {
		// The name is the actor's, and is answered there.
		if k != "actor_name" {
			data[k] = v
		}
	}
	return eventBody{
		ID: e.ID, AlertID: optional(e.AlertID), GroupID: e.GroupID, Type: e.Type, OccurredAt: e.OccurredAt.UTC(), Data: data,
		Actor: actorBody{Type: e.Actor.Type, ID: optional(e.Actor.ID), Name: optional(e.Actor.Name), Provider: optional(e.Actor.Provider), ExternalID: optional(e.Actor.ExternalID)},
	}
}

// eventCursor is where a timeline continues: after the event with the ID.
type eventCursor struct {
	After int64 `json:"after"`
}

func (h *Alerts) timeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, problem, ok := Limit(q)
	if !ok {
		Fail(h.logger, w, r, http.StatusBadRequest, "limit", problem)
		return
	}
	var c eventCursor
	if _, err := ParseCursor(q.Get("cursor"), &c); err != nil || c.After < 0 {
		Fail(h.logger, w, r, http.StatusBadRequest, "cursor", ErrCursor.Error())
		return
	}
	events, known, err := h.store.Events(r.Context(), r.PathValue("id"), c.After, limit+1)
	if err != nil {
		Internal(h.logger, w, r, "read timeline", err)
		return
	}
	if !known {
		Fail(h.logger, w, r, http.StatusNotFound, "", "no such alert")
		return
	}
	body := struct {
		Events     []eventBody `json:"events"`
		NextCursor string      `json:"next_cursor,omitempty"`
	}{Events: make([]eventBody, 0, min(len(events), limit))}
	for i, e := range events {
		if i == limit {
			body.NextCursor = Cursor(eventCursor{After: events[limit-1].ID})
			break
		}
		body.Events = append(body.Events, eventOf(e))
	}
	Write(h.logger, w, r, http.StatusOK, body)
}

// groupBody is an alert group, as the API answers.
type groupBody struct {
	ID string `json:"id"`
	// Status is open, or resolved once every alert of the group is.
	Status alert.GroupStatus `json:"status"`
	// Labels are the label values the alerts of the group share.
	Labels map[string]string `json:"labels"`
	// Team, RoutingRule and EscalationPolicy are what routing assigned, or
	// null.
	Team             *string   `json:"team"`
	RoutingRule      *string   `json:"routing_rule"`
	EscalationPolicy *string   `json:"escalation_policy"`
	CreatedAt        time.Time `json:"created_at"`
	// NotifiedAt is when the group was last told about, or null when it has
	// not been yet.
	NotifiedAt *time.Time  `json:"notified_at"`
	ResolvedAt *time.Time  `json:"resolved_at"`
	Alerts     []AlertBody `json:"alerts"`
	// Actions are what can be done to at least one alert of the group.
	Actions []alert.Action `json:"actions"`
}

func (h *Alerts) groupOf(ctx context.Context, id string) (groupBody, error) {
	g, err := h.store.GroupView(ctx, id)
	if err != nil {
		return groupBody{}, err
	}
	views, err := h.store.Views(ctx, id)
	if err != nil {
		return groupBody{}, err
	}
	body := groupBody{
		ID: g.ID, Status: g.Status, Labels: nonNil(g.Labels), Team: optional(g.Team), RoutingRule: optional(g.RoutingRule),
		EscalationPolicy: optional(g.EscalationPolicy), CreatedAt: g.CreatedAt.UTC(), NotifiedAt: utc(g.NotifiedAt), ResolvedAt: utc(g.ResolvedAt),
		Actions: []alert.Action{},
	}
	if body.Alerts, err = h.Bodies(ctx, views...); err != nil {
		return groupBody{}, err
	}
	allowed := map[alert.Action]bool{}
	for _, a := range body.Alerts {
		for _, action := range a.Actions {
			allowed[action] = true
		}
	}
	for _, action := range []alert.Action{alert.ActionAcknowledge, alert.ActionSnooze, alert.ActionResolve} {
		if allowed[action] {
			body.Actions = append(body.Actions, action)
		}
	}
	return body, nil
}

func (h *Alerts) group(w http.ResponseWriter, r *http.Request) {
	body, err := h.groupOf(r.Context(), r.PathValue("id"))
	if errors.Is(err, alert.ErrNotFound) {
		Fail(h.logger, w, r, http.StatusNotFound, "", "no such alert group")
		return
	}
	if err != nil {
		Internal(h.logger, w, r, "read alert group", err)
		return
	}
	Write(h.logger, w, r, http.StatusOK, body)
}

// snoozeRequest is the body of a request to snooze.
type snoozeRequest struct {
	// Until is when the snooze ends, in RFC 3339 form.
	Until *time.Time `json:"until"`
	// Duration is how long the snooze lasts, such as 1h, in place of Until.
	Duration string `json:"duration"`
}

const snoozeExample = `the body must be JSON such as {"duration": "1h"} or {"until": "2026-12-01T09:00:00Z"}`

// maxActionBytes bounds the body of a request that acts on an alert.
const maxActionBytes = 4096

// actorOf is who a request acts as: the signed-in user, or the API token.
func actorOf(p access.Principal) alert.Actor {
	if p.TokenID != "" {
		return alert.APIToken(p.TokenID, p.Name)
	}
	name := p.Name
	if name == "" {
		name = p.Email
	}
	return alert.User(p.UserID, name)
}

// act returns the handler that takes action on an alert, or, when group is
// set, on every alert of a group that allows it. It answers with the alert
// or the group as it is afterwards.
func (h *Alerts) act(action alert.Action, group bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		what, id := "alert", r.PathValue("id")
		if group {
			what = "alert group"
		}
		var opts alert.Options
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxActionBytes))
		if err != nil {
			Fail(h.logger, w, r, http.StatusRequestEntityTooLarge, "", "the body is larger than 4 KiB")
			return
		}
		if action == alert.ActionSnooze {
			var req snoozeRequest
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				Fail(h.logger, w, r, http.StatusBadRequest, "", snoozeExample)
				return
			}
			now := h.now()
			switch {
			case req.Until != nil && req.Duration != "":
				Fail(h.logger, w, r, http.StatusBadRequest, "duration", "give until or duration, not both")
				return
			case req.Until != nil:
				opts.SnoozeUntil = *req.Until
			case req.Duration != "":
				d, err := config.ParseDuration(req.Duration)
				if err != nil || d <= 0 {
					Fail(h.logger, w, r, http.StatusBadRequest, "duration", "must be a duration such as 30m, 2h or 1d")
					return
				}
				opts.SnoozeUntil = now.Add(time.Duration(d))
			default:
				Fail(h.logger, w, r, http.StatusBadRequest, "until", "until or duration is required: "+snoozeExample)
				return
			}
			field := "until"
			if req.Duration != "" {
				field = "duration"
			}
			if !opts.SnoozeUntil.After(now) {
				Fail(h.logger, w, r, http.StatusBadRequest, field, "a snooze must end in the future")
				return
			}
			if opts.SnoozeUntil.Sub(now) > MaxSnooze {
				Fail(h.logger, w, r, http.StatusBadRequest, field, "a snooze lasts at most 30 days")
				return
			}
		} else if len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("{}")) {
			// Nothing in a body could mean anything here, and a caller who
			// sends one expects that it does.
			Fail(h.logger, w, r, http.StatusBadRequest, "", "this request takes no body")
			return
		}

		by, _ := access.FromContext(ctx)
		actor := actorOf(by)
		err = alert.ErrNotFound
		if IsUUID(id) {
			if group {
				_, err = h.store.ApplyToGroup(ctx, id, action, actor, opts)
			} else {
				_, err = h.store.Apply(ctx, id, action, actor, opts)
			}
		}
		var refused *alert.TransitionError
		switch {
		case errors.Is(err, alert.ErrNotFound):
			Fail(h.logger, w, r, http.StatusNotFound, "", "no such "+what)
			return
		case errors.As(err, &refused):
			// The request was understood; the state of the alert does not
			// allow it.
			Fail(h.logger, w, r, http.StatusConflict, "", "cannot "+string(refused.Action)+" an "+what+" that is "+string(refused.From))
			return
		case errors.Is(err, alert.ErrSnoozeUntil):
			Fail(h.logger, w, r, http.StatusBadRequest, "until", "a snooze must end in the future")
			return
		case err != nil:
			Internal(h.logger, w, r, string(action)+" "+what, err)
			return
		}
		h.logger.InfoContext(ctx, what+" changed through the API", slog.String("action", string(action)), slog.String("id", id),
			slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))

		if group {
			body, err := h.groupOf(ctx, id)
			if err != nil {
				Internal(h.logger, w, r, "read alert group", err)
				return
			}
			Write(h.logger, w, r, http.StatusOK, body)
			return
		}
		v, err := h.store.View(ctx, id)
		if err != nil {
			Internal(h.logger, w, r, "read alert", err)
			return
		}
		body, err := h.body(ctx, v)
		if err != nil {
			Internal(h.logger, w, r, "read alert", err)
			return
		}
		Write(h.logger, w, r, http.StatusOK, body)
	})
}
