package rules

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// A composite alert combines the states of other alerts, metric, log or
// composite ones, instead of querying a store:
//
//	expr: DiskAlmostFull and not MaintenanceRunning
//	expr: HighLatency and on(service) HighErrorRate
//	expr: (A or B) and not ignoring(instance) C
//
// A name stands for the alerts of that name that are firing (pending ones
// do not count), each with its labels; `and`, `and not` and `or` combine
// them the way PromQL's and, unless and or combine series. Two alerts
// match when the labels both carry have the same values (`severity` left
// out, since the composite sets its own), or only the labels in on(...),
// or the shared ones but those in ignoring(...). `and` binds tighter than
// `or`; `not` only comes after `and`: "everything but X" has no labels to
// alert with.
//
// A composite reads the alerts' states as the manager has them, which is
// as of their own rules' last evaluation. Composite rules that use each
// other run in order within a group; across groups one may be up to an
// interval behind. Circles are refused when the file is read.

// cnode is a parsed composite expression.
type cnode struct {
	name string // a reference to an alert, when op is ""
	op   string // and, unless or or
	l, r *cnode
	// on or ignoring, with labels; neither means the shared labels.
	on, ignoring bool
	labels       []string
}

// labelSet is one alert's labels, without alertname and severity.
type labelSet = map[string]string

type ctoken struct {
	pos  int // 1-based character position, for errors
	text string
}

func lexComposite(s string) ([]ctoken, error) {
	var out []ctoken
	rs := []rune(s)
	for i := 0; i < len(rs); {
		c := rs[i]
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '(' || c == ')' || c == ',':
			out = append(out, ctoken{i + 1, string(c)})
			i++
		case c == '_' || c < unicode.MaxASCII && unicode.IsLetter(c):
			j := i + 1
			for j < len(rs) && (rs[j] == '_' || rs[j] == ':' || rs[j] < unicode.MaxASCII && (unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j]))) {
				j++
			}
			out = append(out, ctoken{i + 1, string(rs[i:j])})
			i = j
		default:
			return nil, fmt.Errorf("at character %d: %q has no place in a composite expression; it takes alert names, and, or, not, on(...), ignoring(...) and parentheses", i+1, string(c))
		}
	}
	return out, nil
}

type cparser struct {
	toks []ctoken
	i    int
}

func (p *cparser) peek() string {
	if p.i < len(p.toks) {
		return p.toks[p.i].text
	}
	return ""
}

func (p *cparser) where() string {
	if p.i < len(p.toks) {
		return fmt.Sprintf("at character %d", p.toks[p.i].pos)
	}
	return "at the end"
}

func (p *cparser) keyword(k string) bool {
	if strings.EqualFold(p.peek(), k) {
		p.i++
		return true
	}
	return false
}

func isKeyword(s string) bool {
	switch strings.ToLower(s) {
	case "and", "or", "not", "on", "ignoring", "unless":
		return true
	}
	return false
}

// parseComposite reads a composite expression.
func parseComposite(s string) (*cnode, error) {
	toks, err := lexComposite(s)
	if err != nil {
		return nil, err
	}
	if len(toks) == 0 {
		return nil, fmt.Errorf("the expression is empty")
	}
	p := &cparser{toks: toks}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.i < len(p.toks) {
		return nil, fmt.Errorf("%s: expected and, or or the end, found %q", p.where(), p.peek())
	}
	return n, nil
}

func (p *cparser) or() (*cnode, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.keyword("or") {
		n := &cnode{op: "or", l: l}
		if err := p.matching(n); err != nil {
			return nil, err
		}
		if n.r, err = p.and(); err != nil {
			return nil, err
		}
		l = n
	}
	return l, nil
}

func (p *cparser) and() (*cnode, error) {
	l, err := p.atom()
	if err != nil {
		return nil, err
	}
	for p.keyword("and") {
		n := &cnode{op: "and", l: l}
		// "and not on(x) B" and "and on(x) not B" both read naturally.
		if p.keyword("not") {
			n.op = "unless"
		}
		if err := p.matching(n); err != nil {
			return nil, err
		}
		if n.op == "and" && p.keyword("not") {
			n.op = "unless"
		}
		if n.r, err = p.atom(); err != nil {
			return nil, err
		}
		l = n
	}
	return l, nil
}

func (p *cparser) matching(n *cnode) error {
	switch {
	case p.keyword("on"):
		n.on = true
	case p.keyword("ignoring"):
		n.ignoring = true
	default:
		return nil
	}
	if !p.keyword("(") {
		return fmt.Errorf("%s: expected ( and the labels to match on", p.where())
	}
	for !p.keyword(")") {
		if len(n.labels) > 0 && !p.keyword(",") {
			return fmt.Errorf("%s: expected , or ) in the list of labels", p.where())
		}
		l := p.peek()
		if l == "" || l == "(" || l == ")" || l == "," || strings.Contains(l, ":") {
			return fmt.Errorf("%s: expected a label name", p.where())
		}
		n.labels = append(n.labels, l)
		p.i++
	}
	return nil
}

func (p *cparser) atom() (*cnode, error) {
	t := p.peek()
	switch {
	case t == "":
		return nil, fmt.Errorf("at the end: expected an alert name or (")
	case t == "(":
		p.i++
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		if !p.keyword(")") {
			return nil, fmt.Errorf("%s: expected )", p.where())
		}
		return n, nil
	case strings.EqualFold(t, "not"):
		return nil, fmt.Errorf("%s: not only comes after and, as in A and not B: on its own it would mean every alert but B, which has no labels to alert with", p.where())
	case strings.EqualFold(t, "unless"):
		return nil, fmt.Errorf("%s: write and not, as in A and not B", p.where())
	case isKeyword(t):
		return nil, fmt.Errorf("%s: expected an alert name, found %q", p.where(), t)
	case t == ")" || t == ",":
		return nil, fmt.Errorf("%s: expected an alert name, found %q", p.where(), t)
	}
	p.i++
	return &cnode{name: t}, nil
}

// names lists the alerts the expression refers to, each once.
func (n *cnode) names() []string {
	seen := map[string]bool{}
	var out []string
	var walk func(*cnode)
	walk = func(n *cnode) {
		if n == nil {
			return
		}
		if n.op == "" && !seen[n.name] {
			seen[n.name] = true
			out = append(out, n.name)
		}
		walk(n.l)
		walk(n.r)
	}
	walk(n)
	return out
}

// eval works out the label sets for which the expression holds, given the
// firing alerts of each name.
func (n *cnode) eval(firing func(name string) []labelSet) []labelSet {
	if n.op == "" {
		return dedupe(firing(n.name))
	}
	l, r := n.l.eval(firing), n.r.eval(firing)
	var out []labelSet
	switch n.op {
	case "and":
		for _, a := range l {
			for _, b := range r {
				if n.match(a, b) {
					out = append(out, n.joined(a, b))
				}
			}
		}
	case "unless":
	next:
		for _, a := range l {
			for _, b := range r {
				if n.match(a, b) {
					continue next
				}
			}
			out = append(out, a)
		}
	case "or":
		for _, s := range append(l, r...) {
			out = append(out, n.projected(s))
		}
	}
	return dedupe(out)
}

func (n *cnode) match(a, b labelSet) bool {
	if n.on {
		for _, k := range n.labels {
			if a[k] != b[k] {
				return false
			}
		}
		return true
	}
	for k, v := range a {
		if w, ok := b[k]; ok && w != v && !n.listed(k) {
			return false
		}
	}
	return true
}

func (n *cnode) listed(k string) bool {
	for _, l := range n.labels {
		if l == k {
			return true
		}
	}
	return false
}

// joined is what two matching alerts have in common: the labels of on(...),
// or those both carry.
func (n *cnode) joined(a, b labelSet) labelSet {
	out := labelSet{}
	if n.on {
		for _, k := range n.labels {
			if a[k] != "" {
				out[k] = a[k]
			}
		}
		return out
	}
	for k, v := range a {
		if _, ok := b[k]; ok && !n.listed(k) {
			out[k] = v
		}
	}
	return out
}

// projected is an alert's labels as `or` passes them on: all of them, or
// only those of on(...), or all but those of ignoring(...).
func (n *cnode) projected(s labelSet) labelSet {
	if !n.on && !n.ignoring {
		return s
	}
	out := labelSet{}
	for k, v := range s {
		if n.on == n.listed(k) {
			out[k] = v
		}
	}
	return out
}

func dedupe(sets []labelSet) []labelSet {
	seen := map[string]bool{}
	out := sets[:0:0]
	for _, s := range sets {
		fp := fingerprint(s)
		if !seen[fp] {
			seen[fp] = true
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return fingerprint(out[i]) < fingerprint(out[j]) })
	return out
}

// checkCycles refuses composite alerts that depend on themselves, through
// any number of others.
func checkCycles(f *File) error {
	deps := map[string][]string{} // composite alert → the composite alerts it names
	for gi := range f.Groups {
		g := &f.Groups[gi]
		if g.Type != TypeComposite {
			continue
		}
		for ri := range g.Rules {
			r := &g.Rules[ri]
			if r.composite != nil {
				deps[r.Alert] = append(deps[r.Alert], r.composite.names()...)
			}
		}
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var path []string
	var visit func(string) error
	visit = func(name string) error {
		switch state[name] {
		case done:
			return nil
		case visiting:
			i := 0
			for path[i] != name {
				i++
			}
			return fmt.Errorf("composite alerts refer to each other in a circle: %s → %s", strings.Join(path[i:], " → "), name)
		}
		state[name] = visiting
		path = append(path, name)
		for _, d := range deps[name] {
			if _, ok := deps[d]; ok {
				if err := visit(d); err != nil {
					return err
				}
			}
		}
		path = path[:len(path)-1]
		state[name] = done
		return nil
	}
	names := make([]string, 0, len(deps))
	for n := range deps {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := visit(n); err != nil {
			return err
		}
	}
	return nil
}

// CheckReferences says whether every alert a composite rule names is
// defined somewhere in f. It takes the whole set the server runs (the rule
// file with the built-in and integration groups), which Parse does not
// see, so it is a check of its own.
func CheckReferences(f *File) error {
	defined := map[string]bool{}
	for _, g := range f.Groups {
		for _, r := range g.Rules {
			if r.Alert != "" {
				defined[r.Alert] = true
			}
		}
	}
	for _, g := range f.Groups {
		for _, r := range g.Rules {
			if r.composite == nil {
				continue
			}
			for _, n := range r.composite.names() {
				if !defined[n] {
					return fmt.Errorf("group %q, rule %q: no rule defines an alert called %s", g.Name, r.Alert, n)
				}
			}
		}
	}
	return nil
}

// evalOrder puts a composite group's rules in an order in which the ones
// named by others of the group come first. checkCycles has made sure there
// is one.
func evalOrder(group []*ruleState) []*ruleState {
	byName := map[string][]*ruleState{}
	for _, rs := range group {
		byName[rs.rule.Alert] = append(byName[rs.rule.Alert], rs)
	}
	placed := map[*ruleState]bool{}
	var out []*ruleState
	var place func(rs *ruleState)
	place = func(rs *ruleState) {
		if placed[rs] {
			return
		}
		placed[rs] = true
		if rs.rule.composite != nil {
			for _, n := range rs.rule.composite.names() {
				for _, dep := range byName[n] {
					place(dep)
				}
			}
		}
		out = append(out, rs)
	}
	for _, rs := range group {
		place(rs)
	}
	return out
}
