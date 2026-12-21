// Package inhibit holds back the narrower alerts that a broad one causes, as
// the inhibition rules of the configuration say. docs/inhibition.md
// describes the rules.
//
// Nothing is stored: whether an alert is inhibited is asked of the open
// alerts at the moment a notification or an escalation step is decided, as
// for silences and maintenance windows.
package inhibit

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thanoslabs/beacon/internal/alert"
	"github.com/thanoslabs/beacon/internal/api"
	"github.com/thanoslabs/beacon/internal/config"
	"github.com/thanoslabs/beacon/internal/postgres"
	"github.com/thanoslabs/beacon/internal/silence"
)

// KeyPrefix begins what a group or an escalation that an inhibition holds
// back waits for: the prefix and the identifier of the source alert.
const KeyPrefix = "inhibition:"

// Key is what waits on the source alert with this identifier remember.
func Key(sourceID string) string { return KeyPrefix + sourceID }

// Rule is an inhibition rule of the configuration, ready for matching.
type Rule struct {
	Name   string
	Source []silence.Matcher
	Target []silence.Matcher
	Equal  []string
	// contains holds the exact values of Source, which narrow the search for
	// a source in Postgres.
	contains map[string]string
}

// Rules prepares the rules of the configuration, which config.Read has
// validated.
func Rules(rules []config.InhibitionRule) ([]Rule, error) {
	out := make([]Rule, 0, len(rules))
	for _, cr := range rules {
		source, err := matchers(cr.Source)
		if err != nil {
			return nil, fmt.Errorf("inhibition rule %s: source: %w", cr.Name, err)
		}
		target, err := matchers(cr.Target)
		if err != nil {
			return nil, fmt.Errorf("inhibition rule %s: target: %w", cr.Name, err)
		}
		r := Rule{Name: cr.Name, Source: source, Target: target, Equal: slices.Clone(cr.Equal), contains: map[string]string{}}
		for name, value := range cr.Source.Match {
			// A label that an alert lacks counts as empty, and JSON
			// containment cannot ask for that.
			if value != "" {
				r.contains[name] = value
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func matchers(m config.LabelMatchers) ([]silence.Matcher, error) {
	var out []silence.Matcher
	for _, name := range sortedKeys(m.Match) {
		out = append(out, silence.Matcher{Label: name, Operator: silence.Equal, Value: m.Match[name]})
	}
	for _, name := range sortedKeys(m.MatchRE) {
		out = append(out, silence.Matcher{Label: name, Operator: silence.Matches, Value: m.MatchRE[name]})
	}
	return silence.Compile(out)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Inhibition says what holds an alert back: the rule and the open alert
// that matched its source.
type Inhibition struct {
	Rule   string
	Source alert.Alert
}

// Key is what a group or an escalation that this inhibition holds back
// waits for.
func (i Inhibition) Key() string { return Key(i.Source.ID) }

// Inhibitor finds the inhibitions of alerts under the rules of the active
// configuration. It is safe for concurrent use.
type Inhibitor struct {
	rules atomic.Pointer[[]Rule]
	// db is how the open alerts are read when the caller gives no reader,
	// for the API's marks, and how Wake writes.
	db *pgxpool.Pool
	// onChange is called by Wake with KeyPrefix.
	onChange []func(ctx context.Context, q postgres.Execer, prefix string) error
}

// New returns an inhibitor without rules.
func New(db *pgxpool.Pool) *Inhibitor {
	i := &Inhibitor{db: db}
	i.rules.Store(&[]Rule{})
	return i
}

// SetRules replaces the rules. The provisioner calls it at start and on
// every reload, and then Wake.
func (i *Inhibitor) SetRules(rules []Rule) { i.rules.Store(&rules) }

// OnChange registers fn to be called by Wake, with KeyPrefix, so that what
// waits for an inhibition looks again. Call it before the inhibitor is used.
func (i *Inhibitor) OnChange(fn func(ctx context.Context, q postgres.Execer, prefix string) error) {
	i.onChange = append(i.onChange, fn)
}

// Wake makes everything that an inhibition holds back look again at once,
// as it must when the rules change: a rule that is gone or changed may no
// longer hold it back.
func (i *Inhibitor) Wake(ctx context.Context) error {
	return postgres.InTx(ctx, i.db, func(ctx context.Context, tx pgx.Tx) error {
		for _, fn := range i.onChange {
			if err := fn(ctx, tx, KeyPrefix); err != nil {
				return err
			}
		}
		return nil
	})
}

// Rules returns the rules in force.
func (i *Inhibitor) Rules() []Rule { return *i.rules.Load() }

// HasRules reports whether any rule is in force.
func (i *Inhibitor) HasRules() bool { return len(i.Rules()) > 0 }

// Inhibited returns, for each of alerts that is open and inhibited, what
// inhibits it, read through q.
//
//   - An alert never inhibits itself.
//   - Two alerts that each match both sides of a rule do not hold each other
//     back: for an alert that matches the source of a rule as well as its
//     target, only a source that does not match the target counts, as in
//     Alertmanager.
//   - Alerts never hold each other back in a circle, whatever the rules: a
//     source that the alert itself holds back, directly or through other
//     open alerts, does not count. Rules that point at each other would
//     otherwise keep every alert of the circle quiet for as long as they
//     are open, and nobody would hear of any of them.
//
// The sources of each rule are read once per call, so a group or a page of
// alerts costs one query per rule whose target one of them matches.
func (i *Inhibitor) Inhibited(ctx context.Context, q alert.Reader, alerts []alert.Alert) (map[string]Inhibition, error) {
	rules := i.Rules()
	if len(rules) == 0 || len(alerts) == 0 {
		return nil, nil
	}
	g := graph{rules: rules, sources: make([][]alert.Alert, len(rules))}
	// The sources of a rule are read when an alert matches its target, and
	// the rules that a source can in turn be the target of are read when
	// a path is followed through it.
	loaded := make([]bool, len(rules))
	load := func(k int) error {
		if loaded[k] {
			return nil
		}
		loaded[k] = true
		r := rules[k]
		found, err := alert.Open(ctx, q, r.contains, func(s alert.Alert) bool { return silence.MatchAll(r.Source, s.Labels) })
		g.sources[k] = found
		return err
	}
	out := map[string]Inhibition{}
	for _, a := range alerts {
		if a.Status == alert.StatusResolved {
			continue
		}
		for k, r := range rules {
			if !silence.MatchAll(r.Target, a.Labels) {
				continue
			}
			if err := load(k); err != nil {
				return nil, err
			}
			var found *alert.Alert
			for n := range g.sources[k] {
				s := &g.sources[k][n]
				if !r.inhibits(*s, a) {
					continue
				}
				circle, err := g.reaches(a, s.ID, load)
				if err != nil {
					return nil, err
				}
				if !circle {
					found = s
					break
				}
			}
			if found != nil {
				out[a.ID] = Inhibition{Rule: r.Name, Source: *found}
				break
			}
		}
	}
	return out, nil
}

// inhibits reports whether s holds t back under the rule.
func (r Rule) inhibits(s, t alert.Alert) bool {
	if s.ID == t.ID || s.Status == alert.StatusResolved || !silence.MatchAll(r.Target, t.Labels) || !silence.MatchAll(r.Source, s.Labels) {
		return false
	}
	for _, name := range r.Equal {
		if s.Labels[name] != t.Labels[name] {
			return false
		}
	}
	// Alerts that match both sides do not hold each other back.
	return !silence.MatchAll(r.Source, t.Labels) || !silence.MatchAll(r.Target, s.Labels)
}

// graph is what one call of Inhibited knows of the open alerts: the sources
// of each rule, as they are read.
type graph struct {
	rules   []Rule
	sources [][]alert.Alert
	// all holds the sources of every rule once they have all been read.
	all []alert.Alert
}

// maxPath bounds how many alerts a search for a circle visits. A search
// that reaches it counts as a circle: an alert pages rather than wait on a
// chain too long to follow.
const maxPath = 1000

// reaches reports whether from holds back the alert with the identifier to,
// directly or through other open alerts. Every alert on such a path after
// from holds something back in its turn, or is to, which is a source; so
// the search only needs the sources of the rules.
func (g *graph) reaches(from alert.Alert, to string, load func(int) error) (bool, error) {
	if g.all == nil {
		g.all = []alert.Alert{}
		for k := range g.rules {
			if err := load(k); err != nil {
				return false, err
			}
			g.all = append(g.all, g.sources[k]...)
		}
	}
	all := g.all
	seen := map[string]bool{from.ID: true}
	queue := []alert.Alert{from}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, r := range g.rules {
			if !silence.MatchAll(r.Source, x.Labels) {
				continue
			}
			for _, y := range all {
				if seen[y.ID] || !r.inhibits(x, y) {
					continue
				}
				if y.ID == to {
					return true, nil
				}
				seen[y.ID] = true
				if len(seen) > maxPath {
					return true, nil
				}
				queue = append(queue, y)
			}
		}
	}
	return false, nil
}

// Find answers, for the API, what inhibits each alert of alerts now, or nil.
func (i *Inhibitor) Find(ctx context.Context, alerts []alert.Alert) ([]*api.InhibitionRef, error) {
	found, err := i.Inhibited(ctx, i.db, alerts)
	if err != nil {
		return nil, err
	}
	out := make([]*api.InhibitionRef, len(alerts))
	for j, a := range alerts {
		if in, ok := found[a.ID]; ok {
			ref := &api.InhibitionRef{AlertID: in.Source.ID, Rule: in.Rule}
			if name, ok := in.Source.Labels["alertname"]; ok && name != "" {
				ref.Alertname = &name
			}
			out[j] = ref
		}
	}
	return out, nil
}
