// Package incidents turns what vigil knows is wrong into incidents: one
// per thing that is wrong, with a lifecycle (open, acknowledged, resolved,
// reopened) and an ordered history. The server feeds it the active alerts
// every few seconds (rule alerts and security detections both end up
// there); the Home page reads the result instead of querying the stores.
//
// Correlation is by containment only: while a host is down, its other
// incidents hang under the host's incident instead of standing beside it.
package incidents

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/entities"
)

// Kinds of incident.
const (
	KindHostDown = "host_down" // the agent stopped reporting; the parent of that host's other incidents
	KindAlert    = "alert"
	KindSecurity = "security" // a runtime detection
	KindSLO      = "slo"      // an SLO spends its error budget too fast, or has spent it
	// KindManual is declared by a person: no signal keeps it open, so only
	// a person resolves it.
	KindManual = "manual"
)

// States of an incident.
const (
	StateOpen         = "open"
	StateAcknowledged = "acknowledged"
	StateResolved     = "resolved"
)

// Signal is one thing that says something is wrong right now.
type Signal struct {
	Key      string // kind, resource and what tells it apart; stable while the problem lasts
	Kind     string
	Resource string // slo:<name>, host:<agent>, container:<agent>/<name>, check:<agent>/<probe>, pod:<ns>/<pod>, backend:<agent>/<proxy>[/<server>], service:<name>, or empty
	// ParentResource is what contains Resource besides its host: an open
	// incident on it holds this one (a HAProxy server under its backend).
	ParentResource string
	Agent          string
	Title          string
	Severity       string
	Silenced       bool
	Since          time.Time
	Labels         map[string]string
	Annotations    map[string]string
	// Entities are what the alert is about, as its rule names them (the
	// "entities" annotation): kept with the incident to link it to others.
	Entities []entities.Entity
}

// FromAlert makes a signal of an active alert.
func FromAlert(a alerting.ActiveAlert) Signal {
	l := a.Labels
	sig := Signal{Kind: KindAlert, Agent: l["agent"], Severity: l["severity"], Silenced: a.Silenced,
		Since: a.StartsAt, Labels: l, Annotations: a.Annotations}
	switch {
	case l["alertname"] == "HostDown":
		sig.Kind = KindHostDown
	case l["source"] == "security":
		sig.Kind = KindSecurity
	case l["slo"] != "" && strings.HasPrefix(l["alertname"], "SLO"):
		sig.Kind = KindSLO
	}
	switch {
	case sig.Kind == KindSLO:
		// The SLO is what is wrong, not a host: its alerts carry no agent.
		sig.Resource = "slo:" + l["slo"]
	case l["container"] != "" && l["agent"] != "":
		sig.Resource = "container:" + l["agent"] + "/" + l["container"]
	case l["probe"] != "":
		sig.Resource = "check:" + l["agent"] + "/" + l["probe"]
	case l["pod"] != "":
		sig.Resource = "pod:" + l["namespace"] + "/" + l["pod"]
	case l["proxy"] != "" && l["agent"] != "": // HAProxy: a backend, or one server of it
		sig.Resource = "backend:" + l["agent"] + "/" + l["proxy"]
		if l["server"] != "" {
			sig.ParentResource, sig.Resource = sig.Resource, sig.Resource+"/"+l["server"]
		}
	case l["agent"] != "":
		sig.Resource = "host:" + l["agent"]
	case l["service"] != "":
		sig.Resource = "service:" + l["service"]
	}
	sig.Entities = entities.FromAlert(l, a.Annotations)
	sig.Title = a.Annotations["summary"]
	if sig.Title == "" {
		_, what, _ := strings.Cut(sig.Resource, ":")
		sig.Title = strings.TrimSpace(l["alertname"] + " " + what)
	}
	// Every label counts for identity, so two alerts that differ in any
	// label are two incidents even on the same resource.
	sig.Key = sig.Kind + "|" + sig.Resource + "|" + l["alertname"] + "|" + labelHash(l)
	return sig
}

func labelHash(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k + "\xff" + l[k] + "\xff"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Incident is one thing that is or was wrong.
type Incident struct {
	ID          int64             `json:"id"`
	Key         string            `json:"key"`
	Kind        string            `json:"kind"`
	Resource    string            `json:"resource"`
	ParentRes   string            `json:"parent_resource,omitempty"`
	Agent       string            `json:"agent,omitempty"`
	Title       string            `json:"title"`
	Severity    string            `json:"severity,omitempty"`
	State       string            `json:"state"`
	Silenced    bool              `json:"silenced"`
	Parent      int64             `json:"parent,omitempty"`
	FirstSeen   time.Time         `json:"first_seen"`
	LastSeen    time.Time         `json:"last_seen"`
	ResolvedAt  time.Time         `json:"resolved_at,omitzero"`
	AckBy       string            `json:"ack_by,omitempty"`
	AckAt       time.Time         `json:"ack_at,omitzero"`
	AckComment  string            `json:"ack_comment,omitempty"`
	Owner       string            `json:"owner,omitempty"` // who leads it
	Reopened    int               `json:"reopened"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	// The verdict once a person gave one (security incidents only): real,
	// false_alarm or benign.
	Verdict     string     `json:"verdict,omitempty"`
	VerdictNote string     `json:"verdict_note,omitempty"`
	VerdictBy   string     `json:"verdict_by,omitempty"`
	VerdictAt   time.Time  `json:"verdict_at,omitzero"`
	Security    bool       `json:"security"` // a runtime detection, or an alert of a rule marked category=security
	Children    []Incident `json:"children,omitempty"`
}

// Event is one entry of the history. Ids only grow, so "seen up to" is one
// number per person.
type Event struct {
	ID       int64     `json:"id"`
	Incident int64     `json:"incident"`
	Time     time.Time `json:"time"`
	// opened, resolved, reopened, acknowledged, silenced, unsilenced,
	// declared, note, owner, severity, verdict
	Type   string `json:"type"`
	Detail string `json:"detail,omitempty"`
}

// Tracker keeps the incidents in the server's database.
type Tracker struct {
	db *sql.DB
	// Grace is how long a signal may be missing before its incident is
	// resolved; Reopen is how soon after that it comes back as the same
	// incident rather than a new one.
	Grace, Reopen time.Duration
}

var ErrNotFound = errors.New("no such incident")

// New creates the tables if needed.
func New(db *sql.DB) (*Tracker, error) {
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS incidents (id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL, kind TEXT NOT NULL,
			resource TEXT NOT NULL, agent TEXT NOT NULL, title TEXT NOT NULL, severity TEXT NOT NULL, state TEXT NOT NULL,
			silenced INTEGER NOT NULL, parent INTEGER NOT NULL DEFAULT 0, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL,
			resolved_at INTEGER NOT NULL DEFAULT 0, ack_by TEXT NOT NULL DEFAULT '', ack_at INTEGER NOT NULL DEFAULT 0,
			ack_comment TEXT NOT NULL DEFAULT '', reopened INTEGER NOT NULL DEFAULT 0, labels TEXT NOT NULL, annotations TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS incidents_key ON incidents (key, resolved_at)`,
		`ALTER TABLE incidents ADD COLUMN parent_resource TEXT NOT NULL DEFAULT ''`, // added later
		`CREATE INDEX IF NOT EXISTS incidents_state ON incidents (state, last_seen)`,
		`ALTER TABLE incidents ADD COLUMN owner TEXT NOT NULL DEFAULT ''`,   // added later
		`ALTER TABLE incidents ADD COLUMN verdict TEXT NOT NULL DEFAULT ''`, // added later, with the three below
		`ALTER TABLE incidents ADD COLUMN verdict_note TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE incidents ADD COLUMN verdict_by TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE incidents ADD COLUMN verdict_at INTEGER NOT NULL DEFAULT 0`,
		`CREATE TABLE IF NOT EXISTS incident_events (id INTEGER PRIMARY KEY AUTOINCREMENT, incident INTEGER NOT NULL,
			time INTEGER NOT NULL, type TEXT NOT NULL, detail TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS incident_events_incident ON incident_events (incident)`,
		// How far each person has looked at the history.
		`CREATE TABLE IF NOT EXISTS briefing_seen (user TEXT PRIMARY KEY, event_id INTEGER NOT NULL, at INTEGER NOT NULL)`,
		// What each incident is about (entities.go); pruned with it.
		`CREATE TABLE IF NOT EXISTS incident_entities (incident INTEGER NOT NULL, type TEXT NOT NULL, value TEXT NOT NULL,
			first_seen INTEGER NOT NULL, PRIMARY KEY (incident, type, value))`,
		`CREATE INDEX IF NOT EXISTS incident_entities_value ON incident_entities (type, value)`,
		// Verdicts outlive the incidents (kept 30 days) so a rule's
		// false-alarm rate can be counted over longer (verdicts.go).
		`CREATE TABLE IF NOT EXISTS incident_verdicts (incident INTEGER PRIMARY KEY, rule TEXT NOT NULL, kind TEXT NOT NULL,
			fired_at INTEGER NOT NULL, verdict TEXT NOT NULL, note TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS incident_verdicts_fired ON incident_verdicts (fired_at)`,
	} {
		if _, err := db.Exec(ddl); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, err
		}
	}
	return &Tracker{db: db, Grace: time.Minute, Reopen: 30 * time.Minute}, nil
}

const columns = `id, key, kind, resource, parent_resource, agent, title, severity, state, silenced, parent, first_seen, last_seen,
	resolved_at, ack_by, ack_at, ack_comment, reopened, labels, annotations, owner, verdict, verdict_note, verdict_by, verdict_at`

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Incident, error) {
	var (
		in                           Incident
		silenced                     int
		first, last, resolved, ackAt int64
		verdictAt                    int64
		labels, annotations          string
	)
	err := row.Scan(&in.ID, &in.Key, &in.Kind, &in.Resource, &in.ParentRes, &in.Agent, &in.Title, &in.Severity, &in.State, &silenced,
		&in.Parent, &first, &last, &resolved, &in.AckBy, &ackAt, &in.AckComment, &in.Reopened, &labels, &annotations, &in.Owner,
		&in.Verdict, &in.VerdictNote, &in.VerdictBy, &verdictAt)
	if err != nil {
		return in, err
	}
	in.Silenced = silenced != 0
	in.FirstSeen, in.LastSeen = unix(first), unix(last)
	in.ResolvedAt, in.AckAt, in.VerdictAt = unix(resolved), unix(ackAt), unix(verdictAt)
	json.Unmarshal([]byte(labels), &in.Labels)
	json.Unmarshal([]byte(annotations), &in.Annotations)
	in.Security = IsSecurity(in.Kind, in.Labels)
	return in, nil
}

func unix(s int64) time.Time {
	if s == 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func addEvent(tx *sql.Tx, incident int64, now time.Time, typ, detail string) error {
	_, err := tx.Exec(`INSERT INTO incident_events (incident, time, type, detail) VALUES (?, ?, ?, ?)`, incident, now.Unix(), typ, detail)
	return err
}

// Sync brings the incidents in line with the signals of now. Signals with
// the same key are one problem (the first one wins). With resolve false a
// missing signal resolves nothing: right after the server starts the
// alerts are not all back yet (Alertmanager keeps none across a restart,
// and rules send theirs again only when they next run).
func (t *Tracker) Sync(ctx context.Context, signals []Signal, now time.Time, resolve bool) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	open := map[string]Incident{}
	rows, err := tx.Query(`SELECT `+columns+` FROM incidents WHERE state != ?`, StateResolved)
	if err != nil {
		return err
	}
	for rows.Next() {
		in, err := scan(rows)
		if err != nil {
			rows.Close()
			return err
		}
		open[in.Key] = in
	}
	rows.Close()

	seen := map[string]bool{}
	for _, sig := range signals {
		if seen[sig.Key] {
			continue
		}
		seen[sig.Key] = true
		if in, ok := open[sig.Key]; ok {
			if in.Silenced != sig.Silenced {
				typ := "unsilenced"
				if sig.Silenced {
					typ = "silenced"
				}
				if err := addEvent(tx, in.ID, now, typ, ""); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`UPDATE incidents SET last_seen = ?, silenced = ?, title = ?, severity = ?, annotations = ? WHERE id = ?`,
				now.Unix(), boolInt(sig.Silenced), sig.Title, sig.Severity, jsonText(sig.Annotations), in.ID); err != nil {
				return err
			}
			// A detection's address or path can change from one pass to
			// the next while the alert stays the same: keep them all.
			if err := addEntities(tx, in.ID, sig.Entities, now); err != nil {
				return err
			}
			continue
		}
		// Back soon after it was resolved: the same incident again.
		var id int64
		err := tx.QueryRow(`SELECT id FROM incidents WHERE key = ? AND state = ? AND resolved_at >= ? ORDER BY resolved_at DESC LIMIT 1`,
			sig.Key, StateResolved, now.Add(-t.Reopen).Unix()).Scan(&id)
		switch {
		case err == nil:
			if _, err := tx.Exec(`UPDATE incidents SET state = ?, resolved_at = 0, last_seen = ?, silenced = ?, title = ?, severity = ?,
				annotations = ?, reopened = reopened + 1, ack_by = '', ack_at = 0, ack_comment = '' WHERE id = ?`,
				StateOpen, now.Unix(), boolInt(sig.Silenced), sig.Title, sig.Severity, jsonText(sig.Annotations), id); err != nil {
				return err
			}
			if err := addEvent(tx, id, now, "reopened", ""); err != nil {
				return err
			}
			if err := addEntities(tx, id, sig.Entities, now); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
			first := sig.Since
			if first.IsZero() || first.After(now) {
				first = now
			}
			res, err := tx.Exec(`INSERT INTO incidents (key, kind, resource, parent_resource, agent, title, severity, state, silenced,
				first_seen, last_seen, labels, annotations) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				sig.Key, sig.Kind, sig.Resource, sig.ParentResource, sig.Agent, sig.Title, sig.Severity, StateOpen, boolInt(sig.Silenced),
				first.Unix(), now.Unix(), jsonText(sig.Labels), jsonText(sig.Annotations))
			if err != nil {
				return err
			}
			id, _ = res.LastInsertId()
			if err := addEvent(tx, id, now, "opened", ""); err != nil {
				return err
			}
			if err := addEntities(tx, id, sig.Entities, now); err != nil {
				return err
			}
		default:
			return err
		}
	}

	for key, in := range open {
		if !resolve || seen[key] || now.Sub(in.LastSeen) < t.Grace || in.Kind == KindManual {
			continue
		}
		if _, err := tx.Exec(`UPDATE incidents SET state = ?, resolved_at = ?, parent = 0 WHERE id = ?`, StateResolved, now.Unix(), in.ID); err != nil {
			return err
		}
		if err := addEvent(tx, in.ID, now, "resolved", ""); err != nil {
			return err
		}
	}

	// A host that is down holds the other open incidents of that host;
	// otherwise an open incident on what contains a resource holds it.
	if _, err := tx.Exec(`UPDATE incidents SET parent = COALESCE(
			(SELECT h.id FROM incidents h WHERE h.kind = ? AND h.state != ? AND h.agent = incidents.agent AND h.agent != ''
				ORDER BY h.id LIMIT 1),
			(SELECT p.id FROM incidents p WHERE p.state != ? AND incidents.parent_resource != '' AND p.resource = incidents.parent_resource
				AND p.id != incidents.id ORDER BY p.id LIMIT 1),
			0)
		WHERE state != ? AND kind != ?`, KindHostDown, StateResolved, StateResolved, StateResolved, KindHostDown); err != nil {
		return err
	}
	return tx.Commit()
}

// Acknowledge records that someone is on it. It lasts until the incident
// is resolved; a reopened incident needs it again.
func (t *Tracker) Acknowledge(ctx context.Context, id int64, user, comment string, now time.Time) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE incidents SET state = ?, ack_by = ?, ack_at = ?, ack_comment = ? WHERE id = ? AND state != ?`,
		StateAcknowledged, user, now.Unix(), comment, id, StateResolved)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := addEvent(tx, id, now, "acknowledged", strings.TrimSpace(user+": "+comment)); err != nil {
		return err
	}
	return tx.Commit()
}

// Declare opens an incident a person saw before any alert did, or one no
// alert will ever cover. It stays open until a person resolves it.
func (t *Tracker) Declare(ctx context.Context, title, severity, user string, now time.Time) (int64, error) {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	key := fmt.Sprintf("%s|%d", KindManual, now.UnixNano())
	res, err := tx.Exec(`INSERT INTO incidents (key, kind, resource, agent, title, severity, state, silenced, first_seen, last_seen,
		labels, annotations, owner) VALUES (?, ?, '', '', ?, ?, ?, 0, ?, ?, '{}', '{}', ?)`,
		key, KindManual, title, severity, StateOpen, now.Unix(), now.Unix(), user)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.Exec(`UPDATE incidents SET resource = ? WHERE id = ?`, fmt.Sprintf("manual:%d", id), id); err != nil {
		return 0, err
	}
	if err := addEvent(tx, id, now, "declared", user); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// change sets columns of an incident (where cond also holds) and records
// what changed. With set empty it only records.
func (t *Tracker) change(ctx context.Context, id int64, set, cond string, args []any, typ, detail string, now time.Time) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if set != "" {
		// cond ends in "AND ": its values come before the id's.
		res, err := tx.Exec(`UPDATE incidents SET `+set+` WHERE `+cond+`id = ?`, append(args, id)...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
	} else if err := tx.QueryRow(`SELECT id FROM incidents WHERE id = ?`, id).Scan(&id); err != nil {
		return ErrNotFound
	}
	if err := addEvent(tx, id, now, typ, detail); err != nil {
		return err
	}
	return tx.Commit()
}

// SetOwner names who leads the incident ("" for nobody).
func (t *Tracker) SetOwner(ctx context.Context, id int64, owner, by string, now time.Time) error {
	return t.change(ctx, id, "owner = ?", "", []any{owner}, "owner", strings.TrimSpace(by+": "+orNobody(owner)), now)
}

// SetSeverity changes how bad it is; a later alert may set it again.
func (t *Tracker) SetSeverity(ctx context.Context, id int64, severity, by string, now time.Time) error {
	return t.change(ctx, id, "severity = ?", "", []any{severity}, "severity", by+": "+severity, now)
}

// Note adds an update to the incident's history.
func (t *Tracker) Note(ctx context.Context, id int64, text, by string, now time.Time) error {
	return t.change(ctx, id, "", "", nil, "note", by+": "+text, now)
}

// ResolveManual closes a declared incident. Others resolve when their
// signal is gone.
func (t *Tracker) ResolveManual(ctx context.Context, id int64, by, comment string, now time.Time) error {
	return t.change(ctx, id, "state = ?, resolved_at = ?, last_seen = ?", "kind = ? AND state != ? AND ",
		[]any{StateResolved, now.Unix(), now.Unix(), KindManual, StateResolved}, "resolved", strings.TrimSpace(by+": "+comment), now)
}

func orNobody(s string) string {
	if s == "" {
		return "nobody"
	}
	return s
}

func (t *Tracker) list(ctx context.Context, where string, args ...any) ([]Incident, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT `+columns+` FROM incidents WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		in, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// Open lists the incidents that are not resolved, most urgent first, with
// those held by another (a down host, a backend) nested under it.
func (t *Tracker) Open(ctx context.Context) ([]Incident, error) {
	all, err := t.list(ctx, `state != ?`, StateResolved)
	if err != nil {
		return nil, err
	}
	byID := map[int64]*Incident{}
	for i := range all {
		byID[all[i].ID] = &all[i]
	}
	var nest func(in Incident) Incident
	nest = func(in Incident) Incident {
		for _, c := range all {
			if c.Parent == in.ID {
				in.Children = append(in.Children, nest(c))
			}
		}
		Rank(in.Children)
		return in
	}
	top := []Incident{}
	for _, in := range all {
		if _, held := byID[in.Parent]; in.Parent == 0 || !held { // a parent may vanish between two syncs
			top = append(top, nest(in))
		}
	}
	Rank(top)
	return top, nil
}

// Resolved lists incidents resolved since then, newest first.
func (t *Tracker) Resolved(ctx context.Context, since time.Time, limit int) ([]Incident, error) {
	return t.list(ctx, `state = ? AND resolved_at >= ? ORDER BY resolved_at DESC LIMIT ?`, StateResolved, since.Unix(), limit)
}

// Around lists the incidents of an agent that were open at some point
// between from and to, newest first.
func (t *Tracker) Around(ctx context.Context, agent string, from, to time.Time) ([]Incident, error) {
	return t.list(ctx, `agent = ? AND first_seen <= ? AND (resolved_at = 0 OR resolved_at >= ?) ORDER BY first_seen DESC LIMIT 20`,
		agent, to.Unix(), from.Unix())
}

// Started lists the incidents that started between from and to, oldest
// first.
func (t *Tracker) Started(ctx context.Context, from, to time.Time, limit int) ([]Incident, error) {
	return t.list(ctx, `first_seen >= ? AND first_seen < ? ORDER BY first_seen LIMIT ?`, from.Unix(), to.Unix(), limit)
}

// OfResource lists the incidents of a resource (an SLO's "slo:<name>")
// that were open at some point since then, newest first.
func (t *Tracker) OfResource(ctx context.Context, resource string, since time.Time, limit int) ([]Incident, error) {
	return t.list(ctx, `resource = ? AND (resolved_at = 0 OR resolved_at >= ?) ORDER BY first_seen DESC LIMIT ?`,
		resource, since.Unix(), limit)
}

// ByKey returns the newest incident with that key: the one an alert with
// these labels belongs to now, or did last.
func (t *Tracker) ByKey(ctx context.Context, key string) (Incident, error) {
	list, err := t.list(ctx, `key = ? ORDER BY first_seen DESC LIMIT 1`, key)
	if err == nil && len(list) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Incident{}, err
	}
	return list[0], nil
}

// Get returns one incident and its history.
func (t *Tracker) Get(ctx context.Context, id int64) (Incident, []Event, error) {
	list, err := t.list(ctx, `id = ?`, id)
	if err != nil {
		return Incident{}, nil, err
	}
	if len(list) == 0 {
		return Incident{}, nil, ErrNotFound
	}
	events, err := t.events(ctx, `incident = ? ORDER BY id`, id)
	return list[0], events, err
}

func (t *Tracker) events(ctx context.Context, where string, args ...any) ([]Event, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT id, incident, time, type, detail FROM incident_events WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var (
			e  Event
			ts int64
		)
		if err := rows.Scan(&e.ID, &e.Incident, &ts, &e.Type, &e.Detail); err != nil {
			return nil, err
		}
		e.Time = unix(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Since tells what happened after event id after: how many incidents were
// opened (or reopened) and resolved, and the newest event id.
type Since struct {
	After    int64 `json:"after"`
	Latest   int64 `json:"latest"`
	Opened   int   `json:"opened"`
	Resolved int   `json:"resolved"`
}

func (t *Tracker) Since(ctx context.Context, after int64) (Since, error) {
	out := Since{After: after}
	err := t.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0),
			COUNT(DISTINCT CASE WHEN type IN ('opened', 'reopened') AND id > ? THEN incident END),
			COUNT(DISTINCT CASE WHEN type = 'resolved' AND id > ? THEN incident END)
		FROM incident_events`, after, after).Scan(&out.Latest, &out.Opened, &out.Resolved)
	return out, err
}

// Seen returns how far a person has looked; 0 for someone who never did.
func (t *Tracker) Seen(ctx context.Context, user string) (int64, error) {
	var id int64
	err := t.db.QueryRowContext(ctx, `SELECT event_id FROM briefing_seen WHERE user = ?`, user).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// MarkSeen moves a person's marker to the event id they were shown. It
// never moves back, so an older page sent late changes nothing.
func (t *Tracker) MarkSeen(ctx context.Context, user string, eventID int64, now time.Time) error {
	_, err := t.db.ExecContext(ctx, `INSERT INTO briefing_seen (user, event_id, at) VALUES (?, ?, ?)
		ON CONFLICT(user) DO UPDATE SET event_id = MAX(event_id, excluded.event_id), at = excluded.at`, user, eventID, now.Unix())
	return err
}

// Prune deletes incidents resolved before then, and their history.
func (t *Tracker) Prune(ctx context.Context, before time.Time) error {
	_, err := t.db.ExecContext(ctx, `DELETE FROM incident_events WHERE incident IN
		(SELECT id FROM incidents WHERE state = ? AND resolved_at < ?)`, StateResolved, before.Unix())
	if err == nil {
		_, err = t.db.ExecContext(ctx, `DELETE FROM incident_entities WHERE incident IN
			(SELECT id FROM incidents WHERE state = ? AND resolved_at < ?)`, StateResolved, before.Unix())
	}
	if err == nil {
		_, err = t.db.ExecContext(ctx, `DELETE FROM incidents WHERE state = ? AND resolved_at < ?`, StateResolved, before.Unix())
	}
	return err
}

// Noisy is an alert that keeps coming back: a candidate for tuning (a
// `for`, `keep_firing_for`, a better threshold or a silence), which is the
// operator's call; vigil only shows the history.
type Noisy struct {
	Alertname string  `json:"alertname"`
	Resource  string  `json:"resource"`
	Title     string  `json:"title"`
	Firings   int     `json:"firings"`
	MedianMin float64 `json:"median_minutes"` // how long it fired, the median of the firings that ended
	Incident  int64   `json:"incident"`       // the latest, to see its history
}

// Noisy lists alerts that fired at least min times since then, counted as
// openings and reopenings, most frequent first.
func (t *Tracker) Noisy(ctx context.Context, since time.Time, min int) ([]Noisy, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT e.incident, e.time, e.type, i.resource, i.title, i.labels
		FROM incident_events e JOIN incidents i ON i.id = e.incident
		WHERE e.time >= ? AND e.type IN ('opened', 'reopened', 'resolved') ORDER BY e.id`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type acc struct {
		Noisy
		durations []float64
	}
	groups := map[string]*acc{}
	started := map[int64]int64{}
	for rows.Next() {
		var (
			id, ts                       int64
			typ, resource, title, labels string
		)
		if err := rows.Scan(&id, &ts, &typ, &resource, &title, &labels); err != nil {
			return nil, err
		}
		var l map[string]string
		json.Unmarshal([]byte(labels), &l)
		k := l["alertname"] + "\x00" + resource
		g := groups[k]
		if g == nil {
			g = &acc{Noisy: Noisy{Alertname: l["alertname"], Resource: resource}}
			groups[k] = g
		}
		g.Title, g.Incident = title, max(g.Incident, id)
		switch typ {
		case "resolved":
			if st, ok := started[id]; ok {
				g.durations = append(g.durations, float64(ts-st)/60)
				delete(started, id)
			}
		default:
			g.Firings++
			started[id] = ts
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Noisy{}
	for _, g := range groups {
		if g.Firings < min {
			continue
		}
		if n := len(g.durations); n > 0 {
			sort.Float64s(g.durations)
			g.MedianMin = g.durations[n/2]
		}
		out = append(out, g.Noisy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Firings > out[j].Firings })
	return out, nil
}

var severityRank = map[string]int{"critical": 0, "error": 1, "warning": 2, "info": 3}

func rank(in Incident) int {
	if r, ok := severityRank[in.Severity]; ok {
		return r
	}
	return 4
}

// Rank orders incidents by urgency: unsilenced before silenced, open
// before acknowledged, then by severity, newest first among equals.
func Rank(list []Incident) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Silenced != b.Silenced {
			return !a.Silenced
		}
		if (a.State == StateOpen) != (b.State == StateOpen) {
			return a.State == StateOpen
		}
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		return a.FirstSeen.After(b.FirstSeen)
	})
}

// Stats are the response numbers of a period.
type Stats struct {
	Since      time.Time      `json:"since"`
	Total      int            `json:"total"`
	Open       int            `json:"open"`
	BySeverity map[string]int `json:"by_severity"`
	ByService  map[string]int `json:"by_service"` // the service label, or the resource for incidents without one
	// Seconds from first seen to acknowledged / resolved, over the
	// incidents that got there; 0 when none did.
	Acked      int     `json:"acked"`
	AckMedian  float64 `json:"ack_median_seconds"`
	AckP90     float64 `json:"ack_p90_seconds"`
	Resolved   int     `json:"resolved"`
	ResolveMed float64 `json:"resolve_median_seconds"`
	ResolveP90 float64 `json:"resolve_p90_seconds"`
	Silenced   int     `json:"silenced"`
	Declared   int     `json:"declared"`  // by hand
	CameBack   int     `json:"came_back"` // reopened at least once
}

// StatsSince counts the incidents first seen since then. Incidents held by
// a host that was down count, since someone still had to look.
func (t *Tracker) StatsSince(ctx context.Context, since time.Time) (Stats, error) {
	st := Stats{Since: since, BySeverity: map[string]int{}, ByService: map[string]int{}}
	list, err := t.list(ctx, `first_seen >= ? ORDER BY first_seen`, since.Unix())
	if err != nil {
		return st, err
	}
	var ack, res []float64
	for _, in := range list {
		st.Total++
		sev := in.Severity
		if sev == "" {
			sev = "none"
		}
		st.BySeverity[sev]++
		svc := in.Labels["service"]
		switch {
		case in.Kind == KindManual:
			svc = "(declared by hand)"
		case svc == "":
			svc = in.Resource
		}
		if svc == "" {
			svc = "(none)"
		}
		st.ByService[svc]++
		if in.State != StateResolved {
			st.Open++
		}
		if !in.AckAt.IsZero() {
			ack = append(ack, in.AckAt.Sub(in.FirstSeen).Seconds())
		}
		if !in.ResolvedAt.IsZero() {
			res = append(res, in.ResolvedAt.Sub(in.FirstSeen).Seconds())
		}
		if in.Silenced {
			st.Silenced++
		}
		if in.Kind == KindManual {
			st.Declared++
		}
		if in.Reopened > 0 {
			st.CameBack++
		}
	}
	st.Acked, st.AckMedian, st.AckP90 = len(ack), quantile(ack, 0.5), quantile(ack, 0.9)
	st.Resolved, st.ResolveMed, st.ResolveP90 = len(res), quantile(res, 0.5), quantile(res, 0.9)
	return st, nil
}

// quantile is the nearest-rank quantile; 0 for no values.
func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := int(math.Ceil(q*float64(len(s)))) - 1
	return s[max(0, min(i, len(s)-1))]
}
