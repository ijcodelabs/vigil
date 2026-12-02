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

func TestBacktest(t *testing.T) {
	var asked struct{ start, end, step string }
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		q := r.Form.Get("query")
		if r.URL.Path != "/api/v1/query_range" {
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
			return
		}
		if strings.Contains(q, "(") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"status":"error","error":"unparseable expression"}`)
			return
		}
		asked.start, asked.end, asked.step = r.Form.Get("start"), r.Form.Get("end"), r.Form.Get("step")
		start, _ := strconv.ParseInt(asked.start, 10, 64)
		// web-01 is over for minutes 10 to 20, web-02 for minutes 30 and 31.
		pts := func(from, to int) string {
			var p []string
			for i := from; i <= to; i++ {
				p = append(p, fmt.Sprintf(`[%d,"90"]`, start+int64(i)*60))
			}
			return strings.Join(p, ",")
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[`+
			`{"metric":{"host":"web-01"},"values":[%s]},{"metric":{"host":"web-02"},"values":[%s]}]}}`, pts(10, 20), pts(30, 31))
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

	post := func(body string) (int, string) {
		req, _ := http.NewRequest("POST", central.URL+"/api/v1/rules/backtest", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	code, body := post(`{"expr":"temp > 80","for":"5m","hours":1}`)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var res struct {
		Firings []struct {
			Labels  map[string]string `json:"labels"`
			Started time.Time         `json:"started"`
			Ended   time.Time         `json:"ended"`
			Lasted  float64           `json:"lasted_seconds"`
		} `json:"firings"`
		Blips       int       `json:"blips"`
		Evaluations int       `json:"evaluations"`
		Series      int       `json:"series"`
		From        time.Time `json:"from"`
		Step        float64   `json:"step_seconds"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if asked.step != "60s" || res.Step != 60 || res.Evaluations != 61 || res.Series != 2 {
		t.Errorf("asked %+v; step %v, %d evaluations, %d series", asked, res.Step, res.Evaluations, res.Series)
	}
	if len(res.Firings) != 1 || res.Blips != 1 {
		t.Fatalf("got %s", body)
	}
	f := res.Firings[0]
	if f.Labels["host"] != "web-01" || f.Labels["alertname"] != "" ||
		!f.Started.Equal(res.From.Add(15*time.Minute)) || !f.Ended.Equal(res.From.Add(21*time.Minute)) || f.Lasted != 360 {
		t.Errorf("firing %+v (from %v)", f, res.From)
	}

	// A week at one minute fits; a longer interval only makes fewer steps.
	if code, body := post(`{"expr":"temp > 80","hours":168}`); code != 200 || !strings.Contains(body, `"evaluations":10081`) {
		t.Errorf("a week: %d %.200s", code, body)
	}
	if code, body := post(`{"expr":"temp > 80","hours":168,"interval":"30s"}`); code != 200 || !strings.Contains(body, `"step_seconds":60`) || !strings.Contains(body, `"coarse":true`) {
		t.Errorf("a week of a 30s rule: %d %.300s", code, body)
	}
	if code, body := post(`{"expr":"temp > 80","hours":24,"interval":"5m"}`); code != 200 || !strings.Contains(body, `"step_seconds":300`) {
		t.Errorf("5m interval: %d %.200s", code, body)
	}
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{`{"expr":"rate(x[5m]"}`, 400, "unparseable"},
		{`{"type":"logs","expr":"_time:5m error | stats count()"}`, 400, "log rules"},
		{`{"expr":""}`, 400, "expression"},
		{`{"expr":"x","for":"soon"}`, 400, "for"},
	} {
		if code, body := post(c.body); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s", c.body, code, body)
		}
	}
}
