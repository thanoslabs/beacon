package inhibit_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/inhibit"
	"github.com/thanoslabs/beacon/internal/postgres/postgrestest"
	"github.com/thanoslabs/beacon/internal/provision"
	"github.com/thanoslabs/beacon/internal/provision/provisiontest"
)

type fixture struct {
	t         *testing.T
	pool      *pgxpool.Pool
	alerts    *alert.Store
	inhibitor *inhibit.Inhibitor
	sourceID  string
	policyID  string
}

func newFixture(t *testing.T, rules ...config.InhibitionRule) *fixture {
	t.Helper()
	pool := postgrestest.NewMigrated(t)
	f := &fixture{t: t, pool: pool, alerts: alert.NewStore(pool), inhibitor: inhibit.New(pool)}
	f.sourceID = provisiontest.Row(t, pool, provision.Sources, "test")
	f.policyID = provisiontest.Row(t, pool, provision.EscalationPolicies, "default")
	compiled, err := inhibit.Rules(rules)
	if err != nil {
		t.Fatal(err)
	}
	f.inhibitor.SetRules(compiled)
	return f
}

func (f *fixture) fire(fingerprint string, labels map[string]string) alert.Alert {
	f.t.Helper()
	a, _, err := f.alerts.Fire(context.Background(), alert.Firing{
		SourceID: f.sourceID, Fingerprint: fingerprint, Severity: alert.SeverityWarning, Labels: labels,
		Group: alert.Grouping{Key: fingerprint, EscalationPolicyID: f.policyID},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

// inhibitedBy returns the fingerprint of what inhibits each alert, or "".
func (f *fixture) inhibitedBy(alerts ...alert.Alert) []string {
	f.t.Helper()
	found, err := f.inhibitor.Inhibited(context.Background(), f.pool, alerts)
	if err != nil {
		f.t.Fatal(err)
	}
	out := make([]string, len(alerts))
	for i, a := range alerts {
		if in, ok := found[a.ID]; ok {
			out[i] = in.Rule + ":" + in.Source.Fingerprint
		}
	}
	return out
}

var clusterDown = config.InhibitionRule{
	Name:   "cluster-down",
	Source: config.LabelMatchers{Match: map[string]string{"alertname": "ClusterDown"}},
	Target: config.LabelMatchers{MatchRE: map[string]string{"severity": "warning|critical"}},
	Equal:  []string{"cluster"},
}

func TestEqualLabels(t *testing.T) {
	f := newFixture(t, clusterDown)
	f.fire("down-a", map[string]string{"alertname": "ClusterDown", "cluster": "a"})
	sameCluster := f.fire("disk-a", map[string]string{"alertname": "DiskFull", "cluster": "a", "severity": "warning"})
	otherCluster := f.fire("disk-b", map[string]string{"alertname": "DiskFull", "cluster": "b", "severity": "warning"})
	noCluster := f.fire("disk", map[string]string{"alertname": "DiskFull", "severity": "warning"})
	notTarget := f.fire("info-a", map[string]string{"alertname": "Info", "cluster": "a", "severity": "info"})
	got := f.inhibitedBy(sameCluster, otherCluster, noCluster, notTarget)
	want := []string{"cluster-down:down-a", "", "", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("alert %d: inhibited by %q, want %q", i, got[i], want[i])
		}
	}

	// A label that both lack counts as equal.
	f.fire("down", map[string]string{"alertname": "ClusterDown"})
	if got := f.inhibitedBy(noCluster); got[0] != "cluster-down:down" {
		t.Errorf("without the label: inhibited by %q", got[0])
	}
}

// TestTwoSided: an alert never inhibits itself, and two alerts that each
// match both sides do not hold each other back; a source that matches only
// the source side still holds such an alert back.
func TestTwoSided(t *testing.T) {
	f := newFixture(t, config.InhibitionRule{
		Name:   "critical-over-warning",
		Source: config.LabelMatchers{MatchRE: map[string]string{"severity": "critical"}},
		Target: config.LabelMatchers{MatchRE: map[string]string{"severity": "warning|critical"}},
		Equal:  []string{"host"},
	})
	one := f.fire("one", map[string]string{"alertname": "A", "host": "db1", "severity": "critical"})
	two := f.fire("two", map[string]string{"alertname": "B", "host": "db1", "severity": "critical"})
	if got := f.inhibitedBy(one, two); got[0] != "" || got[1] != "" {
		t.Errorf("alerts that match both sides = %q, want neither inhibited", got)
	}
	warning := f.fire("warn", map[string]string{"alertname": "C", "host": "db1", "severity": "warning"})
	if got := f.inhibitedBy(warning); got[0] != "critical-over-warning:one" {
		t.Errorf("a warning = %q, want it held back by the oldest critical", got)
	}
}

func TestResolvedSourceDoesNotInhibit(t *testing.T) {
	f := newFixture(t, clusterDown)
	f.fire("down-a", map[string]string{"alertname": "ClusterDown", "cluster": "a"})
	disk := f.fire("disk-a", map[string]string{"alertname": "DiskFull", "cluster": "a", "severity": "warning"})
	if _, _, err := f.alerts.ResolveFromSource(context.Background(), f.sourceID, "down-a", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got := f.inhibitedBy(disk); got[0] != "" {
		t.Errorf("inhibited by %q after the source resolved", got[0])
	}
	// A resolved target is never inhibited either.
	f.fire("down-a2", map[string]string{"alertname": "ClusterDown", "cluster": "a"})
	disk.Status = alert.StatusResolved
	if got := f.inhibitedBy(disk); got[0] != "" {
		t.Errorf("a resolved alert is inhibited by %q", got[0])
	}
}

func TestFindForTheAPI(t *testing.T) {
	f := newFixture(t, clusterDown)
	down := f.fire("down-a", map[string]string{"alertname": "ClusterDown", "cluster": "a"})
	disk := f.fire("disk-a", map[string]string{"alertname": "DiskFull", "cluster": "a", "severity": "warning"})
	refs, err := f.inhibitor.Find(context.Background(), []alert.Alert{disk, down})
	if err != nil || len(refs) != 2 || refs[1] != nil || refs[0] == nil {
		t.Fatalf("Find = %v, %v", refs, err)
	}
	if refs[0].AlertID != down.ID || refs[0].Rule != "cluster-down" || refs[0].Alertname == nil || *refs[0].Alertname != "ClusterDown" {
		t.Errorf("ref = %+v", refs[0])
	}
}

// rule is an inhibition rule from the alerts named source to those named
// target, with the same dc.
func rule(source, target string) config.InhibitionRule {
	return config.InhibitionRule{
		Name:   source + "-hides-" + target,
		Source: config.LabelMatchers{Match: map[string]string{"alertname": source}},
		Target: config.LabelMatchers{Match: map[string]string{"alertname": target}},
		Equal:  []string{"dc"},
	}
}

func TestRulesThatPointAtEachOtherHoldNothingBack(t *testing.T) {
	f := newFixture(t, rule("NetDown", "DBDown"), rule("DBDown", "NetDown"))
	net := f.fire("net", map[string]string{"alertname": "NetDown", "dc": "x"})
	db := f.fire("db", map[string]string{"alertname": "DBDown", "dc": "x"})
	if got := f.inhibitedBy(net, db); got[0] != "" || got[1] != "" {
		t.Errorf("inhibited by %q; want neither to hold the other back", got)
	}
}

func TestACircleOfThreeHoldsNothingBack(t *testing.T) {
	f := newFixture(t, rule("A", "B"), rule("B", "C"), rule("C", "A"))
	a := f.fire("a", map[string]string{"alertname": "A", "dc": "x"})
	b := f.fire("b", map[string]string{"alertname": "B", "dc": "x"})
	c := f.fire("c", map[string]string{"alertname": "C", "dc": "x"})
	if got := f.inhibitedBy(a, b, c); got[0] != "" || got[1] != "" || got[2] != "" {
		t.Errorf("inhibited by %q; want nobody in the circle held back", got)
	}

	// Outside the circle, its members still hold back what they cause.
	d := f.fire("d", map[string]string{"alertname": "B", "dc": "y"})
	if got := f.inhibitedBy(d); got[0] != "" {
		t.Errorf("B in another dc inhibited by %q; want nothing", got)
	}
	f.fire("a-y", map[string]string{"alertname": "A", "dc": "y"})
	if got := f.inhibitedBy(d); got[0] != "A-hides-B:a-y" {
		t.Errorf("B in dc y inhibited by %q; want A of dc y, which nothing holds back", got)
	}
}

func TestAChainIsNotACircle(t *testing.T) {
	f := newFixture(t, rule("A", "B"), rule("B", "C"))
	a := f.fire("a", map[string]string{"alertname": "A", "dc": "x"})
	b := f.fire("b", map[string]string{"alertname": "B", "dc": "x"})
	c := f.fire("c", map[string]string{"alertname": "C", "dc": "x"})
	got := f.inhibitedBy(a, b, c)
	if got[0] != "" || got[1] != "A-hides-B:a" || got[2] != "B-hides-C:b" {
		t.Errorf("inhibited by %q; want B held back by A, and C by B", got)
	}
}

// TestCirclesAreFoundOncePerCall is the probe of a storm: two rules that
// point at each other and 400 alerts on each side, a pair in each data
// centre. Nobody is held back, and the work grows with the alerts, not
// with their square: the circles are found once for the whole call, and an
// alert is compared only with the alerts of its own data centre.
func TestCirclesAreFoundOncePerCall(t *testing.T) {
	f := newFixture(t, rule("NetDown", "DBDown"), rule("DBDown", "NetDown"))
	const pairs = 400
	var targets []alert.Alert
	for i := range pairs {
		dc := fmt.Sprintf("dc%d", i)
		f.fire("net-"+dc, map[string]string{"alertname": "NetDown", "dc": dc})
		targets = append(targets, f.fire("db-"+dc, map[string]string{"alertname": "DBDown", "dc": dc}))
	}
	for i, by := range f.inhibitedBy(targets...) {
		if by != "" {
			t.Fatalf("alert %d inhibited by %q; want nobody held back in a circle", i, by)
		}
	}
	if steps := f.inhibitor.Steps(); steps > 10*pairs {
		t.Errorf("%d pairs of alerts compared for %d alerts, want at most %d", steps, pairs, 10*pairs)
	}

	// In one data centre every alert links to every alert of the other
	// side. Following that many links is bounded, and then they page.
	g := newFixture(t, rule("NetDown", "DBDown"), rule("DBDown", "NetDown"))
	targets = nil
	for i := range pairs {
		g.fire(fmt.Sprintf("net-%d", i), map[string]string{"alertname": "NetDown", "dc": "x"})
		targets = append(targets, g.fire(fmt.Sprintf("db-%d", i), map[string]string{"alertname": "DBDown", "dc": "x"}))
	}
	for i, by := range g.inhibitedBy(targets...) {
		if by != "" {
			t.Fatalf("alert %d inhibited by %q; want it to page", i, by)
		}
	}
	if steps := g.inhibitor.Steps(); steps > 2*inhibit.MaxLinks {
		t.Errorf("%d pairs of alerts compared, want at most %d", steps, 2*inhibit.MaxLinks)
	}

	// The shape the docs recommend: a critical alert holds back the
	// critical and warning alerts of its cluster, and ClusterDown holds
	// back both. Two criticals do not hold each other back, so those pairs
	// are never compared, and a storm in one cluster stays far from the
	// bound: ClusterDown holds back every critical, and the criticals every
	// warning.
	h := newFixture(t, config.InhibitionRule{
		Name:   "critical-first",
		Source: config.LabelMatchers{Match: map[string]string{"severity": "critical"}},
		Target: config.LabelMatchers{MatchRE: map[string]string{"severity": "critical|warning"}},
		Equal:  []string{"cluster"},
	}, clusterDown)
	h.fire("down", map[string]string{"alertname": "ClusterDown", "cluster": "a"})
	var criticals, warnings []alert.Alert
	for i := range pairs {
		criticals = append(criticals, h.fire(fmt.Sprintf("crit-%d", i), map[string]string{"alertname": fmt.Sprintf("Crit%d", i), "cluster": "a", "severity": "critical"}))
		warnings = append(warnings, h.fire(fmt.Sprintf("warn-%d", i), map[string]string{"alertname": fmt.Sprintf("Warn%d", i), "cluster": "a", "severity": "warning"}))
	}
	for i, by := range h.inhibitedBy(criticals...) {
		if by != "cluster-down:down" {
			t.Fatalf("critical %d inhibited by %q; want ClusterDown", i, by)
		}
	}
	if steps := h.inhibitor.Steps(); steps > 10*pairs {
		t.Errorf("%d pairs of alerts compared for %d criticals, want at most %d", steps, pairs, 10*pairs)
	}
	for i, by := range h.inhibitedBy(warnings...) {
		if by != "critical-first:crit-0" {
			t.Fatalf("warning %d inhibited by %q; want the oldest critical", i, by)
		}
	}
	if steps := h.inhibitor.Steps(); steps > 10*pairs {
		t.Errorf("%d pairs of alerts compared for %d warnings, want at most %d", steps, pairs, 10*pairs)
	}
}
