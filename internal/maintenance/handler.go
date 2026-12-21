package maintenance

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/silence"
)

// Path is the route of the maintenance windows.
const Path = "/api/v1/maintenance-windows"

// maxRequestBytes bounds the body of a request for a window, as for a
// silence.
const maxRequestBytes = 64 << 10

// Handler serves the maintenance windows API.
type Handler struct {
	logger *slog.Logger
	store  *Store
}

// NewHandler returns a handler that keeps windows in store.
func NewHandler(logger *slog.Logger, store *Store) *Handler {
	return &Handler{logger: logger, store: store}
}

// Routes are the routes of the windows. All are open to members, as for
// silences: planning maintenance and ending it when the work is done are
// part of running what Beacon watches. The author of every window is
// recorded. The windows of the files are listed, and only the files change
// them.
func (h *Handler) Routes() []access.Route {
	return []access.Route{
		{Pattern: "GET " + Path, Level: access.Member, Handler: http.HandlerFunc(h.list)},
		{Pattern: "POST " + Path, Level: access.Member, Handler: http.HandlerFunc(h.create)},
		{Pattern: "GET " + Path + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.get)},
		{Pattern: "DELETE " + Path + "/{id}", Level: access.Member, Handler: http.HandlerFunc(h.end)},
	}
}

// Body is a window, as the API answers.
type Body struct {
	// ID is set for a window created through the API, and Name for one of
	// the files.
	ID          *string           `json:"id"`
	Name        *string           `json:"name"`
	Provisioned bool              `json:"provisioned"`
	Matchers    []silence.Matcher `json:"matchers"`
	StartsAt    time.Time         `json:"starts_at"`
	EndsAt      time.Time         `json:"ends_at"`
	Repeat      *string           `json:"repeat"`
	RepeatUntil *time.Time        `json:"repeat_until"`
	TimeZone    string            `json:"time_zone"`
	Reason      string            `json:"reason"`
	// CreatedBy is the email address of the user who created the window,
	// and CreatedByToken the name of the token it was created with.
	CreatedBy      *string    `json:"created_by"`
	CreatedByToken *string    `json:"created_by_token"`
	CreatedAt      *time.Time `json:"created_at"`
	EndedAt        *time.Time `json:"ended_at"`
	State          State      `json:"state"`
	// Occurrence is the occurrence in force, or the next one, or null when
	// the window has ended.
	Occurrence *Period `json:"occurrence"`
}

// Period is one occurrence of a window.
type Period struct {
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// BodyOf returns a window as the API answers it at a time.
func BodyOf(w Window, at time.Time) Body {
	b := Body{
		ID: optional(w.ID), Name: optional(w.Name), Provisioned: w.Provisioned(), Matchers: w.Matchers,
		StartsAt: w.StartsAt.UTC(), EndsAt: w.EndsAt.UTC(), Repeat: optional(w.Repeat), RepeatUntil: utc(w.RepeatUntil),
		TimeZone: w.TimeZone, Reason: w.Reason, CreatedBy: optional(w.CreatedBy), CreatedByToken: optional(w.CreatedByToken),
		EndedAt: utc(w.EndedAt), State: w.StateAt(at),
	}
	if !w.Provisioned() {
		created := w.CreatedAt.UTC()
		b.CreatedAt = &created
	}
	if o, ok := w.Next(at); ok {
		b.Occurrence = &Period{StartsAt: o.StartsAt, EndsAt: o.EndsAt}
	}
	return b
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for name := range q {
		if name != "ended" && name != "limit" && name != "cursor" {
			api.Fail(h.logger, w, r, http.StatusBadRequest, name, "is not a parameter of this list; the parameters are ended, limit and cursor")
			return
		}
	}
	var ended bool
	switch r.URL.Query().Get("ended") {
	case "", "false":
	case "true":
		ended = true
	default:
		api.Fail(h.logger, w, r, http.StatusBadRequest, "ended", "must be true or false")
		return
	}
	windows, err := h.store.List(r.Context(), ended)
	if err != nil {
		api.Internal(h.logger, w, r, "list maintenance windows", err)
		return
	}
	page, next, field, problem, ok := api.Slice(windows, q)
	if !ok {
		api.Fail(h.logger, w, r, http.StatusBadRequest, field, problem)
		return
	}
	now := h.store.now()
	bodies := make([]Body, len(page))
	for i, win := range page {
		bodies[i] = BodyOf(win, now)
	}
	api.Write(h.logger, w, r, http.StatusOK, struct {
		Windows    []Body `json:"maintenance_windows"`
		NextCursor string `json:"next_cursor,omitempty"`
	}{bodies, next})
}

// createRequest is the body of a request for a new window.
type createRequest struct {
	Matchers []silence.Matcher `json:"matchers"`
	// StartsAt and EndsAt are the first occurrence, in RFC 3339 form.
	// Without StartsAt it begins now.
	StartsAt *time.Time `json:"starts_at"`
	EndsAt   *time.Time `json:"ends_at"`
	// Duration is how long each occurrence lasts, such as 2h, in place of
	// EndsAt.
	Duration    string     `json:"duration"`
	Repeat      *string    `json:"repeat"`
	RepeatUntil *time.Time `json:"repeat_until"`
	TimeZone    string     `json:"time_zone"`
	Reason      string     `json:"reason"`
}

const createExample = `the body must be JSON such as {"matchers": [{"label": "service", "operator": "=", "value": "database"}], "starts_at": "2026-01-06T02:00:00Z", "duration": "2h", "repeat": "weekly", "time_zone": "Europe/Berlin", "reason": "patching the database"}`

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			api.Fail(h.logger, w, r, http.StatusRequestEntityTooLarge, "", "the body is larger than 64 KiB")
			return
		}
		api.Fail(h.logger, w, r, http.StatusBadRequest, "", createExample+"; times are in RFC 3339 form")
		return
	}
	n := New{Matchers: req.Matchers, Reason: req.Reason, TimeZone: req.TimeZone, RepeatUntil: req.RepeatUntil}
	if req.Repeat != nil {
		n.Repeat = *req.Repeat
		if n.Repeat == "" {
			api.Fail(h.logger, w, r, http.StatusBadRequest, "repeat", `must be "daily" or "weekly", or null for a window that happens once`)
			return
		}
	}
	if req.StartsAt != nil {
		n.StartsAt = *req.StartsAt
	}
	switch {
	case req.EndsAt != nil && req.Duration != "":
		api.Fail(h.logger, w, r, http.StatusBadRequest, "duration", "give ends_at or duration, not both")
		return
	case req.EndsAt != nil:
		n.EndsAt = *req.EndsAt
	case req.Duration != "":
		d, err := config.ParseDuration(req.Duration)
		if err != nil || d <= 0 || time.Duration(d) > config.MaxMaintenanceLength {
			api.Fail(h.logger, w, r, http.StatusBadRequest, "duration", "must be a duration such as 30m, 2h or 1d, at most a year")
			return
		}
		n.Duration = time.Duration(d)
	}

	by, _ := access.FromContext(r.Context())
	created, err := h.store.Create(r.Context(), n, by)
	var bad *Error
	if errors.As(err, &bad) {
		api.Fail(h.logger, w, r, http.StatusBadRequest, bad.Field, bad.Msg)
		return
	}
	if err != nil {
		api.Internal(h.logger, w, r, "create maintenance window", err)
		return
	}
	h.logger.InfoContext(r.Context(), "maintenance window created", slog.String("maintenance_window_id", created.ID), slog.Int("matchers", len(created.Matchers)),
		slog.Time("starts_at", created.StartsAt), slog.Time("ends_at", created.EndsAt), slog.String("repeat", created.Repeat),
		slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
	api.Write(h.logger, w, r, http.StatusCreated, BodyOf(created, h.store.now()))
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	found, err := h.store.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		api.Fail(h.logger, w, r, http.StatusNotFound, "", "no such maintenance window")
		return
	}
	if err != nil {
		api.Internal(h.logger, w, r, "read maintenance window", err)
		return
	}
	api.Write(h.logger, w, r, http.StatusOK, BodyOf(found, h.store.now()))
}

// end ends a window created through the API now. A window of the files has
// no identifier, and is ended by changing the files.
func (h *Handler) end(w http.ResponseWriter, r *http.Request) {
	ended, err := h.store.End(r.Context(), r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		api.Fail(h.logger, w, r, http.StatusNotFound, "", "no such maintenance window")
		return
	}
	if err != nil {
		api.Internal(h.logger, w, r, "end maintenance window", err)
		return
	}
	by, _ := access.FromContext(r.Context())
	h.logger.InfoContext(r.Context(), "maintenance window ended", slog.String("maintenance_window_id", ended.ID),
		slog.String("by_user", by.UserID), slog.String("by_token", by.TokenID))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
