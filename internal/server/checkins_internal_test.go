package server

import (
	"testing"
	"time"
)

func TestCheckinState(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	base := Checkin{Name: "backup", Interval: 3600, Grace: 300, Severity: "warning", Created: t0}
	for _, c := range []struct {
		name string
		c    Checkin
		now  time.Duration
		want string
	}{
		{"never called, in time", base, 30 * time.Minute, "new"},
		{"never called, past interval + grace", base, 66 * time.Minute, "late"},
		{"done ok", with(base, func(c *Checkin) { c.LastDone, c.DoneResult = at(0), "ok" }), 50 * time.Minute, "ok"},
		{"done ok long ago", with(base, func(c *Checkin) { c.LastDone, c.DoneResult = at(0), "ok" }), 2 * time.Hour, "late"},
		{"started, not done", with(base, func(c *Checkin) { c.LastDone, c.DoneResult, c.LastStart = at(0), "ok", at(time.Hour) }), 62 * time.Minute, "running"},
		{"started and hung", with(base, func(c *Checkin) { c.LastDone, c.DoneResult, c.LastStart = at(0), "ok", at(time.Hour) }), 3 * time.Hour, "late"},
		{"failed stays failed", with(base, func(c *Checkin) { c.LastDone, c.DoneResult = at(0), "fail" }), 5 * time.Hour, "failed"},
		{"failed, restarted", with(base, func(c *Checkin) { c.LastDone, c.DoneResult, c.LastStart = at(0), "fail", at(time.Hour) }), 61 * time.Minute, "failed"},
	} {
		if got := c.c.withState(t0.Add(c.now)).State; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	// Every state is written, one of them 1, so a recovery shows at once.
	samples := checkinSamples([]Checkin{with(base, func(c *Checkin) { c.LastDone, c.DoneResult = at(0), "fail" })}, t0.Add(time.Minute))
	ones := 0
	for _, s := range samples {
		if s.Name == "vigil_checkin_state" {
			if s.Labels["severity"] != "warning" || s.Labels["checkin"] != "backup" {
				t.Errorf("labels: %v", s.Labels)
			}
			if s.Value == 1 {
				ones++
				if s.Labels["state"] != "failed" {
					t.Errorf("the 1 is %s", s.Labels["state"])
				}
			}
		}
	}
	if ones != 1 || len(samples) != len(checkinStates)+1 {
		t.Errorf("%d samples, %d set: %v", len(samples), ones, samples)
	}
}

func with(c Checkin, f func(*Checkin)) Checkin { f(&c); return c }
