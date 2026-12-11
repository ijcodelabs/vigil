package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

func TestCalibration(t *testing.T) {
	var step string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.URL.Path != "/api/v1/query_range" || r.Form.Get("query") != "ALERTS" {
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
			return
		}
		step = r.Form.Get("step")
		start, _ := strconv.ParseInt(r.Form.Get("start"), 10, 64)
		end, _ := strconv.ParseInt(r.Form.Get("end"), 10, 64)
		st, _ := time.ParseDuration(step)
		at := func(i int) int64 { return start + int64(i)*int64(st.Seconds()) }
		pts := func(ranges ...[2]int) string {
			var p []string
			for _, r := range ranges {
				for i := r[0]; i <= r[1]; i++ {
					p = append(p, fmt.Sprintf(`[%d,"1"]`, at(i)))
				}
			}
			return "[" + strings.Join(p, ",") + "]"
		}
		n := int((end - start) / int64(st.Seconds()))
		// Over one day at a minute: Flappy fires 4 times for 2 minutes
		// each; Noisy 5 times for an hour on two hosts; Busy all the time;
		// Pending is pending twice and never fires; Quiet never shows.
		var noisyA, noisyB [][2]int
		for k := 0; k < 5; k++ {
			noisyA = append(noisyA, [2]int{k*200 + 10, k*200 + 69})
			noisyB = append(noisyB, [2]int{k*200 + 100, k*200 + 159})
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[`+
			`{"metric":{"__name__":"ALERTS","alertname":"Flappy","alertstate":"firing","host":"a"},"values":%s},`+
			`{"metric":{"__name__":"ALERTS","alertname":"Flappy","alertstate":"pending","host":"a"},"values":%s},`+
			`{"metric":{"__name__":"ALERTS","alertname":"Noisy","alertstate":"firing","host":"a"},"values":%s},`+
			`{"metric":{"__name__":"ALERTS","alertname":"Noisy","alertstate":"firing","host":"b"},"values":%s},`+
			`{"metric":{"__name__":"ALERTS","alertname":"Busy","alertstate":"firing"},"values":%s},`+
			`{"metric":{"__name__":"ALERTS","alertname":"Pending","alertstate":"pending","host":"c"},"values":%s}`+
			`]}}`,
			pts([2]int{100, 101}, [2]int{300, 301}, [2]int{500, 501}, [2]int{700, 701}),
			pts([2]int{98, 99}, [2]int{298, 299}),
			pts(noisyA...), pts(noisyB...),
			pts([2]int{0, n}),
			pts([2]int{50, 52}, [2]int{60, 61}))
	}))
	defer store.Close()

	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin",
		HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = store.URL, store.URL
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	central := httptest.NewServer(srv.Handler())
	defer central.Close()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, central.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	rules := `
groups:
  - name: g
    interval: 1h
    rules:
      - {alert: Flappy, expr: flappy}
      - {alert: Noisy, expr: noisy, labels: {severity: warning}}
      - {alert: Busy, expr: busy}
      - {alert: Pending, expr: pending, for: 5m}
      - {alert: Quiet, expr: quiet}
      - {record: not_an_alert, expr: x}
`
	if code, body := do("PUT", "/api/v1/rules/config", rules); code != http.StatusNoContent {
		t.Fatalf("rules: %d %s", code, body)
	}
	if code, _ := do("GET", "/api/v1/rules/calibration?range=2d", ""); code != 400 {
		t.Errorf("unknown range: %d", code)
	}
	code, body := do("GET", "/api/v1/rules/calibration?range=1d", "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if step != "60s" {
		t.Errorf("step %s", step)
	}
	var res struct {
		Rules []struct {
			Alert         string   `json:"alert"`
			Firings       int      `json:"firings"`
			Flaps         int      `json:"flaps"`
			Blips         int      `json:"blips"`
			Series        int      `json:"series"`
			Share         float64  `json:"share"`
			FiringSeconds float64  `json:"firing_seconds"`
			Verdicts      []string `json:"verdicts"`
		} `json:"rules"`
	}
	json.Unmarshal([]byte(body), &res)
	got := map[string]string{}
	var order []string
	for _, r := range res.Rules {
		got[r.Alert] = fmt.Sprintf("firings=%d flaps=%d blips=%d series=%d verdicts=%v", r.Firings, r.Flaps, r.Blips, r.Series, r.Verdicts)
		order = append(order, r.Alert)
		if r.Alert == "Busy" && r.Share < 0.99 {
			t.Errorf("Busy share %v", r.Share)
		}
		if r.Alert == "Noisy" && r.FiringSeconds != 10*3600 {
			t.Errorf("Noisy firing time %v", r.FiringSeconds)
		}
	}
	want := map[string]string{
		// Its two pending stretches led to firing: not blips.
		"Flappy":  "firings=4 flaps=4 blips=0 series=1 verdicts=[noisy flapping]",
		"Noisy":   "firings=10 flaps=0 blips=0 series=2 verdicts=[noisy]",
		"Busy":    "firings=1 flaps=0 blips=0 series=1 verdicts=[always]",
		"Pending": "firings=0 flaps=0 blips=2 series=0 verdicts=[never]",
		"Quiet":   "firings=0 flaps=0 blips=0 series=0 verdicts=[never]",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %s, want %s", k, got[k], v)
		}
	}
	// Built-in rules are listed too. The problems come first, the rules
	// that never fired last.
	pos := map[string]int{}
	for i, a := range order {
		pos[a] = i
	}
	if !(pos["Noisy"] < pos["Busy"] && pos["Busy"] < pos["Quiet"] && pos["Flappy"] < pos["Pending"] && pos["Busy"] <= 2) {
		t.Errorf("order %v", order)
	}
}
