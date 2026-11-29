package server_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckins(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	_, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	job := func(method, path, token string) (int, string) {
		code, out, _ := c.do(method, path, "", "Authorization", "Bearer "+token)
		return code, out
	}

	for _, bad := range []string{`{"interval":"10s"}`, `{"interval":"24h","grace":"200h"}`, `{"interval":"24h","severity":"loud"}`} {
		if code, _ := admin("PUT", "/api/v1/checkins/backup", bad); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if code, _ := admin("PUT", "/api/v1/checkins/Bad Name", `{"interval":"1h"}`); code != 400 {
		t.Errorf("bad name: %d", code)
	}
	code, body := admin("PUT", "/api/v1/checkins/backup", `{"interval":"24h","grace":"30m","description":"nightly backup"}`)
	var made struct {
		Created bool
		Token   string
	}
	json.Unmarshal([]byte(body), &made)
	if code != 200 || !made.Created || len(made.Token) < 32 {
		t.Fatalf("create: %d %s", code, body)
	}
	// Changing settings keeps the token and does not show it again.
	if code, body := admin("PUT", "/api/v1/checkins/backup", `{"interval":"12h","severity":"critical"}`); code != 200 ||
		strings.Contains(body, `"token":`) {
		t.Errorf("update: %d %s", code, body)
	}
	other, _ := admin("PUT", "/api/v1/checkins/export", `{"interval":"1h"}`)
	if other != 200 {
		t.Fatal("second check-in")
	}

	// Only the check-in's own token is accepted, never the admin's or another's.
	if code, _ := job("POST", "/api/v1/checkins/backup/ping", "admin-token-secret"); code != 401 {
		t.Errorf("admin token on the ping: %d", code)
	}
	if code, _ := job("POST", "/api/v1/checkins/export/ping", made.Token); code != 401 {
		t.Errorf("backup's token for export: %d", code)
	}
	if code, _ := job("GET", "/api/v1/checkins/backup/ping?result=maybe", made.Token); code != 400 {
		t.Errorf("unknown result: %d", code)
	}

	state := func() map[string]any {
		_, body := admin("GET", "/api/v1/checkins/backup", "")
		var out struct {
			Checkin map[string]any
			Pings   []map[string]any
		}
		json.Unmarshal([]byte(body), &out)
		out.Checkin["pings"] = len(out.Pings)
		return out.Checkin
	}
	if s := state(); s["state"] != "new" || s["severity"] != "critical" || s["interval_seconds"] != 43200.0 {
		t.Errorf("before any call: %v", s)
	}
	if code, _ := job("POST", "/api/v1/checkins/backup/ping?result=start", made.Token); code != 200 {
		t.Fatal("start")
	}
	if s := state(); s["state"] != "running" {
		t.Errorf("after start: %v", s)
	}
	if code, _ := job("GET", "/api/v1/checkins/backup/ping?exit_code=3", made.Token); code != 200 {
		t.Fatal("exit code")
	}
	if s := state(); s["state"] != "failed" || s["last_exit_code"] != 3.0 || s["last_duration_seconds"] == nil {
		t.Errorf("after exit 3: %v", s)
	}
	if code, _ := job("POST", "/api/v1/checkins/backup/ping", made.Token); code != 200 {
		t.Fatal("ok")
	}
	if s := state(); s["state"] != "ok" || s["pings"] != 3 {
		t.Errorf("after ok: %v", s)
	}

	// A new token replaces the old one.
	_, body = admin("POST", "/api/v1/checkins/backup/token", "")
	var rot struct{ Token string }
	json.Unmarshal([]byte(body), &rot)
	if code, _ := job("POST", "/api/v1/checkins/backup/ping", made.Token); code != 401 {
		t.Errorf("old token after rotation: %d", code)
	}
	if code, _ := job("POST", "/api/v1/checkins/backup/ping", rot.Token); code != 200 {
		t.Errorf("new token: %d", code)
	}

	_, list := admin("GET", "/api/v1/checkins", "")
	if !strings.Contains(list, `"name":"backup"`) || !strings.Contains(list, `"name":"export"`) || strings.Contains(list, `"token":`) {
		t.Errorf("list: %s", list)
	}
	if code, _ := admin("DELETE", "/api/v1/checkins/backup", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if code, _ := job("POST", "/api/v1/checkins/backup/ping", rot.Token); code != 401 {
		t.Errorf("ping after delete: %d", code)
	}
	if code, _, _ := newClient(t, central.URL).do("PUT", "/api/v1/checkins/x", `{"interval":"1h"}`); code != 401 {
		t.Errorf("anonymous create: %d", code)
	}
}
