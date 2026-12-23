package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/auth"
	"github.com/thanoslabs/beacon/internal/calendar"
	"github.com/thanoslabs/beacon/internal/deadman"
	"github.com/thanoslabs/beacon/internal/discord"
	"github.com/thanoslabs/beacon/internal/heartbeat"
	"github.com/thanoslabs/beacon/internal/identity"
	"github.com/thanoslabs/beacon/internal/ingest"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/logging"
	"github.com/thanoslabs/beacon/internal/maintenance"
	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/notify"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/progress"
	"github.com/thanoslabs/beacon/internal/schedule"
	"github.com/thanoslabs/beacon/internal/search"
	"github.com/thanoslabs/beacon/internal/server"
	"github.com/thanoslabs/beacon/internal/silence"
	"github.com/thanoslabs/beacon/internal/slack"
	"github.com/thanoslabs/beacon/internal/summary"
	"github.com/thanoslabs/beacon/internal/usergroup"
	"github.com/thanoslabs/beacon/internal/version"
	"github.com/thanoslabs/beacon/internal/web"
)

// snoozeExpiryInterval is how often the server looks for snoozes that have run
// out, and so the longest a snoozed alert stays quiet past its time.
const snoozeExpiryInterval = 5 * time.Second

// sessionCleanupInterval is how often expired sessions are deleted. They are
// refused from the moment they expire; this only keeps the table small.
const sessionCleanupInterval = 5 * time.Minute

// scheduleInterval is how often the server looks for handoffs that have
// fallen due. A handoff is recorded at the moment it was due, however late
// it is carried out.
const scheduleInterval = 5 * time.Second

func runServe(ctx context.Context, e env, args []string) error {
	var (
		dbCfg     postgres.Config
		srvCfg    server.Config
		logLevel  string
		logFormat string
		migrate   bool
		cfgPath   string
		notifyCfg notify.Config
		// slackAPIURL is a process setting, not part of an integration: it
		// exists so that tests can point Beacon at a fake Slack.
		slackAPIURL string
		// discordAPIURL is the same for Discord.
		discordAPIURL string
		envErrs       []error
	)
	fs := newFlagSet(e, "serve", "Run the Beacon server")
	stringSetting(fs, e, &srvCfg.Addr, "listen-address", "BEACON_LISTEN_ADDRESS", server.DefaultAddr,
		"address to serve HTTP on")
	durationSetting(fs, e, &srvCfg.ShutdownTimeout, "shutdown-timeout", "BEACON_SHUTDOWN_TIMEOUT", server.DefaultShutdownTimeout,
		"how long in-flight requests get to finish after a termination signal", &envErrs)
	boolSetting(fs, e, &migrate, "migrate", "BEACON_MIGRATE", true,
		"apply pending database migrations before serving", &envErrs)
	stringSetting(fs, e, &logLevel, "log-level", "BEACON_LOG_LEVEL", "info",
		"log level: debug, info, warn or error")
	stringSetting(fs, e, &logFormat, "log-format", "BEACON_LOG_FORMAT", logging.FormatJSON,
		"log format: json or text")
	intSetting(fs, e, &notifyCfg.Workers, "notification-workers", "BEACON_NOTIFICATION_WORKERS", notify.DefaultWorkers,
		"how many notifications this process delivers at a time", &envErrs)
	stringSetting(fs, e, &slackAPIURL, "slack-api-url", "BEACON_SLACK_API_URL", slack.DefaultAPIURL,
		"base URL of the Slack Web API; change it only to test against a fake Slack")
	stringSetting(fs, e, &discordAPIURL, "discord-api-url", "BEACON_DISCORD_API_URL", discord.DefaultAPIURL,
		"base URL of the Discord HTTP API; change it only to test against a fake Discord")
	secretSetting(fs, e, &srvCfg.MetricsToken, "metrics-token", "BEACON_METRICS_TOKEN",
		"bearer token a scrape of /metrics must carry; without one the metrics are open to whoever reaches the port")
	databaseSettings(fs, e, &dbCfg, &envErrs)
	configSetting(fs, e, &cfgPath)
	if err := parseFlags(fs, args, envErrs...); err != nil {
		return err
	}

	if err := checkDatabaseSettings(dbCfg); err != nil {
		return err
	}
	if _, err := url.ParseRequestURI(slackAPIURL); err != nil || !strings.HasPrefix(slackAPIURL, "http") {
		return fmt.Errorf("--slack-api-url must be an http or https URL, got %q", slackAPIURL)
	}
	if _, err := url.ParseRequestURI(discordAPIURL); err != nil || !strings.HasPrefix(discordAPIURL, "http") {
		return fmt.Errorf("--discord-api-url must be an http or https URL, got %q", discordAPIURL)
	}
	if srvCfg.ShutdownTimeout <= 0 {
		return fmt.Errorf("--shutdown-timeout must be positive, got %s", srvCfg.ShutdownTimeout)
	}
	if notifyCfg.Workers < 1 || notifyCfg.Workers > 64 {
		return fmt.Errorf("--notification-workers must be between 1 and 64, got %d", notifyCfg.Workers)
	}
	// Logs go to stderr, so stdout stays free for command output.
	logger, err := logging.New(e.stderr, logLevel, logFormat)
	if err != nil {
		return err
	}

	// The configuration is read before anything is started, so that a mistake
	// in it stops the start instead of leaving half a system running.
	cfg, err := readConfig(e, cfgPath)
	if err != nil {
		return err
	}
	if cfgPath == "" {
		logger.WarnContext(ctx, "no configuration: there are no sources and nobody is notified; set --config or BEACON_CONFIG")
	}

	info := version.Get()
	logger.InfoContext(ctx, "starting beacon",
		slog.String("version", info.Version),
		slog.String("commit", info.Commit),
		slog.String("go_version", info.GoVersion),
	)

	pool, err := postgres.Open(ctx, dbCfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	logger.InfoContext(ctx, "connected to database", slog.Int("max_conns", int(pool.Config().MaxConns)))

	if migrate {
		if err := migrateOnStart(ctx, logger, pool); err != nil {
			return err
		}
	}

	// The parts that follow the configuration start empty. The provisioner
	// fills them now, and again on every reload.
	alerts := alert.NewStore(pool)
	sessions := auth.NewStore(pool)
	signIn := auth.NewHandler(logger, sessions)
	pipeline := notify.New(pool, alerts, logger, notifyCfg)
	// Silences keep the pipeline quiet, and one that is ended early wakes
	// the groups that were waiting for its end.
	silences := silence.NewStore(pool)
	silences.OnExpire(alerts.WakeGroupsWaitingFor)
	silences.OnExpire(pipeline.WakeEscalationsWaitingFor)
	pipeline.SetSilences(silences)
	// So do maintenance windows, and one that is ended early wakes what
	// waited for its end too.
	windows := maintenance.NewStore(pool)
	windows.OnEnd(alerts.WakeGroupsWaitingOn)
	windows.OnEnd(pipeline.WakeEscalationsWaitingOn)
	pipeline.SetWindows(windows)
	// Inhibition rules follow the files; a change wakes what they held back.
	inhibitor := inhibit.New(pool)
	inhibitor.OnChange(alerts.WakeGroupsWaitingOn)
	inhibitor.OnChange(pipeline.WakeEscalationsWaitingOn)
	pipeline.SetInhibitor(inhibitor)

	schedules := schedule.NewStore(pool)
	identities := identity.NewStore(pool)
	linker := identity.NewLinker(identities, logger)
	// The escalation engine asks these two who to notify and where.
	directory := &people{schedules: schedules, identities: identities}
	pipeline.SetPeople(directory)

	registry := server.NewRegistry()
	if srvCfg.MetricsToken != "" {
		logger.InfoContext(ctx, "the metrics endpoint asks for the metrics token")
	}
	srvCfg.Authenticator = signIn
	srv := server.New(srvCfg, logger, pool, registry)
	if err := srv.Listen(); err != nil {
		return err
	}
	// The web interface is in the binary when it was built before the
	// binary was; a build without it serves the API alone.
	app, err := web.New(web.Dist(), srv.NotFound())
	if err != nil {
		return fmt.Errorf("read the embedded web interface: %w", err)
	}
	if !app.Built() {
		logger.WarnContext(ctx, "this binary was built without the web interface: the API works, and a browser is told how to build it; the release image includes it")
	}
	alerts.Observe(pipeline.Observe)
	// How alerts are handled is counted where they change. What is true of
	// the whole install is read from Postgres when the metrics are scraped.
	alertMetrics := metrics.NewAlerts()
	alerts.Observe(observeAlerts(alertMetrics))
	pipeline.OnPage(func(page notify.Page) { alertMetrics.Paged(page.UserID, page.TeamID, string(page.Severity)) })
	state := &installState{pool: pool, pipeline: pipeline, alerts: alerts, schedules: schedules, people: directory, metrics: alertMetrics}
	summaries := summary.NewStore(pool, logger, alerts, silences, pipeline)
	summaries.SetWindows(windows)
	summaries.SetInhibitor(inhibitor)
	workers := progress.NewTracker()
	prov := &provisioner{
		logger: logger, pool: pool, path: cfgPath, getenv: e.getenv, slackAPIURL: slackAPIURL, discordAPIURL: discordAPIURL,
		ingest:              ingest.New(logger, alerts, nil),
		heartbeats:          heartbeat.NewStore(pool),
		interactions:        slack.NewInteractions(logger, alerts, nil),
		discordInteractions: discord.NewInteractions(logger, alerts),
		discordCommands:     discord.NewCommands(logger),
		pipeline:            pipeline,
		deadMan:             deadman.New(logger, pool, workers),
		people:              directory,
		auth:                signIn,
		silences:            silence.NewHandler(logger, silences),
		windows:             windows,
		inhibitor:           inhibitor,
		maintenanceAPI:      maintenance.NewHandler(logger, windows),
		alertsAPI:           api.NewAlerts(logger, alerts),
		notesAPI:            api.NewNotes(logger, alerts),
		provisionedAPI:      api.NewProvisioned(logger, pool),
		searchAPI:           search.NewHandler(logger, pool, alerts, windows),
		schedules:           schedules,
		scheduleAPI:         schedule.NewHandler(logger, schedules),
		identities:          identities,
		identityAPI:         identity.NewHandler(logger, identities, linker.Integrations),
		linker:              linker,
		calendars:           calendar.NewHandler(logger, calendar.NewStore(pool), schedules),
		web:                 app,
		alertMetrics:        alertMetrics,
		state:               state,
		summaries:           summaries,
		userGroups:          usergroup.New(pool, logger, schedules, identities),
	}
	// The switch reflects every replica: each says in Postgres whether it is
	// healthy, under a name that stays the same when its process restarts.
	prov.deadMan.SetPeers(deadman.NewPeerStore(pool, replicaName(srvCfg.Addr)))
	prov.silences.SetAlerts(alerts)
	prov.alertsAPI.SetMaintenance(windows)
	prov.alertsAPI.SetInhibitions(inhibitor)
	// An alert that the next escalation step would wait for is not paging.
	prov.alertsAPI.SetQuiet(pipeline)
	prov.silences.SetAnswerer(prov.alertsAPI)
	prov.ingest.SetHeartbeats(prov.heartbeats, alerts)
	prov.registerMetrics(registry)
	prov.ingest.RegisterMetrics(registry)
	pipeline.RegisterMetrics(registry)
	prov.deadMan.RegisterMetrics(registry)
	prov.userGroups.RegisterMetrics(registry)
	// What is true of the whole install is read from Postgres when the
	// metrics are scraped, within a bound, so that a slow database costs a
	// scrape two seconds and never hangs it.
	alertMetrics.Register(registry)
	registry.MustRegister(metrics.NewStateCollector(logger, state.read))
	linker.RegisterMetrics(registry)
	prov.interactions.SetIdentities(prov)
	prov.discordInteractions.SetIdentities(prov)
	// A sign-in may have made a user: a schedule with nobody on call gets
	// its first member at once, through the same pass the worker makes, the
	// skipped members are counted again, and the user's chat accounts are
	// looked for without waiting.
	prov.auth.AfterSignIn(func(ctx context.Context) {
		_ = schedules.AdvanceAndReport(ctx, logger) // logged; the worker tries again
		prov.refreshSkipped(ctx)
		linker.Kick()
	})
	for _, route := range prov.routes() {
		srv.Handle(route)
	}
	// The provisioned rows are made to match the files before anything that
	// refers to them is served.
	if err := prov.apply(ctx, cfg); err != nil {
		return err
	}

	// SIGHUP asks for the configuration to be read again.
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	defer signal.Stop(hangup)

	// The workers that an alert depends on to reach someone report their
	// progress, which is what the dead man's switch asks about.
	var (
		deliveries  = workers.Worker("notification delivery")
		groups      = workers.Worker("group notifications")
		escalations = workers.Worker("escalation steps")
		heartbeats  = workers.Worker("missed heartbeats")
		snoozes     = workers.Worker("snooze expiry")
		handoffs    = workers.Worker("schedule handoffs")
	)
	err = serveWith(ctx, srv.Serve,
		func(ctx context.Context) { pipeline.Run(ctx, deliveries) },
		func(ctx context.Context) { pipeline.RunGroups(ctx, notify.DefaultGroupPollInterval, groups) },
		func(ctx context.Context) {
			pipeline.RunEscalations(ctx, notify.DefaultEscalationPollInterval, escalations)
		},
		func(ctx context.Context) { prov.ingest.RunHeartbeats(ctx, heartbeat.DefaultPollInterval, heartbeats) },
		func(ctx context.Context) { alerts.RunSnoozeExpiry(ctx, logger, snoozeExpiryInterval, snoozes) },
		func(ctx context.Context) { schedules.Run(ctx, logger, scheduleInterval, handoffs) },
		// Nobody is paged by a summary, so its loop does not report progress.
		func(ctx context.Context) { summaries.Run(ctx, summary.DefaultPollInterval) },
		func(ctx context.Context) { prov.userGroups.Run(ctx, usergroup.DefaultPollInterval) },
		func(ctx context.Context) { prov.deadMan.Run(ctx) },
		func(ctx context.Context) { linker.Run(ctx, identity.DefaultInterval) },
		func(ctx context.Context) { prov.discordCommands.Run(ctx, discord.DefaultCommandInterval) },
		func(ctx context.Context) { sessions.RunCleanup(ctx, logger, sessionCleanupInterval) },
		func(ctx context.Context) {
			for {
				select {
				case <-ctx.Done():
					return
				case <-hangup:
					// The outcome is logged and counted by reload.
					_ = prov.reload(ctx, "signal")
				}
			}
		},
	)
	if err != nil {
		return err
	}
	logger.Info("beacon stopped")
	return nil
}

// serveWith runs the background work beside serve and returns the error of
// serve once everything has stopped. The work stops with the server, also
// when the server fails by itself: otherwise the process would stay, take
// no alerts, and go on telling the dead man's switch that all is well.
func serveWith(ctx context.Context, serve func(context.Context) error, work ...func(context.Context)) error {
	ctx, cancel := context.WithCancel(ctx)
	var background sync.WaitGroup
	for _, w := range work {
		background.Go(func() { w(ctx) })
	}
	err := serve(ctx)
	cancel()
	background.Wait()
	return err
}

// migrateOnStart applies pending migrations. It is safe when several replicas
// start together: the migrator serialises them with an advisory lock.
func migrateOnStart(ctx context.Context, logger *slog.Logger, pool *pgxpool.Pool) error {
	migrator, err := postgres.NewMigrator(pool, postgres.Migrations())
	if err != nil {
		return err
	}
	defer migrator.Close() //nolint:errcheck // the pool outlives the migrator and is closed by the caller

	start := time.Now()
	applied, err := migrator.Migrate(ctx)
	for _, m := range applied {
		logger.InfoContext(ctx, "applied migration", slog.String("migration", m.Name))
	}
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "database schema is up to date",
		slog.Int("applied", len(applied)),
		slog.Duration("duration", time.Since(start)),
	)
	return nil
}

// replicaName names this process among the replicas: its host and the
// address it listens on, which say where to look, and a random part, because
// replicas can share both (Compose's hostname with several replicas).
func replicaName(addr string) string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return host + " " + addr + " " + rand.Text()[:8]
}
