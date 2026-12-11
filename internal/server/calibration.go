package server

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// Calibrating the alert rules: which fire too often, which flap, which are
// firing most of the time, which never fired and which fail. It reads the
// ALERTS series the rules write at every evaluation (alertname, the alert's
// labels and alertstate pending or firing), once as a range query, so it
// sees what really happened, silences and all, rather than a replay.

const (
	calibrationMaxSeries = 20000
	// A firing shorter than this is a flap: it is over before anyone could
	// act on it.
	calibrationFlap = 5 * time.Minute
	// More firings a day than this is noisy.
	calibrationNoisyPerDay = 3
	// Firing more than this share of the time is "always firing".
	calibrationAlwaysShare = 0.5
)

type ruleCalibration struct {
	Alert    string  `json:"alert"`
	Group    string  `json:"group"`
	Type     string  `json:"type"` // metrics or logs
	Severity string  `json:"severity,omitempty"`
	Query    string  `json:"query"`
	For      float64 `json:"for"` // seconds
	// KeepFiringFor and Interval (seconds) are for a backtest from here.
	KeepFiringFor float64 `json:"keep_firing_for,omitempty"`
	Interval      float64 `json:"interval"`
	Health        string  `json:"health"`
	Error         string  `json:"error,omitempty"`
	// Firings counts separate firings over the range, over all the alerts
	// (label sets) the rule made; Flaps are those shorter than five minutes.
	Firings int `json:"firings"`
	Flaps   int `json:"flaps"`
	// Blips are times it was pending and went back without firing: `for`
	// kept them quiet.
	Blips         int     `json:"blips"`
	Series        int     `json:"series"`         // alerts (label sets) that fired
	FiringSeconds float64 `json:"firing_seconds"` // summed over the alerts
	// Share is the part of the range at least one of its alerts was firing.
	Share      float64   `json:"share"`
	Median     float64   `json:"median_seconds,omitempty"` // a firing's median length
	LastFiring time.Time `json:"last_firing,omitzero"`
	// Verdicts: failing, noisy, flapping, always, never; empty is fine.
	Verdicts []string `json:"verdicts"`
}

type calibrationResponse struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Step float64   `json:"step_seconds"`
	// Flaps are counted only at a step of a minute: at a coarser one every
	// short firing would look like one.
	FlapsCounted bool              `json:"flaps_counted"`
	Rules        []ruleCalibration `json:"rules"`
}

var calibrationRanges = map[string]time.Duration{"1d": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

func (s *Server) handleCalibration(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "7d"
	}
	span, ok := calibrationRanges[rng]
	if !ok {
		http.Error(w, "range is 1d, 7d or 30d", http.StatusBadRequest)
		return
	}
	end := time.Now().Truncate(time.Minute)
	start := end.Add(-span)
	// One point a minute up to a week; longer ranges a coarser step, so a
	// flap may be missed there.
	step := time.Minute
	if per := time.Duration(backtestMaxSteps) * time.Second; span/step > backtestMaxSteps {
		step = (span + per - 1) / per * time.Second
	}
	matrix, err := s.rangeMatrix(r.Context(), `ALERTS`, start, end, step)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if len(matrix) > calibrationMaxSeries {
		http.Error(w, fmt.Sprintf("%d alert series over this range is more than the %d this page reads; choose a shorter range", len(matrix), calibrationMaxSeries), http.StatusBadRequest)
		return
	}
	writeJSON(w, calibrationResponse{From: start, To: end, Step: step.Seconds(), FlapsCounted: step <= time.Minute,
		Rules: s.calibrate(matrix, start, end, step)})
}

func (s *Server) calibrate(matrix []matrixSeries, start, end time.Time, step time.Duration) []ruleCalibration {
	// Each alert's timeline: per step, pending or firing.
	type timeline map[int]byte
	byRule := map[string]map[string]timeline{}
	for _, m := range matrix {
		name, state := m.labels["alertname"], m.labels["alertstate"]
		if name == "" || (state != "firing" && state != "pending") {
			continue
		}
		key := alertKey(m.labels)
		if byRule[name] == nil {
			byRule[name] = map[string]timeline{}
		}
		tl := byRule[name][key]
		if tl == nil {
			tl = timeline{}
			byRule[name][key] = tl
		}
		for _, p := range m.points {
			i := int(p.t.Sub(start) / step)
			if state == "firing" || tl[i] == 0 {
				tl[i] = state[0]
			}
		}
	}
	steps := int(end.Sub(start)/step) + 1
	days := end.Sub(start).Hours() / 24

	var out []ruleCalibration
	seen := map[string]bool{}
	for _, g := range s.rules.Status() {
		for _, rs := range g.Rules {
			if rs.Type != "alerting" || seen[rs.Name] {
				continue
			}
			seen[rs.Name] = true
			c := ruleCalibration{Alert: rs.Name, Group: g.Name, Type: g.Type, Severity: rs.Labels["severity"],
				Query: rs.Query, For: rs.Duration, KeepFiringFor: rs.KeepFiringFor, Interval: g.Interval, Health: rs.Health, Error: rs.LastError, Verdicts: []string{}}
			if c.Type == "" {
				c.Type = "metrics"
			}
			any := make([]bool, steps)
			var lengths []float64
			for _, tl := range byRule[rs.Name] {
				fired := false
				run, prev := 0, byte(0)
				closeRun := func(i int) {
					if run > 0 {
						d := time.Duration(run) * step
						c.Firings++
						c.FiringSeconds += d.Seconds()
						lengths = append(lengths, d.Seconds())
						if d < calibrationFlap && step <= time.Minute {
							c.Flaps++
						}
						if t := start.Add(time.Duration(i) * step); t.After(c.LastFiring) {
							c.LastFiring = t
						}
					}
					run = 0
				}
				for i := 0; i <= steps; i++ {
					st := tl[i] // 0 past the end closes the last run
					if st == 'f' {
						fired = true
						run++
						if i < steps {
							any[i] = true
						}
					} else {
						closeRun(i)
					}
					if prev == 'p' && st == 0 && i < steps { // pending, then gone
						c.Blips++
					}
					prev = st
				}
				if fired {
					c.Series++
				}
			}
			n := 0
			for _, a := range any {
				if a {
					n++
				}
			}
			c.Share = float64(n) / float64(steps)
			if len(lengths) > 0 {
				sort.Float64s(lengths)
				c.Median = lengths[len(lengths)/2]
			}
			if c.Health == "err" || c.Error != "" {
				c.Verdicts = append(c.Verdicts, "failing")
			}
			switch {
			case c.Share > calibrationAlwaysShare:
				c.Verdicts = append(c.Verdicts, "always")
			case days > 0 && float64(c.Firings)/days > calibrationNoisyPerDay:
				c.Verdicts = append(c.Verdicts, "noisy")
			}
			// A log rule's firings are events, short by nature.
			if c.Type == "metrics" && c.Flaps >= 3 && c.Flaps*2 >= c.Firings {
				c.Verdicts = append(c.Verdicts, "flapping")
			}
			if c.Firings == 0 {
				c.Verdicts = append(c.Verdicts, "never")
			}
			out = append(out, c)
		}
	}
	// The worst first: failing, then by firings.
	rank := func(c ruleCalibration) int {
		switch {
		case slices.Contains(c.Verdicts, "failing"):
			return 0
		case slices.Contains(c.Verdicts, "always"), slices.Contains(c.Verdicts, "noisy"), slices.Contains(c.Verdicts, "flapping"):
			return 1
		case slices.Contains(c.Verdicts, "never"):
			return 3
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := rank(out[i]), rank(out[j]); a != b {
			return a < b
		}
		if out[i].Firings != out[j].Firings {
			return out[i].Firings > out[j].Firings
		}
		return out[i].Alert < out[j].Alert
	})
	return out
}

// alertKey is an alert's labels without its state, so its pending and
// firing series are one timeline.
func alertKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if k != "alertstate" && k != "__name__" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(0)
		b.WriteString(labels[k])
		b.WriteByte(0)
	}
	return b.String()
}
