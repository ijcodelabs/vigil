package rules

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestParseCompositeErrors(t *testing.T) {
	for expr, want := range map[string]string{
		"":                       "empty",
		"A and":                  "at the end: expected an alert name",
		"not A":                  "not only comes after and",
		"A or not B":             "not only comes after and",
		"A unless B":             "expected and, or or the end",
		"A and unless":           "write and not",
		"(A and B":               "expected )",
		"A and B)":               `found ")"`,
		"A and on service B":     "expected ( and the labels",
		"A and on(service B":     "expected , or )",
		"A > 3":                  `">" has no place`,
		"A and on(a:b) B":        "expected a label name",
		"A B":                    "expected and, or or the end",
		"A and or":               `expected an alert name, found "or"`,
		"A and ignoring(,) B":    "expected a label name",
		"A and ignoring(x,y,) B": "expected a label name",
	} {
		if _, err := parseComposite(expr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error containing %q", expr, err, want)
		}
	}
	for _, expr := range []string{"A", "A and B", "A AND NOT B", "A and on(service) not B", "A and not on(service) B",
		"(A or B) and ignoring(instance, job) C", "a_b:c or d"} {
		if _, err := parseComposite(expr); err != nil {
			t.Errorf("%q: %v", expr, err)
		}
	}
	n, _ := parseComposite("A and B or C and not D")
	if n.op != "or" || n.l.op != "and" || n.r.op != "unless" {
		t.Errorf("and binds tighter than or: %+v", n)
	}
	if got := n.names(); strings.Join(got, ",") != "A,B,C,D" {
		t.Errorf("names: %v", got)
	}
}

func TestCompositeSemantics(t *testing.T) {
	firing := map[string][]labelSet{
		"HighLatency":   {{"service": "shop", "instance": "a"}, {"service": "cart", "instance": "b"}},
		"HighErrors":    {{"service": "shop", "instance": "c"}, {"service": "auth"}},
		"DiskFull":      {{"instance": "db-01", "mountpoint": "/data"}, {"instance": "db-02", "mountpoint": "/data"}},
		"Maintenance":   {{"instance": "db-02"}},
		"Anywhere":      {{"zone": "x"}},
		"NothingFiring": nil,
	}
	get := func(name string) []labelSet { return firing[name] }
	for expr, want := range map[string][]string{
		// Shared labels must agree: instance differs, so nothing matches.
		"HighLatency and HighErrors": nil,
		// On service only: the shop pair, with service as the labels.
		"HighLatency and on(service) HighErrors": {"service=shop"},
		// Ignoring instance: the shared label service must agree.
		"HighLatency and ignoring(instance) HighErrors": {"service=shop"},
		// Maintenance on db-02 hides that disk; db-01 keeps all its labels.
		"DiskFull and not Maintenance":      {"instance=db-01,mountpoint=/data"},
		"DiskFull and on() not Maintenance": nil,
		// No labels in common: the composite holds while both fire anywhere.
		"DiskFull and Anywhere":                        {""},
		"DiskFull and NothingFiring":                   nil,
		"Maintenance or Anywhere":                      {"instance=db-02", "zone=x"},
		"HighLatency or on(service) HighErrors":        {"service=auth", "service=cart", "service=shop"},
		"HighLatency or ignoring(instance) HighErrors": {"service=auth", "service=cart", "service=shop"},
		"(DiskFull and not Maintenance) or Anywhere":   {"instance=db-01,mountpoint=/data", "zone=x"},
		"Maintenance and Maintenance":                  {"instance=db-02"},
	} {
		n, err := parseComposite(expr)
		if err != nil {
			t.Fatalf("%q: %v", expr, err)
		}
		var got []string
		for _, s := range n.eval(get) {
			var kv []string
			for k, v := range s {
				kv = append(kv, k+"="+v)
			}
			sort.Strings(kv)
			got = append(got, strings.Join(kv, ","))
		}
		sort.Strings(got)
		if strings.Join(got, ";") != strings.Join(want, ";") {
			t.Errorf("%q: got %q, want %q", expr, got, want)
		}
	}
}

func TestCompositeCyclesAndReferences(t *testing.T) {
	_, err := Parse(`
groups:
  - name: c
    type: composite
    rules:
      - {alert: A, expr: B and X}
      - {alert: B, expr: C or X}
      - {alert: C, expr: A}
`)
	if err == nil || !strings.Contains(err.Error(), "circle: A → B → C → A") {
		t.Errorf("cycle: %v", err)
	}
	if _, err := Parse("groups: [{name: c, type: composite, rules: [{alert: A, expr: A}]}]"); err == nil || !strings.Contains(err.Error(), "circle") {
		t.Errorf("self reference: %v", err)
	}
	for want, text := range map[string]string{
		"alerts only":      "groups: [{name: c, type: composite, rules: [{record: a, expr: A}]}]",
		"metrics groups":   "groups: [{name: c, type: composite, store: history, rules: [{alert: A, expr: B}]}]",
		`rule "A": at the`: "groups: [{name: c, type: composite, rules: [{alert: A, expr: 'B and'}]}]",
	} {
		if _, err := Parse(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}

	f, err := Parse(`
groups:
  - name: m
    rules: [{alert: X, expr: up}]
  - name: c
    type: composite
    rules: [{alert: A, expr: X and not Y}]
`)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckReferences(f); err == nil || !strings.Contains(err.Error(), "no rule defines an alert called Y") {
		t.Errorf("unknown reference: %v", err)
	}
	f.Groups[0].Rules = append(f.Groups[0].Rules, Rule{Alert: "Y", Expr: "up"})
	if err := CheckReferences(f); err != nil {
		t.Errorf("known references: %v", err)
	}
	// Check runs no query for a composite rule.
	be := newBackend()
	if err := NewManager(be, "", quiet).Check(context.Background(), f); err != nil {
		t.Errorf("Check: %v", err)
	}
}

// A composite rule follows the firing (not pending) states of the rules it
// names, with its own `for` and `keep_firing_for`, and runs after the rules
// of its group that it names.
func TestCompositeEvaluation(t *testing.T) {
	f, err := Parse(`
groups:
  - name: m
    labels: {team: ops}
    rules:
      - alert: DiskAlmostFull
        expr: disk
        for: 1m
        labels: {severity: warning}
      - alert: MaintenanceRunning
        expr: maint
  - name: c
    type: composite
    labels: {source: combined}
    rules:
      - alert: Outer
        expr: DiskNoMaintenance or MaintenanceRunning
      - alert: DiskNoMaintenance
        expr: DiskAlmostFull and not on(instance) MaintenanceRunning
        for: 1m
        keep_firing_for: 1m
        labels: {severity: critical}
        annotations: {summary: '{{ $labels.instance }} is full'}
`)
	if err != nil {
		t.Fatal(err)
	}
	be := newBackend()
	m := NewManager(be, "", quiet)
	if err := m.Apply(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	m.Stop() // evaluated by hand below
	rule := map[string]*ruleState{}
	for _, rs := range m.rules {
		rule[rs.rule.Alert] = rs
	}
	var comp []*ruleState
	for _, rs := range m.rules {
		if rs.group.Type == TypeComposite {
			comp = append(comp, rs)
		}
	}
	if order := evalOrder(comp); order[0].rule.Alert != "DiskNoMaintenance" {
		t.Errorf("composite named by another of its group runs second")
	}
	t0 := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	at := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	round := func(min int) {
		for _, name := range []string{"DiskAlmostFull", "MaintenanceRunning", "DiskNoMaintenance", "Outer"} {
			step(m, rule[name], at(min))
		}
	}
	state := func(name string) string {
		rs := rule[name]
		if len(rs.alerts) > 1 {
			t.Fatalf("%s has %d alerts", name, len(rs.alerts))
		}
		for _, in := range rs.alerts {
			return in.State
		}
		return ""
	}
	disk := func(inst string) Series {
		return Series{Labels: map[string]string{"__name__": "disk", "instance": inst, "mountpoint": "/"}, Value: 97}
	}

	be.set("disk", disk("db-01"))
	round(0)
	if state("DiskAlmostFull") != StatePending || state("DiskNoMaintenance") != "" {
		t.Fatalf("a pending alert must not count: disk=%s composite=%s", state("DiskAlmostFull"), state("DiskNoMaintenance"))
	}
	round(1)
	if state("DiskAlmostFull") != StateFiring || state("DiskNoMaintenance") != StatePending {
		t.Fatalf("after 1m: disk=%s composite=%s", state("DiskAlmostFull"), state("DiskNoMaintenance"))
	}
	round(2)
	if state("DiskNoMaintenance") != StateFiring {
		t.Fatalf("composite `for`: %s", state("DiskNoMaintenance"))
	}
	var in *Instance
	for _, in = range rule["DiskNoMaintenance"].alerts {
	}
	want := map[string]string{"alertname": "DiskNoMaintenance", "instance": "db-01", "mountpoint": "/", "team": "ops",
		"source": "combined", "severity": "critical"}
	if fingerprint(in.Labels) != fingerprint(want) || in.Annotations["summary"] != "db-01 is full" || in.Value != 1 {
		t.Errorf("composite alert: %+v", in)
	}
	// Outer runs after DiskNoMaintenance in the same round, so sees it firing at once.
	if state("Outer") != StateFiring {
		t.Errorf("Outer did not see DiskNoMaintenance firing in the same round: %s", state("Outer"))
	}

	// Maintenance on the same instance: the composite stops holding and
	// keep_firing_for holds it for a minute.
	be.set("maint", Series{Labels: map[string]string{"__name__": "maint", "instance": "db-01"}, Value: 1})
	round(3)
	if state("DiskNoMaintenance") != StateFiring {
		t.Errorf("keep_firing_for: %s", state("DiskNoMaintenance"))
	}
	round(4)
	if state("DiskNoMaintenance") != stateResolved {
		t.Errorf("after keep_firing_for: %s", state("DiskNoMaintenance"))
	}
	// Maintenance on another instance does not hide this one.
	be.set("maint", Series{Labels: map[string]string{"__name__": "maint", "instance": "db-02"}, Value: 1})
	round(5)
	if state("DiskNoMaintenance") != StatePending {
		t.Errorf("maintenance elsewhere: %s", state("DiskNoMaintenance"))
	}
	if s := m.Status(); s[1].Type != TypeComposite || s[1].Rules[1].Query != f.Groups[1].Rules[1].Expr || s[1].Rules[1].Health != "ok" {
		t.Errorf("status: %+v", s[1])
	}

	// A name nobody defines (an integration that went) is an error on the rule, not a crash.
	f2, _ := Parse("groups: [{name: c, type: composite, rules: [{alert: A, expr: Gone}]}]")
	if err := m.Apply(context.Background(), f2); err != nil {
		t.Fatal(err)
	}
	m.Stop()
	step(m, m.rules[0], at(6))
	if m.rules[0].health != "err" || !strings.Contains(m.rules[0].lastErr, "Gone") {
		t.Errorf("unknown name: %s %q", m.rules[0].health, m.rules[0].lastErr)
	}
}
