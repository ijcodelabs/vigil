package rules

import (
	"sort"
	"time"
)

// A backtest answers "how often would this alert have fired?" before the
// rule is saved. It replays the rule over past evaluations with the same
// code the manager runs (ruleState.update), so `for`, `keep_firing_for`
// and the labels an alert gets mean exactly what they mean live.

// Step is one past evaluation: what the expression returned at At.
type Step struct {
	At     time.Time
	Series []Series
}

// Firing is one alert that would have fired.
type Firing struct {
	Labels  map[string]string `json:"labels"`
	Started time.Time         `json:"started"`        // when it would have fired (after `for`)
	Ended   time.Time         `json:"ended,omitzero"` // when it would have resolved; zero while it still fires
	Pending time.Time         `json:"pending"`        // when the condition was first met
	Peak    float64           `json:"peak"`           // the highest value while it fired
	Lasted  float64           `json:"lasted_seconds"` // up to Ended, or to the last step
}

// BacktestResult is what a rule would have done over the steps.
type BacktestResult struct {
	Firings []Firing `json:"firings"` // newest first
	// Blips are the times the condition was met but did not last for `for`:
	// what `for` kept quiet.
	Blips int `json:"blips"`
	// FiringSeconds adds up how long alerts fired, overlaps counted once per alert.
	FiringSeconds float64 `json:"firing_seconds"`
	Alerts        int     `json:"alerts"`     // distinct label sets that fired
	FiringNow     int     `json:"firing_now"` // still firing at the last step
}

// Backtest replays an alerting rule over steps, oldest first.
func Backtest(g Group, r Rule, steps []Step) (BacktestResult, error) {
	rs := &ruleState{group: &g, rule: &r, alerts: map[string]*Instance{}}
	open := map[string]*Firing{} // by fingerprint, while firing
	var done []Firing
	res := BacktestResult{}
	distinct := map[string]bool{}
	var last time.Time
	for _, st := range steps {
		before := map[string]string{}
		for fp, in := range rs.alerts {
			before[fp] = in.State
		}
		if err := rs.update(st.Series, st.At, ""); err != nil {
			return res, err
		}
		last = st.At
		for fp, in := range rs.alerts {
			switch {
			case in.State == StateFiring && open[fp] == nil:
				open[fp] = &Firing{Labels: in.Labels, Started: in.FiredAt, Pending: in.ActiveAt, Peak: in.Value}
				distinct[fp] = true
			case in.State == StateFiring:
				if in.Value > open[fp].Peak && in.MissingSince.IsZero() {
					open[fp].Peak = in.Value
				}
			case in.State == stateResolved && open[fp] != nil:
				f := open[fp]
				f.Ended = in.ResolvedAt
				f.Lasted = f.Ended.Sub(f.Started).Seconds()
				done = append(done, *f)
				delete(open, fp)
			}
		}
		// A pending alert that is gone now never fired.
		for fp, state := range before {
			if state == StatePending && rs.alerts[fp] == nil {
				res.Blips++
			}
		}
	}
	for _, f := range open {
		f.Lasted = last.Sub(f.Started).Seconds()
		done = append(done, *f)
		res.FiringNow++
	}
	for _, f := range done {
		res.FiringSeconds += f.Lasted
	}
	sort.Slice(done, func(i, j int) bool {
		if !done[i].Started.Equal(done[j].Started) {
			return done[i].Started.After(done[j].Started)
		}
		return fingerprint(done[i].Labels) < fingerprint(done[j].Labels)
	})
	res.Firings, res.Alerts = done, len(distinct)
	if res.Firings == nil {
		res.Firings = []Firing{}
	}
	return res, nil
}
