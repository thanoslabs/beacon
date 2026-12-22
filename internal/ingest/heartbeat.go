package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
)

// This file is the heartbeat source: whatever posts to its endpoint checks
// in, and an alert is opened when nothing has for its interval and grace.
// docs/heartbeats.md is the guide. The alert is routed and grouped like one
// that a source sent; only who notices it differs.

// The events a heartbeat adds to the timeline of its alert.
const (
	// EventHeartbeatMissed says what was expected and when it last came.
	EventHeartbeatMissed alert.EventType = "heartbeat_missed"
	// EventHeartbeatRecovered is written by the check-in that ends a miss.
	EventHeartbeatRecovered alert.EventType = "heartbeat_recovered"
)

// heartbeatFingerprint identifies the alert of a heartbeat source, which has
// one. It does not depend on the labels, so changing those in the files does
// not leave an open alert that no check-in resolves.
const heartbeatFingerprint = "heartbeat"

// The results of a request to a heartbeat source, beside resolved.
const (
	resultCheckedIn = "checked_in"
	resultIgnored   = "ignored"
)

// reasonNotWatched is why a check-in that a replica with older files took is
// ignored.
const reasonNotWatched = "not a heartbeat in the configuration applied last"

// TxAlerts is what heartbeats need from the alert store: to open and resolve
// an alert in the transaction that changes the heartbeat.
type TxAlerts interface {
	FireIn(ctx context.Context, tx pgx.Tx, f alert.Firing) (a alert.Alert, created bool, err error)
	ResolveFromSourceIn(ctx context.Context, tx pgx.Tx, sourceID, fingerprint string, resolvedAt time.Time) (a alert.Alert, found bool, err error)
}

// SetHeartbeats gives the handler where the state of heartbeats is kept.
// Call it before the handler is used.
func (h *Handler) SetHeartbeats(store *heartbeat.Store, alerts TxAlerts) {
	h.heartbeats, h.txAlerts = store, alerts
	store.OnLapse(func() {
		h.lapses.Inc()
		h.logger.Warn("no replica looked for missed heartbeats for a while: heartbeats whose check-in was expected get their interval and grace again",
			slog.Duration("lapse", heartbeat.WatchLapse))
	})
}

func (s Source) heartbeat() heartbeat.Heartbeat {
	return heartbeat.Heartbeat{SourceID: s.ID, Interval: time.Duration(s.Heartbeat.Interval), Grace: time.Duration(s.Heartbeat.Grace)}
}

// Heartbeats returns the heartbeats among sources.
func Heartbeats(sources []Source) []heartbeat.Heartbeat {
	var out []heartbeat.Heartbeat
	for _, s := range sources {
		if s.Type == config.SourceTypeHeartbeat {
			out = append(out, s.heartbeat())
		}
	}
	return out
}

// serveHeartbeat handles a check-in. The body may be anything, or nothing,
// with one exception: see saysResolved.
func (h *Handler) serveHeartbeat(w http.ResponseWriter, r *http.Request, src Source, body []byte) {
	ctx := r.Context()
	if saysResolved(body) {
		h.requested(src, resultIgnored)
		h.logger.InfoContext(ctx, "not a check-in: the notification says that something was resolved", slog.String("source", src.Name))
		h.write(w, r, http.StatusOK, response{Result: resultIgnored})
		return
	}
	res := response{Result: resultCheckedIn}
	err := h.heartbeats.CheckIn(ctx, src.ID, func(ctx context.Context, tx pgx.Tx, rec heartbeat.Recovery) error {
		err := alert.AppendEvent(ctx, tx, &alert.Event{AlertID: rec.AlertID, GroupID: rec.GroupID, Type: EventHeartbeatRecovered,
			Actor: alert.Source(src.ID), OccurredAt: rec.CheckedInAt, Data: map[string]any{"last_check_in_at": stamp(rec.LastCheckIn)}})
		if err != nil {
			return err
		}
		// A person may have resolved the alert already; the event above is
		// then all there is to add.
		a, found, err := h.txAlerts.ResolveFromSourceIn(ctx, tx, src.ID, heartbeatFingerprint, time.Time{})
		if err != nil {
			return err
		}
		if found {
			res = response{Result: resultResolved, AlertID: a.ID, Status: string(a.Status)}
		}
		return nil
	})
	if errors.Is(err, heartbeat.ErrNotWatched) {
		// This replica runs older files than were applied last, which no
		// longer have the source as a heartbeat. Retrying would not help.
		h.requested(src, resultIgnored)
		h.logger.WarnContext(ctx, "check-in ignored: the configuration applied last has no such heartbeat", slog.String("source", src.Name))
		h.write(w, r, http.StatusOK, response{Result: resultIgnored, Reason: reasonNotWatched})
		return
	}
	if err != nil {
		h.failed(w, r, src, err)
		return
	}
	h.requested(src, requestAccepted)
	h.logger.InfoContext(ctx, "heartbeat checked in", slog.String("source", src.Name), slog.String("result", res.Result), slog.String("alert_id", res.AlertID))
	h.write(w, r, http.StatusOK, res)
}

// saysResolved reports whether a body is a notification that an alert is
// over, as Alertmanager, Grafana and the generic webhook write it. When the
// alert that keeps a heartbeat alive ends, its sender says so once, and that
// is the opposite of a check-in.
func saysResolved(body []byte) bool {
	var p struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(body, &p) == nil && p.Status == statusResolved
}

// RunHeartbeats opens alerts for missed heartbeats until ctx is cancelled.
// Several replicas may run it at once; see heartbeat.Store.MissDue.
func (h *Handler) RunHeartbeats(ctx context.Context, interval time.Duration, worker *progress.Worker) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := h.missHeartbeats(ctx, worker); err != nil && ctx.Err() == nil {
			h.logger.ErrorContext(ctx, "look for missed heartbeats", slog.Any("error", err))
		}
	}
}

// MissHeartbeats opens an alert for every heartbeat whose time has run out,
// and reports how many it opened.
func (h *Handler) MissHeartbeats(ctx context.Context) (int, error) { return h.missHeartbeats(ctx, nil) }

func (h *Handler) missHeartbeats(ctx context.Context, worker *progress.Worker) (int, error) {
	byID := map[string]Source{}
	var known []heartbeat.Heartbeat
	for _, s := range *h.sources.Load() {
		if s.Type == config.SourceTypeHeartbeat {
			byID[s.ID] = s
			known = append(known, s.heartbeat())
		}
	}
	return h.heartbeats.MissDue(ctx, known, worker, func(ctx context.Context, tx pgx.Tx, m heartbeat.Miss) (string, error) {
		return h.missed(ctx, tx, byID[m.SourceID], m)
	})
}

// missed opens the alert of a heartbeat that did not check in.
func (h *Handler) missed(ctx context.Context, tx pgx.Tx, src Source, m heartbeat.Miss) (alertID string, err error) {
	// What the miss was judged by is that of the configuration applied
	// last, which may not be this process's during a rollout.
	interval, grace, due := config.Duration(m.Interval), config.Duration(m.Grace), m.DueAt
	firing, matched := h.firing(src, delivery{
		Fingerprint: heartbeatFingerprint,
		// The name keeps heartbeats apart when alerts are grouped by name,
		// which is the default: each is a problem of its own. The labels of
		// the source may say otherwise.
		Labels: heartbeatLabels(src),
		Annotations: map[string]string{
			"summary": fmt.Sprintf("%s has not checked in since %s", src.Name, stamp(m.LastCheckIn)),
			"description": fmt.Sprintf("A check-in is expected every %s, with %s of grace. The alert resolves itself at the next one.",
				interval, grace),
		},
		StartsAt: due,
	})
	a, created, err := h.txAlerts.FireIn(ctx, tx, firing)
	if err != nil {
		return "", fmt.Errorf("open the alert of heartbeat %s: %w", src.Name, err)
	}
	err = alert.AppendEvent(ctx, tx, &alert.Event{AlertID: a.ID, GroupID: a.GroupID, Type: EventHeartbeatMissed, Actor: alert.System(), OccurredAt: a.LastReceivedAt,
		Data: map[string]any{"last_check_in_at": stamp(m.LastCheckIn), "due_at": stamp(due), "interval": interval.String(), "grace": grace.String()}})
	if err != nil {
		return "", err
	}
	postgres.AfterCommit(ctx, func() {
		h.missedTotal.WithLabelValues(src.Name).Inc()
		if created && !matched {
			h.unmatched.WithLabelValues(src.Name).Inc()
		}
		h.logger.WarnContext(ctx, "heartbeat missed", slog.String("source", src.Name), slog.Time("last_check_in_at", m.LastCheckIn), slog.String("alert_id", a.ID))
	})
	return a.ID, nil
}

func heartbeatLabels(src Source) map[string]string {
	labels := map[string]string{"alertname": src.Name, "heartbeat": src.Name}
	for k, v := range src.Labels {
		labels[k] = v
	}
	return labels
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
