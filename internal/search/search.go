// Package search serves GET /api/v1/search: one box in the web interface
// that finds alerts, notes, people and what the configuration defines.
// docs/search.md is the contract.
//
// Search answers nothing that the caller could not read through another
// route. Every route it draws from is open to members, so it is too, and it
// answers the same to a member and to an admin: it leaves out what other
// routes answer to admins only (the addresses of team members that no user
// has, API tokens), and never reads a credential, a reference to one or a
// calendar feed. It keeps nothing between requests, so replicas answer
// alike for the same configuration.
package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/silence"
)

// Path is the route of search.
const Path = "/api/v1/search"

// The bounds of a search.
const (
	// MaxQueryLength bounds what is searched for, in characters.
	MaxQueryLength = 200
	// DefaultLimit and MaxLimit bound the results of each kind.
	DefaultLimit = 5
	MaxLimit     = 20
	// Timeout bounds the read of each kind that is in Postgres. The kinds
	// are read at once, each in a transaction of its own whose statements
	// Postgres cancels after Timeout, so a slow kind costs no other its
	// time and leaves no work behind. A kind that is not read in time is
	// left out, and the answer says it is incomplete.
	Timeout = 2 * time.Second
	// maxDetail bounds the text of a result's detail, in characters.
	maxDetail = 160
)

// errNoConnection is the error of a kind that could not have a connection
// before its deadline.
var errNoConnection = errors.New("no connection for search in time")

// Kind is what a result is.
type Kind string

// The kinds, in the order they are answered.
const (
	KindAlert             Kind = "alert"
	KindNote              Kind = "note"
	KindUser              Kind = "user"
	KindTeam              Kind = "team"
	KindSchedule          Kind = "schedule"
	KindEscalationPolicy  Kind = "escalation_policy"
	KindRoutingRule       Kind = "routing_rule"
	KindMaintenanceWindow Kind = "maintenance_window"
	KindInhibitionRule    Kind = "inhibition_rule"
	KindSource            Kind = "source"
	KindIntegration       Kind = "integration"
)

// Result is one thing that a search found, as the API answers.
type Result struct {
	Kind Kind `json:"kind"`
	// ID identifies the object among those of its kind: the identifier of
	// an alert, a note, a user or a maintenance window created through the
	// API, and the name of anything the configuration defines.
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Detail *string `json:"detail"`
	// AlertID is the alert whose page shows the result: the alert itself,
	// or the alert a note is on. Null for every other kind.
	AlertID *string `json:"alert_id"`
	// Status is the state of an alert, and null for every other kind.
	Status *alert.Status `json:"status"`
	// Team is the team of a schedule or a routing rule, or the first team
	// of a user, by name; null when there is none.
	Team *string `json:"team"`
}

// Alerts is what search needs from the alert store. Each reads through the
// transaction it is given.
type Alerts interface {
	Search(ctx context.Context, q alert.Querier, text string, limit int) ([]alert.View, error)
	SearchNotes(ctx context.Context, q alert.Querier, text string, limit int) ([]alert.NoteHit, error)
}

// Windows is what search needs from the store of maintenance windows.
type Windows interface {
	ListIn(ctx context.Context, q silence.Querier, ended bool) ([]maintenance.Window, error)
}

// Handler serves search.
type Handler struct {
	logger  *slog.Logger
	db      *pgxpool.Pool
	alerts  Alerts
	windows Windows
	timeout time.Duration
	// slots bounds the connections of the pool that searches hold at once,
	// in every request of this process together; held counts them and most
	// is the most that were ever held, for tests.
	slots      chan struct{}
	held, most atomic.Int32
	// cfg is replaced as a whole when the configuration is reloaded.
	cfg atomic.Pointer[config.Config]
}

// NewHandler returns a handler that knows no configuration yet.
func NewHandler(logger *slog.Logger, db *pgxpool.Pool, alerts Alerts, windows Windows) *Handler {
	h := &Handler{logger: logger, db: db, alerts: alerts, windows: windows, timeout: Timeout}
	conns := 4
	if db != nil {
		conns = int(db.Config().MaxConns)
	}
	h.SetConnections(max(1, conns/4))
	h.SetConfig(config.Config{})
	return h
}

// SetConnections replaces how many connections of the pool searches may
// hold at once, which is a quarter of the pool by default: ingest,
// escalation and notifications need the rest. It is not safe while
// requests are being handled.
func (h *Handler) SetConnections(n int) { h.slots = make(chan struct{}, max(1, n)) }

// acquire waits for a connection that search may hold, until deadline. It
// is false when none came in time, or when ctx ended first.
func (h *Handler) acquire(ctx context.Context, deadline time.Time) bool {
	wait, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		n := h.held.Add(1)
		for {
			most := h.most.Load()
			if n <= most || h.most.CompareAndSwap(most, n) {
				break
			}
		}
		return true
	case <-wait.Done():
		return false
	}
}

func (h *Handler) release() {
	h.held.Add(-1)
	<-h.slots
}

// SetConfig replaces the configuration that is searched. It is safe while
// requests are being handled.
func (h *Handler) SetConfig(cfg config.Config) { h.cfg.Store(&cfg) }

// SetTimeout replaces Timeout, so tests can run out of time. It is not
// safe while requests are being handled.
func (h *Handler) SetTimeout(d time.Duration) { h.timeout = d }

// Routes is the route of search. It is open to members, like every route
// whose objects it answers.
func (h *Handler) Routes() []access.Route {
	return []access.Route{{Pattern: "GET " + Path, Level: access.Member, Handler: http.HandlerFunc(h.search)}}
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for name := range q {
		if name != "q" && name != "limit" {
			api.Fail(h.logger, w, r, http.StatusBadRequest, name, "is not a parameter of search; the parameters are q and limit")
			return
		}
	}
	text := strings.TrimSpace(q.Get("q"))
	if text == "" || utf8.RuneCountInString(text) > MaxQueryLength || !utf8.ValidString(text) {
		api.Fail(h.logger, w, r, http.StatusBadRequest, "q", "must be between 1 and "+strconv.Itoa(MaxQueryLength)+" characters")
		return
	}
	if strings.ContainsRune(text, 0) {
		// Postgres cannot hold the character in a text, so nothing has it.
		api.Fail(h.logger, w, r, http.StatusBadRequest, "q", "must not contain the character NUL")
		return
	}
	limit := DefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxLimit {
			api.Fail(h.logger, w, r, http.StatusBadRequest, "limit", "must be a number between 1 and "+strconv.Itoa(MaxLimit))
			return
		}
		limit = n
	}

	// The kinds that are in Postgres, read at once, each bounded on its own
	// and together by the connections that search may hold. A kind that
	// cannot have a connection before the deadline is left out, as one
	// that runs out of time is; one that has it gets what is left of the
	// time.
	reads := []func(context.Context, pgx.Tx, string, int) ([]Result, error){h.findAlerts, h.findNotes, h.findUsers, h.findWindows}
	found := make([][]Result, len(reads))
	errs := make([]error, len(reads))
	if h.db != nil {
		deadline := time.Now().Add(h.timeout)
		done := make(chan struct{})
		var wg sync.WaitGroup
		for i, read := range reads {
			wg.Go(func() {
				if !h.acquire(r.Context(), deadline) {
					errs[i] = errNoConnection
					return
				}
				defer h.release()
				errs[i] = postgres.ReadBounded(r.Context(), h.db, time.Until(deadline), func(ctx context.Context, tx pgx.Tx) error {
					var err error
					found[i], err = read(ctx, tx, text, limit)
					return err
				})
			})
		}
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-r.Context().Done():
			// The client left. The reads end by their statement timeout
			// and give their connections back; nobody waits for them.
			api.Internal(h.logger, w, r, "search", context.Cause(r.Context()))
			return
		}
	}
	body := struct {
		Results []Result `json:"results"`
		// Complete is false when a kind could not be searched in time and
		// is left out.
		Complete bool `json:"complete"`
	}{Results: []Result{}, Complete: true}
	for _, err := range errs {
		switch {
		case err == nil:
		case postgres.TimedOut(err) || errors.Is(err, errNoConnection):
			body.Complete = false
		default:
			api.Internal(h.logger, w, r, "search", err)
			return
		}
	}
	cfg := h.cfg.Load()
	alerts, notes, users, windows := found[0], found[1], found[2], found[3]
	// Concat answers nil for nothing, and a list is never null.
	body.Results = append(body.Results, slices.Concat(alerts, notes, users,
		configured(cfg, text, limit, KindTeam, KindSchedule, KindEscalationPolicy, KindRoutingRule),
		windows,
		configured(cfg, text, limit, KindInhibitionRule, KindSource, KindIntegration))...)
	api.Write(h.logger, w, r, http.StatusOK, body)
}

func (h *Handler) findAlerts(ctx context.Context, tx pgx.Tx, text string, limit int) ([]Result, error) {
	if h.alerts == nil {
		return nil, nil
	}
	views, err := h.alerts.Search(ctx, tx, text, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(views))
	for _, v := range views {
		title := v.Labels["alertname"]
		if title == "" {
			title = "Alert " + v.Fingerprint
		}
		detail := cmp.Or(v.Annotations["summary"], v.Annotations["description"], v.Annotations["message"])
		if detail == "" {
			detail = "From " + v.Source
		}
		out = append(out, Result{Kind: KindAlert, ID: v.ID, Title: clip(title), Detail: optional(clip(detail)), AlertID: optional(v.ID), Status: &v.Status, Team: optional(v.Team)})
	}
	return out, nil
}

func (h *Handler) findNotes(ctx context.Context, tx pgx.Tx, text string, limit int) ([]Result, error) {
	if h.alerts == nil {
		return nil, nil
	}
	hits, err := h.alerts.SearchNotes(ctx, tx, text, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(hits))
	for _, n := range hits {
		on := n.Alertname
		if on == "" {
			on = "an alert"
		}
		detail := "On " + on
		if n.AuthorName != "" {
			detail += ", by " + n.AuthorName
		}
		out = append(out, Result{Kind: KindNote, ID: n.ID, Title: clip(n.Body), Detail: optional(clip(detail)), AlertID: optional(n.AlertID)})
	}
	return out, nil
}

// findUsers finds people as GET /api/v1/users answers them, by name and by
// address. A disabled account is left out: nobody can be reached through it.
func (h *Handler) findUsers(ctx context.Context, tx pgx.Tx, text string, limit int) ([]Result, error) {
	rows, err := tx.Query(ctx, `
		SELECT u.id::text, u.email, u.display_name,
			COALESCE((SELECT min(t.name) FROM team_members m JOIN teams t ON t.id = m.team_id AND t.removed_at IS NULL WHERE m.user_id = u.id), '')
		FROM users u
		WHERE u.disabled_at IS NULL AND (u.email ILIKE $1 OR u.display_name ILIKE $1)
		ORDER BY lower(u.display_name) = lower($2) OR u.email = lower($2) DESC, u.email LIMIT $3`, alert.LikePattern(text), text, limit)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Result, error) {
		var id, email, name, team string
		if err := row.Scan(&id, &email, &name, &team); err != nil {
			return Result{}, err
		}
		r := Result{Kind: KindUser, ID: id, Title: clip(cmp.Or(name, email)), Team: optional(team)}
		if name != "" {
			r.Detail = optional(email)
		}
		return r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	return out, nil
}

// findWindows finds the maintenance windows that GET /api/v1/maintenance-
// windows lists, of the files and of the API, by name, reason and matcher.
func (h *Handler) findWindows(ctx context.Context, tx pgx.Tx, text string, limit int) ([]Result, error) {
	if h.windows == nil {
		return nil, nil
	}
	windows, err := h.windows.ListIn(ctx, tx, false)
	if err != nil {
		return nil, err
	}
	var found []ranked
	for _, w := range windows {
		fields := []string{w.Name, w.Reason}
		for _, m := range w.Matchers {
			fields = append(fields, m.Label, m.Value)
		}
		rank, ok := match(text, fields...)
		if !ok {
			continue
		}
		r := Result{Kind: KindMaintenanceWindow, ID: cmp.Or(w.ID, w.Name), Title: clip(cmp.Or(w.Name, w.Reason)), Detail: optional(clip(w.Reason))}
		if w.Name == "" || w.Reason == w.Name {
			r.Detail = nil
		}
		found = append(found, ranked{r, rank})
	}
	return best(found, limit), nil
}

// configured finds what the configuration defines, of the kinds given.
func configured(cfg *config.Config, text string, limit int, kinds ...Kind) []Result {
	var out []Result
	for _, kind := range kinds {
		var found []ranked
		add := func(r Result, fields ...string) {
			if rank, ok := match(text, fields...); ok {
				found = append(found, ranked{r, rank})
			}
		}
		switch kind {
		case KindTeam:
			for _, t := range cfg.Teams {
				r := Result{Kind: kind, ID: t.Name, Title: cmp.Or(t.DisplayName, t.Name)}
				if t.DisplayName != "" && t.DisplayName != t.Name {
					r.Detail = optional(t.Name)
				}
				add(r, t.Name, t.DisplayName)
			}
		case KindSchedule:
			for _, s := range cfg.Schedules {
				add(Result{Kind: kind, ID: s.Name, Title: s.Name, Detail: optional("Team " + s.Team + ", " + s.TimeZone), Team: optional(s.Team)}, s.Name, s.Team)
			}
		case KindEscalationPolicy:
			for _, p := range cfg.EscalationPolicies {
				add(Result{Kind: kind, ID: p.Name, Title: p.Name, Detail: optional(steps(len(p.Steps)))}, p.Name)
			}
		case KindRoutingRule:
			if cfg.Routing == nil {
				continue
			}
			for _, rule := range cfg.Routing.Rules {
				detail := "To " + rule.EscalationPolicy
				if rule.Service != "" {
					detail = "Service " + rule.Service + ", to " + rule.EscalationPolicy
				}
				add(Result{Kind: kind, ID: rule.Name, Title: rule.Name, Detail: optional(detail), Team: optional(rule.Team)}, rule.Name, rule.Service, rule.Team)
			}
		case KindInhibitionRule:
			for _, rule := range cfg.InhibitionRules {
				add(Result{Kind: kind, ID: rule.Name, Title: rule.Name}, rule.Name)
			}
		case KindSource:
			// The name and the type, never the token.
			for _, s := range cfg.Sources {
				add(Result{Kind: kind, ID: s.Name, Title: s.Name, Detail: optional(typeName(s.Type) + " source")}, s.Name, s.Type)
			}
		case KindIntegration:
			// The name and the type, never a credential or an address.
			for _, i := range cfg.Integrations {
				add(Result{Kind: kind, ID: i.Name, Title: i.Name, Detail: optional(typeName(i.Type) + " integration")}, i.Name, i.Type)
			}
		}
		out = append(out, best(found, limit)...)
	}
	return out
}

func steps(n int) string {
	if n == 1 {
		return "1 step"
	}
	return strconv.Itoa(n) + " steps"
}

var typeNames = map[string]string{"webhook": "Webhook", "alertmanager": "Alertmanager", "grafana": "Grafana", "heartbeat": "Heartbeat", "slack": "Slack", "discord": "Discord", "email": "Email"}

func typeName(t string) string { return cmp.Or(typeNames[t], t) }

// ranked is a result with how well it matched: 0 when a field is the text,
// 1 when one begins with it, 2 when one has it inside.
type ranked struct {
	Result
	rank int
}

// match reports whether any field has text in it, in any case, and how well
// the best field matched.
func match(text string, fields ...string) (rank int, ok bool) {
	text = strings.ToLower(text)
	rank = 3
	for _, f := range fields {
		f = strings.ToLower(f)
		switch {
		case f == text:
			rank = min(rank, 0)
		case strings.HasPrefix(f, text):
			rank = min(rank, 1)
		case strings.Contains(f, text):
			rank = min(rank, 2)
		}
	}
	return rank, rank < 3
}

// best returns at most limit results, the best matches first and otherwise
// in the order of the configuration.
func best(found []ranked, limit int) []Result {
	slices.SortStableFunc(found, func(a, b ranked) int { return cmp.Compare(a.rank, b.rank) })
	out := make([]Result, 0, min(len(found), limit))
	for _, f := range found[:min(len(found), limit)] {
		out = append(out, f.Result)
	}
	return out
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// clip bounds a text that a person or a source wrote to one line of
// maxDetail characters.
func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxDetail {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxDetail-1]) + "…"
}
