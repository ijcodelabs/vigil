package server_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Composite rules are saved only when the alerts they name exist (the
// built-in ones count) and do not go round in a circle; saved, they fire
// from the alerts they combine. Anomaly rules come from the Explore form
// as `anomaly:` and run as the expression they make.
func TestCompositeAndAnomalyRules(t *testing.T) {
	stores := &alertStores{}
	srv := httptest.NewServer(stores)
	defer srv.Close()
	_, central := startServer(t, srv.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	const file = `groups:
  - name: hosts
    interval: 1s
    rules:
      - alert: Busy
        expr: cpu_high
        labels: {severity: warning}
  - name: combined
    type: composite
    interval: 1s
    rules:
      - alert: BusyAndUp
        expr: Busy and not on(instance) HostDown
        labels: {severity: critical}
`
	for body, want := range map[string]string{
		strings.Replace(file, "HostDown", "Nobody", 1):    "no rule defines an alert called Nobody",
		strings.Replace(file, "HostDown", "BusyAndUp", 1): "circle",
		strings.Replace(file, "Busy and", "Busy >", 1):    `">" has no place`,
	} {
		if code, out := admin("PUT", "/api/v1/rules/config", body); code != 400 || !strings.Contains(out, want) {
			t.Errorf("%d %s, want 400 with %q", code, out, want)
		}
	}
	if code, out := admin("PUT", "/api/v1/rules/config", file); code != 204 {
		t.Fatalf("a composite naming a built-in alert: %d %s", code, out)
	}

	stores.mu.Lock()
	stores.cpuHigh = true
	stores.mu.Unlock()
	var alerts struct {
		Data struct {
			Alerts []struct {
				Labels map[string]string `json:"labels"`
				State  string            `json:"state"`
			} `json:"alerts"`
		} `json:"data"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for found := false; !found; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the composite alert did not fire: %+v", alerts)
		}
		_, body := admin("GET", "/api/v1/alerts", "")
		json.Unmarshal([]byte(body), &alerts)
		for _, a := range alerts.Data.Alerts {
			if a.Labels["alertname"] == "BusyAndUp" && a.State == "firing" {
				found = true
				if a.Labels["instance"] != "web-01" || a.Labels["agent"] != "web-01" || a.Labels["severity"] != "critical" {
					t.Errorf("labels: %v", a.Labels)
				}
			}
		}
	}
	if _, body := admin("GET", "/api/v1/rules", ""); !strings.Contains(body, `"type":"composite"`) {
		t.Errorf("rules status: %.300s", body)
	}

	// Anomaly: the expression it makes, and a rule added from the form.
	code, body := admin("POST", "/api/v1/rules/anomaly", `{"expr":"sum by (service) (rate(http_requests_total[10m]))","direction":"up"}`)
	if code != 200 || !strings.Contains(body, "offset 4w") || !strings.Contains(body, `"weeks":4`) {
		t.Errorf("anomaly expression: %d %s", code, body)
	}
	if code, body := admin("POST", "/api/v1/rules/anomaly", `{"expr":"up","weeks":30}`); code != 400 || !strings.Contains(body, "weeks must be") {
		t.Errorf("bad anomaly: %d %s", code, body)
	}
	add := `{"group":"hosts","alert":"TrafficUnusual","for":"15m","anomaly":{"expr":"sum by (service) (rate(http_requests_total[10m]))","sensitivity":2.5,"min_value":1}}`
	if code, body := admin("POST", "/api/v1/rules/config/alerts", add); code != 204 {
		t.Fatalf("add an anomaly rule: %d %s", code, body)
	}
	_, text := admin("GET", "/api/v1/rules/config", "")
	for _, want := range []string{"alert: TrafficUnusual", "anomaly:", "expr: 'sum by (service) (rate(http_requests_total[10m]))'",
		"weeks: 4", "sensitivity: 2.5", "direction: both", "min_value: 1", "for: 15m"} {
		if !strings.Contains(text, want) {
			t.Errorf("the rule file lacks %q:\n%s", want, text)
		}
	}
	if _, body := admin("GET", "/api/v1/rules", ""); !strings.Contains(body, `"name":"TrafficUnusual"`) || !strings.Contains(body, "anomaly_baseline") {
		t.Errorf("the anomaly rule does not run: %.500s", body)
	}
	for body, want := range map[string]string{
		`{"group":"hosts","alert":"X","expr":"up","anomaly":{"expr":"up"}}`:            "under anomaly and not expr",
		`{"group":"l","type":"logs","alert":"X","anomaly":{"expr":"up"}}`:              "takes a metric query",
		`{"group":"hosts","alert":"X","anomaly":{"expr":"up","direction":"sideways"}}`: "direction must be",
	} {
		if code, out := admin("POST", "/api/v1/rules/config/alerts", body); code != 400 || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s, want %q", body, code, out, want)
		}
	}
}
