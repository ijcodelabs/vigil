package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

// fakeMetrics answers instant queries: the first answer whose fragments
// are all in the query wins; anything else is an empty vector.
func fakeMetrics(t *testing.T, answers []fakeAnswer) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		result := []any{}
		for _, a := range answers {
			match := true
			for _, f := range a.has {
				match = match && strings.Contains(q, f)
			}
			for _, f := range a.not {
				match = match && !strings.Contains(q, f)
			}
			if match {
				result = append(result, map[string]any{"metric": a.labels, "value": []any{float64(time.Now().Unix()), a.value}})
				break
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	}))
}

type fakeAnswer struct {
	has, not []string
	labels   map[string]string
	value    string
}

func TestInvestigationOfAnAlert(t *testing.T) {
	vm := fakeMetrics(t, []fakeAnswer{
		// shop-api: 30 of 100 requests failed now, 4 of 400 before.
		{has: []string{`status="error"}[15m]))`}, labels: map[string]string{"service": "shop-api"}, value: "30"},
		{has: []string{`status="error"}[1h] offset 15m`}, labels: map[string]string{"service": "shop-api"}, value: "4"},
		{has: []string{`increase(traces_spans_total{kind=~"server|consumer"}[15m]))`}, labels: map[string]string{"service": "shop-api"}, value: "100"},
		{has: []string{`increase(traces_spans_total{kind=~"server|consumer"}[1h] offset 15m))`}, labels: map[string]string{"service": "shop-api"}, value: "400"},
		{has: []string{"service_version", "unless"}, labels: map[string]string{"service": "shop-api", "service_version": "1.4.2"}, value: "1"},
		{has: []string{"container_restarts_total"}, labels: map[string]string{"agent": "db-9", "container": "cache"}, value: "2"},
	})
	defer vm.Close()
	logs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer logs.Close()

	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute), ExternalURL: "https://vigil.example.com"}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = vm.URL, logs.URL
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.am == nil {
		t.Fatal("no alert manager")
	}
	ctx := context.Background()
	labels := map[string]string{"alertname": "ShopErrors", "service": "shop-api", "agent": "web-1", "severity": "critical"}
	start := time.Now().Add(-time.Minute).Truncate(time.Second)
	key := incidents.FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels}}).Key
	send := func(start time.Time) {
		t.Helper()
		if err := s.am.Send(ctx, []alerting.Alert{{Labels: labels, StartsAt: start, EndsAt: start.Add(3 * time.Hour)}}); err != nil {
			t.Fatal(err)
		}
	}
	waitLine := func() string {
		t.Helper()
		for range 100 {
			if l := s.inv.line(key); l != "" {
				return l
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no investigation line")
		return ""
	}
	count := func() (n int) {
		s.store.db.QueryRow(`SELECT count(*) FROM investigations WHERE key = ?`, key).Scan(&n)
		return n
	}

	send(start)
	line := waitLine()
	for _, want := range []string{"Degraded: shop-api: 30.0% of requests failed (before: 1.0%)", "Changed: shop-api version 1.4.2 first seen"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q lacks %q", line, want)
		}
	}
	// Added to the alert Alertmanager already holds, before the next send.
	var got string
	for range 50 {
		active, _, _ := s.am.Active(ctx)
		if len(active) == 1 {
			got = active[0].Annotations[investigationAnnotation]
		}
		if got != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got != line {
		t.Errorf("alert annotation %q, want %q", got, line)
	}

	inv, found, err := s.store.latestInvestigation(key, start)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	if inv.Trigger != "alert" || len(inv.Degraded) != 2 || !inv.Degraded[0].Related || inv.Degraded[1].Related {
		t.Errorf("degraded: %+v", inv.Degraded)
	}
	if len(inv.Changed) == 0 || !inv.Changed[0].Own {
		t.Errorf("changed: %+v", inv.Changed)
	}

	// The same episode again (the rule's next evaluation): no second run,
	// and the line stays on the alert.
	send(start)
	time.Sleep(200 * time.Millisecond)
	if n := count(); n != 1 {
		t.Errorf("%d investigations after the second send", n)
	}
	if a := s.alertAnnotations(labels)[investigationAnnotation]; a != line {
		t.Errorf("annotate: %q", a)
	}

	// After a restart the line is read back, not investigated again.
	s.inv = investigator{}
	send(start)
	waitLine()
	if n := count(); n != 1 {
		t.Errorf("%d investigations after a restart", n)
	}

	// A person's Run again later, made for an incident that began before
	// this alert episode (the tracker kept it open): it is the newest, so
	// the alert carries it, after the next send and after a restart too.
	again := inv
	again.Summary, again.Start, again.At, again.Trigger = "again", start.Add(-30*24*time.Hour), time.Now(), "someone"
	if err := s.store.saveInvestigation(&again); err != nil {
		t.Fatal(err)
	}
	s.inv.remember(key, again.At, again.Summary)
	send(start)
	if l := s.inv.line(key); l != "again" {
		t.Errorf("line after Run again: %q", l)
	}
	s.inv = investigator{}
	send(start)
	if l := s.inv.line(key); l != "again" {
		t.Errorf("line after Run again and a restart: %q", l)
	}
	if got, _, _ := s.store.latestInvestigation(key, start.Add(-30*24*time.Hour)); got.Summary != "again" {
		t.Errorf("the panel's run: %q", got.Summary)
	}

	// A new episode is a new investigation.
	send(start.Add(2 * time.Hour))
	time.Sleep(50 * time.Millisecond)
	for range 100 {
		if count() == 3 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := count(); n != 3 {
		t.Errorf("%d investigations after a new episode", n)
	}
}

func TestInvestigatorClaim(t *testing.T) {
	var iv investigator
	now := time.Now()
	if !iv.claim("a", now) || iv.claim("a", now) {
		t.Fatal("a running key claimed twice")
	}
	iv.done("a")
	for i := range investigationBurst - 1 {
		iv.claim(string(rune('b'+i)), now)
	}
	if iv.claim("storm", now) {
		t.Error("over the burst limit")
	}
	if !iv.claim("storm", now.Add(investigationBurstWindow)) {
		t.Error("not claimed after the window")
	}
}

func TestInvestigatorCovers(t *testing.T) {
	var iv investigator
	start := time.Now().Add(-time.Hour)
	iv.remember("a", start.Add(time.Minute), "line")
	if !iv.covers("a", start) || iv.line("a") != "line" {
		t.Error("a line run after the start does not cover the episode")
	}
	// Run long after an incident began (a person's Run again): still covers
	// an alert episode that started in between.
	iv.remember("a", start.Add(50*time.Minute), "again")
	if !iv.covers("a", start.Add(30*time.Minute)) || iv.line("a") != "again" {
		t.Error("a later run does not cover")
	}
	// A new episode after the run: the old line goes.
	if iv.covers("a", start.Add(2*time.Hour)) || iv.line("a") != "" {
		t.Error("an old line kept for a new episode")
	}
}

func TestInvestigationSummary(t *testing.T) {
	start := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	inv := Investigation{Start: start,
		Causes:   []Cause{{Title: "Out of memory"}},
		Degraded: []Finding{{Title: "Container cache on db-9 restarted twice", Score: 2}},
		// Only a change to the incident's own service or container is named.
		Changed: []Finding{{Title: "Container sshd on db-9 now runs sshd:local", Related: true, Score: 3},
			{Title: "Fleet profile web saved", At: start.Add(-20 * time.Minute), Score: 2},
			{Title: "shop-api version 1.4.2 first seen", At: start.Add(-12 * time.Minute), Related: true, Own: true, Score: 3}}}
	want := "Likely: Out of memory · Degraded: Container cache on db-9 restarted twice · Changed: shop-api version 1.4.2 first seen (12 min before)"
	if got := investigationSummary(inv); got != want {
		t.Errorf("summary\n got %q\nwant %q", got, want)
	}
	inv.Changed = inv.Changed[:2]
	if got := investigationSummary(inv); strings.Contains(got, "Changed") {
		t.Errorf("a change elsewhere in the line: %q", got)
	}
	if got := investigationSummary(Investigation{}); !strings.HasPrefix(got, "Nothing") {
		t.Errorf("empty: %q", got)
	}
	fs := rank([]Finding{{Title: "b", Score: 3}, {Title: "a", Score: 1, Related: true}, {Title: "c", Score: 2}})
	if fs[0].Title != "a" || fs[1].Title != "b" || fs[2].Title != "c" {
		t.Errorf("rank: %+v", fs)
	}
}
