package server

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/logwire"
	"github.com/ijcodelabs/vigil/internal/profiles"
)

// Profiles are folded stacks the agent's profiler module adds up per
// minute: one row of the log store per service and stack, the stack in
// _msg (root first, frames joined by ";"), the count in "samples". A flame
// graph is their sum over a range. Only this endpoint marks rows
// source=profile, so a log line cannot pass for a profile.
func (s *Server) profileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/profiles", s.ingest(s.bounded(s.handleProfileRows)))
	mux.HandleFunc("GET /api/v1/profiles/services", s.viewer(s.handleProfileServices))
	mux.HandleFunc("GET /api/v1/profiles/stacks", s.viewer(s.handleProfileStacks))
}

func (s *Server) handleProfileRows(w http.ResponseWriter, r *http.Request) {
	id, ok := agentID(w, r)
	if !ok {
		return
	}
	entries, err := logwire.Decode(http.MaxBytesReader(w, r.Body, maxWriteBody), maxLogBatch)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, logwire.ErrTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "bad profile batch: "+err.Error(), code)
		return
	}
	size := 0
	kept := entries[:0]
	for _, e := range entries {
		n, err := strconv.ParseInt(e.Fields["samples"], 10, 64)
		if err != nil || n <= 0 || e.Msg == "" || e.Stream["service"] == "" {
			continue // not a profile row
		}
		// Only what a profile row has; the stream is set here.
		e.Stream = map[string]string{"source": profiles.Source, "service": e.Stream["service"]}
		fields := map[string]string{"samples": e.Fields["samples"]}
		for _, k := range []string{"kind", "unit", "process", "container_id"} {
			if v := e.Fields[k]; v != "" {
				fields[k] = v
			}
		}
		e.Fields = fields
		size += len(e.Msg) + 64
		kept = append(kept, e)
	}
	// Profiles count against the agent's log allowance: they are rows of
	// the same store.
	if rate := s.cfg.Limits.For(id).LogBytesPerSecond; rate > 0 && !s.limiter.allow(id, signalLogs, size, rate, time.Now()) {
		overLimit(w, "bytes of logs", rate)
		return
	}
	if err := s.forwardLogs(r.Context(), id, kept); err != nil {
		s.log.Warn("forward of profiles to log store failed", "agent", id, "err", err)
		http.Error(w, "log store unavailable", http.StatusServiceUnavailable)
		return
	}
	s.touch(id, r)
	w.WriteHeader(http.StatusNoContent)
}

// profileRange reads start and end (unix seconds) from the query, the last
// hour by default.
func profileRange(r *http.Request) (from, to time.Time, err error) {
	to = time.Now()
	from = to.Add(-time.Hour)
	if v := r.URL.Query().Get("end"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return from, to, fmt.Errorf("end: %w", err)
		}
		to = time.Unix(n, 0)
	}
	if v := r.URL.Query().Get("start"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return from, to, fmt.Errorf("start: %w", err)
		}
		from = time.Unix(n, 0)
	}
	if !from.Before(to) {
		return from, to, errors.New("start must be before end")
	}
	return from, to, nil
}

// profileFilter is the LogsQL filter for the query's service, agent and kind.
func profileFilter(r *http.Request) string {
	q := r.URL.Query()
	f := `source:=` + profiles.Source
	for _, k := range []string{"service", "agent", "kind", "process"} {
		if v := q.Get(k); v != "" {
			f += " " + k + ":=" + strconv.Quote(v)
		}
	}
	return f
}

// handleProfileServices lists the services with profiles in the range and
// their samples, most first.
func (s *Server) handleProfileServices(w http.ResponseWriter, r *http.Request) {
	from, to, err := profileRange(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, err := s.panelLogLines(r.Context(), profileFilter(r)+` | stats by (service, kind) sum(samples) as n`, from, to, 1000)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	type svc struct {
		Service string `json:"service"`
		Kind    string `json:"kind"`
		Samples int64  `json:"samples"`
	}
	out := []svc{}
	for _, row := range rows {
		n, _ := strconv.ParseFloat(row["n"], 64)
		out = append(out, svc{row["service"], row["kind"], int64(n)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Samples > out[j].Samples })
	writeJSON(w, out)
}

// maxStacks bounds what a flame graph is drawn from: the stacks with the
// most samples; the rest are added up as one "other" entry.
const maxStacks = 5000

func (s *Server) handleProfileStacks(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("service") == "" {
		http.Error(w, "service is required", http.StatusBadRequest)
		return
	}
	from, to, err := profileRange(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	total, err := s.panelLogLines(r.Context(), profileFilter(r)+` | stats sum(samples) as n`, from, to, 1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	rows, err := s.panelLogLines(r.Context(), profileFilter(r)+
		fmt.Sprintf(` | stats by (_msg) sum(samples) as n | sort by (n desc) | limit %d`, maxStacks), from, to, maxStacks)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	type stack struct {
		Frames  []string `json:"frames"`
		Samples int64    `json:"samples"`
	}
	out := struct {
		Total  int64   `json:"total"`
		Stacks []stack `json:"stacks"`
	}{Stacks: []stack{}}
	if len(total) > 0 {
		n, _ := strconv.ParseFloat(total[0]["n"], 64)
		out.Total = int64(n)
	}
	var shown int64
	for _, row := range rows {
		n, _ := strconv.ParseFloat(row["n"], 64)
		out.Stacks = append(out.Stacks, stack{strings.Split(row["_msg"], ";"), int64(n)})
		shown += int64(n)
	}
	sort.Slice(out.Stacks, func(i, j int) bool { return out.Stacks[i].Samples > out.Stacks[j].Samples })
	if rest := out.Total - shown; rest > 0 {
		out.Stacks = append(out.Stacks, stack{[]string{"[other stacks]"}, rest})
	}
	writeJSON(w, out)
}
