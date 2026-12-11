package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

// fakeMetrics answers range and instant queries with one series per
// agent and records every query it was asked.
func fakeMetrics(t *testing.T) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		q := r.Form.Get("query")
		mu.Lock()
		asked = append(asked, r.URL.Path+" "+q)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/query_range":
			start, _ := strconv.ParseInt(r.Form.Get("start"), 10, 64)
			var pts []string
			for i := 0; i < 10; i++ {
				pts = append(pts, fmt.Sprintf(`[%d,"%d"]`, start+int64(i)*60, 40+i))
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"agent":"web-01"},"values":[%s]}]}}`, strings.Join(pts, ","))
		case "/api/v1/query":
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"agent":"web-01"},"value":[1,"97.25"]}]}}`)
		default:
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

const reportDashboard = `{"title": "Web hosts", "variables": [{"name": "agent", "label": "agent"}], "panels": [
  {"title": "CPU busy", "type": "timeseries", "unit": "percent", "w": 6, "h": 3, "queries": [{"expr": "cpu_busy{agent=~\"$agent\"}", "legend": "{{agent}}"}]},
  {"title": "Disk free", "type": "stat", "unit": "percent", "w": 3, "h": 2, "warn": 90, "queries": [{"expr": "disk_free{agent=~\"$agent\"}"}]},
  {"title": "Layout", "type": "map", "w": 6, "h": 3, "queries": [{"expr": "up", "node": "agent", "tier": "a"}]}]}`

type reportEnv struct {
	srv      *server.Server
	central  *httptest.Server
	admin    *client
	dataDir  string
	asked    func() []string
	messages func() []string
}

func setupReports(t *testing.T) reportEnv {
	store, asked := fakeMetrics(t)
	e := reportEnv{asked: asked, dataDir: t.TempDir()}
	cfg := &config.Server{DataDir: e.dataDir, IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute), ExternalURL: "https://vigil.example.com"}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = store.URL, store.URL
	var err error
	if e.srv, err = server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	e.central = httptest.NewServer(e.srv.Handler())
	t.Cleanup(func() { e.central.Close(); e.srv.Close() })
	e.admin = newClient(t, e.central.URL)
	e.admin.login("admin", "admin-token-secret")
	for id, body := range map[string]string{"web": reportDashboard,
		"secret-stuff": `{"title": "Secret stuff", "panels": [{"title": "Hidden", "type": "stat", "w": 3, "h": 2, "queries": [{"expr": "secret_metric"}]}]}`} {
		if code, out, _ := e.admin.do("PUT", "/api/v1/dashboards/"+id, body); code != 204 {
			t.Fatalf("dashboard %s: %d %s", id, code, out)
		}
	}
	port, _, messages := relay(t)
	e.messages = messages
	settings := fmt.Sprintf(`{"settings": {"host": "127.0.0.1", "port": %d, "security": "none", "from": "vigil@example.com"}, "password_action": "none", "password": "admin-token-secret"}`, port)
	if code, out, _ := e.admin.do("PUT", "/api/v1/email", settings); code != 204 {
		t.Fatalf("email: %d %s", code, out)
	}
	return e
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }

// htmlPart reads a mail's HTML part.
func htmlPart(t *testing.T, raw string) string {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	r := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := r.NextPart()
		if err != nil {
			t.Fatalf("no HTML part: %v", err)
		}
		if strings.HasPrefix(p.Header.Get("Content-Type"), "text/html") {
			b, _ := io.ReadAll(p)
			return string(b)
		}
	}
}

// A schedule sends once per due time: several passes of the loop, or a
// server that was down over several due times, send one mail.
func TestReportScheduleSendsOnce(t *testing.T) {
	e := setupReports(t)
	admin, asked, messages, srv, j := e.admin, e.asked, e.messages, e.srv, js
	now := time.Now().UTC()
	sch := map[string]any{"kind": "dashboard", "dashboard": "web", "last": 21600, "variables": map[string]string{"agent": "web-01"},
		"every": "daily", "hour": (now.Hour() + 2) % 24, "zone": "UTC", "to": []string{"Ops <ops@example.com>"}, "subject": "Daily web hosts"}
	code, out, _ := admin.do("POST", "/api/v1/reports", j(sch))
	if code != 200 {
		t.Fatalf("create: %d %s", code, out)
	}
	if code, out, _ := admin.do("POST", "/api/v1/reports", j(map[string]any{"kind": "dashboard", "dashboard": "nope", "every": "daily", "to": []string{"a@example.com"}})); code != 400 {
		t.Errorf("unknown dashboard: %d %s", code, out)
	}
	_, list, _ := admin.do("GET", "/api/v1/reports?dashboard=web", "")
	if !strings.Contains(list, `"next":`) || !strings.Contains(list, `"created_by":"admin"`) {
		t.Errorf("list: %s", list)
	}

	ctx := context.Background()
	srv.SendDueReports(ctx, now.Add(time.Hour)) // not due yet
	if n := len(messages()); n != 0 {
		t.Fatalf("sent before it was due: %d", n)
	}
	// Three days later: three due times passed, one mail.
	later := now.Add(3*24*time.Hour + 3*time.Hour)
	for i := 0; i < 3; i++ {
		srv.SendDueReports(ctx, later.Add(time.Duration(i)*time.Minute))
	}
	msgs := messages()
	if len(msgs) != 1 {
		t.Fatalf("%d mails, want 1", len(msgs))
	}
	page := htmlPart(t, msgs[0])
	for _, want := range []string{"Web hosts", "CPU busy", "web-01", "49.0%", "Disk free", "97.2%", "Maps are shown in vigil only", "agent: web-01"} {
		if !strings.Contains(page, want) {
			t.Errorf("the mail lacks %q:\n%s", want, page)
		}
	}
	if !strings.Contains(msgs[0], "Subject: Daily web hosts") || !strings.Contains(msgs[0], "multipart/alternative") {
		t.Errorf("headers: %.400s", msgs[0])
	}
	if strings.Contains(page, "<script") || strings.Contains(page, "<svg") {
		t.Error("the mail has script or SVG")
	}
	for _, q := range asked() {
		if strings.Contains(q, "$agent") || (strings.Contains(q, "cpu_busy") && !strings.Contains(q, `agent=~"web-01"`)) {
			t.Errorf("query not filled in: %s", q)
		}
	}
	// The next day's due time sends again, once.
	srv.SendDueReports(ctx, later.Add(24*time.Hour))
	srv.SendDueReports(ctx, later.Add(24*time.Hour+time.Minute))
	if n := len(messages()); n != 2 {
		t.Errorf("%d mails after the next day, want 2", n)
	}
	// Send now does not move the due times.
	var created struct{ ID int64 }
	json.Unmarshal([]byte(out), &created)
	if _, out, _ := admin.do("POST", fmt.Sprintf("/api/v1/reports/%d/send", created.ID), ""); !strings.Contains(out, `"ok":true`) {
		t.Errorf("send now: %s", out)
	}
	srv.SendDueReports(ctx, later.Add(24*time.Hour+2*time.Minute))
	if n := len(messages()); n != 3 {
		t.Errorf("%d mails after send now, want 3", n)
	}
	code, prev, h := admin.do("GET", fmt.Sprintf("/api/v1/reports/%d/preview", created.ID), "")
	if code != 200 || !strings.Contains(prev, "CPU busy") || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("preview: %d %s", code, h)
	}
	if code, _, _ := admin.do("DELETE", fmt.Sprintf("/api/v1/reports/%d", created.ID), ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
}

// A share link shows its dashboard, and only it, to someone without an
// account; expired and removed links, and anything that is not a link,
// are all the same 404; the token is not kept in the data files.
func TestShareLink(t *testing.T) {
	e := setupReports(t)
	admin, asked, central, srv, j := e.admin, e.asked, e.central, e.srv, js
	code, out, _ := admin.do("POST", "/api/v1/shares", j(map[string]any{"dashboard": "web", "last": 86400, "expires_days": 7,
		"variables": map[string]string{"agent": "web-01"}, "note": "for the shop team"}))
	if code != 200 {
		t.Fatalf("create: %d %s", code, out)
	}
	var made struct {
		ID    int64
		Token string
		Path  string
	}
	json.Unmarshal([]byte(out), &made)
	if !regexp.MustCompile(`^vsh_[A-Za-z0-9_-]{43}$`).MatchString(made.Token) || made.Path != "/share/"+made.Token {
		t.Fatalf("token: %s", out)
	}
	for _, bad := range []map[string]any{{"dashboard": "web", "expires_days": 365}, {"dashboard": "web", "variables": map[string]string{"other": "x"}},
		{"dashboard": "nope"}, {"dashboard": "web", "last": 7}} {
		if code, out, _ := admin.do("POST", "/api/v1/shares", j(bad)); code != 400 {
			t.Errorf("%v: %d %s", bad, code, out)
		}
	}

	visitor := &http.Client{}
	get := func(path string) (int, string, http.Header) {
		resp, err := visitor.Get(central.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	before := len(asked())
	// The visitor tries to choose another agent: the link's value stays.
	code, page, h := get(made.Path + "?var-agent=db-01&last=31536000")
	if code != 200 {
		t.Fatalf("share page: %d %s", code, page)
	}
	for _, want := range []string{"Web hosts", "CPU busy", "<svg", "Disk free", "agent: web-01"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, "Secret stuff") || strings.Contains(page, "<script") || strings.Contains(page, "for the shop team") {
		t.Error("the page shows more than its dashboard")
	}
	if !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") || h.Get("Referrer-Policy") != "no-referrer" ||
		h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", h)
	}
	ran := asked()[before:]
	if len(ran) != 2 {
		t.Errorf("queries run for the page: %q", ran)
	}
	for _, q := range ran {
		if !strings.Contains(q, `agent=~"web-01"`) || strings.Contains(q, "db-01") || strings.Contains(q, "secret_metric") {
			t.Errorf("query run for the page: %s", q)
		}
	}
	// Seen again within the cache time: no new queries.
	get(made.Path)
	if n := len(asked()); n != before+2 {
		t.Errorf("a cached view asked the store again: %d", n-before)
	}
	// Without an account, the API stays shut, the token opens nothing there.
	for _, p := range []string{"/api/v1/query?query=secret_metric", "/api/v1/dashboards/secret-stuff", "/api/v1/dashboards"} {
		if code, _, _ := get(p); code != 401 {
			t.Errorf("%s without an account: %d", p, code)
		}
		req, _ := http.NewRequest("GET", central.URL+p, nil)
		req.Header.Set("Authorization", "Bearer "+made.Token)
		if resp, err := visitor.Do(req); err == nil {
			if resp.StatusCode != 401 {
				t.Errorf("%s with the share token: %d", p, resp.StatusCode)
			}
			resp.Body.Close()
		}
	}

	_, list, _ := admin.do("GET", "/api/v1/shares?dashboard=web", "")
	if !strings.Contains(list, `"last_used":`) || !strings.Contains(list, `"uses":2`) || !strings.Contains(list, `"title":"Web hosts"`) || strings.Contains(list, made.Token) {
		t.Errorf("list: %s", list)
	}

	// The data files hold the token's hash, never the token.
	files := map[string][]byte{}
	filepath.Walk(e.dataDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			b, _ := os.ReadFile(p)
			files[p] = b
		}
		return nil
	})
	if len(files) == 0 {
		t.Fatal("no data files found")
	}
	for p, b := range files {
		if bytes.Contains(b, []byte(made.Token)) || bytes.Contains(b, []byte(strings.TrimPrefix(made.Token, "vsh_"))) {
			t.Errorf("%s holds the token in the clear", p)
		}
	}

	// Not a link, a near miss, an expired link, a removed link: all 404.
	for _, p := range []string{"/share/nothing", "/share/" + made.Token[:len(made.Token)-1] + "x", "/share/vsh_"} {
		if code, _, _ := get(p); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
	if err := srv.ExpireShare(made.ID); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := get(made.Path); code != 404 {
		t.Errorf("expired: %d", code)
	}
	code, out, _ = admin.do("POST", "/api/v1/shares", j(map[string]any{"dashboard": "web", "expires_days": 1}))
	json.Unmarshal([]byte(out), &made)
	if code, _, _ := get(made.Path); code != 200 {
		t.Fatalf("second link: %d", code)
	}
	if code, _, _ := admin.do("DELETE", fmt.Sprintf("/api/v1/shares/%d", made.ID), ""); code != 204 {
		t.Errorf("remove: %d", code)
	}
	if code, _, _ := get(made.Path); code != 404 {
		t.Errorf("removed: %d", code)
	}

	// Views are limited per link.
	_, out, _ = admin.do("POST", "/api/v1/shares", j(map[string]any{"dashboard": "web"}))
	json.Unmarshal([]byte(out), &made)
	limited := false
	for i := 0; i < 40 && !limited; i++ {
		code, _, _ := get(made.Path)
		limited = code == 429
	}
	if !limited {
		t.Error("40 views in a row were not limited")
	}
}
