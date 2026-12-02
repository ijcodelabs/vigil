package rules

import (
	"testing"
	"time"

	commonmodel "github.com/prometheus/common/model"
)

// steps builds one step a minute from values per series: a NaN-free
// shorthand where a negative value means "not in the result".
func steps(t0 time.Time, rows map[string][]float64) []Step {
	n := 0
	for _, vs := range rows {
		n = max(n, len(vs))
	}
	out := make([]Step, n)
	for i := range out {
		out[i].At = t0.Add(time.Duration(i) * time.Minute)
		for host, vs := range rows {
			if i < len(vs) && vs[i] >= 0 {
				out[i].Series = append(out[i].Series, Series{Labels: map[string]string{"host": host}, Value: vs[i]})
			}
		}
	}
	return out
}

func TestBacktestFor(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := Rule{Alert: "Hot", Expr: "x > 1", For: commonmodel.Duration(2 * time.Minute), Labels: map[string]string{"severity": "warning"}}
	// a: a one-minute blip, then four minutes over (fires after two), then gone.
	// b: over from the third step to the end: still firing.
	res, err := Backtest(Group{Name: "g"}, r, steps(t0, map[string][]float64{
		"a": {5, -1, 7, 8, 9, 6, -1, -1},
		"b": {-1, -1, 3, 3, 3, 3, 3, 4},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Alerts != 2 || len(res.Firings) != 2 || res.FiringNow != 1 || res.Blips != 1 {
		t.Fatalf("got %+v", res)
	}
	var a, b Firing
	for _, f := range res.Firings {
		switch f.Labels["host"] {
		case "a":
			a = f
		case "b":
			b = f
		}
	}
	if a.Labels["alertname"] != "Hot" || a.Labels["severity"] != "warning" {
		t.Errorf("labels %v", a.Labels)
	}
	if !a.Pending.Equal(t0.Add(2*time.Minute)) || !a.Started.Equal(t0.Add(4*time.Minute)) || !a.Ended.Equal(t0.Add(6*time.Minute)) {
		t.Errorf("a: %+v", a)
	}
	if a.Peak != 9 || a.Lasted != 120 {
		t.Errorf("a peak %v lasted %v", a.Peak, a.Lasted)
	}
	if !b.Ended.IsZero() || !b.Started.Equal(t0.Add(4*time.Minute)) || b.Lasted != 180 || b.Peak != 4 {
		t.Errorf("b: %+v", b)
	}
	if res.FiringSeconds != 300 {
		t.Errorf("firing seconds %v", res.FiringSeconds)
	}
	// Newest first; same start, ordered by labels.
	if res.Firings[0].Labels["host"] != "a" {
		t.Errorf("order: %v first", res.Firings[0].Labels)
	}
}

func TestBacktestKeepFiringFor(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := Rule{Alert: "Flappy", Expr: "x", KeepFiringFor: commonmodel.Duration(3 * time.Minute)}
	// Gaps shorter than keep_firing_for do not end the alert: one firing.
	res, err := Backtest(Group{Name: "g"}, r, steps(t0, map[string][]float64{
		"a": {1, -1, 1, -1, -1, 1, -1, -1, -1, -1},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Firings) != 1 || res.FiringNow != 0 {
		t.Fatalf("got %+v", res)
	}
	if f := res.Firings[0]; !f.Started.Equal(t0) || !f.Ended.Equal(t0.Add(9*time.Minute)) {
		t.Errorf("firing %+v", f)
	}
	// Without it, the same data fires three times.
	r.KeepFiringFor = 0
	res, _ = Backtest(Group{Name: "g"}, r, steps(t0, map[string][]float64{
		"a": {1, -1, 1, -1, -1, 1, -1, -1, -1, -1},
	}))
	if len(res.Firings) != 3 {
		t.Errorf("without keep_firing_for: %d firings", len(res.Firings))
	}
}

func TestBacktestLabelClash(t *testing.T) {
	r := Rule{Alert: "A", Expr: "x", Labels: map[string]string{"host": "same"}}
	_, err := Backtest(Group{Name: "g"}, r, steps(time.Now(), map[string][]float64{"a": {1}, "b": {1}}))
	if err == nil {
		t.Fatal("two series with the same labels should be an error, as they are live")
	}
}
