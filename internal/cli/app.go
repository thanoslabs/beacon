package cli

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/thanoslabs/beacon/internal/access"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/auth"
	"github.com/thanoslabs/beacon/internal/calendar"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/deadman"
	"github.com/thanoslabs/beacon/internal/discord"
	"github.com/thanoslabs/beacon/internal/email"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/identity"
	"github.com/thanoslabs/beacon/internal/ingest"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/routing"
	"github.com/thanoslabs/beacon/internal/schedule"
	"github.com/thanoslabs/beacon/internal/search"
	"github.com/thanoslabs/beacon/internal/silence"
	"github.com/thanoslabs/beacon/internal/slack"
	"github.com/thanoslabs/beacon/internal/summary"
	"github.com/thanoslabs/beacon/internal/usergroup"
	"github.com/thanoslabs/beacon/internal/web"
	"github.com/thanoslabs/beacon/internal/webhook"
)

// provisioner applies a configuration to the running server: it reconciles
// the database, then swaps what the handlers and the pipeline work from. It
// does so at start and again on every reload.
type provisioner struct {
	logger *slog.Logger
	pool   *pgxpool.Pool
	// path is where the configuration is read from; empty means none.
	path   string
	getenv func(string) string
	// slackAPIURL and discordAPIURL are process settings, not part of an
	// integration.
	slackAPIURL   string
	discordAPIURL string

	ingest       *ingest.Handler
	heartbeats   *heartbeat.Store
	interactions *slack.Interactions
	// discordInteractions handles what Discord sends to the same route, and
	// discordCommands keeps the link command of each Discord application
	// registered.
	discordInteractions *discord.Interactions
	discordCommands     *discord.Commands
	// integrationTypes maps each integration of the active configuration to
	// its type, which decides whose interactions a request is checked as.
	integrationTypes atomic.Pointer[map[string]string]
	pipeline         *notify.Pipeline
	// deadMan pings the external dead man's switch.
	deadMan *deadman.Switch
	// people is the directory the escalation engine asks. It is told which
	// integrations reach a person by email address.
	people   *people
	auth     *auth.Handler
	silences *silence.Handler
	// windows are the maintenance windows, and maintenanceAPI serves those
	// created through the API.
	windows *maintenance.Store
	// inhibitor holds the inhibition rules of the files.
	inhibitor      *inhibit.Inhibitor
	maintenanceAPI *maintenance.Handler
	// alertsAPI serves the alerts and their groups.
	alertsAPI *api.Alerts
	// notesAPI serves the notes on alerts and groups.
	notesAPI *api.Notes
	// provisionedAPI shows what the configuration defines, and the users.
	provisionedAPI *api.Provisioned
	// searchAPI finds alerts, notes, people and what the configuration
	// defines, for the search of the web interface.
	searchAPI   *search.Handler
	schedules   *schedule.Store
	scheduleAPI *schedule.Handler
	identities  *identity.Store
	identityAPI *identity.Handler
	linker      *identity.Linker
	calendars   *calendar.Handler
	// web serves the web interface, to every address that is not the API's.
	web http.Handler
	// alertMetrics and state are told the names of the configuration, which
	// bound the labels of the metrics. Both may be nil in tests.
	alertMetrics *metrics.Alerts
	summaries    *summary.Store
	userGroups   *usergroup.Syncer
	state        *installState

	// mu makes applications take turns, so that the configuration that was
	// reconciled last is also the one that is live.
	mu sync.Mutex

	reloads    *prometheus.CounterVec
	successful prometheus.Gauge
	lastOK     prometheus.Gauge
	skipped    *prometheus.GaugeVec
	// rotationSkipped counts the rotation members that are not users.
	rotationSkipped *prometheus.GaugeVec

	// teams are the teams of the active configuration.
	teams atomic.Pointer[[]config.Team]
}

// ReloadPath is the route that reloads the configuration.
const ReloadPath = "/api/v1/config/reload"

// routes lists every route that beacon serve adds to the server, with who
// may use it. The server refuses anything that is not listed, and puts every
// route that is not public behind a session.
//
// The public routes are the explicit allow-list of what is reachable without
// a session. Each must either be harmless to a stranger or check a
// credential of its own. TestRoutes holds the same list; a route added here
// must be added there, which is a second look at its level.
func (p *provisioner) routes() []access.Route {
	routes := []access.Route{
		// The source's token is checked by the handler.
		{Pattern: "POST " + ingest.Path, Level: access.Public, Handler: p.ingest},
		// Slack's signature over the body, or Discord's, is checked by the
		// handler.
		{Pattern: "POST " + slack.InteractionsPath, Level: access.Public, Handler: http.HandlerFunc(p.handleInteractions)},
		{Pattern: "POST " + ReloadPath, Level: access.Admin, Handler: http.HandlerFunc(p.handleReload)},
	}
	// The description of the API is the same for everyone.
	routes = append(routes, api.OpenAPIRoutes()...)
	routes = append(routes, p.auth.Routes()...)
	// Members see alerts and respond to them.
	routes = append(routes, p.alertsAPI.Routes()...)
	routes = append(routes, p.notesAPI.Routes()...)
	// Members read what the configuration defines; nobody changes it here.
	routes = append(routes, p.provisionedAPI.Routes()...)
	// Search answers what the routes above answer members, and no more.
	routes = append(routes, p.searchAPI.Routes()...)
	// Silences are runtime state that members create and end.
	routes = append(routes, p.silences.Routes()...)
	// So are maintenance windows; those of the files are only listed.
	routes = append(routes, p.maintenanceAPI.Routes()...)
	// So are the overrides of schedules.
	routes = append(routes, p.scheduleAPI.Routes()...)
	// A person sees their own chat accounts.
	routes = append(routes, p.identityAPI.Routes()...)
	// And their own calendar feeds. The feeds themselves are public, and
	// check their token.
	routes = append(routes, p.calendars.Routes()...)
	// The web interface: every GET that no route above takes. It is the same
	// files for everyone, and shows nothing until the API has answered a
	// session. The handler gives the addresses of the API back to the
	// server, which refuses them as before.
	return append(routes, access.Route{Pattern: web.Pattern, Level: access.Public, Handler: p.web})
}

// handleInteractions hands what a chat service sends about the integration
// named in the path to the handler of that service. Each handler verifies
// the service's signature before it reads anything. A name that is no
// integration goes to Slack's handler, which knows no secret for it and
// refuses.
func (p *provisioner) handleInteractions(w http.ResponseWriter, r *http.Request) {
	if types := p.integrationTypes.Load(); types != nil && (*types)[r.PathValue("name")] == config.IntegrationTypeDiscord {
		p.discordInteractions.ServeHTTP(w, r)
		return
	}
	p.interactions.ServeHTTP(w, r)
}

// handleReload reloads the configuration for an admin. It does what SIGHUP
// does, and answers with the outcome.
func (p *provisioner) handleReload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	err := p.reload(r.Context(), "api")
	if err == nil {
		_ = json.NewEncoder(w).Encode(map[string]string{"result": "reloaded"})
		return
	}
	// The problems name files, objects and fields, never the value of a
	// secret, and the caller is an admin.
	body := struct {
		Error    string          `json:"error"`
		Problems []reloadProblem `json:"problems,omitempty"`
	}{Error: err.Error() + "; the previous configuration stays active"}
	var problems config.Errors
	status := http.StatusInternalServerError
	if errors.As(err, &problems) {
		status = http.StatusUnprocessableEntity
		for _, problem := range problems {
			body.Problems = append(body.Problems, reloadProblem{File: problem.File, Line: problem.Line, Object: problem.Object, Field: problem.Field, Problem: problem.Msg})
		}
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// reloadProblem is one problem of a rejected configuration, as the reload
// endpoint reports it.
type reloadProblem struct {
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Object  string `json:"object,omitempty"`
	Field   string `json:"field,omitempty"`
	Problem string `json:"problem"`
}

// invalidConfig is a configuration that was rejected, with its problems.
type invalidConfig struct{ problems config.Errors }

func (e *invalidConfig) Error() string {
	return "the configuration is not valid: " + plural(len(e.problems), "problem")
}

// As lets errors.As find the problems.
func (e *invalidConfig) As(target any) bool {
	if t, ok := target.(*config.Errors); ok {
		*t = e.problems
		return true
	}
	return false
}

// Values of the result label of the reload counter.
const (
	resultSuccess = "success"
	resultFailure = "failure"
)

// registerMetrics creates the reload metrics on reg.
func (p *provisioner) registerMetrics(reg prometheus.Registerer) {
	p.reloads = metrics.NewCounterVec(metrics.ConfigReloads)
	p.successful = metrics.NewGauge(metrics.ConfigLastReloadOK)
	p.lastOK = metrics.NewGauge(metrics.ConfigLastReloadTimestamp)
	p.skipped = metrics.NewGaugeVec(metrics.TeamMembersSkipped)
	p.rotationSkipped = metrics.NewGaugeVec(metrics.ScheduleMembersSkipped)
	reg.MustRegister(p.reloads, p.successful, p.lastOK, p.skipped, p.rotationSkipped)
	// Both results exist from the start, so a rate over them is never empty.
	p.reloads.WithLabelValues(resultSuccess)
	p.reloads.WithLabelValues(resultFailure)
}

// apply makes cfg the active configuration. The database is reconciled
// first; if that fails nothing is swapped, and the configuration that was
// active stays active.
func (p *provisioner) apply(ctx context.Context, cfg config.Config) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	// The maintenance windows and inhibition rules of the files are read
	// before anything is stored: if one cannot be, the configuration that
	// was active stays.
	windows, err := maintenance.Configured(cfg.MaintenanceWindows)
	if err != nil {
		return err
	}
	inhibitions, err := inhibit.Rules(cfg.InhibitionRules)
	if err != nil {
		return err
	}
	// Replicas that apply configurations at the same moment, as during a
	// rollout, take turns for the whole of the database's part, so that each
	// step sees the configuration of one replica and the last to apply wins
	// in every table. Without that, two configurations that order their
	// schedules differently lock the positions in opposite orders.
	st, err := p.storeInTurn(ctx, cfg)
	if err != nil {
		return err
	}
	rows, router, rotations, sources := st.rows, st.router, st.rotations, st.sources
	for _, c := range rows.Changes {
		p.logger.InfoContext(ctx, "provisioned object "+string(c.Action), slog.String("kind", string(c.Kind)), slog.String("name", c.Name))
	}
	p.logger.InfoContext(ctx, "configuration reconciled", slog.Int("changes", len(rows.Changes)),
		slog.Int("team_members_added", rows.MembersAdded), slog.Int("team_members_removed", rows.MembersRemoved))
	// A listed person who has never signed in is an error in the log, as
	// the requirements ask, but not a failure: everything else is applied.
	for _, s := range rows.Skipped {
		p.logger.ErrorContext(ctx, "team member skipped: no user has this email address; they join the team when they first sign in",
			slog.String("team", s.Team), slog.String("email", s.Email))
	}
	p.teams.Store(&cfg.Teams)
	p.applyWindows(ctx, windows)
	p.applyInhibitions(ctx, inhibitions)
	p.provisionedAPI.SetConfig(cfg)
	p.searchAPI.SetConfig(cfg)
	p.countSkipped(cfg.Teams, rows.Skipped)

	if p.alertMetrics != nil {
		p.alertMetrics.SetNames(metricNames(cfg, rows.IDs[provision.Teams]))
	}
	if p.state != nil {
		p.state.live.Store(newLiveNames(cfg, rows.IDs))
	}

	p.reportSchedules(ctx, cfg, rotations)
	p.applySources(ctx, sources)
	p.applyRouting(ctx, cfg, router)
	p.applyNotifications(ctx, cfg, rows.IDs)
	publicURL := ""
	if cfg.Auth != nil {
		publicURL = cfg.Auth.PublicURL
	}
	p.summaries.SetPublicURL(publicURL)
	p.auth.Configure(ctx, cfg.Auth, cfg.Teams)
	if p.deadMan != nil {
		p.deadMan.Configure(cfg.DeadMansSwitch)
	}
	p.calendars.Configure(publicURL, cfg.CalendarFeeds)
	p.warnLocalCredentials(ctx, cfg)
	p.successful.Set(1)
	p.lastOK.SetToCurrentTime()
	return nil
}

// applyLockKey names the advisory lock that makes replicas apply their
// configurations one at a time. It differs from the lock of
// provision.Reconcile, which is taken while this one is held.
const applyLockKey = "beacon: apply configuration"

// applyLockTimeout bounds the wait for another replica to apply its
// configuration. An application takes seconds; a holder that takes longer
// is stuck, and failing says so instead of hanging every replica that
// starts. A holder that died lets go within about a minute.
const applyLockTimeout = 2 * time.Minute

// storeInTurn is store, while no other replica stores a configuration.
//
// When the lock was lost while store ran, another replica may have applied
// its files at the same time, so store runs once more under a fresh lock.
// The database then holds these files whole, and only a second failure
// fails the application.
func (p *provisioner) storeInTurn(ctx context.Context, cfg config.Config) (st stored, err error) {
	lock := postgres.Lock{Key: applyLockKey, Timeout: applyLockTimeout, Notice: 5 * time.Second, Waiting: func() {
		p.logger.WarnContext(ctx, "waiting for another replica to apply its configuration", slog.Duration("timeout", applyLockTimeout))
	}}
	inTurn := func() error {
		return postgres.WithLock(ctx, p.pool, lock, func(ctx context.Context) (err error) {
			st, err = p.store(ctx, cfg)
			return err
		})
	}
	err = inTurn()
	if errors.Is(err, postgres.ErrLockLost) {
		p.logger.WarnContext(ctx, "the lock was lost while the configuration was applied; applying it again", slog.Any("error", err))
		err = inTurn()
	}
	return st, err
}

// stored is what store did, for apply to swap in.
type stored struct {
	rows      provision.Result
	router    *routing.Router
	rotations schedule.Applied
	sources   []ingest.Source
}

// store makes the database follow cfg: the provisioned rows, the positions
// of schedules, and the timers that follow the files. It changes nothing in
// the process. The router is built here too, before anything is swapped.
func (p *provisioner) store(ctx context.Context, cfg config.Config) (st stored, err error) {
	rows, err := provision.Reconcile(ctx, p.pool, cfg)
	if err != nil {
		return stored{}, err
	}
	// The router is built before anything is swapped, like the rows: if it
	// cannot be, the configuration that was active stays active.
	router, err := routing.New(cfg.Routing, routing.Refs{
		Rules: rows.IDs[provision.RoutingRules], Teams: rows.IDs[provision.Teams], Policies: rows.IDs[provision.EscalationPolicies],
	})
	if err != nil {
		return stored{}, err
	}
	// Positions are runtime state that follows the rows: a new schedule
	// starts its rotation here, and one that left the files ends.
	rotations, err := p.applySchedules(ctx, cfg, rows.IDs[provision.Schedules])
	if err != nil {
		return stored{}, err
	}
	// So is the state of heartbeats, whose timers follow the files.
	sources := make([]ingest.Source, 0, len(cfg.Sources))
	for _, s := range cfg.Sources {
		sources = append(sources, ingest.Source{ID: rows.IDs[provision.Sources][s.Name], Source: s})
	}
	if err := p.heartbeats.Apply(ctx, ingest.Heartbeats(sources)); err != nil {
		return stored{}, err
	}
	// The timers of the recurring summaries follow the files too.
	if err := p.summaries.Apply(ctx, summaryPlans(cfg, rows.IDs)); err != nil {
		return stored{}, err
	}
	if err := p.userGroups.Apply(ctx, p.slackUserGroups(cfg, rows.IDs)); err != nil {
		return stored{}, err
	}
	return stored{rows: rows, router: router, rotations: rotations, sources: sources}, nil
}

// The credentials that compose.yaml falls back to, so that Beacon can be
// tried without setting any. They are published in the repository.
const (
	localSourceToken   = "local-development-token"
	localAdminPassword = "local-development-password"
	// localAdminHash is the hash of localAdminPassword in compose.yaml.
	localAdminHash = "$2a$12$AxLH.cSYxO4J7BQSRKiZceiSKU7VLV8.WPzpFtwpkCgeMoYxt8AiW"
)

// warnLocalCredentials says so in the log when the configuration runs on
// the credentials of the quickstart, which everyone can read in the
// repository: a first run should work without ceremony, and an install
// that people depend on should not stay on them unnoticed. The values are
// public, so naming the variable to set gives nothing away.
func (p *provisioner) warnLocalCredentials(ctx context.Context, cfg config.Config) {
	for _, s := range cfg.Sources {
		if s.Token.Reveal() == localSourceToken {
			p.logger.WarnContext(ctx, "the source has the token of the quickstart, which is published: anyone who reaches Beacon can send it alerts; set BEACON_SOURCE_TOKEN before anything depends on this install",
				slog.String("source", s.Name))
		}
	}
	if cfg.Auth != nil && cfg.Auth.BootstrapAdmin != nil && cfg.Auth.BootstrapAdmin.PasswordHash.Reveal() == localAdminHash {
		p.logger.WarnContext(ctx, "the bootstrap admin has the password of the quickstart, which is published: anyone who reaches Beacon can sign in as an admin; set BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH to a hash from `beacon hash-password` before anything depends on this install")
	}
}

// countSkipped sets the metric of skipped team members.
func (p *provisioner) countSkipped(teams []config.Team, skipped []provision.SkippedMember) {
	// Reset first, so that a team that left the configuration leaves the
	// metric too.
	p.skipped.Reset()
	for _, t := range teams {
		p.skipped.WithLabelValues(t.Name).Set(0)
	}
	for _, s := range skipped {
		p.skipped.WithLabelValues(s.Team).Inc()
	}
}

// refreshSkipped counts the skipped team members again. It runs after each
// sign-in, which is when a skipped person may have become a user.
func (p *provisioner) refreshSkipped(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	loaded := p.teams.Load()
	if loaded == nil {
		return
	}
	teams := *loaded
	skipped, err := provision.SkippedMembers(ctx, p.pool, teams)
	if err != nil {
		p.logger.ErrorContext(ctx, "count skipped team members", slog.Any("error", err))
		return
	}
	p.countSkipped(teams, skipped)
}

// reload reads the configuration again and applies it. A configuration that
// is not valid, or cannot be applied, is rejected as a whole and the one
// that was active stays active. The outcome is logged and counted.
func (p *provisioner) reload(ctx context.Context, trigger string) error {
	start := time.Now()
	err := p.reloadFrom(ctx)
	if err != nil {
		p.reloads.WithLabelValues(resultFailure).Inc()
		p.successful.Set(0)
		p.logger.ErrorContext(ctx, "configuration reload failed; the previous configuration stays active",
			slog.String("trigger", trigger), slog.String("path", p.path), slog.Any("error", err))
		return err
	}
	p.reloads.WithLabelValues(resultSuccess).Inc()
	p.logger.InfoContext(ctx, "configuration reloaded",
		slog.String("trigger", trigger), slog.String("path", p.path), slog.Duration("duration", time.Since(start)))
	return nil
}

func (p *provisioner) reloadFrom(ctx context.Context) error {
	if p.path == "" {
		return errors.New("there is no configuration to reload: beacon serve was started without --config")
	}
	cfg, err := config.Read(p.path, config.LoadOptions{Getenv: p.getenv})
	var problems config.Errors
	if errors.As(err, &problems) {
		// Each problem is its own record, so that none is lost in a long
		// message. They hold names and positions, never values of secrets.
		for _, problem := range problems {
			p.logger.ErrorContext(ctx, "configuration problem",
				slog.String("file", problem.File), slog.Int("line", problem.Line),
				slog.String("object", problem.Object), slog.String("field", problem.Field), slog.String("problem", problem.Msg))
		}
		return &invalidConfig{problems: problems}
	}
	if err != nil {
		return err
	}
	return p.apply(ctx, cfg)
}

// applySchedules gives every schedule of the configuration a position in its
// rotation. ids maps each schedule to its row.
func (p *provisioner) applySchedules(ctx context.Context, cfg config.Config, ids map[string]string) (schedule.Applied, error) {
	provisioned := make([]schedule.Provisioned, 0, len(cfg.Schedules))
	for _, s := range cfg.Schedules {
		provisioned = append(provisioned, schedule.Provisioned{ID: ids[s.Name], Schedule: s})
	}
	return p.schedules.Apply(ctx, provisioned)
}

// reportSchedules logs what applying the schedules did, and counts the
// rotation members that were passed over.
func (p *provisioner) reportSchedules(ctx context.Context, cfg config.Config, applied schedule.Applied) {
	for _, name := range applied.Started {
		p.logger.InfoContext(ctx, "schedule started its rotation", slog.String("schedule", name))
	}
	for _, name := range applied.Ended {
		p.logger.InfoContext(ctx, "schedule ended: it left the configuration; its recorded shifts are kept", slog.String("schedule", name))
	}
	// A changed definition never moves the shift in progress. It is said
	// once when it is stored, with when it takes over.
	for _, c := range applied.Changed {
		if !c.New {
			continue
		}
		when := "at the next handoff"
		if c.Stated {
			when = "at the time that effective_from states"
		}
		p.logger.InfoContext(ctx, "schedule definition changed: the rotation in force runs until the change takes over, "+when,
			slog.String("schedule", c.Schedule), slog.Time("takes_over_at", c.At))
	}
	// Nobody on call is a state some teams choose, so it is a warning.
	for _, name := range applied.Uncovered {
		p.logger.WarnContext(ctx, schedule.GapInCoverage, slog.String("schedule", name))
	}
	// Reset first, so that a schedule that left the configuration leaves
	// the metric too.
	p.rotationSkipped.Reset()
	for _, s := range cfg.Schedules {
		p.rotationSkipped.WithLabelValues(s.Name).Set(0)
	}
	// As for a team: an error in the log, as the requirements ask, and not
	// a failure.
	for _, s := range applied.Skipped {
		p.rotationSkipped.WithLabelValues(s.Schedule).Inc()
		p.logger.ErrorContext(ctx, "rotation member skipped: no user has this email address; they take their place in the rotation once they have signed in",
			slog.String("schedule", s.Schedule), slog.String("email", s.Email))
	}
}

// applyWindows makes the maintenance windows of the files the ones that
// apply. What waited for a window of the files before looks again at once,
// since the window may have changed or gone.
func (p *provisioner) applyWindows(ctx context.Context, windows []maintenance.Window) {
	p.windows.SetConfigured(windows)
	for _, w := range windows {
		p.logger.InfoContext(ctx, "maintenance window configured", slog.String("window", w.Name), slog.Time("starts_at", w.StartsAt),
			slog.Time("ends_at", w.EndsAt), slog.String("repeat", w.Repeat))
	}
	if err := p.windows.Wake(ctx, maintenance.ConfiguredPrefix); err != nil {
		// Logged and not a failure: what waits looks again when the window
		// it knew of would have ended.
		p.logger.ErrorContext(ctx, "wake what waited for the maintenance windows of the files", slog.Any("error", err))
	}
}

// applyInhibitions makes the inhibition rules of the files the ones that
// apply, and wakes what they held back, since a rule may have changed or
// gone.
func (p *provisioner) applyInhibitions(ctx context.Context, rules []inhibit.Rule) {
	p.inhibitor.SetRules(rules)
	for _, r := range rules {
		p.logger.InfoContext(ctx, "inhibition rule configured", slog.String("rule", r.Name))
	}
	if err := p.inhibitor.Wake(ctx); err != nil {
		// Logged and not a failure: what waits looks again within
		// notify.InhibitionRecheck.
		p.logger.ErrorContext(ctx, "wake what the inhibition rules held back", slog.Any("error", err))
	}
}

// applySources makes the ingest endpoint serve the configured sources.
func (p *provisioner) applySources(ctx context.Context, sources []ingest.Source) {
	for _, s := range sources {
		p.logger.InfoContext(ctx, "source configured",
			slog.String("source", s.Name), slog.String("type", s.Type),
			slog.String("path", strings.Replace(ingest.Path, "{source}", s.Name, 1)))
	}
	if len(sources) == 0 {
		p.logger.WarnContext(ctx, "no source is configured, so every request to the ingest endpoint is refused; add a source to the configuration")
	}
	p.ingest.SetSources(sources)
}

// summaryPlans resolves the summaries of the configuration to rows: that of
// the whole instance and those of escalation policies.
func summaryPlans(cfg config.Config, rows map[provision.Kind]map[string]string) []summary.Plan {
	var plans []summary.Plan
	add := func(policyID string, s *config.Summary) {
		if s == nil {
			return
		}
		full := s.WithDefaults()
		plans = append(plans, summary.Plan{
			PolicyID: policyID, IntegrationID: rows[provision.Integrations][full.Integration], Destination: full.Channel,
			Recurrence: schedule.Recurrence{TimeZone: full.TimeZone, Days: int(time.Duration(full.Period) / config.Day), Time: full.Time, Day: full.Day},
		})
	}
	add("", cfg.Summary)
	for _, p := range cfg.EscalationPolicies {
		add(rows[provision.EscalationPolicies][p.Name], p.Summary)
	}
	return plans
}

// slackUserGroups lists the user groups that schedules name, each once, with
// every schedule that names it.
func (p *provisioner) slackUserGroups(cfg config.Config, rows map[provision.Kind]map[string]string) []usergroup.Group {
	clients := map[string]*slack.Client{}
	for _, i := range cfg.Integrations {
		if i.Type == config.IntegrationTypeSlack {
			clients[i.Name] = slack.NewClient(p.slackAPIURL, i.Slack.BotToken)
		}
	}
	var out []usergroup.Group
	at := map[config.SlackUserGroup]int{}
	for _, s := range cfg.Schedules {
		if s.SlackUserGroup == nil {
			continue
		}
		g := *s.SlackUserGroup
		i, known := at[g]
		if !known {
			i = len(out)
			at[g] = i
			out = append(out, usergroup.Group{IntegrationID: rows[provision.Integrations][g.Integration], Integration: g.Integration, ID: g.ID, Client: clients[g.Integration]})
		}
		out[i].ScheduleIDs = append(out[i].ScheduleIDs, rows[provision.Schedules][s.Name])
	}
	return out
}

// applyRouting makes new alerts follow the routing block.
func (p *provisioner) applyRouting(ctx context.Context, cfg config.Config, router *routing.Router) {
	grouping := cfg.Routing.Grouping()
	rules := 0
	if cfg.Routing != nil {
		rules = len(cfg.Routing.Rules)
	}
	p.logger.InfoContext(ctx, "alerts are routed and grouped", slog.Int("rules", rules), slog.Any("group_by", grouping.By),
		slog.String("group_wait", config.Duration(grouping.Wait).String()), slog.String("group_interval", config.Duration(grouping.Interval).String()))
	p.ingest.SetRouter(router)
}

// applyNotifications gives the pipeline a channel for each configured
// integration and the escalation policies, with their targets resolved to
// rows, and tells the interactions endpoint the signing secrets. rows maps
// each object to its row, by kind.
func (p *provisioner) applyNotifications(ctx context.Context, cfg config.Config, rows map[provision.Kind]map[string]string) {
	integrations, policies := rows[provision.Integrations], rows[provision.EscalationPolicies]
	schedules, teams := rows[provision.Schedules], rows[provision.Teams]
	channels := make(map[string]notify.Channel, len(cfg.Integrations))
	signingSecrets := make(map[string]config.Secret, len(cfg.Integrations))
	clients := make(map[string]*slack.Client, len(cfg.Integrations))
	// The chat services in which people have accounts. Slack can be asked
	// for an account by email address; in Discord people link theirs.
	var chat []identity.Integration
	// A person is reached through every integration that can reach one
	// directly, unless the target narrows that with via: a direct message
	// in Slack or in Discord.
	var direct []notify.Via
	publicKeys := map[string]string{}
	var applications []discord.Application
	// The address at which people reach Beacon, for the links in messages
	// that cannot carry buttons.
	publicURL := ""
	if cfg.Auth != nil {
		publicURL = cfg.Auth.PublicURL
	}
	// The integrations that reach a person at their email address.
	addressed := map[string]bool{}
	for _, i := range cfg.Integrations {
		id := integrations[i.Name]
		switch i.Type {
		case config.IntegrationTypeSlack:
			client := slack.NewClient(p.slackAPIURL, i.Slack.BotToken)
			channels[id] = slack.NewChannel(client)
			signingSecrets[i.Name] = i.Slack.SigningSecret
			clients[i.Name] = client
			chat = append(chat, identity.Integration{ID: id, Name: i.Name, Provider: identity.ProviderSlack, Lookup: client})
			direct = append(direct, notify.Via{IntegrationID: id, Name: i.Name, Provider: i.Type})
			p.logger.InfoContext(ctx, "integration configured", slog.String("integration", i.Name), slog.String("type", i.Type),
				slog.String("interactions_path", strings.Replace(slack.InteractionsPath, "{name}", i.Name, 1)))
		case config.IntegrationTypeDiscord:
			client := discord.NewClient(p.discordAPIURL, i.Discord.BotToken)
			channels[id] = discord.NewChannel(client)
			publicKeys[i.Name] = i.Discord.PublicKey
			applications = append(applications, discord.Application{Integration: i.Name, ID: i.Discord.ApplicationID, Client: client})
			chat = append(chat, identity.Integration{ID: id, Name: i.Name, Provider: identity.ProviderDiscord, LinkCommand: "/" + discord.LinkCommand + " code:"})
			direct = append(direct, notify.Via{IntegrationID: id, Name: i.Name, Provider: i.Type})
			p.logger.InfoContext(ctx, "integration configured", slog.String("integration", i.Name), slog.String("type", i.Type),
				slog.String("interactions_path", strings.Replace(discord.InteractionsPath, "{name}", i.Name, 1)))
		case config.IntegrationTypeEmail:
			channels[id] = email.NewChannel(*i.Email, publicURL)
			addressed[id] = true
			direct = append(direct, notify.Via{IntegrationID: id, Name: i.Name, Provider: i.Type})
			p.logger.InfoContext(ctx, "integration configured", slog.String("integration", i.Name), slog.String("type", i.Type),
				slog.String("smtp_server", i.Email.Host), slog.String("tls", i.Email.TLS))
			if publicURL == "" {
				p.logger.WarnContext(ctx, "emails will carry no link to the alert in Beacon: Beacon does not know its own address; set auth.public_url",
					slog.String("integration", i.Name))
			}
		case config.IntegrationTypeWebhook:
			channels[id] = webhook.NewChannel(*i.Webhook, publicURL)
			// The address may hold a token, so only its host is logged.
			host := ""
			if u, err := url.Parse(i.Webhook.URL); err == nil {
				host = u.Host
			}
			p.logger.InfoContext(ctx, "integration configured", slog.String("integration", i.Name), slog.String("type", i.Type), slog.String("host", host))
		}
	}
	// via returns the integration with a name as a step uses it.
	types := map[string]string{}
	named := make(map[string]notify.Via, len(cfg.Integrations))
	for _, i := range cfg.Integrations {
		types[i.Name] = i.Type
		named[integrations[i.Name]] = notify.Via{IntegrationID: integrations[i.Name], Name: i.Name, Provider: i.Type}
	}
	// The pipeline counts its deliveries by these names.
	p.pipeline.SetIntegrations(named)
	via := func(name string) notify.Via {
		return notify.Via{IntegrationID: integrations[name], Name: name, Provider: types[name]}
	}

	byID := make(map[string]notify.Policy, len(cfg.EscalationPolicies))
	notifies := map[string]bool{}
	for _, policy := range cfg.EscalationPolicies {
		out := notify.Policy{Name: policy.Name, Repeat: policy.Repeat, RepageAfter: time.Duration(policy.RepageAfter)}
		for _, step := range policy.Steps {
			next := notify.Step{Timeout: time.Duration(step.Timeout)}
			for _, t := range step.Notify {
				var target notify.StepTarget
				switch {
				case t.Integration != "":
					// An outbound webhook has one address and no channels:
					// its destination is the integration itself.
					destination := t.Channel
					if destination == "" {
						destination = t.Integration
					}
					target = notify.ChannelTarget(integrations[t.Integration], t.Integration, destination)
				case t.Schedule != "":
					target = notify.StepTarget{Kind: notify.TargetSchedule, Name: t.Schedule, ID: schedules[t.Schedule], Via: direct}
				case t.Team != "":
					target = notify.StepTarget{Kind: notify.TargetTeam, Name: t.Team, ID: teams[t.Team], Via: direct}
				default:
					target = notify.StepTarget{Kind: notify.TargetUser, Name: config.NormalizeEmail(t.User), Via: direct}
				}
				if len(t.Via) > 0 {
					target.Via = nil
					for _, name := range t.Via {
						target.Via = append(target.Via, via(name))
					}
				}
				for _, v := range target.Via {
					if _, delivers := channels[v.IntegrationID]; delivers {
						notifies[policy.Name] = true
					}
				}
				next.Targets = append(next.Targets, target)
			}
			out.Steps = append(out.Steps, next)
		}
		byID[policies[policy.Name]] = out
		p.logger.InfoContext(ctx, "escalation policy configured", slog.String("policy", policy.Name), slog.Int("steps", len(out.Steps)), slog.Int("repeat", out.Repeat), slog.Duration("repage_after", out.RepageAfter))
		if !notifies[policy.Name] {
			p.logger.WarnContext(ctx, "this escalation policy can notify nobody: its targets are people, and no integration in the configuration reaches a person; add a Slack, Discord or email integration",
				slog.String("policy", policy.Name))
		}
	}
	if cfg.Routing == nil {
		p.logger.WarnContext(ctx, "alerts are stored but nobody is notified: the configuration has no routing block, so alerts have no escalation policy")
	}
	if p.people != nil {
		p.people.SetAddressed(addressed)
	}
	p.pipeline.SetChannels(channels)
	p.pipeline.SetPolicies(byID)
	p.interactions.SetSecrets(signingSecrets)
	p.interactions.SetClients(clients)
	// Acknowledging from Slack needs a Slack account that is linked to a
	// user, and a person becomes a user by signing in through the identity
	// provider. The bootstrap admin has no address to link by.
	signIn := ""
	if cfg.Auth != nil && cfg.Auth.OIDC != nil {
		signIn = cfg.Auth.PublicURL
	}
	p.interactions.SetSignInURL(signIn)
	if len(clients) > 0 && signIn == "" {
		p.logger.WarnContext(ctx, "nobody can acknowledge or snooze from Slack: that needs a Slack account linked to a Beacon user, and without an identity provider (auth.oidc) there are no users to link; alerts can still be resolved from Slack")
	}
	// The same goes for Discord, where people link their accounts
	// themselves, once they are users.
	p.integrationTypes.Store(&types)
	p.discordInteractions.SetPublicKeys(publicKeys)
	p.discordInteractions.SetSignInURL(signIn)
	p.discordCommands.SetApplications(applications)
	if len(applications) > 0 && signIn == "" {
		p.logger.WarnContext(ctx, "nobody can acknowledge or snooze from Discord: that needs a Discord account linked to a Beacon user, and without an identity provider (auth.oidc) there are no users to link; alerts can still be resolved from Discord")
	}
	p.linker.SetIntegrations(chat)
	// The new integrations are asked about their users at once.
	p.linker.Kick()
}

// CompleteLink links the account of a chat service to the user who was
// given the code for the integration with this name, for the handler of
// that service, which has verified where the request comes from.
func (p *provisioner) CompleteLink(ctx context.Context, integration, externalID, code string) (name string, err error) {
	in, ok := p.linker.Integrations()[integration]
	if !ok || in.Lookup != nil {
		return "", identity.ErrBadCode
	}
	u, err := p.identities.CompleteLink(ctx, in.ID, in.Provider, externalID, code)
	return u.Name, err
}

// UserFor tells the handler of a chat service which Beacon user an account
// of the integration with this name belongs to.
func (p *provisioner) UserFor(ctx context.Context, integration, externalID string) (userID, name string, found bool, err error) {
	in, ok := p.linker.Integrations()[integration]
	if !ok {
		return "", "", false, nil
	}
	u, found, err := p.identities.UserFor(ctx, p.pool, in.ID, externalID)
	return u.ID, u.Name, found, err
}
