package oncall

import (
	"strings"
	"testing"
	"time"
)

func at(t *testing.T, loc *time.Location, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWeeklyRotationKeepsLocalHandoffAcrossDST(t *testing.T) {
	zg, _ := time.LoadLocation("Europe/Zagreb")
	s := Schedule{Name: "ops", TZ: "Europe/Zagreb", Layers: []Layer{
		{Users: []string{"ana", "ben", "cid"}, Rotation: "weekly", Start: "2027-03-15", Handoff: "09:00"}, // a Monday
	}}
	if err := s.Check(nil); err != nil {
		t.Fatal(err)
	}
	for when, want := range map[string]string{
		"2027-03-15 08:59": "",    // before the first shift
		"2027-03-15 09:00": "ana", // first week
		"2027-03-22 08:59": "ana",
		"2027-03-22 09:00": "ben",
		"2027-03-29 09:00": "cid", // the week after the clocks go forward (28 March)
		"2027-04-05 09:00": "ana", // round again
		"2027-04-05 08:30": "cid",
	} {
		if got := s.who(nil, at(t, zg, when)).User; got != want {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	// The handoff after DST is still 09:00 local, so 07:00 UTC, not 08:00.
	now := s.Now(nil, at(t, zg, "2027-03-29 10:00"))
	if now.User != "cid" || !now.End.Equal(at(t, zg, "2027-04-05 09:00")) {
		t.Errorf("now: %+v", now)
	}
}

func TestLayersAndOverrides(t *testing.T) {
	s := Schedule{Name: "ops", Layers: []Layer{
		{Name: "weekdays", Users: []string{"ana", "ben"}, Rotation: "daily", Start: "2027-01-04", Handoff: "08:00"},
		{Name: "weekend", Users: []string{"cid"}, Rotation: "daily", Start: "2027-01-01", Handoff: "08:00", Days: []string{"sat", "sun"}},
	}}
	if err := s.Check(func(u string) bool { return u != "nobody" }); err != nil {
		t.Fatal(err)
	}
	u := time.UTC
	// Mon 4 Jan ana, Tue ben, ... Sat 9 Jan the weekend layer.
	if got := s.who(nil, at(t, u, "2027-01-05 12:00")).User; got != "ben" {
		t.Errorf("Tuesday: %s", got)
	}
	sat := s.who(nil, at(t, u, "2027-01-09 12:00"))
	if sat.User != "cid" || sat.Layer != "weekend" {
		t.Errorf("Saturday: %+v", sat)
	}
	// Ben swaps Tuesday afternoon with Ana; a later override wins.
	ov := []Override{
		{ID: 1, User: "ana", Start: at(t, u, "2027-01-05 12:00"), End: at(t, u, "2027-01-05 20:00")},
		{ID: 2, User: "cid", Start: at(t, u, "2027-01-05 18:00"), End: at(t, u, "2027-01-05 19:00")},
	}
	sh := s.Shifts(ov, at(t, u, "2027-01-05 08:00"), at(t, u, "2027-01-06 08:00"))
	var got []string
	for _, x := range sh {
		got = append(got, x.Start.Format("15:04")+" "+x.User)
	}
	want := "08:00 ben,12:00 ana,18:00 cid,19:00 ana,20:00 ben"
	if strings.Join(got, ",") != want {
		t.Errorf("shifts: %s, want %s", strings.Join(got, ","), want)
	}
	if sh[1].Layer != "override" || sh[1].Override != 1 {
		t.Errorf("override shift: %+v", sh[1])
	}

	s.Layers[0].Users = append(s.Layers[0].Users, "nobody")
	if err := s.Check(func(u string) bool { return u != "nobody" }); err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Errorf("unknown user: %v", err)
	}
}

func TestHourlyRotationAndJoining(t *testing.T) {
	s := Schedule{Name: "x", Layers: []Layer{{Users: []string{"ana"}, Rotation: "hours", Hours: 12, Start: "2027-01-01", Handoff: "06:00"}}}
	if err := s.Check(nil); err != nil {
		t.Fatal(err)
	}
	// One person: back-to-back shifts join into one stretch.
	sh := s.Shifts(nil, at(t, time.UTC, "2027-01-02 00:00"), at(t, time.UTC, "2027-01-04 00:00"))
	if len(sh) != 1 || sh[0].User != "ana" {
		t.Errorf("one person: %+v", sh)
	}
	s.Layers[0].Users = []string{"ana", "ben"}
	if got := s.who(nil, at(t, time.UTC, "2027-01-01 18:00")).User; got != "ben" {
		t.Errorf("second 12h shift: %s", got)
	}
}

func TestCheckRefuses(t *testing.T) {
	for _, s := range []Schedule{
		{Name: "Bad Name", Layers: []Layer{{Users: []string{"a"}, Rotation: "daily", Start: "2027-01-01"}}},
		{Name: "x", TZ: "Mars/Olympus", Layers: []Layer{{Users: []string{"a"}, Rotation: "daily", Start: "2027-01-01"}}},
		{Name: "x"},
		{Name: "x", Layers: []Layer{{Users: []string{"a"}, Rotation: "monthly", Start: "2027-01-01"}}},
		{Name: "x", Layers: []Layer{{Users: []string{"a"}, Rotation: "hours", Start: "2027-01-01"}}},
		{Name: "x", Layers: []Layer{{Users: []string{"a"}, Rotation: "daily", Start: "1 Jan"}}},
		{Name: "x", Layers: []Layer{{Users: []string{"a"}, Rotation: "daily", Start: "2027-01-01", Handoff: "9am"}}},
		{Name: "x", Layers: []Layer{{Users: []string{"a"}, Rotation: "daily", Start: "2027-01-01", Days: []string{"funday"}}}},
		{Name: "x", Layers: []Layer{{Rotation: "daily", Start: "2027-01-01"}}},
	} {
		if err := s.Check(nil); err == nil {
			t.Errorf("accepted: %+v", s)
		}
	}
}
