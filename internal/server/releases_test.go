package server_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// releaseStore answers the release comparison's queries: per version, when
// it had requests (the range query), and per endpoint its requests,
// failures and percentiles.
type releaseStore struct {
	mu    sync.Mutex
	at    float64                          // "now" in the test, the window's end
	live  map[string][2]float64            // version -> [from, to] of its requests
	table map[string]map[string][4]float64 // version -> endpoint -> requests, failed, p50, p95
	seen  []string
}

func (s *releaseStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	q := r.Form.Get("query")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, q)
	vec := func(rows []map[string]any) {
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": rows}})
	}
	if strings.HasSuffix(r.URL.Path, "query_range") {
		start, _ := strconv.ParseFloat(r.Form.Get("start"), 64)
		end, _ := strconv.ParseFloat(r.Form.Get("end"), 64)
		step, _ := strconv.ParseFloat(r.Form.Get("step"), 64)
		rows := []map[string]any{}
		for v, span := range s.live {
			var points [][]any
			for t := start; t <= end; t += step {
				val := 0.0
				if t > span[0] && t-step < span[1] {
					val = 12
				}
				points = append(points, []any{t, fmt.Sprint(val)})
			}
			rows = append(rows, map[string]any{"metric": map[string]string{"service_version": v}, "values": points})
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": rows}})
		return
	}
	col := 0
	switch {
	case strings.Contains(q, "histogram_quantile(0.5,"):
		col = 2
	case strings.Contains(q, "histogram_quantile(0.95,"):
		col = 3
	case strings.Contains(q, `status="error"`):
		col = 1
	}
	whole := strings.Contains(q, "sum by (service_version, le)")
	rows := []map[string]any{}
	for v, eps := range s.table {
		labels := func(name string) map[string]string {
			m := map[string]string{}
			if name != "" {
				m["span_name"], m["kind"] = name, "server"
			}
			if v != "" {
				m["service_version"] = v
			}
			return m
		}
		if whole { // the service's own percentiles: the busiest endpoint's will do
			best := [4]float64{}
			for _, row := range eps {
				if row[0] > best[0] {
					best = row
				}
			}
			rows = append(rows, map[string]any{"metric": labels(""), "value": []any{s.at, fmt.Sprint(best[col])}})
			continue
		}
		for name, row := range eps {
			rows = append(rows, map[string]any{"metric": labels(name), "value": []any{s.at, fmt.Sprint(row[col])}})
		}
	}
	vec(rows)
}

func TestReleases(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	from := now.Add(-6 * time.Hour)
	store := &releaseStore{at: float64(now.Unix()),
		live: map[string][2]float64{
			"1.4.2":  {float64(from.Add(-time.Hour).Unix()), float64(now.Add(-2 * time.Hour).Unix())},
			"1.10.0": {float64(now.Add(-3 * time.Hour).Unix()), float64(now.Unix())},
			"":       {float64(from.Unix()), float64(now.Unix())},
		},
		table: map[string]map[string][4]float64{
			"1.4.2": {"GET /cart": {1000, 10, 0.02, 0.1}, "GET /orders": {500, 0, 0.05, 0.2}, "POST /rare": {5, 0, 0.1, 0.2}, "GET /old": {100, 0, 0.01, 0.02}},
			"1.10.0": {"GET /cart": {1000, 80, 0.02, 0.1}, "GET /orders": {500, 0, 0.05, 0.21}, "POST /rare": {8, 4, 0.1, 0.2}, "GET /new": {50, 0, 0.01, 0.02},
				"GET /quiet": {math.NaN(), 0, math.NaN(), math.NaN()}},
			"": {"GET /cart": {50, 0, 0.02, 0.1}},
		}}
	ts := httptest.NewServer(store)
	defer ts.Close()
	_, central := startServer(t, ts.URL)
	c := newClient(t, central.URL)
	c.csrf = false
	ask := func(path string) (int, map[string]any) {
		code, body, _ := c.do("GET", path, "", "Authorization", "Bearer admin-token-secret")
		var out map[string]any
		json.Unmarshal([]byte(body), &out)
		if out == nil {
			out = map[string]any{"body": body}
		}
		return code, out
	}
	win := fmt.Sprintf("from=%d&to=%d", from.Unix(), now.Unix())

	for path, want := range map[string]int{
		"/api/v1/services/shop-api/releases?from=x":                                                      400,
		fmt.Sprintf("/api/v1/services/shop-api/releases?from=%d&to=%d", now.Unix()-60, now.Unix()):       400,
		fmt.Sprintf("/api/v1/services/shop-api/releases?from=%d&to=%d", now.Unix()-40*86400, now.Unix()): 400,
	} {
		if code, out := ask(path); code != want {
			t.Errorf("%s: %d %v, want %d", path, code, out, want)
		}
	}
	if code, _, _ := c.do("GET", "/api/v1/services/shop-api/releases?"+win, ""); code != 401 {
		t.Errorf("anonymous: %d", code)
	}

	code, out := ask("/api/v1/services/shop-api/releases?" + win)
	if code != 200 {
		t.Fatalf("releases: %d %v", code, out)
	}
	vs := out["versions"].([]any)
	if len(vs) != 2 || vs[0].(map[string]any)["version"] != "1.4.2" || vs[1].(map[string]any)["version"] != "1.10.0" {
		t.Fatalf("versions (by first seen, not by name): %v", vs)
	}
	old, newer := vs[0].(map[string]any), vs[1].(map[string]any)
	if old["before_window"] != true || newer["before_window"] != false || old["requests"] != 1605.0 || newer["errors"] != 84.0 {
		t.Errorf("versions: %v", vs)
	}
	if first, _ := time.Parse(time.RFC3339, newer["first_seen"].(string)); first.Sub(now.Add(-3*time.Hour)).Abs() > 2*time.Minute {
		t.Errorf("1.10.0 first seen %v, want about %v", first, now.Add(-3*time.Hour))
	}
	if out["a"] != "1.4.2" || out["b"] != "1.10.0" || out["unversioned"] != 50.0 || out["verdict"] != "worse" {
		t.Errorf("compared %v with %v, unversioned %v, verdict %v", out["a"], out["b"], out["unversioned"], out["verdict"])
	}
	eps := map[string]map[string]any{}
	for _, e := range out["endpoints"].([]any) {
		m := e.(map[string]any)
		eps[m["name"].(string)] = m
	}
	for name, want := range map[string]string{"GET /cart": "worse", "GET /orders": "no change", "POST /rare": "not enough data", "GET /new": "new", "GET /old": "gone"} {
		if eps[name]["verdict"] != want {
			t.Errorf("%s: %v, want %s", name, eps[name], want)
		}
	}
	if len(eps) != 5 {
		t.Errorf("endpoints: %v", eps)
	}
	if first := out["endpoints"].([]any)[0].(map[string]any); first["name"] != "GET /cart" {
		t.Errorf("the worse endpoint should come first: %v", first)
	}
	// Rates are per second of the version's own time: 1.10.0 ran three hours.
	b := eps["GET /cart"]["b"].(map[string]any)
	if r := b["rate"].(float64); math.Abs(r-1000.0/(3*3600)) > 0.01 {
		t.Errorf("1.10.0 GET /cart rate %v, want about %v", r, 1000.0/(3*3600))
	}
	if b["error_pct"] != 8.0 || b["p95"] != 0.1 {
		t.Errorf("1.10.0 GET /cart: %v", b)
	}

	// Any two, either way round; an unknown version: nothing to compare.
	code, out = ask("/api/v1/services/shop-api/releases?" + win + "&a=1.10.0&b=1.4.2")
	if code != 200 || out["a"] != "1.10.0" || out["b"] != "1.4.2" || out["verdict"] != "better" {
		t.Errorf("reversed: %d a=%v b=%v %v", code, out["a"], out["b"], out["verdict"])
	}
	code, out = ask("/api/v1/services/shop-api/releases?" + win + "&a=1.10.0")
	if code != 200 || out["a"] != "1.4.2" || out["b"] != "1.10.0" {
		t.Errorf("a version against itself: %d a=%v b=%v", code, out["a"], out["b"])
	}
	code, out = ask("/api/v1/services/shop-api/releases?" + win + "&a=0.0.1")
	if code != 200 || out["a"] != nil || len(out["endpoints"].([]any)) != 0 {
		t.Errorf("unknown version: %d %v", code, out)
	}

	// The name is quoted; versions never reach a query.
	code, _ = ask("/api/v1/services/" + url.PathEscape(`a"}or{x="`) + "/releases?" + win)
	if code != 200 {
		t.Errorf("odd name: %d", code)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for _, q := range store.seen {
		if strings.Contains(q, "1.4.2") || strings.Contains(q, "1.10.0") {
			t.Errorf("a version in a query: %s", q)
		}
	}
	if last := store.seen[len(store.seen)-1]; !strings.Contains(last, `service="a\"}or{x=\""`) {
		t.Errorf("the name was not quoted: %s", last)
	}
}
