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
	"strconv"
	"strings"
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
const KeyPrefix = alert.InhibitionKeyPrefix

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
	// steps is how many pairs of alerts the last call of Inhibited
	// compared. It holds the count of the last call alone, and is a hook
	// for the tests, not a metric.
	steps atomic.Int64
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
// alerts costs one query per rule whose target one of them matches. The
// circles are found once per call too, and only when an alert that a source
// holds back is itself a source of some rule.
func (i *Inhibitor) Inhibited(ctx context.Context, q alert.Reader, alerts []alert.Alert) (map[string]Inhibition, error) {
	rules := i.Rules()
	if len(rules) == 0 || len(alerts) == 0 {
		return nil, nil
	}
	g := newGraph(ctx, q, rules)
	defer func() { i.steps.Store(g.steps) }()
	out := map[string]Inhibition{}
	for _, a := range alerts {
		if a.Status == alert.StatusResolved {
			continue
		}
		for k, r := range rules {
			if !silence.MatchAll(r.Target, a.Labels) {
				continue
			}
			candidates, err := g.sourcesLike(k, a)
			if err != nil {
				return nil, err
			}
			var found *alert.Alert
			for n := range candidates {
				s := &candidates[n]
				g.steps++
				if !r.inhibits(*s, a) {
					continue
				}
				circle, err := g.circle(s.ID, a)
				if err != nil {
					return nil, err
				}
				if !circle {
					found = s
					break
				}
				if g.overflow {
					// Every source counts as part of a circle.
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

// equalKey is what an alert must share with another under the rule: the
// values of the equal labels, a label that the alert lacks counting as
// empty.
func (r Rule) equalKey(labels map[string]string) string {
	var b strings.Builder
	for _, name := range r.Equal {
		value := labels[name]
		b.WriteString(strconv.Itoa(len(value)))
		b.WriteByte(':')
		b.WriteString(value)
	}
	return b.String()
}

// maxLinks bounds how many links between alerts one call follows to find
// the circles. A call that reaches it counts every source as part of a
// circle: an alert pages rather than wait on a web of alerts too large to
// follow.
const maxLinks = 100_000

// graph is what one call of Inhibited knows of the open alerts: the sources
// of each rule, as they are read, and the circles among them.
type graph struct {
	ctx   context.Context
	q     alert.Reader
	rules []Rule
	// sources holds the sources of each rule once read, oldest first, and
	// byKey the same by their equalKey under the rule. strict holds, the
	// same way, only the sources that do not match the rule's target: the
	// only ones that can hold back an alert that matches both sides.
	sources [][]alert.Alert
	byKey   []map[string][]alert.Alert
	strict  []map[string][]alert.Alert
	loaded  []bool
	// component maps each source of every rule to its strongly connected
	// component, once found: two alerts hold each other back, directly or
	// through others, exactly when they are in one. overflow says that the
	// search stopped at maxLinks.
	component map[string]int
	overflow  bool
	// steps counts the pairs of alerts compared, for the tests.
	steps int64
}

func newGraph(ctx context.Context, q alert.Reader, rules []Rule) *graph {
	return &graph{ctx: ctx, q: q, rules: rules, sources: make([][]alert.Alert, len(rules)), byKey: make([]map[string][]alert.Alert, len(rules)), strict: make([]map[string][]alert.Alert, len(rules)), loaded: make([]bool, len(rules))}
}

func (g *graph) load(k int) error {
	if g.loaded[k] {
		return nil
	}
	r := g.rules[k]
	found, err := alert.Open(g.ctx, g.q, r.contains, func(s alert.Alert) bool { return silence.MatchAll(r.Source, s.Labels) })
	if err != nil {
		return err
	}
	g.loaded[k] = true
	g.sources[k] = found
	g.byKey[k] = map[string][]alert.Alert{}
	g.strict[k] = map[string][]alert.Alert{}
	for _, s := range found {
		key := r.equalKey(s.Labels)
		g.byKey[k][key] = append(g.byKey[k][key], s)
		if !silence.MatchAll(r.Target, s.Labels) {
			g.strict[k][key] = append(g.strict[k][key], s)
		}
	}
	return nil
}

// sourcesLike returns the sources of rule k that share the equal labels of
// a, oldest first. For an alert that matches both sides of the rule, they
// are only those that do not match its target, which are all that can hold
// it back.
func (g *graph) sourcesLike(k int, a alert.Alert) ([]alert.Alert, error) {
	if err := g.load(k); err != nil {
		return nil, err
	}
	r := g.rules[k]
	if silence.MatchAll(r.Source, a.Labels) {
		return g.strict[k][r.equalKey(a.Labels)], nil
	}
	return g.byKey[k][r.equalKey(a.Labels)], nil
}

// circle reports whether the source with the identifier s, which holds t
// back, is itself held back by t, directly or through other open alerts.
// Only a source holds anything back, so t must be one for that to be.
func (g *graph) circle(s string, t alert.Alert) (bool, error) {
	source := false
	for _, r := range g.rules {
		if silence.MatchAll(r.Source, t.Labels) {
			source = true
			break
		}
	}
	if !source {
		return false, nil
	}
	if g.component == nil {
		if err := g.components(); err != nil {
			return false, err
		}
	}
	if g.overflow {
		return true, nil
	}
	ct, ok := g.component[t.ID]
	return ok && ct == g.component[s], nil
}

// components finds the strongly connected components of the sources of
// every rule, where a source links to each source it holds back, with
// Tarjan's algorithm, written without recursion.
func (g *graph) components() error {
	var nodes []alert.Alert
	at := map[string]int{}
	for k := range g.rules {
		if err := g.load(k); err != nil {
			return err
		}
		for _, s := range g.sources[k] {
			if _, ok := at[s.ID]; !ok {
				at[s.ID] = len(nodes)
				nodes = append(nodes, s)
			}
		}
	}
	// targets holds, for each rule, the sources that match its target, by
	// their equalKey: where a link under the rule can lead. strict holds
	// those of them that do not match the rule's source: where a link can
	// lead from an alert that matches both sides, since two such alerts do
	// not hold each other back. Pairs that the rule excludes so are never
	// compared, and do not count towards maxLinks.
	targets := make([]map[string][]int, len(g.rules))
	strict := make([]map[string][]int, len(g.rules))
	for k, r := range g.rules {
		targets[k], strict[k] = map[string][]int{}, map[string][]int{}
		for n, s := range nodes {
			if silence.MatchAll(r.Target, s.Labels) {
				key := r.equalKey(s.Labels)
				targets[k][key] = append(targets[k][key], n)
				if !silence.MatchAll(r.Source, s.Labels) {
					strict[k][key] = append(strict[k][key], n)
				}
			}
		}
	}
	links := 0
	next := func(v int) []int {
		var out []int
		x := nodes[v]
		for k, r := range g.rules {
			if !silence.MatchAll(r.Source, x.Labels) {
				continue
			}
			into := targets[k]
			if silence.MatchAll(r.Target, x.Labels) {
				into = strict[k]
			}
			for _, w := range into[r.equalKey(x.Labels)] {
				links++
				g.steps++
				if r.inhibits(x, nodes[w]) {
					out = append(out, w)
				}
			}
		}
		return out
	}

	g.component = make(map[string]int, len(nodes))
	index := make([]int, len(nodes))
	low := make([]int, len(nodes))
	onStack := make([]bool, len(nodes))
	for n := range index {
		index[n] = -1
	}
	var stack []int
	counter, found := 0, 0
	type frame struct {
		v     int
		links []int
		i     int
	}
	for root := range nodes {
		if index[root] >= 0 {
			continue
		}
		index[root], low[root] = counter, counter
		counter++
		stack = append(stack, root)
		onStack[root] = true
		frames := []frame{{v: root, links: next(root)}}
		for len(frames) > 0 {
			if links > maxLinks {
				g.overflow = true
				return nil
			}
			f := &frames[len(frames)-1]
			if f.i < len(f.links) {
				w := f.links[f.i]
				f.i++
				switch {
				case index[w] < 0:
					index[w], low[w] = counter, counter
					counter++
					stack = append(stack, w)
					onStack[w] = true
					frames = append(frames, frame{v: w, links: next(w)})
				case onStack[w]:
					low[f.v] = min(low[f.v], index[w])
				}
				continue
			}
			v := f.v
			frames = frames[:len(frames)-1]
			if len(frames) > 0 {
				parent := frames[len(frames)-1].v
				low[parent] = min(low[parent], low[v])
			}
			if low[v] == index[v] {
				for {
					w := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					onStack[w] = false
					g.component[nodes[w].ID] = found
					if w == v {
						break
					}
				}
				found++
			}
		}
	}
	return nil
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
