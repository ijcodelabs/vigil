package server_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

func TestServiceInfo(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	srv, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	if code, _ := admin("PUT", "/api/v1/service-info/shop-api", `{"runbook":"javascript:alert(1)"}`); code != 400 {
		t.Errorf("a runbook that is not a web link: %d", code)
	}
	if code, body := admin("PUT", "/api/v1/service-info/shop-api",
		`{"owner":"payments team","runbook":"https://wiki.example.com/shop-api","channel":"#payments"}`); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	_, list := admin("GET", "/api/v1/service-info", "")
	if !strings.Contains(list, `"shop-api":{"owner":"payments team"`) {
		t.Errorf("list: %s", list)
	}

	now := time.Now()
	srv.SendAlerts(context.Background(), []alerting.Alert{{Labels: map[string]string{"alertname": "HighErrorRate", "service": "shop-api",
		"severity": "warning"}, Annotations: map[string]string{"summary": "errors"}, StartsAt: now, EndsAt: now.Add(time.Hour)}})
	_, body := admin("GET", "/alertmanager/api/v2/alerts", "")
	var alerts []struct{ Annotations map[string]string }
	json.Unmarshal([]byte(body), &alerts)
	if len(alerts) != 1 || alerts[0].Annotations["service_owner"] != "payments team" ||
		alerts[0].Annotations["runbook_url"] != "https://wiki.example.com/shop-api" || alerts[0].Annotations["chat_channel"] != "#payments" ||
		alerts[0].Annotations["summary"] != "errors" {
		t.Errorf("alert annotations: %s", body)
	}

	// Emptying every field removes the service's entry.
	admin("PUT", "/api/v1/service-info/shop-api", `{}`)
	if _, list := admin("GET", "/api/v1/service-info", ""); strings.Contains(list, "shop-api") {
		t.Errorf("after clearing: %s", list)
	}
}
