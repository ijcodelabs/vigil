package server

import (
	"testing"
	"time"
)

func TestMaintenanceOccurrence(t *testing.T) {
	zagreb, _ := time.LoadLocation("Europe/Zagreb")
	ts := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, zagreb); return v }
	p := func(t time.Time) *time.Time { return &t }

	once := Maintenance{Title: "db upgrade", Matchers: []string{"agent=db-1"}, Start: p(ts("2026-11-29 22:00")), End: p(ts("2026-11-30 01:00"))}
	for _, c := range []struct {
		now            string
		active, ok     bool
		start, endWant string
	}{
		{"2026-11-29 21:00", false, true, "2026-11-29 22:00", "2026-11-30 01:00"},
		{"2026-11-29 23:30", true, true, "2026-11-29 22:00", "2026-11-30 01:00"},
		{"2026-11-30 01:00", false, false, "", ""},
	} {
		s, e, active, ok := once.occurrence(ts(c.now))
		if active != c.active || ok != c.ok || (ok && (!s.Equal(ts(c.start)) || !e.Equal(ts(c.endWant)))) {
			t.Errorf("one-off at %s: %v %v %v %v", c.now, s, e, active, ok)
		}
	}

	// Sundays at 23:00 for 2h, Zagreb time: runs across midnight into Monday.
	weekly := Maintenance{Title: "backups", Matchers: []string{"agent=nas"}, Weekly: &Weekly{Days: []string{"sun"}, At: "23:00", Duration: "2h", TZ: "Europe/Zagreb"}}
	if _, err := weekly.check(); err != nil {
		t.Fatal(err)
	}
	s, e, active, ok := weekly.occurrence(ts("2026-11-30 00:30")) // Monday 00:30, inside Sunday's run
	if !ok || !active || !s.Equal(ts("2026-11-29 23:00")) || !e.Equal(ts("2026-11-30 01:00")) {
		t.Errorf("across midnight: %v %v %v %v", s, e, active, ok)
	}
	s, _, active, _ = weekly.occurrence(ts("2026-11-30 02:00")) // after it: next Sunday
	if active || !s.Equal(ts("2026-12-06 23:00")) {
		t.Errorf("next run: %v %v", s, active)
	}
	st := weekly.withState(ts("2026-11-29 23:30"))
	if !st.Active || st.ActiveTill == nil || st.Next == nil || !st.Next.Equal(ts("2026-12-06 23:00")) {
		t.Errorf("state while running: %+v", st)
	}

	for _, bad := range []Maintenance{
		{Matchers: []string{"agent=x"}, Start: p(ts("2026-11-29 22:00")), End: p(ts("2026-11-29 23:00"))}, // no title
		{Title: "x", Start: p(ts("2026-11-29 22:00")), End: p(ts("2026-11-29 23:00"))},                    // no matcher
		{Title: "x", Matchers: []string{"agent x"}, Start: p(ts("2026-11-29 22:00")), End: p(ts("2026-11-29 23:00"))},
		{Title: "x", Matchers: []string{"agent=x"}, Start: p(ts("2026-11-29 22:00")), End: p(ts("2026-11-29 21:00"))},
		{Title: "x", Matchers: []string{"agent=x"}, Weekly: &Weekly{Days: []string{"monday"}, At: "03:00", Duration: "1h"}},
		{Title: "x", Matchers: []string{"agent=x"}, Weekly: &Weekly{Days: []string{"mon"}, At: "3am", Duration: "1h"}},
		{Title: "x", Matchers: []string{"agent=x"}, Weekly: &Weekly{Days: []string{"mon"}, At: "03:00", Duration: "200h"}},
		{Title: "x", Matchers: []string{"agent=x"}, Weekly: &Weekly{Days: []string{"mon"}, At: "03:00", Duration: "1h", TZ: "Mars/Base"}},
	} {
		if _, err := bad.check(); err == nil {
			t.Errorf("accepted: %+v", bad)
		}
	}
}
