package server

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestQuantileSorted(t *testing.T) {
	v := []float64{1, 2, 3, 4, 5}
	for q, want := range map[float64]float64{0: 1, 0.5: 3, 1: 5, 0.95: 4.8} {
		if got := quantileSorted(v, q); math.Abs(got-want) > 1e-9 {
			t.Errorf("q%.2f: %v, want %v", q, got, want)
		}
	}
	if quantileSorted(nil, 0.5) != 0 {
		t.Error("empty")
	}
}

// Thirty ordinary sessions and two far above them: the expensive one and the
// long one are listed with how many times the median they are; a session
// above the 95th percentile but under twice the median is not.
func TestFindOutliers(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339Nano) }
	var calls, tools, prompts []map[string]string
	add := func(id string, usd float64, n int, start, last time.Duration) {
		calls = append(calls, map[string]string{"session_id": id, "agent": "mac", "user_email": "dev@example.com",
			"usd": fmt.Sprint(usd), "calls": fmt.Sprint(n), "input": "1000", "output": "200", "cache_read": "5000", "cache_write": "0",
			"started": at(start), "last": at(last)})
		tools = append(tools, map[string]string{"session_id": id, "n": fmt.Sprint(n)})
		prompts = append(prompts, map[string]string{"session_id": id, "n": "2"})
	}
	for i := 0; i < 30; i++ {
		day := time.Duration(i+1) * 24 * time.Hour
		add(fmt.Sprintf("usual-%d", i), 1+float64(i%5)*0.1, 10, day+30*time.Minute, day) // 1.0-1.4 USD, 30 min
	}
	add("costly", 12, 10, 2*time.Hour, 5*time.Minute) // 10x the cost, still going
	add("long", 1.2, 10, 20*time.Hour, 10*time.Hour)  // 20x the length
	add("old-costly", 15, 10, 20*24*time.Hour, 19*24*time.Hour)
	calls = append(calls, map[string]string{"session_id": "", "usd": "99"}) // no session id: ignored

	sessions := sessionRows(calls, tools, prompts)
	if len(sessions) != 33 {
		t.Fatalf("%d sessions", len(sessions))
	}
	b := baselineOf(sessions)
	if !b.Enough || b.Measures["cost_usd"].Median != 1.2 {
		t.Fatalf("baseline: %+v", b)
	}
	list := findOutliers(b, sessions, now.Add(-24*time.Hour), now, now)
	got := map[string]SessionOutlier{}
	for _, o := range list {
		got[o.Session] = o
	}
	if len(list) != 2 || list[0].Session != "long" {
		t.Fatalf("outliers: %+v", list)
	}
	c := got["costly"]
	if !c.Running || len(c.Measures) == 0 || c.Measures[0].Measure != "cost_usd" || math.Abs(c.Measures[0].Times-10) > 1e-9 {
		t.Errorf("costly: %+v", c)
	}
	if l := got["long"]; l.Running || l.Measures[0].Measure != "duration_seconds" || math.Abs(l.Times-20) > 1e-9 {
		t.Errorf("long: %+v", l)
	}
	// Too few sessions: nothing is unusual.
	if few := sessionRows(calls[:5], nil, nil); findOutliers(baselineOf(few), few, now.Add(-90*24*time.Hour), now, now) != nil {
		t.Error("outliers from five sessions")
	}
}

func TestRunningCostSamples(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	rows := []map[string]string{
		{"session_id": "a", "agent": "mac", "user_email": "dev@example.com", "usd": "3.5", "last": now.Add(-time.Minute).Format(time.RFC3339Nano)},
		{"session_id": "b", "agent": "mac", "usd": "9", "last": now.Add(-time.Hour).Format(time.RFC3339Nano)},
	}
	s := runningCostSamples(rows, now)
	if len(s) != 1 || s[0].Labels["session_id"] != "a" || s[0].Value != 3.5 || s[0].Labels["tool"] != "claude_code" {
		t.Errorf("%+v", s)
	}
}
