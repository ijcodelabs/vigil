package server_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIgnores(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	_, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	type sil struct {
		ID, CreatedBy, Comment string
		Status                 struct{ State string }
	}
	active := func() []sil {
		_, body := admin("GET", "/alertmanager/api/v2/silences", "")
		var all, out []sil
		json.Unmarshal([]byte(body), &all)
		for _, s := range all {
			if strings.HasPrefix(s.CreatedBy, "ignore:") && s.Status.State == "active" {
				out = append(out, s)
			}
		}
		return out
	}
	if code, _ := admin("POST", "/api/v1/ignores", `{"matchers":["proxy=backend_archive"],"reason":""}`); code != 400 {
		t.Errorf("no reason: %d", code)
	}
	code, body := admin("POST", "/api/v1/ignores", `{"matchers":["alertname=~Haproxy.*","proxy=backend_archive"],"reason":"the archive is off on purpose"}`)
	var ig struct{ ID int64 }
	json.Unmarshal([]byte(body), &ig)
	if code != 200 || ig.ID == 0 {
		t.Fatalf("ignore: %d %s", code, body)
	}
	a := active()
	if len(a) != 1 || !strings.Contains(a[0].Comment, "the archive is off on purpose") {
		t.Fatalf("silences: %+v", a)
	}
	// Someone ends it under Silences: the next pass makes it again.
	if code, _ := admin("DELETE", "/alertmanager/api/v2/silence/"+a[0].ID, ""); code != 200 {
		t.Fatalf("expire: %d", code)
	}
	if len(active()) != 0 {
		t.Fatal("still active after expiring")
	}
	admin("POST", "/api/v1/ignores", `{"matchers":["proxy=backend_media"],"reason":"media is off too"}`) // runs a pass
	if n := len(active()); n != 2 {
		t.Errorf("after the next pass: %d active, want 2 (made again + the new one)", n)
	}
	_, list := admin("GET", "/api/v1/ignores", "")
	if !strings.Contains(list, "the archive is off on purpose") || strings.Contains(list, `"active":false`) {
		t.Errorf("list: %s", list)
	}
	if code, _ := admin("DELETE", fmt.Sprintf("/api/v1/ignores/%d", ig.ID), ""); code != 204 {
		t.Errorf("stop ignoring: %d", code)
	}
	if n := len(active()); n != 1 {
		t.Errorf("after stop ignoring one: %d active", n)
	}
}
