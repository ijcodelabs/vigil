package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/entities"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

// Entities and verdicts on security incidents. An entity page gathers all
// vigil knows about an address, a user, a host or a file: the incidents
// about it, and its lines in the SSH, proxy and runtime detection logs. A
// verdict says whether a closed security incident was real, so each rule's
// false-alarm rate can be counted.

const (
	// verdictKeep is how long verdicts are kept for the rates.
	verdictKeep = 400 * 24 * time.Hour
	// entityLines is how many log lines the entity page shows per source.
	entityLines = 50
)

// sshUnit matches sshd's own unit; the SSH rules check it too, since only
// sshd writes under it (anyone can log a line with an ssh_from field).
const sshUnit = `unit:~"^sshd?(@.+)?[.]service$"`

// entitySource is one place in the logs an entity shows up, as a LogsQL
// filter, and the counts worth having from it.
type entitySource struct {
	Name   string `json:"name"`  // ssh, proxy, security, logs
	Title  string `json:"title"` // what the interface calls it
	Query  string `json:"query"` // a LogsQL filter, for Explore too
	counts string // stats functions after "count() as lines", or ""
}

// entitySources says where to look for an entity of a type. Field names
// are the ones vigil writes: the sshd integration's ssh_from and ssh_user,
// the HAProxy and nginx templates' client and path, the runtime
// detections' addr and path (source=security, which only detections can
// carry: other log lines saying it are renamed on the way in).
func entitySources(typ, v string) []entitySource {
	q := strconv.Quote(v)
	ssh := func(f string) entitySource {
		return entitySource{Name: "ssh", Title: "SSH logins and attempts", Query: sshUnit + " " + f + ":=" + q,
			counts: `count() if (ssh_result:=Failed) as ssh_failed, count() if (ssh_result:=Accepted) as ssh_accepted`}
	}
	proxy := func(filter string) entitySource {
		return entitySource{Name: "proxy", Title: "Proxy requests (HAProxy, nginx)", Query: filter,
			counts: `count() if (status:~"^(401|403|429)$") as proxy_blocked`}
	}
	security := func(f string) entitySource {
		return entitySource{Name: "security", Title: "Runtime detections", Query: "source:=security " + f + ":=" + q}
	}
	switch typ {
	case entities.IP:
		return []entitySource{ssh("ssh_from"), proxy("client:=" + q), security("addr")}
	case entities.User:
		return []entitySource{ssh("ssh_user"), proxy(`client:* user:=` + q)}
	case entities.Host:
		return []entitySource{
			{Name: "ssh", Title: "SSH logins and attempts", Query: sshUnit + " agent:=" + q + " ssh_result:*",
				counts: `count() if (ssh_result:=Failed) as ssh_failed, count() if (ssh_result:=Accepted) as ssh_accepted`},
			security("agent")}
	case entities.File:
		return []entitySource{security("path")}
	case entities.URL:
		path := v
		if i := strings.Index(path, "://"); i >= 0 { // a full URL: the proxies log only the path
			if j := strings.IndexByte(path[i+3:], '/'); j >= 0 {
				path = path[i+3+j:]
			} else {
				path = "/"
			}
		}
		if k := strings.IndexAny(path, "?#"); k >= 0 {
			path = path[:k]
		}
		return []entitySource{proxy(`client:* path:=` + strconv.Quote(path))}
	case entities.Email:
		return []entitySource{{Name: "logs", Title: "Log lines naming it", Query: "user_email:=" + q + " OR " + q}}
	case entities.Hash:
		return []entitySource{{Name: "logs", Title: "Log lines naming it", Query: q}}
	}
	return nil
}

// EntitySourceResult is what one source said about the entity.
type EntitySourceResult struct {
	entitySource
	Counts map[string]int      `json:"counts"`
	First  string              `json:"first,omitempty"`
	Last   string              `json:"last,omitempty"`
	Lines  []map[string]string `json:"lines"`
	Error  string              `json:"error,omitempty"`
}

func (s *Server) entityRoutes(mux *http.ServeMux) {
	// GET /api/v1/entities/{type}?value=…&days=7: the entity page.
	mux.HandleFunc("GET /api/v1/entities/{type}", s.viewer(s.handleEntity))
	mux.HandleFunc("POST /api/v1/incidents/{id}/verdict", s.admin(s.handleIncidentVerdict))
	mux.HandleFunc("GET /api/v1/rules/verdicts", s.viewer(s.handleVerdictRates))
}

func (s *Server) handleEntity(w http.ResponseWriter, r *http.Request) {
	typ := r.PathValue("type")
	if !slices.Contains(entities.Types, typ) {
		http.Error(w, "type is one of "+strings.Join(entities.Types, ", "), http.StatusBadRequest)
		return
	}
	v, ok := entities.Normalize(typ, r.URL.Query().Get("value"))
	if !ok {
		http.Error(w, "value is not a "+typ, http.StatusBadRequest)
		return
	}
	days := 7
	if d := r.URL.Query().Get("days"); d != "" {
		n, err := strconv.Atoi(d)
		if err != nil || n < 1 || n > 30 {
			http.Error(w, "days is 1 to 30", http.StatusBadRequest)
			return
		}
		days = n
	}
	e := entities.Entity{Type: typ, Value: v}
	list, err := s.incidents.WithEntity(r.Context(), e, 100)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	now := time.Now()
	from := now.AddDate(0, 0, -days)
	sources := s.entityLogs(r.Context(), entitySources(typ, v), from, now)
	out := map[string]any{"type": typ, "value": v, "days": days, "from": from.UTC(), "to": now.UTC(),
		"incidents": list, "sources": sources}
	// First and last seen over the incidents and the log lines.
	var first, last time.Time
	see := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
		if t.After(last) {
			last = t
		}
	}
	for _, in := range list {
		see(in.FirstSeen)
		see(in.LastSeen)
	}
	for _, src := range sources {
		for _, ts := range []string{src.First, src.Last} {
			if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
				see(t)
			}
		}
	}
	if !first.IsZero() {
		out["first_seen"], out["last_seen"] = first.UTC(), last.UTC()
	}
	writeJSON(w, out)
}

// entityLogs asks the log store, one source at a time but all at once,
// for the counts and the latest lines.
func (s *Server) entityLogs(ctx context.Context, srcs []entitySource, from, to time.Time) []EntitySourceResult {
	out := make([]EntitySourceResult, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		out[i] = EntitySourceResult{entitySource: src, Counts: map[string]int{}, Lines: []map[string]string{}}
		wg.Go(func() {
			res := &out[i]
			stats := "count() as lines, min(_time) as first, max(_time) as last"
			if src.counts != "" {
				stats += ", " + src.counts
			}
			rows, err := s.logQuery(ctx, "("+src.Query+") | stats "+stats, from, to, 1)
			if err != nil {
				res.Error = err.Error()
				return
			}
			if len(rows) == 1 {
				for k, v := range rows[0] {
					switch k {
					case "first":
						res.First = v
					case "last":
						res.Last = v
					default:
						if n, err := strconv.Atoi(v); err == nil {
							res.Counts[k] = n
						}
					}
				}
			}
			if res.Counts["lines"] == 0 {
				return
			}
			lines, err := s.logLines(ctx, "("+src.Query+")", from, to, entityLines)
			if err != nil {
				res.Error = err.Error()
				return
			}
			res.Lines = lines
		})
	}
	wg.Wait()
	return out
}

func (s *Server) handleIncidentVerdict(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	var in struct{ Verdict, Note string }
	if !readJSON(w, r, &in) {
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	if !slices.Contains(incidents.Verdicts, in.Verdict) {
		http.Error(w, "verdict is real, false_alarm or benign", http.StatusBadRequest)
		return
	}
	if len(in.Note) > 1000 {
		http.Error(w, "the note is longer than 1000 characters", http.StatusBadRequest)
		return
	}
	err := s.incidents.SetVerdict(r.Context(), id, in.Verdict, in.Note, caller(r).User, time.Now())
	switch {
	case errors.Is(err, incidents.ErrNotFound):
		http.Error(w, "no such incident", http.StatusNotFound)
	case errors.Is(err, incidents.ErrNotSecurity):
		http.Error(w, err.Error()+": a runtime detection, or an alert whose rule has the label category=security", http.StatusBadRequest)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleVerdictRates gives each rule's verdicts over the last ?days
// (default 30, at most 365).
func (s *Server) handleVerdictRates(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			http.Error(w, "days is 1 to 365", http.StatusBadRequest)
			return
		}
		days = n
	}
	since := time.Now().AddDate(0, 0, -days)
	rates, err := s.incidents.VerdictRates(r.Context(), since)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"days": days, "since": since.UTC(), "rules": rates})
}

// incidentDetail is the incident page: the incident, its history, what it
// is about and the incidents that share it.
func (s *Server) incidentDetail(ctx context.Context, id int64) (map[string]any, error) {
	in, events, err := s.incidents.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	ents, err := s.incidents.Entities(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("entities: %w", err)
	}
	related, err := s.incidents.Related(ctx, id, time.Now())
	if err != nil {
		return nil, fmt.Errorf("related incidents: %w", err)
	}
	return map[string]any{"incident": in, "events": events, "entities": ents, "related": related}, nil
}
