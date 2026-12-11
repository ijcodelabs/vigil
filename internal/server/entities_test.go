package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// entityLogs stands in for the log store: a stats query gets counts, a
// line query two lines; every query is kept to check its filter.
type entityLogs struct {
	mu      sync.Mutex
	queries []string
}

func (f *entityLogs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/select/logsql/query" {
		io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
		return
	}
	r.ParseForm()
	q := r.Form.Get("query")
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	switch {
	case strings.Contains(q, "| stats") && strings.Contains(q, "ssh_from"):
		io.WriteString(w, `{"lines":"3","first":"2026-12-10T08:00:00Z","last":"2026-12-11T08:00:00Z","ssh_failed":"2","ssh_accepted":"1"}`+"\n")
	case strings.Contains(q, "| stats"):
		io.WriteString(w, `{"lines":"0"}`+"\n")
	default:
		io.WriteString(w, `{"_time":"2026-12-11T08:00:00Z","_msg":"Failed password for root from 203.0.113.7 port 4 ssh2","agent":"web-1"}`+"\n")
	}
}

func TestEntitiesAndVerdicts(t *testing.T) {
	logs := &entityLogs{}
	store := httptest.NewServer(logs)
	defer store.Close()
	srv, central := startServer(t, store.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}

	ctx, now := context.Background(), time.Now()
	ssh := func(name, agent string) alerting.Alert {
		return alerting.Alert{Labels: map[string]string{"alertname": name, "agent": agent, "ssh_from": "203.0.113.7", "category": "security", "severity": "warning"},
			Annotations: map[string]string{"summary": name + " on " + agent, "entities": "ip=ssh_from, host=agent"}, StartsAt: now, EndsAt: now.Add(time.Hour)}
	}
	err := srv.SendAlerts(ctx, []alerting.Alert{ssh("SshLoginAfterFailures", "web-1"), ssh("SshRootLogin", "web-2"),
		{Labels: map[string]string{"alertname": "DiskFull", "agent": "web-1", "severity": "warning"}, StartsAt: now, EndsAt: now.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	srv.SyncIncidents(ctx, now)

	_, body := admin("GET", "/api/v1/briefing", "")
	var b struct {
		Open []struct {
			ID       int64
			Labels   map[string]string
			Security bool
		}
	}
	json.Unmarshal([]byte(body), &b)
	ids := map[string]int64{}
	for _, in := range b.Open {
		ids[in.Labels["alertname"]] = in.ID
		if in.Security != (in.Labels["alertname"] != "DiskFull") {
			t.Errorf("%s: security %v", in.Labels["alertname"], in.Security)
		}
	}
	if len(ids) != 3 {
		t.Fatalf("open: %s", body)
	}

	// The incident page names its entities and the incident sharing one.
	_, body = admin("GET", fmt.Sprintf("/api/v1/incidents/%d", ids["SshLoginAfterFailures"]), "")
	var detail struct {
		Entities []struct{ Type, Value string }
		Related  []struct {
			Incident struct{ ID int64 }
			Shared   []struct{ Type, Value string }
		}
	}
	json.Unmarshal([]byte(body), &detail)
	if len(detail.Entities) != 2 || len(detail.Related) != 1 || detail.Related[0].Incident.ID != ids["SshRootLogin"] ||
		len(detail.Related[0].Shared) != 1 || detail.Related[0].Shared[0].Value != "203.0.113.7" {
		t.Errorf("incident detail: %s", body)
	}

	// Verdicts: only on security incidents, only known ones, only admins.
	p := func(name string) string { return fmt.Sprintf("/api/v1/incidents/%d/verdict", ids[name]) }
	if code, _ := admin("POST", p("DiskFull"), `{"verdict":"real"}`); code != 400 {
		t.Errorf("verdict on a disk alert: %d", code)
	}
	if code, _ := admin("POST", p("SshRootLogin"), `{"verdict":"perhaps"}`); code != 400 {
		t.Errorf("unknown verdict: %d", code)
	}
	if code, _ := admin("POST", "/api/v1/incidents/9999/verdict", `{"verdict":"real"}`); code != 404 {
		t.Errorf("unknown incident: %d", code)
	}
	if code, _, _ := newClient(t, central.URL).do("POST", p("SshRootLogin"), `{"verdict":"real"}`); code != 401 {
		t.Errorf("anonymous verdict: %d", code)
	}
	if code, body := admin("POST", p("SshRootLogin"), `{"verdict":"false_alarm","note":"the backup job logs in as root"}`); code != 204 {
		t.Errorf("verdict: %d %s", code, body)
	}
	if code, body := admin("POST", p("SshLoginAfterFailures"), `{"verdict":"real"}`); code != 204 {
		t.Errorf("verdict: %d %s", code, body)
	}
	_, tl := admin("GET", fmt.Sprintf("/api/v1/incidents/%d/timeline", ids["SshRootLogin"]), "")
	if !strings.Contains(tl, `"type":"verdict"`) || !strings.Contains(tl, "false alarm (the backup job logs in as root)") {
		t.Errorf("timeline: %s", tl)
	}
	_, rates := admin("GET", "/api/v1/rules/verdicts?days=90", "")
	var rr struct {
		Days  int
		Rules []struct {
			Rule           string
			Judged         int
			FalseAlarmRate float64 `json:"false_alarm_rate"`
		}
	}
	json.Unmarshal([]byte(rates), &rr)
	if rr.Days != 90 || len(rr.Rules) != 2 || rr.Rules[0].Rule != "SshRootLogin" || rr.Rules[0].FalseAlarmRate != 1 || rr.Rules[1].FalseAlarmRate != 0 {
		t.Errorf("rates: %s", rates)
	}
	if code, _ := admin("GET", "/api/v1/rules/verdicts?days=0", ""); code != 400 {
		t.Errorf("0 days: %d", code)
	}

	// The entity page: both incidents, and what each log source said.
	code, body := admin("GET", "/api/v1/entities/ip?value=203.0.113.7&days=7", "")
	var ent struct {
		Value     string
		Incidents []struct{ ID int64 }
		Sources   []struct {
			Name   string
			Query  string
			Counts map[string]int
			Lines  []map[string]string
		}
		FirstSeen time.Time `json:"first_seen"`
	}
	json.Unmarshal([]byte(body), &ent)
	if code != 200 || ent.Value != "203.0.113.7" || len(ent.Incidents) != 2 || len(ent.Sources) != 3 {
		t.Fatalf("entity: %d %s", code, body)
	}
	if s := ent.Sources[0]; s.Name != "ssh" || s.Counts["ssh_failed"] != 2 || len(s.Lines) != 1 || !strings.Contains(s.Query, `ssh_from:="203.0.113.7"`) {
		t.Errorf("ssh source: %+v", s)
	}
	if s := ent.Sources[1]; s.Name != "proxy" || s.Query != `client:="203.0.113.7"` || len(s.Lines) != 0 {
		t.Errorf("proxy source: %+v", s)
	}
	if s := ent.Sources[2]; s.Name != "security" || s.Query != `source:=security addr:="203.0.113.7"` {
		t.Errorf("security source: %+v", s)
	}
	if want := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC); !ent.FirstSeen.Equal(want) {
		t.Errorf("first seen %v", ent.FirstSeen)
	}
	// A quote in the value stays inside the string it is put in.
	admin("GET", "/api/v1/entities/user?value="+`x"%20OR%20*`, "")
	logs.mu.Lock()
	var quoted bool
	for _, q := range logs.queries {
		quoted = quoted || strings.Contains(q, `ssh_user:="x\" OR *"`)
	}
	logs.mu.Unlock()
	if !quoted {
		t.Error("the user name was not quoted in the query")
	}
	for _, bad := range []string{"/api/v1/entities/ip?value=nope", "/api/v1/entities/planet?value=x", "/api/v1/entities/ip?value=203.0.113.7&days=99"} {
		if code, _ := admin("GET", bad, ""); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
}
