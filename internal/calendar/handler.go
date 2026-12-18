package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/schedule"
)

const (
	// Path is the route of a person's calendar feeds.
	Path = "/api/v1/me/calendar-feeds"
	// FeedPath is the route that a calendar reads: the token, with or
	// without .ics behind it.
	FeedPath = "/api/v1/calendar-feeds/{token}"
)

// past is how far back a feed goes. A calendar drops what leaves its feed,
// so this is how long someone can look up who had a night.
const past = 365 * config.Day

// Shifts is where the shifts of a feed come from. *schedule.Store is one.
type Shifts interface {
	ScheduleCalendar(ctx context.Context, scheduleID string, from, to time.Time) ([]schedule.CalendarShift, error)
	PersonCalendar(ctx context.Context, userID string, from, to time.Time) ([]schedule.CalendarShift, error)
}

// Handler serves the calendar feeds and the routes with which people manage
// theirs.
type Handler struct {
	logger *slog.Logger
	store  *Store
	shifts Shifts
	// settings follow the configuration.
	settings atomic.Pointer[settings]
}

type settings struct {
	publicURL string
	ahead     time.Duration
}

// NewHandler returns a handler that keeps feeds in store and fills them from
// shifts.
func NewHandler(logger *slog.Logger, store *Store, shifts Shifts) *Handler {
	h := &Handler{logger: logger, store: store, shifts: shifts}
	h.Configure("", nil)
	return h
}

// Configure sets the address at which people reach Beacon, which the
// addresses of feeds start with, and the settings of the feeds, or nil for
// the defaults. It is safe while requests run.
func (h *Handler) Configure(publicURL string, c *config.CalendarFeeds) {
	h.settings.Store(&settings{publicURL: strings.TrimRight(publicURL, "/"), ahead: c.Window()})
}

// Routes are the routes of the calendar feeds. A person sees and renews
// their own. The feed itself is public, because no calendar can sign in: its
// token is the credential, and it opens the feed and nothing else.
func (h *Handler) Routes() []access.Route {
	return []access.Route{
		{Pattern: "GET " + Path, Level: access.Member, Handler: http.HandlerFunc(h.list)},
		{Pattern: "POST " + Path, Level: access.Member, Handler: http.HandlerFunc(h.issue)},
		{Pattern: "GET " + FeedPath, Level: access.Public, Handler: http.HandlerFunc(h.feed)},
	}
}

// feedBody is a feed, as the API answers it to its owner.
type feedBody struct {
	// Schedule is null for the person's own shifts.
	Schedule  *string   `json:"schedule"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
}

func (h *Handler) body(f Feed) feedBody {
	out := feedBody{URL: h.settings.Load().publicURL + strings.Replace(FeedPath, "{token}", f.Token, 1) + ".ics", CreatedAt: f.CreatedAt}
	if f.Schedule != "" {
		out.Schedule = &f.Schedule
	}
	return out
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	out := []feedBody{}
	// An API token is not a person and has none.
	if p, _ := access.FromContext(r.Context()); p.UserID != "" {
		feeds, err := h.store.Feeds(r.Context(), p.UserID)
		if err != nil {
			api.Internal(h.logger, w, r, "list calendar feeds", err)
			return
		}
		for _, f := range feeds {
			out = append(out, h.body(f))
		}
	}
	api.Write(h.logger, w, r, http.StatusOK, map[string][]feedBody{"calendar_feeds": out})
}

// issueRequest is the body of a request for a feed.
type issueRequest struct {
	// Schedule is the name of the schedule; without one the feed has the
	// person's own shifts.
	Schedule *string `json:"schedule"`
}

func (h *Handler) issue(w http.ResponseWriter, r *http.Request) {
	var req issueRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		api.Fail(h.logger, w, r, http.StatusBadRequest, "", `the body must be JSON: {"schedule": "platform-primary"} for a schedule, or {} for your own shifts`)
		return
	}
	var name string
	if req.Schedule != nil {
		if name = *req.Schedule; name == "" {
			api.Fail(h.logger, w, r, http.StatusBadRequest, "schedule", "must be the name of a schedule; leave it out for your own shifts")
			return
		}
	}
	p, _ := access.FromContext(r.Context())
	if p.UserID == "" {
		api.Fail(h.logger, w, r, http.StatusForbidden, "", "an API token is not a person and has no calendar; sign in as the person")
		return
	}
	f, err := h.store.Issue(r.Context(), p.UserID, name)
	switch {
	case errors.Is(err, ErrNoSchedule):
		api.Fail(h.logger, w, r, http.StatusBadRequest, "schedule", "the configuration has no schedule with this name")
	case errors.Is(err, ErrNotAPerson):
		api.Fail(h.logger, w, r, http.StatusForbidden, "", "this account is not a person who signed in through the identity provider, and cannot have a calendar feed")
	case err != nil:
		api.Internal(h.logger, w, r, "issue calendar feed", err)
	default:
		// The address itself is never logged.
		h.logger.InfoContext(r.Context(), "calendar feed address issued", slog.String("schedule", name), slog.String("by_user", p.UserID))
		api.Write(h.logger, w, r, http.StatusCreated, h.body(f))
	}
}

// feed answers a calendar.
func (h *Handler) feed(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSuffix(r.PathValue("token"), ".ics")
	if !tokenRE.MatchString(token) {
		api.Fail(h.logger, w, r, http.StatusNotFound, "", ErrNoFeed.Error())
		return
	}
	f, err := h.store.Find(r.Context(), token)
	if errors.Is(err, ErrNoFeed) {
		api.Fail(h.logger, w, r, http.StatusNotFound, "", ErrNoFeed.Error())
		return
	}
	if err != nil {
		api.Internal(h.logger, w, r, "read calendar feed", err)
		return
	}
	set := h.settings.Load()
	now := h.store.now()
	from, to := now.Add(-past), now.Add(set.ahead)
	var shifts []schedule.CalendarShift
	name := "On call: " + f.Person
	if f.ScheduleID != "" {
		name = "On call: " + f.Schedule
		shifts, err = h.shifts.ScheduleCalendar(r.Context(), f.ScheduleID, from, to)
	} else {
		shifts, err = h.shifts.PersonCalendar(r.Context(), f.UserID, from, to)
	}
	if err != nil {
		api.Internal(h.logger, w, r, "read the shifts of a calendar feed", err)
		return
	}
	events := make([]event, 0, len(shifts))
	for _, s := range shifts {
		events = append(events, eventOf(s, f.ScheduleID == "", set.publicURL))
	}
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Content-Disposition", `inline; filename="on-call.ics"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write(render(name, events, now)); err != nil {
		h.logger.DebugContext(r.Context(), "write response", slog.Any("error", err))
	}
}

// eventOf makes the calendar entry of a shift. It says who is on call and
// for what, and no more: whoever has the address reads it without signing
// in, so the reason of an override and anyone's address stay out of it.
func eventOf(s schedule.CalendarShift, own bool, publicURL string) event {
	e := event{uid: s.ID + "@beacon", start: s.StartsAt, end: s.EndsAt, summary: s.Name + " on call: " + s.Schedule}
	if own {
		e.summary = "On call: " + s.Schedule
	}
	if s.Kind == schedule.KindOverride {
		e.description = "An override, in place of the rotation."
	}
	if publicURL != "" {
		e.url = publicURL + "/schedules/" + url.PathEscape(s.Schedule)
	}
	return e
}
