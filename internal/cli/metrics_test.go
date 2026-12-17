package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil/promlint"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/thanoslabs/beacon/internal/metrics"
	"github.com/thanoslabs/beacon/internal/metrics/metricstest"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/slack/slacktest"
)

// scrapeMetrics reads /metrics of a running server as Prometheus would.
func scrapeMetrics(t *testing.T, srv *serving, token string) (status int, body string, families map[string]*dto.MetricFamily) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.baseURL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // test cleanup
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, string(raw), nil
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err = parser.TextToMetricFamilies(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("the metrics are not in the text format: %v", err)
	}
	return resp.StatusCode, string(raw), families
}

// TestMetricsMatchTheCatalogue scrapes the real server after it has taken
// alerts, notified and answered the API, and holds what it exposes to the
// catalogue: every Beacon metric is described there with exactly the labels
// it has, every metric of the catalogue is exposed, the output passes the
// linter of the Prometheus client library, and nothing that an alert or a
// stranger brought, and nothing about a person, is in it.
//
// With the tests of internal/metrics, which hold the catalogue to the
// allow-list of labels and the source tree to the catalogue, this is what
// keeps a label with unbounded values from reaching /metrics.
func TestMetricsMatchTheCatalogue(t *testing.T) {
	const (
		sourceToken = "source-token-marker-7c2e41d0"
		botToken    = "xoxb-bot-token-marker-55d1"
	)
	fake := slacktest.New(t, botToken)
	dbURL := postgrestest.NewURL(t)
	deadMan := httptest.NewServer(http.NotFoundHandler())
	defer deadMan.Close()
	srv := startServe(t, map[string]string{
		"BEACON_DEAD_MANS_SWITCH_URL": deadMan.URL + "/switch-marker-2f6c",
		"BEACON_DATABASE_URL":         dbURL, "BEACON_CONFIG": writeConfig(t, openAPIConfig+"dead_mans_switch: {url: {env: BEACON_DEAD_MANS_SWITCH_URL}, interval: 10s}\n"), "BEACON_SOURCE_TOKEN": sourceToken,
		"BEACON_SLACK_BOT_TOKEN": botToken, "BEACON_SLACK_SIGNING_SECRET": "signing-secret-marker-e07b", "BEACON_SLACK_API_URL": fake.URL,
		"BEACON_HOOK_SIGNING_SECRET": "hook-signing-secret-marker-4d1a", "BEACON_BOOTSTRAP_ADMIN_PASSWORD_HASH": "$2a$10$2b2cU8CPhOTaGrs1HRQuAueS7JTT5ZHsHSzYiFPm1leZck7Mc8T4W",
	})
	post := func(source, token, body string) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.baseURL+"/api/v1/ingest/"+source, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close() //nolint:errcheck,gosec // test cleanup
		return resp.StatusCode
	}
	// Ada has signed in before, and Slack knows her. She is the first of the
	// rotation who is a user, so the schedule's worker puts her on call.
	pool, err := pgxpool.New(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var ada string
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, display_name, oidc_issuer, oidc_subject) VALUES ('ada@example.com', 'Ada Lovelace', 'https://idp.example.com', 'ada') RETURNING id::text`).Scan(&ada); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO user_identities (user_id, integration_id, provider, external_id, origin, created_at)
		SELECT $1, id, 'slack', 'U0ADA', 'email', now() FROM integrations WHERE name = 'slack'`, ada); err != nil {
		t.Fatal(err)
	}
	onCall := `beacon_schedule_on_call{schedule="primary",user="` + ada + `"}`
	pages := func(team, severity string) string {
		return `beacon_pages_total{severity="` + severity + `",team="` + team + `",user="` + ada + `"}`
	}
	waitFor(t, "Ada to be on call", func() bool {
		_, _, families := scrapeMetrics(t, srv, "")
		values := metricstest.FromFamilies(slices.Collect(mapValues(families)))
		return values[onCall] == 1
	})
	// What must never show up in a label: all of it is sent or asked for
	// below.
	unbounded := []string{"QueueTooDeep", "db-host-7", "checkout-from-a-label", "a1b2c3d4fingerprint", "invented-source", "ada@example.com", "Ada Lovelace", "C0ALERTS", "no-such-page", "switch-marker-2f6c"}
	if code := post("default", sourceToken, `{"fingerprint": "a1b2c3d4fingerprint", "labels": {"alertname": "QueueTooDeep", "host": "db-host-7", "service": "checkout-from-a-label", "severity": "critical"}}`); code != http.StatusCreated {
		t.Fatalf("fire = %d", code)
	}
	if code := post("default", sourceToken, `{"labels": {"alertname": "QueueTooDeep", "team": "dba", "severity": "page"}}`); code != http.StatusCreated {
		t.Fatalf("fire = %d", code)
	}
	post("invented-source", sourceToken, `{"labels": {"alertname": "QueueTooDeep"}}`)
	post("default", sourceToken, `{"labels": {}}`)
	for _, path := range []string{"/healthz", "/readyz", "/api/v1/alerts", "/api/v1/alerts/no-such-page", "/no-such-page", "/api/v1/openapi.json"} {
		resp, err := http.Get(srv.baseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close() //nolint:errcheck,gosec // test cleanup
	}
	waitFor(t, "the groups to be posted to Slack", func() bool { return len(fake.Messages()) >= 2 })

	// Every metric of the catalogue is exposed. Some follow background
	// work, so the scrape is repeated until they are all there.
	var (
		body     string
		families map[string]*dto.MetricFamily
	)
	missing := func() []string {
		var out []string
		for _, d := range metrics.Catalog() {
			if families[d.Name] == nil {
				out = append(out, d.Name)
			}
		}
		return out
	}
	waitFor(t, "a scrape with every metric of the catalogue, both deliveries made and none waiting", func() bool {
		var status int
		if status, body, families = scrapeMetrics(t, srv, ""); status != http.StatusOK {
			t.Fatalf("GET /metrics = %d", status)
		}
		values := metricstest.FromFamilies(slices.Collect(mapValues(families)))
		// The queue is read from Postgres at most once in five seconds, so
		// a scrape may still show a delivery that has been made since.
		return len(missing()) == 0 && values[`beacon_notification_attempts_total{integration="slack",outcome="success",type="slack"}`] >= 2 &&
			values[`beacon_notifications_pending{integration="slack"}`] == 0 &&
			values[`beacon_alerts_open{severity="critical",state="firing",team="platform"}`] == 1
	})
	if t.Failed() {
		t.Fatalf("missing from the scrape: %v", missing())
	}

	for name, family := range families {
		if !strings.HasPrefix(name, "beacon_") {
			continue
		}
		d, ok := metrics.Lookup(name)
		if !ok {
			t.Errorf("%s is exposed and is not in the catalogue of internal/metrics", name)
			continue
		}
		if got := strings.ToLower(family.GetType().String()); got != string(d.Type) {
			t.Errorf("%s is a %s, and a %s in the catalogue", name, got, d.Type)
		}
		want := slices.Sorted(slices.Values(slices.Concat(d.Labels, d.ConstLabels)))
		for _, m := range family.GetMetric() {
			var got []string
			for _, l := range m.GetLabel() {
				got = append(got, l.GetName())
				if l.GetValue() == "" {
					t.Errorf("%s has an empty %s", metricstest.Series(name, m), l.GetName())
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s has the labels %v, and %v in the catalogue", metricstest.Series(name, m), got, want)
			}
		}
	}

	problems, err := promlint.New(strings.NewReader(body)).Lint()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if strings.HasPrefix(p.Metric, "beacon_") {
			t.Errorf("promlint: %s: %s", p.Metric, p.Text)
		}
	}

	// Nothing unbounded, no credential, and of a person the identifier of
	// their row alone.
	for _, leak := range slices.Concat(unbounded, []string{sourceToken, botToken, "bootstrap-admin", "U0"}) {
		if strings.Contains(body, leak) {
			t.Errorf("/metrics contains %q", leak)
		}
	}
	identifier := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[^" ]+@[^" ]+\.[a-z]+`)
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "beacon_") && identifier.MatchString(strings.ReplaceAll(line, `user="`+ada+`"`, "")) {
			t.Errorf("a series holds an identifier or an address: %s", line)
		}
	}

	// What happened is what was counted.
	values := metricstest.FromFamilies(slices.Collect(mapValues(families)))
	metricstest.Expect(t, values, map[string]float64{
		`beacon_ingest_requests_total{result="accepted",source="default"}`: 2,
		`beacon_ingest_requests_total{result="invalid",source="default"}`:  1,
		`beacon_ingest_alerts_total{result="created",source="default"}`:    2,
		`beacon_ingest_unauthorized_requests_total`:                        1,
		// The first alert took the default route, to the team platform, and
		// brought a service of its own; the second matched the rule that
		// names the service postgres and no team, with a severity
		// the source does not map, which is a warning.
		`beacon_alerts_opened_total{service="other",severity="critical",team="platform"}`:     1,
		`beacon_alerts_opened_total{service="postgres",severity="warning",team="none"}`:       1,
		`beacon_alerts_open{severity="critical",state="firing",team="platform"}`:              1,
		`beacon_alerts_open{severity="warning",state="firing",team="none"}`:                   1,
		`beacon_alerts_open{severity="warning",state="acknowledged",team="platform"}`:         0,
		`beacon_alert_time_to_acknowledge_seconds_count{severity="critical",team="platform"}`: 0,
		`beacon_escalation_steps_total{policy="default",result="notified",step="1"}`:          2,
		`beacon_escalations_exhausted_total{policy="default"}`:                                0,
		`beacon_schedule_covered{schedule="primary"}`:                                         1,
		onCall: 1,
		// The policy names Ada three times over, as the person on call and
		// by name, which is one page for each of the two groups.
		pages("platform", "critical"):                             1,
		pages("none", "warning"):                                  1,
		pages("platform", "info"):                                 0,
		`beacon_routing_unmatched_alerts_total{source="default"}`: 1,
		`beacon_http_requests_total{code="201",method="POST",route="/api/v1/ingest/{source}"}`: 2,
		`beacon_http_requests_total{code="401",method="GET",route="/api/v1/alerts/{id}"}`:      1,
		`beacon_http_requests_total{code="200",method="GET",route="/healthz"}`:                 1,
		`beacon_state_metrics_up`:                           1,
		`beacon_notifications_pending{integration="slack"}`: 0,
		`beacon_config_last_reload_successful`:              1,
	})
	if _, ok := values[`beacon_notifications_pending{integration="tickets"}`]; !ok {
		t.Error("the queue of an integration of the configuration is not exposed")
	}
}

func mapValues[K comparable, V any](m map[K]V) func(func(V) bool) {
	return func(yield func(V) bool) {
		for _, v := range m {
			if !yield(v) {
				return
			}
		}
	}
}

// TestServeProtectsMetricsWithAToken: with BEACON_METRICS_TOKEN set, the
// real server refuses a scrape without it, and never logs it.
func TestServeProtectsMetricsWithAToken(t *testing.T) {
	token := secretSettings["BEACON_METRICS_TOKEN"]
	srv := startServe(t, map[string]string{"BEACON_DATABASE_URL": postgrestest.NewURL(t), "BEACON_METRICS_TOKEN": token})
	if status, body, _ := scrapeMetrics(t, srv, ""); status != http.StatusUnauthorized || strings.Contains(body, "beacon_") {
		t.Errorf("a scrape without the token = %d %s", status, body)
	}
	if status, _, _ := scrapeMetrics(t, srv, "not-the-token"); status != http.StatusUnauthorized {
		t.Errorf("a scrape with a wrong token = %d", status)
	}
	if status, body, _ := scrapeMetrics(t, srv, token); status != http.StatusOK || !strings.Contains(body, "beacon_build_info") {
		t.Errorf("a scrape with the token = %d", status)
	}
	resp, err := http.Get(srv.baseURL + "/readyz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("GET /readyz = %v, %v; the probes stay open", resp, err)
	}
	if resp != nil {
		resp.Body.Close() //nolint:errcheck,gosec // test cleanup
	}
	if !strings.Contains(srv.logs.String(), `"msg":"the metrics endpoint asks for the metrics token"`) {
		t.Errorf("the logs do not say that the metrics are protected:\n%s", srv.logs.String())
	}
	assertNoSecrets(t, "the logs", srv.logs.String(), "metrics-token-marker-8b1d")
}

// TestPagesStartAtZero has an alert of one team page people of another, and
// an alert of no team: the team of a page is that of the alert group. Each
// series must have its zero before the first page, or increase() would not
// see that page.
func TestPagesStartAtZero(t *testing.T) {
	const cfg = `sources: [{name: default, type: webhook, token: {env: BEACON_SOURCE_TOKEN}}]
integrations: [{name: slack, type: slack, slack: {bot_token: {env: BEACON_SLACK_BOT_TOKEN}, signing_secret: {env: BEACON_SLACK_SIGNING_SECRET}}}]
teams: [{name: platform}, {name: shop, members: [grace@example.com]}, {name: search}]
schedules:
  - {name: primary, team: platform, time_zone: UTC, rotation: {members: [ada@example.com], shift_length: 1d, handoff: {time: "09:00"}}}
escalation_policies:
  - name: default
    steps: [{notify: [{schedule: primary}, {team: shop}, {user: Ken@Example.com}], timeout: 1h}]
routing:
  group_wait: 0s
  default: {escalation_policy: default}
  rules: [{name: search, match: {team: search}, team: search, escalation_policy: default}]
`
	fake := slacktest.New(t, "xoxb-test")
	dbURL := postgrestest.NewURL(t)
	srv := startServe(t, map[string]string{
		"BEACON_DATABASE_URL": dbURL, "BEACON_CONFIG": writeConfig(t, cfg), "BEACON_SOURCE_TOKEN": "source-token-marker-7c2e41d0", "BEACON_SLACK_API_URL": fake.URL,
		"BEACON_SLACK_BOT_TOKEN": "xoxb-test", "BEACON_SLACK_SIGNING_SECRET": "signing-secret",
	})
	pool, err := pgxpool.New(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	users := map[string]string{}
	for _, name := range []string{"ada", "grace", "ken", "linus"} {
		var id string
		if err := pool.QueryRow(t.Context(), `INSERT INTO users (email, oidc_issuer, oidc_subject) VALUES ($1 || '@example.com', 'https://idp.example.com', $1) RETURNING id::text`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		users[name] = id
	}
	for _, statement := range []string{
		`INSERT INTO user_identities (user_id, integration_id, provider, external_id, origin, created_at)
			SELECT u.id, i.id, 'slack', 'U0' || upper(u.oidc_subject), 'email', now() FROM users u, integrations i`,
		`INSERT INTO team_members (team_id, user_id, origin) SELECT t.id, u.id, 'config' FROM teams t, users u WHERE t.name = 'shop' AND u.email = 'grace@example.com'`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	series := func(name, team, severity string) string {
		return `beacon_pages_total{severity="` + severity + `",team="` + team + `",user="` + users[name] + `"}`
	}
	scrape := func() map[string]float64 {
		_, _, families := scrapeMetrics(t, srv, "")
		return metricstest.FromFamilies(slices.Collect(mapValues(families)))
	}
	var before map[string]float64
	waitFor(t, "Ada to have her zeros", func() bool {
		before = scrape()
		_, found := before[series("ada", "none", "critical")]
		return found
	})
	for _, name := range []string{"ada", "grace", "ken"} {
		for _, team := range []string{"platform", "shop", "search", "none"} {
			for _, severity := range metrics.Severities {
				if value, found := before[series(name, team, severity)]; !found || value != 0 {
					t.Errorf("before any page, %s is %v, %v; want 0", series(name, team, severity), value, found)
				}
			}
		}
	}
	// No policy can page Linus.
	if _, found := before[series("linus", "none", "critical")]; found {
		t.Error("somebody whom nothing can page has series")
	}

	for _, labels := range []string{`{"alertname": "A", "team": "search", "severity": "warning"}`, `{"alertname": "B", "severity": "critical"}`} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.baseURL+"/api/v1/ingest/default", strings.NewReader(`{"labels": `+labels+`}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer source-token-marker-7c2e41d0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close() //nolint:errcheck,gosec // test cleanup
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("fire %s = %d", labels, resp.StatusCode)
		}
	}
	waitFor(t, "everyone to be paged for both", func() bool {
		values := scrape()
		for _, name := range []string{"ada", "grace", "ken"} {
			if values[series(name, "search", "warning")] != 1 || values[series(name, "none", "critical")] != 1 {
				return false
			}
		}
		return true
	})
}
