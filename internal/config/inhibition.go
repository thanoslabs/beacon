package config

import "slices"

// InhibitionRule holds back the narrower alerts that a broad one causes: while
// an alert that matches Source is open, an alert that matches Target, and has
// the same values for the Equal labels, pages nobody. docs/inhibition.md
// describes it.
type InhibitionRule struct {
	Name   string        `yaml:"name" json:"name"`
	Source LabelMatchers `yaml:"source" json:"source"`
	Target LabelMatchers `yaml:"target" json:"target"`
	// Equal names the labels whose values the source and the target must
	// share. A label that both lack counts as shared.
	Equal []string `yaml:"equal" json:"equal,omitempty"`

	Origin Origin `yaml:"-" json:"-"`
}

// LabelMatchers are conditions on labels, as in a routing rule: Match maps a
// label to the exact value it must have, and MatchRE to a regular
// expression, anchored at both ends. An alert must satisfy all of them.
type LabelMatchers struct {
	Match   map[string]string `yaml:"match" json:"match,omitempty"`
	MatchRE map[string]string `yaml:"match_re" json:"match_re,omitempty"`
}

// MaxInhibitionEqual bounds the labels of equal.
const MaxInhibitionEqual = 20

// validate checks a rule of the files.
func (r InhibitionRule) validate(o object) {
	r.Source.validate(o, "source")
	r.Target.validate(o, "target")
	if len(r.Equal) > MaxInhibitionEqual {
		o.errorf("equal", "may name at most %d labels", MaxInhibitionEqual)
	}
	for i, name := range r.Equal {
		switch {
		case !labelNameRE.MatchString(name):
			o.errorf("equal", "%q is not a label name", name)
		case slices.Index(r.Equal, name) < i:
			o.errorf("equal", "%q is named twice", name)
		}
	}
}

// validate checks matchers of one side of an inhibition rule: they must exist,
// and at least one must not match an empty value, or the side covers every
// alert that lacks the labels it names.
func (m LabelMatchers) validate(o object, field string) {
	if len(m.Match) == 0 && len(m.MatchRE) == 0 {
		o.errorf(field, "needs match, match_re or both")
		return
	}
	selective := false
	for name, value := range m.Match {
		if !labelNameRE.MatchString(name) {
			o.errorf(field+".match", "%q is not a label name", name)
		}
		if len(value) > MaxMatcherLength {
			o.errorf(field+".match."+name, "is longer than %d characters", MaxMatcherLength)
		}
		if _, both := m.MatchRE[name]; both {
			o.errorf(field+".match."+name, "the label is in match and in match_re; use one of them")
		}
		selective = selective || value != ""
	}
	for name, expr := range m.MatchRE {
		if !labelNameRE.MatchString(name) {
			o.errorf(field+".match_re", "%q is not a label name", name)
		}
		re, err := CompileMatcher(expr)
		if err != nil {
			o.errorf(field+".match_re."+name, "%s", err)
			continue
		}
		selective = selective || !re.MatchString("")
	}
	if !selective {
		o.errorf(field, "at least one matcher must not match an empty value; otherwise it covers alerts that lack every label it names")
	}
}
