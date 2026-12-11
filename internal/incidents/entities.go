package incidents

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"github.com/ijcodelabs/vigil/internal/entities"
)

// RelatedWindow is how far apart two incidents may begin and still be
// linked by an entity they share: an address that scans today and logs in
// next week is still worth seeing together.
const RelatedWindow = 7 * 24 * time.Hour

// IsSecurity says whether an incident is a security one: a runtime
// detection, or an alert whose rule carries the label category=security
// (the SSH rules, for one). Those ask for a verdict when they are closed.
func IsSecurity(kind string, labels map[string]string) bool {
	return kind == KindSecurity || labels["category"] == "security"
}

func addEntities(tx *sql.Tx, incident int64, list []entities.Entity, now time.Time) error {
	for _, e := range list {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO incident_entities (incident, type, value, first_seen) VALUES (?, ?, ?, ?)`,
			incident, e.Type, e.Value, now.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// Entities lists what an incident is about, in type order.
func (t *Tracker) Entities(ctx context.Context, id int64) ([]entities.Entity, error) {
	rows, err := t.db.QueryContext(ctx, `SELECT type, value FROM incident_entities WHERE incident = ? ORDER BY first_seen, type, value`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []entities.Entity{}
	for rows.Next() {
		var e entities.Entity
		if err := rows.Scan(&e.Type, &e.Value); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, typ := range entities.Types {
		order[typ] = i
	}
	sort.SliceStable(out, func(i, j int) bool { return order[out[i].Type] < order[out[j].Type] })
	return out, nil
}

// Related is another incident that shares entities with one.
type Related struct {
	Incident Incident          `json:"incident"`
	Shared   []entities.Entity `json:"shared"`
}

// Related lists the incidents that share an entity with this one and
// began within RelatedWindow of it (before it began, or before it ended),
// those sharing the most first, then the newest.
func (t *Tracker) Related(ctx context.Context, id int64, now time.Time) ([]Related, error) {
	list, err := t.list(ctx, `id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	in := list[0]
	end := in.ResolvedAt
	if end.IsZero() {
		end = now
	}
	rows, err := t.db.QueryContext(ctx, `SELECT o.incident, o.type, o.value FROM incident_entities e
		JOIN incident_entities o ON o.type = e.type AND o.value = e.value AND o.incident != e.incident
		JOIN incidents i ON i.id = o.incident
		WHERE e.incident = ? AND i.first_seen >= ? AND i.first_seen <= ?
		ORDER BY o.incident, o.type, o.value`,
		id, in.FirstSeen.Add(-RelatedWindow).Unix(), end.Add(RelatedWindow).Unix())
	if err != nil {
		return nil, err
	}
	shared := map[int64][]entities.Entity{}
	var ids []int64
	for rows.Next() {
		var (
			other int64
			e     entities.Entity
		)
		if err := rows.Scan(&other, &e.Type, &e.Value); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := shared[other]; !ok {
			ids = append(ids, other)
		}
		shared[other] = append(shared[other], e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The most recent first, so a host with hundreds of detections
	// costs a bounded number of reads.
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	if len(ids) > 200 {
		ids = ids[:200]
	}
	out := []Related{}
	for _, other := range ids {
		l, err := t.list(ctx, `id = ?`, other)
		if err != nil {
			return nil, err
		}
		if len(l) == 1 {
			out = append(out, Related{Incident: l[0], Shared: shared[other]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].Shared) != len(out[j].Shared) {
			return len(out[i].Shared) > len(out[j].Shared)
		}
		return out[i].Incident.FirstSeen.After(out[j].Incident.FirstSeen)
	})
	if len(out) > 50 {
		out = out[:50]
	}
	return out, nil
}

// WithEntity lists the incidents about an entity, newest first, at most
// limit of them. Incidents are kept 30 days, so that is as far back as it
// goes.
func (t *Tracker) WithEntity(ctx context.Context, e entities.Entity, limit int) ([]Incident, error) {
	return t.list(ctx, `id IN (SELECT incident FROM incident_entities WHERE type = ? AND value = ?) ORDER BY first_seen DESC LIMIT ?`,
		e.Type, e.Value, limit)
}
