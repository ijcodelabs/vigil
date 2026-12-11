package server

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestReportNextRun(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no time zone data:", err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, berlin)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Local times: the zone's abbreviation for an hour that happens twice
	// is up to the time package, and either is fine as long as it is once.
	fmtB := func(v time.Time) string { return v.In(berlin).Format("2006-01-02 15:04") }
	cases := []struct {
		name  string
		sch   ReportSchedule
		after string
		want  []string // the next due times, one after another
	}{
		{"daily, later today then tomorrow", ReportSchedule{Every: "daily", Hour: 8, Zone: "Europe/Berlin"}, "2026-12-11 07:59",
			[]string{"2026-12-11 08:00", "2026-12-12 08:00"}},
		{"daily at the due time itself is the next day", ReportSchedule{Every: "daily", Hour: 8, Zone: "Europe/Berlin"}, "2026-12-11 08:00",
			[]string{"2026-12-12 08:00"}},
		// Clocks go forward on 29 March 2026: 08:00 stays 08:00 local.
		{"daily across spring DST", ReportSchedule{Every: "daily", Hour: 8, Zone: "Europe/Berlin"}, "2026-03-28 09:00",
			[]string{"2026-03-29 08:00", "2026-03-30 08:00"}},
		// 02:00 does not exist that day: the zone's rules move it to 03:00.
		{"an hour the clock skips", ReportSchedule{Every: "daily", Hour: 2, Zone: "Europe/Berlin"}, "2026-03-28 12:00",
			[]string{"2026-03-29 03:00", "2026-03-30 02:00"}},
		// Clocks go back on 25 October 2026: 02:00 happens twice, sent once.
		{"an hour that happens twice", ReportSchedule{Every: "daily", Hour: 2, Zone: "Europe/Berlin"}, "2026-10-24 12:00",
			[]string{"2026-10-25 02:00", "2026-10-26 02:00"}},
		{"weekly on Monday", ReportSchedule{Every: "weekly", Weekday: 1, Hour: 9, Zone: "Europe/Berlin"}, "2026-12-11 10:00",
			[]string{"2026-12-14 09:00", "2026-12-21 09:00"}},
		{"monthly from the 31st, over a year end", ReportSchedule{Every: "monthly", Hour: 6, Zone: "Europe/Berlin"}, "2026-12-31 23:00",
			[]string{"2027-01-01 06:00", "2027-02-01 06:00", "2027-03-01 06:00"}},
		{"monthly on the 1st after the hour", ReportSchedule{Every: "monthly", Hour: 6, Zone: "Europe/Berlin"}, "2026-01-01 06:30",
			[]string{"2026-02-01 06:00"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cur := at(c.after)
			for _, want := range c.want {
				cur = c.sch.nextRun(cur)
				if got := fmtB(cur); got != want {
					t.Fatalf("got %s, want %s", got, want)
				}
			}
		})
	}
	// In UTC, a zone without daylight saving: always the same instant of the day.
	u := ReportSchedule{Every: "daily", Hour: 23, Zone: "UTC"}
	if got := u.nextRun(time.Date(2026, 3, 29, 0, 30, 0, 0, berlin)); !got.Equal(time.Date(2026, 3, 29, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("UTC: %s", got)
	}
}

func TestReportCheck(t *testing.T) {
	dash := func(string) (*Dashboard, error) {
		return &Dashboard{Title: "Hosts", Variables: []Variable{{Name: "agent", Label: "agent"}}}, nil
	}
	good := ReportSchedule{Kind: "dashboard", Dashboard: "hosts", Every: "weekly", Weekday: 1, Hour: 8, Zone: "Europe/Berlin",
		To: []string{"Ops <ops@example.com>", "ops@example.com", "b@example.com"}, Variables: map[string]string{"agent": "web-01"}}
	if err := good.check(dash); err != nil {
		t.Fatal(err)
	}
	if len(good.To) != 2 || good.To[0] != "ops@example.com" || good.Last != 86400 {
		t.Errorf("normalised: %+v", good)
	}
	for name, change := range map[string]func(*ReportSchedule){
		"unknown variable":    func(r *ReportSchedule) { r.Variables = map[string]string{"host": "x"} },
		"value with newline":  func(r *ReportSchedule) { r.Variables = map[string]string{"agent": "a\nb"} },
		"no recipient":        func(r *ReportSchedule) { r.To = nil },
		"bad recipient":       func(r *ReportSchedule) { r.To = []string{"nobody"} },
		"too many recipients": func(r *ReportSchedule) { r.To = strings.Split(strings.Repeat("a@example.com,", 21), ",")[:21] },
		"hour":                func(r *ReportSchedule) { r.Hour = 24 },
		"zone":                func(r *ReportSchedule) { r.Zone = "Mars/Olympus" },
		"every":               func(r *ReportSchedule) { r.Every = "hourly" },
		"range":               func(r *ReportSchedule) { r.Last = 5 },
		"subject":             func(r *ReportSchedule) { r.Subject = "a\r\nBcc: x@example.com" },
		"kind":                func(r *ReportSchedule) { r.Kind = "logs" },
	} {
		r := good
		r.To = append([]string(nil), good.To...)
		change(&r)
		if err := r.check(dash); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReportFormatting(t *testing.T) {
	for _, c := range []struct {
		v    float64
		unit string
		want string
	}{
		{1234.5678, "", "1.23 k"}, {12.5, "", "12.5"}, {0.000012, "", "1.200e-05"}, {1536, "bytes", "1.5 KiB"},
		{512, "bytes", "512 B"}, {93.456, "percent", "93.5%"}, {0.25, "ratio", "25.0%"}, {0.0042, "seconds", "4.20 ms"},
		{90, "seconds", "90 s"}, {5400, "seconds", "90.0 min"}, {9000, "seconds", "2.5 h"}, {1, "yesno", "yes"}, {math.NaN(), "", "–"}, {1500, "ms", "1.50 s"},
	} {
		if got := fmtUnit(c.v, c.unit); got != c.want {
			t.Errorf("fmtUnit(%v, %q) = %q, want %q", c.v, c.unit, got, c.want)
		}
	}
	if got := fmtNum(1234567.891); got != "1,234,567.89" {
		t.Errorf("fmtNum: %s", got)
	}
	if got := sparkline([]float64{0, 1, 2, 3, 4, 5, 6, 7}, 24); got != "▁▂▃▄▅▆▇█" {
		t.Errorf("sparkline: %s", got)
	}
	if got := sparkline([]float64{3, 3, 3}, 24); got != "▁▁▁" {
		t.Errorf("flat sparkline: %s", got)
	}
	vars := []Variable{{Name: "agent", Label: "agent"}, {Name: "job", Label: "job"}}
	got := fillQuery(`sum(rate(x{agent=~"$agent",job=~"$job",other="$other"}[$__range])) / $__range_s`, vars,
		map[string]string{"agent": "web-01"}, 2*time.Hour)
	if got != `sum(rate(x{agent=~"web-01",job=~".*",other="$other"}[7200s])) / 7200` {
		t.Errorf("fillQuery: %s", got)
	}
}

// A failed send is tried again up to three times; then its due time is
// given up and the next one waited for.
func TestReportRetries(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := initReports(st.db); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	id, err := st.AddReportSchedule(ReportSchedule{Kind: "slo", Every: "daily", Hour: 8, Zone: "UTC", To: []string{"a@example.com"}}, "admin", created)
	if err != nil {
		t.Fatal(err)
	}
	slot := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	row := func() scheduleRow {
		list, _ := st.ReportSchedules()
		return list[0]
	}
	for i := 1; i <= 2; i++ {
		st.reportSent(id, slot, slot.Add(time.Duration(i)*time.Minute), errors.New("relay down"))
		if r := row(); r.tries != i || !r.lastSlot.Equal(created) || r.LastError != "relay down" {
			t.Fatalf("after %d failures: tries %d, slot %s, %q", i, r.tries, r.lastSlot, r.LastError)
		}
	}
	st.reportSent(id, slot, slot.Add(3*time.Minute), errors.New("relay down"))
	if r := row(); r.tries != 0 || !r.lastSlot.Equal(slot) {
		t.Errorf("after 3 failures: tries %d, slot %s", r.tries, r.lastSlot)
	}
	next := slot.Add(24 * time.Hour)
	st.reportSent(id, next, next, nil)
	if r := row(); r.LastError != "" || r.LastSent == nil || !r.lastSlot.Equal(next) {
		t.Errorf("after a send: %+v", r)
	}
}

func TestSLOReportPanel(t *testing.T) {
	ach, met, used := 99.5, false, 1.25
	ach2, met2, used2 := 99.99, true, 0.1
	rep := &SLOReport{Period: "2026-11", SLOs: []SLOReportRow{
		{Name: "checkout", Service: "shop-api", Objective: 99.9, Achieved: &ach, Met: &met, BudgetUsed: &used, Bad: 1234, Coverage: 1,
			WorstDay: &SLOReportDay{Day: "2026-11-14", Achieved: 97.5}, Incidents: []SLOReportIncident{{}, {}}, ObjectiveChanged: true},
		{Name: "login", Objective: 99.9, Achieved: &ach2, Met: &met2, BudgetUsed: &used2, Coverage: 0.5},
		{Name: "quiet", Objective: 99, Coverage: 1},
	}}
	p := sloReportPanel(rep)
	text := func(r []cellView) string {
		var parts []string
		for _, c := range r {
			parts = append(parts, c.Text)
		}
		return strings.Join(parts, "|")
	}
	want := []string{
		"checkout|shop-api|99.900% *|99.500%|missed|125.0%|1,234|2026-11-14 (97.500%)|2|100.0%",
		"login||99.900%|99.990%|met|10.0%|0||0|50.0%",
		"quiet||99.000%|–|no events|–|0||0|100.0%",
	}
	for i, w := range want {
		if got := text(p.Rows[i]); got != w {
			t.Errorf("row %d: %s, want %s", i, got, w)
		}
	}
	if p.Rows[0][4].Color != levelBad || p.Rows[1][4].Color != levelOK {
		t.Error("met and missed are not coloured")
	}
}
