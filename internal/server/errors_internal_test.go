package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
)

// fakeLogStore answers the scan's two queries: the lines (whatever is
// pending, once) and the count of a window (for a burst).
type fakeLogStore struct {
	mu      sync.Mutex
	pending []map[string]string
	total   int // what a count says; 0: len(pending)
	starts  []string
	queries []string
}

func (f *fakeLogStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.ParseForm()
	q := r.Form.Get("query")
	if strings.HasSuffix(q, "| stats count() n") {
		fmt.Fprintf(w, `{"n":"%d"}`+"\n", f.total)
		return
	}
	f.starts = append(f.starts, r.Form.Get("start"))
	f.queries = append(f.queries, q)
	for _, row := range f.pending {
		b, _ := json.Marshal(row)
		w.Write(append(b, '\n'))
	}
	f.pending = nil
}

func (f *fakeLogStore) add(rows ...map[string]string) {
	f.mu.Lock()
	f.pending = append(f.pending, rows...)
	f.mu.Unlock()
}

const pyLine = "checkout failed\nTraceback (most recent call last):\n  File \"/srv/app/views.py\", line %d, in checkout\n    int(x)\nValueError: invalid literal for int() with base 10: '%s'"

func errLine(at time.Time, msg string, extra ...string) map[string]string {
	r := map[string]string{"_time": at.UTC().Format(time.RFC3339Nano), "_msg": msg, "agent": "web-01",
		"app": "errtrack-shop", "level": "error", "errtrack_test": "1"}
	for i := 0; i+1 < len(extra); i += 2 {
		r[extra[i]] = extra[i+1]
	}
	return r
}

func newErrorServer(t *testing.T, store http.Handler, tune func(*config.Server)) *Server {
	t.Helper()
	logs := httptest.NewServer(store)
	t.Cleanup(logs.Close)
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute), ExternalURL: "https://vigil.example.com"}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", logs.URL
	if tune != nil {
		tune(cfg)
	}
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// issueAlerts lists the active alerts the error tracking raised.
func issueAlerts(t *testing.T, s *Server) map[string]int {
	t.Helper()
	active, _, err := s.am.Active(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, a := range active {
		if a.Labels["source"] == "errors" {
			out[a.Labels["alertname"]+" "+a.Labels["issue"]]++
		}
	}
	return out
}

func TestErrorPass(t *testing.T) {
	fake := &fakeLogStore{}
	s := newErrorServer(t, fake, func(c *config.Server) { c.ErrorTracking.Filter = "errtrack_test:=1" })
	ctx := context.Background()
	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Second)

	// Two tracebacks of the same fault (other line, other value) and a
	// message without a stack.
	fake.add(errLine(t0, fmt.Sprintf(pyLine, 31, "abc"), "version", "1.4.0"),
		errLine(t0.Add(time.Second), fmt.Sprintf(pyLine, 33, "12x"), "version", "1.4.1"),
		errLine(t0.Add(2*time.Second), "payment gateway timeout after 3000 ms for order 991"))
	if err := s.errorPass(ctx, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if q := fake.queries[0]; !strings.Contains(q, "(errtrack_test:=1)") || !strings.Contains(q, "-source:=security") ||
		!strings.HasSuffix(q, "| sort by (_time) | limit 5000") {
		t.Errorf("query: %s", q)
	}
	list, err := s.store.Issues(IssueFilter{Status: "all", Limit: 10})
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %+v", err, list)
	}
	byType := map[string]Issue{}
	for _, i := range list {
		byType[i.Type] = i
	}
	py := byType["ValueError"]
	if py.Count != 2 || py.Status != "open" || py.Service != "errtrack-shop" || py.ServiceField != "app" ||
		py.FirstRelease != "1.4.0" || py.LastRelease != "1.4.1" || !strings.Contains(py.Example, "'12x'") ||
		py.Title != "ValueError: invalid literal for int() with base 10: '12x'" || py.Lang != "python" ||
		py.Query != `app:="errtrack-shop" _msg:"ValueError"` {
		t.Errorf("python issue: %+v", py)
	}
	plain := byType[""]
	if plain.Count != 1 || !strings.HasPrefix(plain.Query, `app:="errtrack-shop" _msg:~"payment gateway timeout after \\d+ ms`) {
		t.Errorf("plain issue: %+v", plain)
	}
	if a := issueAlerts(t, s); len(a) != 0 {
		t.Errorf("new issues alerted with alert_new off: %v", a)
	}

	// The next pass starts just after where this one ended.
	fake.add()
	s.errorPass(ctx, t0.Add(2*time.Minute))
	if want := t0.Add(time.Minute - errorLag + time.Nanosecond).UTC().Format(time.RFC3339Nano); fake.starts[1] != want {
		t.Errorf("second pass from %s, want %s", fake.starts[1], want)
	}

	// Resolved, then seen again: open again, a regression, one alert.
	resolvedAt := t0.Add(3 * time.Minute)
	s.store.SetIssueStatus(py.ID, "resolved", "alice", resolvedAt)
	s.store.SetIssueStatus(plain.ID, "ignored", "alice", resolvedAt)
	// A line written before the resolution and read after it is no regression.
	fake.add(errLine(resolvedAt.Add(-time.Second), fmt.Sprintf(pyLine, 31, "late")))
	s.errorPass(ctx, t0.Add(4*time.Minute))
	if i, _, _ := s.store.Issue(py.ID); i.Status != "resolved" || i.Count != 3 {
		t.Errorf("a line from before the resolution reopened it: %+v", i)
	}
	fake.add(errLine(resolvedAt.Add(time.Minute), fmt.Sprintf(pyLine, 40, "zz"), "version", "1.5.0"),
		errLine(resolvedAt.Add(time.Minute), "payment gateway timeout after 10 ms for order 7"))
	s.errorPass(ctx, t0.Add(5*time.Minute))
	back, _, _ := s.store.Issue(py.ID)
	if back.Status != "open" || !back.Regression || back.Regressions != 1 || back.LastRelease != "1.5.0" || back.FirstRelease != "1.4.0" {
		t.Errorf("after coming back: %+v", back)
	}
	ign, _, _ := s.store.Issue(plain.ID)
	if ign.Status != "ignored" || ign.Count != 2 {
		t.Errorf("ignored issue: %+v", ign)
	}
	want := fmt.Sprintf("ErrorIssueBack %d", py.ID)
	if a := issueAlerts(t, s); len(a) != 1 || a[want] != 1 {
		t.Errorf("alerts after the regression: %v, want only %s", a, want)
	}

	// Seen again while open: counted, no second regression.
	fake.add(errLine(resolvedAt.Add(90*time.Second), fmt.Sprintf(pyLine, 40, "yy")))
	s.errorPass(ctx, t0.Add(6*time.Minute))
	if i, _, _ := s.store.Issue(py.ID); i.Regressions != 1 || i.Count != 5 {
		t.Errorf("seen while open: %+v", i)
	}
	// Resolving by hand clears the flag.
	s.store.SetIssueStatus(py.ID, "open", "alice", t0.Add(7*time.Minute))
	if i, _, _ := s.store.Issue(py.ID); i.Regression {
		t.Error("reopened by hand, still flagged")
	}

	if sc := s.errorScan(); sc.Lines != 7 || sc.Skipped != 0 || sc.Error != "" || !sc.Enabled {
		t.Errorf("scan: %+v", sc)
	}
}

func TestErrorPassBurstAndNew(t *testing.T) {
	fake := &fakeLogStore{total: 50}
	s := newErrorServer(t, fake, func(c *config.Server) { c.ErrorTracking.MaxLines = 3; c.ErrorTracking.AlertNew = true })
	t0 := time.Now().Add(-5 * time.Minute)
	for i := range 3 {
		fake.add(errLine(t0.Add(time.Duration(i)*time.Second), "disk full on /var/lib/errtrack/data"))
	}
	if err := s.errorPass(context.Background(), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sc := s.errorScan(); sc.Lines != 3 || sc.Skipped != 47 {
		t.Errorf("burst: %+v", sc)
	}
	list, _ := s.store.Issues(IssueFilter{Status: "open", Limit: 10})
	if len(list) != 1 {
		t.Fatalf("%+v", list)
	}
	if a := issueAlerts(t, s); a[fmt.Sprintf("ErrorIssueNew %d", list[0].ID)] != 1 {
		t.Errorf("no alert for a new issue with alert_new: %v", a)
	}
}

func TestRecordErrorsBounded(t *testing.T) {
	s := newErrorServer(t, &fakeLogStore{}, nil)
	now := time.Now()
	var seen []errorSeen
	for i := range 5 {
		e, _ := lineError(errLine(now, fmt.Sprintf("failure kind-%c", 'a'+i)))
		seen = append(seen, e)
	}
	events, overflow, err := s.store.recordErrors("logs", now, seen, now, 3)
	if err != nil || len(events) != 3 || overflow != 2 {
		t.Errorf("%v: %d new, %d over", err, len(events), overflow)
	}
	if p, _ := s.store.errorPosition("logs"); !p.Equal(time.Unix(0, now.UnixNano())) {
		t.Errorf("position %v", p)
	}
}

func TestSpanError(t *testing.T) {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	e, ok := spanError(map[string]string{"_time": at, "name": "POST /cart", "status_code": "2",
		"resource_attr:service.name": "errtrack-cart", "resource_attr:service.version": "2.1.0",
		"event:0:event_attr:exception.type":       "TypeError",
		"event:0:event_attr:exception.message":    "x is undefined",
		"event:0:event_attr:exception.stacktrace": "TypeError: x is undefined\n    at add (/app/cart.js:3:9)"})
	if !ok || e.err.Type != "TypeError" || e.service != "errtrack-cart" || e.release != "2.1.0" || len(e.err.Frames) != 1 ||
		!strings.HasPrefix(e.raw, "span POST /cart\n") {
		t.Errorf("%v %+v", ok, e)
	}
	if _, ok := spanError(map[string]string{"_time": at, "status_code": "2"}); ok {
		t.Error("a failed span without an exception became an issue")
	}
}

func TestOTLPExceptionFields(t *testing.T) {
	e, _ := lineError(errLine(time.Now(), "could not charge", "service", "errtrack-pay", "exception_type", "stripe.CardError",
		"exception_message", "card declined", "exception_stacktrace", "Traceback (most recent call last):\n  File \"/app/pay.py\", line 3, in charge\nstripe.CardError: card declined"))
	if e.err.Type != "stripe.CardError" || e.field != "service" || len(e.err.Frames) != 1 || e.raw != "could not charge" {
		t.Errorf("%+v", e)
	}
}

func TestErrorsAPI(t *testing.T) {
	fake := &fakeLogStore{}
	s := newErrorServer(t, fake, nil)
	t0 := time.Now().Add(-5 * time.Minute)
	fake.add(errLine(t0, fmt.Sprintf(pyLine, 1, "a")), errLine(t0, "token=abcdefabcdefabcdef1234 rejected", "app", "errtrack-auth"))
	if err := s.errorPass(context.Background(), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s.Handler())
	defer web.Close()
	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, web.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin-token-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	var list struct {
		Issues   []Issue
		Services []string
		Scan     ErrorScan
	}
	code, body := call("GET", "/api/v1/errors?sort=count", "")
	json.Unmarshal([]byte(body), &list)
	if code != 200 || len(list.Issues) != 2 || len(list.Services) != 2 || len(list.Issues[0].Hours) != 24 || list.Scan.Lines != 2 {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, "abcdefabcdefabcdef1234") {
		t.Error("the example's secret is shown")
	}
	// The masked part of the message matches any word in the query.
	if !strings.Contains(body, `"query":"app:=\"errtrack-auth\" _msg:~\"token=\\\\S+ rejected\""`) {
		t.Errorf("query for a masked message: %s", body)
	}
	if code, body := call("GET", "/api/v1/errors?q=valueerror&service=errtrack-shop", ""); code != 200 || strings.Count(body, `"fingerprint"`) != 1 {
		t.Errorf("filtered: %d %s", code, body)
	}
	if code, _ := call("GET", "/api/v1/errors?status=gone", ""); code != 400 {
		t.Errorf("bad status filter: %d", code)
	}
	id := list.Issues[0].ID
	var one struct {
		Issue Issue
		Hours []struct{ N int64 }
		Days  []struct{ N int64 }
	}
	code, body = call("GET", fmt.Sprintf("/api/v1/errors/%d", id), "")
	json.Unmarshal([]byte(body), &one)
	if code != 200 || one.Issue.ID != id || len(one.Hours) != 48 || len(one.Days) != 14 || one.Hours[47].N+one.Hours[46].N != 1 {
		t.Errorf("one: %d %s", code, body)
	}
	if code, _ := call("POST", fmt.Sprintf("/api/v1/errors/%d/status", id), `{"status":"done"}`); code != 400 {
		t.Errorf("bad status: %d", code)
	}
	if code, _ := call("POST", "/api/v1/errors/999/status", `{"status":"resolved"}`); code != 404 {
		t.Errorf("missing issue: %d", code)
	}
	if code, _ := call("POST", fmt.Sprintf("/api/v1/errors/%d/status", id), `{"status":"resolved"}`); code != 204 {
		t.Errorf("resolve: %d", code)
	}
	if code, body := call("GET", "/api/v1/errors?status=resolved", ""); code != 200 || strings.Count(body, `"fingerprint"`) != 1 || !strings.Contains(body, `"status_by":"admin`) {
		t.Errorf("resolved list: %d %s", code, body)
	}
	if code, _ := call("GET", "/api/v1/errors/abc", ""); code != 404 {
		t.Errorf("bad id: %d", code)
	}
}
