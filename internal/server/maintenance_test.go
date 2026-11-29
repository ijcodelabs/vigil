package server_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMaintenanceSilences(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	_, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	silences := func() []map[string]any {
		_, body := admin("GET", "/alertmanager/api/v2/silences", "")
		var out []map[string]any
		json.Unmarshal([]byte(body), &out)
		var mine []map[string]any
		for _, s := range out {
			if s["createdBy"] == "maintenance:db-upgrade" {
				mine = append(mine, s)
			}
		}
		return mine
	}
	active := func() int {
		n := 0
		for _, s := range silences() {
			if s["status"].(map[string]any)["state"] == "active" {
				n++
			}
		}
		return n
	}
	now := time.Now().UTC()
	window := func(from, to time.Duration) string {
		return fmt.Sprintf(`{"title":"database upgrade","matchers":["agent=db-1","alertname=~Host.*"],"start":%q,"end":%q}`,
			now.Add(from).Format(time.RFC3339), now.Add(to).Format(time.RFC3339))
	}

	if code, body := admin("PUT", "/api/v1/maintenance/db-upgrade", `{"title":"x","matchers":[]}`); code != 400 {
		t.Errorf("no matchers: %d %s", code, body)
	}
	// Covering now: silenced at once.
	if code, body := admin("PUT", "/api/v1/maintenance/db-upgrade", window(-time.Minute, time.Hour)); code != 200 || !strings.Contains(body, `"active":true`) {
		t.Fatalf("save: %d %s", code, body)
	}
	if n := active(); n != 1 {
		t.Fatalf("%d active maintenance silences, want 1: %v", n, silences())
	}
	s := silences()[0]
	if !strings.Contains(fmt.Sprint(s["comment"]), "database upgrade") || len(s["matchers"].([]any)) != 2 {
		t.Errorf("silence: %v", s)
	}
	// Saving it again changes nothing: still one.
	admin("PUT", "/api/v1/maintenance/db-upgrade", window(-time.Minute, time.Hour))
	if n := active(); n != 1 {
		t.Errorf("after saving again: %d active", n)
	}
	// Moved to tomorrow: the silence ends now, the window shows its next start.
	code, body := admin("PUT", "/api/v1/maintenance/db-upgrade", window(24*time.Hour, 25*time.Hour))
	if code != 200 || !strings.Contains(body, `"active":false`) || !strings.Contains(body, `"next"`) {
		t.Errorf("moved: %d %s", code, body)
	}
	if n := active(); n != 0 {
		t.Errorf("after moving it away: %d active", n)
	}
	// Back to now, then deleted: the silence ends with it.
	admin("PUT", "/api/v1/maintenance/db-upgrade", window(-time.Minute, time.Hour))
	if n := active(); n != 1 {
		t.Errorf("back: %d active", n)
	}
	_, list := admin("GET", "/api/v1/maintenance", "")
	if !strings.Contains(list, `"name":"db-upgrade"`) || !strings.Contains(list, `"active_until"`) {
		t.Errorf("list: %s", list)
	}
	if code, _ := admin("DELETE", "/api/v1/maintenance/db-upgrade", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if n := active(); n != 0 {
		t.Errorf("after delete: %d active", n)
	}
	if code, _, _ := newClient(t, central.URL).do("PUT", "/api/v1/maintenance/x", window(0, time.Hour)); code != 401 {
		t.Errorf("anonymous: %d", code)
	}
}
