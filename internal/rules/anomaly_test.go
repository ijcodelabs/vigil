package rules

import (
	"strings"
	"testing"
)

func TestAnomalyParse(t *testing.T) {
	f, err := Parse(`
groups:
  - name: traffic
    rules:
      - alert: TrafficUnusual
        anomaly:
          expr: sum by (service) (rate(http_requests_total[10m]))
          direction: down
          min_value: 5
        for: 15m
`)
	if err != nil {
		t.Fatal(err)
	}
	r := f.Groups[0].Rules[0]
	a := r.Anomaly
	if a.Weeks != 4 || a.Sensitivity != 3 || a.Direction != DirectionDown {
		t.Errorf("defaults: %+v", a)
	}
	for _, want := range []string{
		"anomaly_value = (sum by (service) (rate(http_requests_total[10m]))),",
		`label_replace((anomaly_value) offset 1w, "anomaly_week", "1", "", "")`,
		`label_replace((anomaly_value) offset 4w, "anomaly_week", "4", "", "")`,
		"(anomaly_baseline - anomaly_value) > 3 * anomaly_spread",
		"count without (anomaly_week) (anomaly_weeks) >= 2",
		"anomaly_value >= 5 or anomaly_baseline >= 5",
		"clamp_min((anomaly_mad > anomaly_floor) or anomaly_floor, 0)",
	} {
		if !strings.Contains(r.Expr, want) {
			t.Errorf("expression lacks %q:\n%s", want, r.Expr)
		}
	}
	if strings.Contains(r.Expr, "offset 5w") {
		t.Errorf("more weeks than asked for:\n%s", r.Expr)
	}
	// The same rule parsed again has the same key: its alerts carry on over a reload.
	f2, _ := Parse(`
groups:
  - name: traffic
    rules:
      - alert: TrafficUnusual
        anomaly: {expr: 'sum by (service) (rate(http_requests_total[10m]))', direction: down, min_value: 5}
        for: 15m
`)
	if f.Groups[0].key(&f.Groups[0].Rules[0]) != f2.Groups[0].key(&f2.Groups[0].Rules[0]) {
		t.Error("the generated expression is not stable")
	}

	up := (&Anomaly{Expr: "x", Direction: DirectionUp, Weeks: 7, Sensitivity: 2.5, MinSpread: 0.5})
	if err := up.Check(); err != nil {
		t.Fatal(err)
	}
	e := up.Expression()
	for _, want := range []string{"(anomaly_value - anomaly_baseline) > 2.5 * anomaly_spread", "offset 7w", ">= 4", "anomaly_floor, 0.5)"} {
		if !strings.Contains(e, want) {
			t.Errorf("expression lacks %q:\n%s", want, e)
		}
	}
	if strings.Contains(e, "min_value") || strings.Contains(e, "anomaly_value >=") {
		t.Errorf("min_value unset but used:\n%s", e)
	}
}

func TestAnomalyErrors(t *testing.T) {
	for want, text := range map[string]string{
		"expr is required":   "groups: [{name: a, rules: [{alert: A, anomaly: {weeks: 2}}]}]",
		"weeks must be":      "groups: [{name: a, rules: [{alert: A, anomaly: {expr: up, weeks: 1}}]}]",
		"direction must be":  "groups: [{name: a, rules: [{alert: A, anomaly: {expr: up, direction: sideways}}]}]",
		"sensitivity must":   "groups: [{name: a, rules: [{alert: A, anomaly: {expr: up, sensitivity: -1}}]}]",
		"min_spread cannot":  "groups: [{name: a, rules: [{alert: A, anomaly: {expr: up, min_spread: -1}}]}]",
		"not both":           "groups: [{name: a, rules: [{alert: A, expr: up, anomaly: {expr: up}}]}]",
		"takes a metrics":    "groups: [{name: a, type: logs, rules: [{alert: A, anomaly: {expr: up}}]}]",
		"not recording rule": "groups: [{name: a, rules: [{record: a, anomaly: {expr: up}}]}]",
		"field sensitivty":   "groups: [{name: a, rules: [{alert: A, anomaly: {expr: up, sensitivty: 2}}]}]",
	} {
		if _, err := Parse(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error containing %q", text, err, want)
		}
	}
}
