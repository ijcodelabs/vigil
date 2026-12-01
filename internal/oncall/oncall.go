// Package oncall works out who is on call: schedules made of rotation
// layers and overrides. It only computes; the server stores schedules,
// shows them and puts the names on alerts.
//
// A layer rotates through its people: daily or weekly at a local time of
// day in the schedule's time zone (so a handoff stays at 09:00 across
// daylight saving), or every N hours. Layers are listed bottom first; at
// any moment the top layer that has someone wins (a weekend layer over a
// weekday one). An override puts one person on call for a stretch, over
// every layer; of overlapping overrides the one made last wins.
package oncall

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// Schedule is one rotation and the alerts it is for.
type Schedule struct {
	Name     string   `json:"name"`
	Title    string   `json:"title"`
	TZ       string   `json:"tz"`                 // Europe/Zagreb; empty: UTC
	Matchers []string `json:"matchers,omitempty"` // which alerts it covers; empty: all
	Layers   []Layer  `json:"layers"`
	// Page is the lowest severity that pages the person on call: warning
	// or critical; empty pages nobody (the name is still on the alerts).
	Page string `json:"page,omitempty"`
	// PageSince is when paging was switched on: alerts that started
	// before it do not page, so turning it on does not page for
	// everything already firing. Set by the server.
	PageSince *time.Time `json:"page_since,omitempty"`
	// Escalation pages more people when nobody acknowledges a page.
	Escalation *Escalation `json:"escalation,omitempty"`
}

// Escalation: when a page is not acknowledged within After minutes, page
// Users and whoever is on call on Schedule; Repeat times more, every
// After minutes, while it stays unacknowledged.
type Escalation struct {
	After    int      `json:"after"` // minutes
	Users    []string `json:"users,omitempty"`
	Schedule string   `json:"schedule,omitempty"`
	Repeat   int      `json:"repeat,omitempty"`
}

var severities = []string{"info", "warning", "critical"}

// Pages says whether an alert of this severity pages under the schedule.
// An alert without a known severity counts as a warning.
func (s *Schedule) Pages(severity string) bool {
	if s.Page == "" {
		return false
	}
	i := slices.Index(severities, severity)
	if i < 0 {
		i = 1
	}
	return i >= slices.Index(severities, s.Page)
}

// Layer is one rotation of people.
type Layer struct {
	Name     string   `json:"name,omitempty"`
	Users    []string `json:"users"`
	Rotation string   `json:"rotation"`        // daily, weekly or hours
	Hours    int      `json:"hours,omitempty"` // with rotation hours: the shift length
	Start    string   `json:"start"`           // 2026-12-07: the first shift starts this day at Handoff; a weekly one hands off on its weekday
	Handoff  string   `json:"handoff"`         // 09:00, local to the schedule's time zone
	// Only these weekdays (mon, tue, ...), counted by the day a shift
	// starts: a weekend layer is [sat, sun]. Empty: every day.
	Days []string `json:"days,omitempty"`
}

// Override puts one person on call for a while.
type Override struct {
	ID    int64     `json:"id"`
	User  string    `json:"user"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Note  string    `json:"note,omitempty"`
	By    string    `json:"by,omitempty"`
}

// Shift is a stretch of time with one person on call ("" for nobody).
type Shift struct {
	User     string    `json:"user"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Layer    string    `json:"layer,omitempty"` // which layer, or "override"
	Override int64     `json:"override,omitempty"`
}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Check normalises a schedule and says what is wrong with it. known says
// whether a user name exists.
func (s *Schedule) Check(known func(string) bool) error {
	s.Title, s.TZ = strings.TrimSpace(s.Title), strings.TrimSpace(s.TZ)
	if !NameRe.MatchString(s.Name) {
		return errors.New("name is lowercase letters, digits, '.', '_' and '-'")
	}
	if s.Title == "" {
		s.Title = s.Name
	}
	if _, err := time.LoadLocation(s.TZ); err != nil {
		return fmt.Errorf("tz %q is not a time zone (like Europe/Zagreb)", s.TZ)
	}
	if s.Page != "" && s.Page != "warning" && s.Page != "critical" {
		return errors.New("page is warning, critical or empty (no paging)")
	}
	if e := s.Escalation; e != nil {
		if s.Page == "" {
			return errors.New("escalation needs paging: set page first")
		}
		if e.After == 0 {
			e.After = 15
		}
		if e.After < 1 || e.After > 24*60 {
			return errors.New("escalation: after is 1 to 1440 minutes")
		}
		if e.Repeat < 0 || e.Repeat > 5 {
			return errors.New("escalation: repeat is 0 to 5")
		}
		e.Schedule = strings.TrimSpace(e.Schedule)
		if len(e.Users) == 0 && e.Schedule == "" {
			return errors.New("escalation: name people, a schedule, or both")
		}
		if e.Schedule != "" && (!NameRe.MatchString(e.Schedule) || e.Schedule == s.Name) {
			return errors.New("escalation: schedule names another schedule")
		}
		for j, u := range e.Users {
			e.Users[j] = strings.TrimSpace(u)
			if known != nil && !known(e.Users[j]) {
				return fmt.Errorf("escalation: %q is not a user of this server", e.Users[j])
			}
		}
	}
	if len(s.Layers) == 0 {
		return errors.New("a schedule needs at least one layer")
	}
	if len(s.Layers) > 10 {
		return errors.New("at most 10 layers")
	}
	for i := range s.Layers {
		l := &s.Layers[i]
		where := fmt.Sprintf("layer %d", i+1)
		if l.Name = strings.TrimSpace(l.Name); l.Name != "" {
			where = "layer " + l.Name
		}
		if len(l.Users) == 0 || len(l.Users) > 100 {
			return fmt.Errorf("%s: one to 100 people", where)
		}
		for j, u := range l.Users {
			l.Users[j] = strings.TrimSpace(u)
			if known != nil && !known(l.Users[j]) {
				return fmt.Errorf("%s: %q is not a user of this server", where, l.Users[j])
			}
		}
		switch l.Rotation {
		case "daily", "weekly":
			l.Hours = 0
		case "hours":
			if l.Hours < 1 || l.Hours > 24*28 {
				return fmt.Errorf("%s: hours is 1 to 672", where)
			}
		default:
			return fmt.Errorf("%s: rotation is daily, weekly or hours", where)
		}
		if _, err := time.Parse("2006-01-02", l.Start); err != nil {
			return fmt.Errorf("%s: start is a date like 2026-12-07", where)
		}
		if l.Handoff == "" {
			l.Handoff = "09:00"
		}
		if _, err := time.Parse("15:04", l.Handoff); err != nil {
			return fmt.Errorf("%s: handoff is a time like 09:00", where)
		}
		for j, d := range l.Days {
			l.Days[j] = strings.ToLower(strings.TrimSpace(d))
			if !slices.Contains(weekdays, l.Days[j]) {
				return fmt.Errorf("%s: %q is not a day (mon, tue, ...)", where, d)
			}
		}
	}
	return nil
}

func (s *Schedule) loc() *time.Location {
	loc, err := time.LoadLocation(s.TZ)
	if err != nil {
		return time.UTC
	}
	return loc
}

// anchor is the first shift's start, in the schedule's zone.
func (l *Layer) anchor(loc *time.Location) time.Time {
	d, _ := time.Parse("2006-01-02", l.Start)
	h, _ := time.Parse("15:04", l.Handoff)
	return time.Date(d.Year(), d.Month(), d.Day(), h.Hour(), h.Minute(), 0, 0, loc)
}

// shiftStart is the start of shift k. Daily and weekly shifts move by
// calendar days, so the handoff keeps its local time across DST.
func (l *Layer) shiftStart(a time.Time, k int) time.Time {
	switch l.Rotation {
	case "daily":
		return a.AddDate(0, 0, k)
	case "weekly":
		return a.AddDate(0, 0, 7*k)
	}
	return a.Add(time.Duration(k*l.Hours) * time.Hour)
}

// index finds the shift that holds t (k may be negative: before the start).
func (l *Layer) index(a, t time.Time) int {
	var k int
	switch l.Rotation {
	case "daily":
		k = int(t.Sub(a).Hours() / 24)
	case "weekly":
		k = int(t.Sub(a).Hours() / (24 * 7))
	default:
		k = int(t.Sub(a) / (time.Duration(l.Hours) * time.Hour))
	}
	if t.Before(a) {
		k-- // int() rounds toward zero
	}
	for l.shiftStart(a, k).After(t) {
		k--
	}
	for !l.shiftStart(a, k+1).After(t) {
		k++
	}
	return k
}

// at is who this layer has on call at t, and when that shift ends.
func (l *Layer) at(loc *time.Location, t time.Time) (string, time.Time, time.Time) {
	a := l.anchor(loc)
	k := l.index(a, t)
	start, end := l.shiftStart(a, k), l.shiftStart(a, k+1)
	if k < 0 {
		return "", start, end
	}
	if len(l.Days) > 0 && !slices.Contains(l.Days, weekdays[start.In(loc).Weekday()]) {
		return "", start, end
	}
	return l.Users[k%len(l.Users)], start, end
}

// Shifts lists who is on call from from to to, joined where the same
// person goes on (with the layer of the first stretch).
func (s *Schedule) Shifts(overrides []Override, from, to time.Time) []Shift {
	loc := s.loc()
	// Every moment someone may change: layer handoffs and override edges.
	cuts := []time.Time{from, to}
	for i := range s.Layers {
		l := &s.Layers[i]
		for t := from; t.Before(to); {
			_, _, end := l.at(loc, t)
			if end.After(from) && end.Before(to) {
				cuts = append(cuts, end)
			}
			if !end.After(t) {
				break
			}
			t = end
		}
	}
	for _, o := range overrides {
		for _, t := range []time.Time{o.Start, o.End} {
			if t.After(from) && t.Before(to) {
				cuts = append(cuts, t)
			}
		}
	}
	sort.Slice(cuts, func(i, j int) bool { return cuts[i].Before(cuts[j]) })
	var out []Shift
	for i := 0; i+1 < len(cuts); i++ {
		if !cuts[i+1].After(cuts[i]) {
			continue
		}
		sh := s.who(overrides, cuts[i])
		sh.Start, sh.End = cuts[i], cuts[i+1]
		if n := len(out); n > 0 && out[n-1].User == sh.User && out[n-1].Override == sh.Override && out[n-1].End.Equal(sh.Start) {
			out[n-1].End = sh.End
			continue
		}
		out = append(out, sh)
	}
	return out
}

// who is on call at t (Start and End are not set).
func (s *Schedule) who(overrides []Override, t time.Time) Shift {
	var best *Override
	for i := range overrides {
		o := &overrides[i]
		if !t.Before(o.Start) && t.Before(o.End) && (best == nil || o.ID > best.ID) {
			best = o
		}
	}
	if best != nil {
		return Shift{User: best.User, Layer: "override", Override: best.ID}
	}
	loc := s.loc()
	for i := len(s.Layers) - 1; i >= 0; i-- {
		l := &s.Layers[i]
		if u, _, _ := l.at(loc, t); u != "" {
			name := l.Name
			if name == "" {
				name = fmt.Sprintf("layer %d", i+1)
			}
			return Shift{User: u, Layer: name}
		}
	}
	return Shift{}
}

// Now is who is on call at t and until when that lasts (looking at most a
// month ahead).
func (s *Schedule) Now(overrides []Override, t time.Time) Shift {
	sh := s.Shifts(overrides, t, t.Add(31*24*time.Hour))
	if len(sh) == 0 {
		return Shift{Start: t}
	}
	return sh[0]
}
