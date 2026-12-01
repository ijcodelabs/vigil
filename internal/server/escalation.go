package server

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/incidents"
	"github.com/ijcodelabs/vigil/internal/oncall"
)

// Escalation (step 3 of on-call): when the person paged does not
// acknowledge (the incident's "I'm on it") within a schedule's
// escalation.after minutes, the people it names and whoever is on call on
// the schedule it names are paged; again every `after` minutes, `repeat`
// times, while it stays unacknowledged and firing. Anyone with the
// acknowledge link can also escalate at once. Each level is recorded like
// a page, under the first page's key plus "|esc<level>".

func initEscalation(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS oncall_escalate_now (incident_key TEXT PRIMARY KEY, at INTEGER NOT NULL, by TEXT NOT NULL DEFAULT '')`)
	return err
}

// PageSentAt is when the page under key was recorded.
func (s *Store) PageSentAt(key string) (time.Time, bool) {
	var sent int64
	err := s.db.QueryRow(`SELECT sent FROM oncall_pages WHERE key = ?`, key).Scan(&sent)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sent, 0), true
}

func (s *Store) RequestEscalation(incidentKey, by string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO oncall_escalate_now (incident_key, at, by) VALUES (?, ?, ?)
		ON CONFLICT(incident_key) DO UPDATE SET at = excluded.at, by = excluded.by`, incidentKey, at.Unix(), by)
	return err
}

func (s *Store) EscalationRequested(incidentKey string) (time.Time, string, bool) {
	var at int64
	var by string
	err := s.db.QueryRow(`SELECT at, by FROM oncall_escalate_now WHERE incident_key = ?`, incidentKey).Scan(&at, &by)
	if err != nil {
		return time.Time{}, "", false
	}
	return time.Unix(at, 0), by, true
}

// escalationTargets are the people a level pages: the named ones and
// whoever is on call on the named schedule, each once.
func escalationTargets(st *oncallState, e *oncall.Escalation, now time.Time) []string {
	out := slices.Clone(e.Users)
	if e.Schedule != "" {
		for _, sc := range st.schedules {
			if sc.Name == e.Schedule {
				if u := sc.Now(st.overrides[sc.Name], now).User; u != "" {
					out = append(out, u)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// escalateOnce sends every escalation that is due: at most one level per
// alert and schedule each look.
func (s *Server) escalateOnce(ctx context.Context, st *oncallState, alerts []alerting.ActiveAlert, now time.Time) {
	for _, a := range alerts {
		if a.Silenced {
			continue
		}
		for i, sc := range st.schedules {
			e := sc.Escalation
			if e == nil || !sc.Pages(a.Labels["severity"]) || (len(sc.Matchers) > 0 && !alerting.Matches(st.matchers[i], a.Labels)) {
				continue
			}
			key0 := pageKey(sc.Name, a)
			last, paged := s.store.PageSentAt(key0)
			if !paged {
				continue // not paged (yet): nothing to escalate
			}
			incKey := incidents.FromAlert(a).Key
			acked := false
			if in, err := s.incidents.ByKey(ctx, incKey); err == nil && in.State != incidents.StateResolved && in.AckBy != "" {
				acked = true
			}
			reqAt, reqBy, requested := s.store.EscalationRequested(incKey)
			level := 1
			for ; level <= 1+e.Repeat; level++ {
				t, sent := s.store.PageSentAt(fmt.Sprintf("%s|esc%d", key0, level))
				if !sent {
					break
				}
				last = t
			}
			if level > 1+e.Repeat {
				continue // every level sent
			}
			forced := requested && reqAt.After(last) // asked after the last page or level went out
			due := now.Sub(last) >= time.Duration(e.After)*time.Minute
			if !forced && (acked || !due) {
				continue
			}
			s.sendEscalation(ctx, st, sc, a, level, now, forced, reqBy)
		}
	}
}

func (s *Server) sendEscalation(ctx context.Context, st *oncallState, sc oncall.Schedule, a alerting.ActiveAlert, level int, now time.Time, forced bool, by string) {
	e := sc.Escalation
	targets := escalationTargets(st, e, now)
	why := fmt.Sprintf("nobody acknowledged it within %d minutes", e.After)
	if forced {
		why = "escalated by " + by
	}
	subject, body := pageText([]pending{{sched: sc, alert: a}})
	subject = strings.Replace(subject, "[vigil] ", "[vigil] Escalated: ", 1)
	body = fmt.Sprintf("Escalated to you (level %d): %s.\n%s", level, why, strings.TrimPrefix(body, "You are on call ("+sc.Title+").\n"))
	var parts []string
	ok := false
	for _, u := range targets {
		c, err := s.store.UserContacts(u)
		if err != nil {
			parts = append(parts, u+": "+err.Error())
			continue
		}
		res, delivered := s.deliver(ctx, c, subject, body)
		parts = append(parts, u+": "+res)
		ok = ok || delivered
	}
	result := strings.Join(parts, " · ")
	if len(targets) == 0 {
		result = "nobody to escalate to"
	}
	// Nothing got through: try again at each look for ten minutes.
	if !ok && len(targets) > 0 && !forced && now.Sub(s.escalationDue(sc, a, level)) < 10*time.Minute {
		s.log.Warn("escalation not delivered, trying again", "schedule", sc.Name, "level", level, "result", result)
		return
	}
	s.store.RecordPage(fmt.Sprintf("%s|esc%d", pageKey(sc.Name, a), level), Page{Schedule: sc.Name, User: strings.Join(targets, ", "),
		Alert: a.Labels["alertname"], Severity: a.Labels["severity"], Summary: a.Annotations["summary"], Sent: now,
		Result: fmt.Sprintf("escalation %d (%s): %s", level, why, result), OK: ok})
	if in, err := s.incidents.ByKey(ctx, incidents.FromAlert(a).Key); err == nil {
		s.incidents.Note(ctx, in.ID, fmt.Sprintf("escalated (level %d, %s) to %s", level, why, strings.Join(targets, ", ")), "vigil", now)
	}
	s.log.Info("escalated", "schedule", sc.Name, "alert", a.Labels["alertname"], "level", level, "to", strings.Join(targets, ","), "result", result)
}

// escalatable says whether an incident's alerts are covered by a schedule
// that escalates, so the acknowledge page offers Escalate.
func (s *Server) escalatable(ctx context.Context, incidentKey string) bool {
	st := s.oncall.Load()
	if st == nil || s.am == nil {
		return false
	}
	alerts, _, err := s.am.Active(ctx)
	if err != nil {
		return false
	}
	for _, a := range alerts {
		if incidents.FromAlert(a).Key != incidentKey {
			continue
		}
		for i, sc := range st.schedules {
			if sc.Escalation != nil && sc.Pages(a.Labels["severity"]) && (len(sc.Matchers) == 0 || alerting.Matches(st.matchers[i], a.Labels)) {
				return true
			}
		}
	}
	return false
}

// escalationDue is when a level fell due: the first page plus level times
// the wait (an estimate when earlier levels were late; only used to stop
// retrying).
func (s *Server) escalationDue(sc oncall.Schedule, a alerting.ActiveAlert, level int) time.Time {
	t0, _ := s.store.PageSentAt(pageKey(sc.Name, a))
	return t0.Add(time.Duration(level*sc.Escalation.After) * time.Minute)
}
