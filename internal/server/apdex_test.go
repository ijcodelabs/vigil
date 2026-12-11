package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// apdexStore answers the Apdex queries: shop-api has one endpoint whose
// 100 ok requests all took between 0.25 and 0.5 s, and 100 requests in all.
type apdexStore struct {
	mu   sync.Mutex
	seen []string
}

func (a *apdexStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.FormValue("query")
	a.mu.Lock()
	a.seen = append(a.seen, q)
	a.mu.Unlock()
	lbl := func(extra ...string) map[string]string {
		m := map[string]string{"service": "shop-api"}
		if strings.Contains(q, "span_name") {
			m["span_name"], m["kind"] = "GET /items", "server"
		}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	var result []any
	add := func(m map[string]string, v float64) {
		result = append(result, map[string]any{"metric": m, "value": []any{1, fmt.Sprint(v)}})
	}
	switch {
	case strings.Contains(q, "_bucket"):
		for _, le := range []string{"0.1", "0.25", "0.5", "1", "2.5", "5", "10", "30", "+Inf"} {
			n := 100.0
			if le == "0.1" || le == "0.25" {
				n = 0
			}
			add(lbl("le", le), n)
		}
	case strings.Contains(q, `status="error"`):
		add(lbl(), 0)
	case strings.Contains(q, "_sum"):
		add(lbl(), 40)
	default:
		add(lbl(), 100)
	}
	json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
}

func TestApdexRoute(t *testing.T) {
	store := &apdexStore{}
	ts := httptest.NewServer(store)
	defer ts.Close()
	_, central := startServer(t, ts.URL)
	c := newClient(t, central.URL)
	c.csrf = false
	do := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	for q, want := range map[string]int{
		"service=bad%20name":       400,
		"start=10&end=20":          400, // shorter than a minute
		"start=1&end=99999999":     400, // longer than 31 days
		"end=x":                    400,
		"service=shop-api":         200,
		"start=1000&end=4600":      200,
		"service=shop-api&end=1e9": 200,
	} {
		if code, body := do("GET", "/api/v1/apdex?"+q, ""); code != want {
			t.Errorf("%s: %d %s, want %d", q, code, body, want)
		}
	}

	type result struct {
		Services map[string]struct {
			TMs       int      `json:"t_ms"`
			Default   bool     `json:"default_t"`
			Score     *float64 `json:"score"`
			Band      string   `json:"band"`
			Endpoints []struct {
				Name   string  `json:"name"`
				Impact float64 `json:"impact"`
				Score  float64 `json:"score"`
			} `json:"endpoints"`
		} `json:"services"`
	}
	get := func(q string) result {
		code, body := do("GET", "/api/v1/apdex?"+q, "")
		var r result
		if code != 200 || json.Unmarshal([]byte(body), &r) != nil {
			t.Fatalf("%s: %d %s", q, code, body)
		}
		return r
	}
	// Default T 500 ms: every request satisfied.
	r := get("service=shop-api")
	s := r.Services["shop-api"]
	if !s.Default || s.TMs != 500 || s.Score == nil || *s.Score != 1 || s.Band != "excellent" || len(s.Endpoints) != 1 || s.Endpoints[0].Impact != 1 {
		t.Errorf("default T: %+v", s)
	}

	// T = 125 ms: 4T = 0.5 s is a bound; every request is over T, under 4T.
	if code, body := do("PUT", "/api/v1/service-info/shop-api", `{"apdex_ms": 125}`); code != 200 {
		t.Fatalf("set T: %d %s", code, body)
	}
	if code, _ := do("PUT", "/api/v1/service-info/shop-api", `{"apdex_ms": 9000}`); code != 400 {
		t.Errorf("T over the limit: %d", code)
	}
	r = get("")
	s = r.Services["shop-api"]
	if s.Default || s.TMs != 125 || s.Score == nil || *s.Score != 0.5 || s.Band != "poor" || s.Endpoints != nil {
		t.Errorf("T 125 ms, all services: %+v", s)
	}
	_, list := do("GET", "/api/v1/service-info", "")
	if !strings.Contains(list, `"apdex_ms":125`) {
		t.Errorf("service-info: %s", list)
	}
	// Only the threshold set: the entry stays; nothing set removes it.
	do("PUT", "/api/v1/service-info/shop-api", `{}`)
	if _, list := do("GET", "/api/v1/service-info", ""); strings.Contains(list, "shop-api") {
		t.Errorf("after clearing: %s", list)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	for _, q := range store.seen {
		if strings.Contains(q, "_bucket") && !strings.Contains(q, `status="ok"`) {
			t.Errorf("failed requests counted as satisfied: %s", q)
		}
		if !strings.Contains(q, `kind=~"server|consumer"`) {
			t.Errorf("not only requests: %s", q)
		}
	}
}
