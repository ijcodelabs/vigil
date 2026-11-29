package server_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIncidentWork(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	_, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	if code, _ := admin("POST", "/api/v1/incidents", `{"title":""}`); code != 400 {
		t.Errorf("no title: %d", code)
	}
	code, body := admin("POST", "/api/v1/incidents", `{"title":"Customers cannot log in","severity":"critical"}`)
	var made struct{ ID int64 }
	json.Unmarshal([]byte(body), &made)
	if code != 200 || made.ID == 0 {
		t.Fatalf("declare: %d %s", code, body)
	}
	p := func(what string) string { return fmt.Sprintf("/api/v1/incidents/%d/%s", made.ID, what) }
	for _, c := range []struct{ path, body string }{
		{p("owner"), `{"owner":"ada"}`}, {p("severity"), `{"severity":"warning"}`}, {p("notes"), `{"text":"the login service restarts in a loop"}`},
	} {
		if code, body := admin("POST", c.path, c.body); code != 204 {
			t.Errorf("%s: %d %s", c.path, code, body)
		}
	}
	if code, _ := admin("POST", p("severity"), `{"severity":"loud"}`); code != 400 {
		t.Errorf("bad severity: %d", code)
	}
	_, tl := admin("GET", p("timeline"), "")
	for _, want := range []string{`"type":"declared"`, `"type":"owner"`, `"type":"note"`, "restarts in a loop"} {
		if !strings.Contains(tl, want) {
			t.Errorf("timeline lacks %s: %s", want, tl)
		}
	}
	if code, _ := admin("POST", p("resolve"), `{"comment":"restarted with more memory"}`); code != 204 {
		t.Errorf("resolve: %d", code)
	}
	_, one := admin("GET", fmt.Sprintf("/api/v1/incidents/%d", made.ID), "")
	if !strings.Contains(one, `"state":"resolved"`) || !strings.Contains(one, `"owner":"ada"`) {
		t.Errorf("after resolving: %s", one)
	}
	_, stats := admin("GET", "/api/v1/incidents/stats?days=7", "")
	if !strings.Contains(stats, `"total":1`) || !strings.Contains(stats, `"declared":1`) || !strings.Contains(stats, `"resolved":1`) {
		t.Errorf("stats: %s", stats)
	}
	if code, _ := admin("GET", "/api/v1/incidents/stats?days=99", ""); code != 400 {
		t.Errorf("99 days: %d", code)
	}
	if code, _, _ := newClient(t, central.URL).do("POST", "/api/v1/incidents", `{"title":"x"}`); code != 401 {
		t.Errorf("anonymous declare: %d", code)
	}
}
