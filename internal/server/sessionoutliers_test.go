package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// GET /api/v1/sessions/outliers reads the sessions of 30 days from the log
// store once, and lists the one far above the rest with how many times the
// usual it is.
func TestSessionOutliersAPI(t *testing.T) {
	now := time.Now().UTC()
	var calls atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/select/logsql/query") {
			io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
			return
		}
		q := r.FormValue("query")
		if !strings.Contains(q, `_msg:"claude_code.api_request"`) {
			return // tool and prompt counts: none
		}
		calls.Add(1)
		for i := 0; i < 25; i++ {
			usd := "1"
			if i == 0 {
				usd = "8"
			}
			b, _ := json.Marshal(map[string]string{"session_id": fmt.Sprintf("s%d", i), "agent": "mac", "user_email": "dev@example.com",
				"usd": usd, "calls": "10", "started": now.Add(-time.Duration(i+1) * time.Hour).Format(time.RFC3339Nano),
				"last": now.Add(-time.Duration(i+1)*time.Hour + 20*time.Minute).Format(time.RFC3339Nano)})
			fmt.Fprintln(w, string(b))
		}
	}))
	defer store.Close()
	_, central := startServer(t, store.URL)
	c := newClient(t, central.URL)
	get := func(q string) (int, string) {
		code, body, _ := c.do("GET", "/api/v1/sessions/outliers?"+q, "", "Authorization", "Bearer admin-token-secret")
		return code, body
	}
	for _, q := range []string{"days=0", "days=91", "from=x", "to=x"} {
		if code, _ := get(q); code != 400 {
			t.Errorf("%q: %d", q, code)
		}
	}
	code, body := get("")
	var res struct {
		Baseline struct {
			Sessions int
			Enough   bool
			Measures map[string]struct{ Median, P95 float64 }
		}
		Outliers []struct {
			Session  string `json:"session_id"`
			Times    float64
			Measures []struct{ Measure string }
		}
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if res.Baseline.Sessions != 25 || !res.Baseline.Enough || res.Baseline.Measures["cost_usd"].Median != 1 {
		t.Errorf("baseline: %+v", res.Baseline)
	}
	if len(res.Outliers) != 1 || res.Outliers[0].Session != "s0" || res.Outliers[0].Times != 8 || res.Outliers[0].Measures[0].Measure != "cost_usd" {
		t.Errorf("outliers: %s", body)
	}
	get("")
	if n := calls.Load(); n != 1 {
		t.Errorf("%d reads of 30 days for two requests", n)
	}
}
