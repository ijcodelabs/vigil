package incidents

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// Verdicts on security incidents. A person says whether it was real, a
// false alarm, or something that happened as expected (a planned root
// login, a scan by the own scanner); counted per rule, the false alarms
// show which rules to tune or drop, with numbers.

const (
	VerdictReal       = "real"
	VerdictFalseAlarm = "false_alarm"
	VerdictBenign     = "benign" // it happened, and was expected
)

// Verdicts lists the verdicts there are.
var Verdicts = []string{VerdictReal, VerdictFalseAlarm, VerdictBenign}

var verdictWords = map[string]string{VerdictReal: "real", VerdictFalseAlarm: "false alarm", VerdictBenign: "benign, expected"}

// ErrNotSecurity is returned for a verdict on an incident that is not a
// security one.
var ErrNotSecurity = errors.New("only security incidents take a verdict")

// SetVerdict records a person's verdict on a security incident, open or
// resolved; a later one replaces it, and both stay in the history. The
// verdict is also kept apart from the incident, so a rule's false-alarm
// rate outlives the incidents' 30 days.
func (t *Tracker) SetVerdict(ctx context.Context, id int64, verdict, note, by string, now time.Time) error {
	if verdictWords[verdict] == "" {
		return errors.New("verdict is real, false_alarm or benign")
	}
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	in, err := scan(tx.QueryRowContext(ctx, `SELECT `+columns+` FROM incidents WHERE id = ?`, id))
	if err != nil {
		return ErrNotFound
	}
	if !in.Security {
		return ErrNotSecurity
	}
	if _, err := tx.Exec(`UPDATE incidents SET verdict = ?, verdict_note = ?, verdict_by = ?, verdict_at = ? WHERE id = ?`,
		verdict, note, by, now.Unix(), id); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO incident_verdicts (incident, rule, kind, fired_at, verdict, note, by, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(incident) DO UPDATE SET verdict = excluded.verdict, note = excluded.note, by = excluded.by, at = excluded.at`,
		id, in.Labels["alertname"], in.Kind, in.FirstSeen.Unix(), verdict, note, by, now.Unix()); err != nil {
		return err
	}
	detail := by + ": " + verdictWords[verdict]
	if note != "" {
		detail += " (" + note + ")"
	}
	if err := addEvent(tx, id, now, "verdict", detail); err != nil {
		return err
	}
	return tx.Commit()
}

// RuleVerdicts are the verdicts on one rule's incidents in a period.
type RuleVerdicts struct {
	Rule   string `json:"rule"`
	Source string `json:"source"` // detection (a runtime rule on the agents) or rule (the server's rule file)
	Judged int    `json:"judged"`
	Real   int    `json:"real"`
	False  int    `json:"false_alarm"`
	Benign int    `json:"benign"`
	// Closed security incidents of the rule with no verdict yet. Counted
	// from the incidents, which are kept 30 days, so a longer period
	// counts only the last 30 days here.
	Unjudged       int       `json:"unjudged"`
	FalseAlarmRate float64   `json:"false_alarm_rate"` // false alarms of the judged, 0-1
	NotRealRate    float64   `json:"not_real_rate"`    // false alarms and benign of the judged, 0-1
	Last           time.Time `json:"last,omitzero"`    // the latest verdict
}

// VerdictRates counts the verdicts on incidents that began since then,
// per rule, the highest false-alarm rate first (then the most judged).
func (t *Tracker) VerdictRates(ctx context.Context, since time.Time) ([]RuleVerdicts, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT rule, kind, verdict, at FROM incident_verdicts WHERE fired_at >= ?`, since.Unix())
	if err != nil {
		return nil, err
	}
	by := map[string]*RuleVerdicts{}
	get := func(rule, kind string) *RuleVerdicts {
		r := by[rule]
		if r == nil {
			r = &RuleVerdicts{Rule: rule, Source: "rule"}
			by[rule] = r
		}
		if kind == KindSecurity {
			r.Source = "detection"
		}
		return r
	}
	for rows.Next() {
		var (
			rule, kind, verdict string
			at                  int64
		)
		if err := rows.Scan(&rule, &kind, &verdict, &at); err != nil {
			rows.Close()
			return nil, err
		}
		r := get(rule, kind)
		r.Judged++
		switch verdict {
		case VerdictReal:
			r.Real++
		case VerdictFalseAlarm:
			r.False++
		case VerdictBenign:
			r.Benign++
		}
		if a := unix(at); a.After(r.Last) {
			r.Last = a
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	closed, err := t.list(ctx, `state = ? AND verdict = '' AND first_seen >= ?`, StateResolved, since.Unix())
	if err != nil {
		return nil, err
	}
	for _, in := range closed {
		if in.Security && in.Labels["alertname"] != "" {
			get(in.Labels["alertname"], in.Kind).Unjudged++
		}
	}
	out := make([]RuleVerdicts, 0, len(by))
	for _, r := range by {
		if r.Judged > 0 {
			r.FalseAlarmRate = float64(r.False) / float64(r.Judged)
			r.NotRealRate = float64(r.False+r.Benign) / float64(r.Judged)
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.FalseAlarmRate != b.FalseAlarmRate {
			return a.FalseAlarmRate > b.FalseAlarmRate
		}
		if a.Judged != b.Judged {
			return a.Judged > b.Judged
		}
		return strings.Compare(a.Rule, b.Rule) < 0
	})
	return out, nil
}

// NeedVerdict lists closed security incidents since then that have no
// verdict yet, newest first.
func (t *Tracker) NeedVerdict(ctx context.Context, since time.Time, limit int) ([]Incident, error) {
	list, err := t.list(ctx, `state = ? AND verdict = '' AND resolved_at >= ? ORDER BY resolved_at DESC`, StateResolved, since.Unix())
	if err != nil {
		return nil, err
	}
	out := []Incident{}
	for _, in := range list {
		if in.Security && len(out) < limit {
			out = append(out, in)
		}
	}
	return out, nil
}

// PruneVerdicts deletes verdicts on incidents that began before then.
func (t *Tracker) PruneVerdicts(ctx context.Context, before time.Time) error {
	_, err := t.db.ExecContext(ctx, `DELETE FROM incident_verdicts WHERE fired_at < ?`, before.Unix())
	return err
}
