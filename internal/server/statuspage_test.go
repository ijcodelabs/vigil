package server_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStatusPage(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	_, central := startServer(t, stores.URL)
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}
	anon := func(path string) (int, string) {
		code, out, _ := newClient(t, central.URL).do("GET", path, "")
		return code, out
	}
	status := func() map[string]any {
		_, body := admin("GET", "/api/v1/status", "")
		var v map[string]any
		json.Unmarshal([]byte(body), &v)
		return v
	}
	comp := func(name string) string {
		for _, x := range status()["components"].([]any) {
			if m := x.(map[string]any); m["name"] == name {
				return m["state"].(string)
			}
		}
		return "missing"
	}

	if code, _ := admin("PUT", "/api/v1/status/config", "components: [{name: API, title: x, matchers: [a=b]}]"); code != 400 {
		t.Errorf("bad name: %d", code)
	}
	if code, _ := admin("PUT", "/api/v1/status/config", "components: [{name: api, title: API, matchers: []}]"); code != 400 {
		t.Errorf("no matchers: %d", code)
	}
	cfg := "title: Shop status\ncomponents:\n  - {name: api, title: API, matchers: [service=shop-api]}\n  - {name: web, title: Website, matchers: [probe=shop-home]}\n"
	if code, body := admin("PUT", "/api/v1/status/config", cfg); code != 204 {
		t.Fatalf("config: %d %s", code, body)
	}

	// match_any: a component seen through several kinds of alert, under a group.
	if code, _ := admin("PUT", "/api/v1/status/config", "components: [{name: api, title: API, match_any: [[]]}]"); code != 400 {
		t.Errorf("empty match_any set: %d", code)
	}
	if code, _ := admin("PUT", "/api/v1/status/config", "components: [{name: api, title: API, match_any: [['a=~(']]}]"); code != 400 {
		t.Errorf("bad match_any matcher: %d", code)
	}
	cfg = cfg + "  - name: chat\n    title: Chat\n    group: Shop\n    match_any:\n      - [alertname=HaproxyBackendDown, proxy=chat_backend]\n      - ['container=~chat-ws|chat-redis']\n  - {name: voice, title: Voice, group: Shop, match_any: [[proxy=voice_backend], [container=voice-redis]]}\n"
	if code, body := admin("PUT", "/api/v1/status/config", cfg); code != 204 {
		t.Fatalf("config with match_any: %d %s", code, body)
	}

	// Private by default.
	if code, _ := anon("/status"); code != 401 {
		t.Errorf("private page, anonymous: %d", code)
	}
	if s := status(); s["overall"] != "operational" || len(s["components"].([]any)) != 4 ||
		len(s["components"].([]any)[0].(map[string]any)["days"].([]any)) != 90 {
		t.Errorf("all well: %v", s)
	}

	// A critical alert about the API: outage; a warning about the site: degraded.
	post := func(labels string) {
		code, body, _ := c.do("POST", "/alertmanager/api/v2/alerts", `[{"labels":`+labels+`}]`,
			"Authorization", "Bearer admin-token-secret", "Content-Type", "application/json")
		if code != 200 {
			t.Fatalf("alert: %d %s", code, body)
		}
	}
	post(`{"alertname":"ApiDown","service":"shop-api","severity":"critical"}`)
	post(`{"alertname":"ProbeSlow","probe":"shop-home","severity":"warning"}`)
	if comp("api") != "outage" || comp("web") != "degraded" || status()["overall"] != "outage" {
		t.Errorf("with alerts: api %s, web %s, overall %v", comp("api"), comp("web"), status()["overall"])
	}
	if comp("chat") != "operational" || comp("voice") != "operational" {
		t.Errorf("before their alerts: chat %s, voice %s", comp("chat"), comp("voice"))
	}
	post(`{"alertname":"HaproxyBackendDown","proxy":"chat_backend","severity":"warning"}`)
	post(`{"alertname":"ContainerRestarting","container":"voice-redis","severity":"warning"}`)
	post(`{"alertname":"HaproxyBackendDown","proxy":"web_backend","severity":"critical"}`) // nobody's backend here
	if comp("chat") != "degraded" || comp("voice") != "degraded" {
		t.Errorf("an alert of the first set (chat %s) and of the second (voice %s)", comp("chat"), comp("voice"))
	}
	if _, page := admin("GET", "/status", ""); !strings.Contains(page, "<h3>Shop</h3>") || strings.Count(page, `<div class="panel">`) < 2 {
		t.Errorf("the group heading is missing from the page")
	}
	// A maintenance window over the API: maintenance, not outage.
	now := time.Now().UTC()
	win := fmt.Sprintf(`{"title":"API upgrade","matchers":["service=shop-api"],"start":%q,"end":%q}`,
		now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	if code, body := admin("PUT", "/api/v1/maintenance/api-upgrade", win); code != 200 {
		t.Fatalf("window: %d %s", code, body)
	}
	if comp("api") != "maintenance" {
		t.Errorf("api during maintenance: %s", comp("api"))
	}

	// Notices: started, updated, resolved.
	code, body := admin("POST", "/api/v1/status/notices", `{"title":"Slow checkout","impact":"minor","message":"We are looking into slow payments."}`)
	var n struct{ ID int64 }
	json.Unmarshal([]byte(body), &n)
	if code != 200 || n.ID == 0 {
		t.Fatalf("notice: %d %s", code, body)
	}
	if status()["overall"] != "degraded" {
		t.Errorf("overall with a minor notice, a degraded site and the api in maintenance: %v", status()["overall"])
	}
	_, mb := admin("POST", "/api/v1/status/notices", `{"title":"Down","impact":"major","message":"Nothing works."}`)
	var major struct{ ID int64 }
	json.Unmarshal([]byte(mb), &major)
	if status()["overall"] != "outage" {
		t.Errorf("a major notice: %v", status()["overall"])
	}
	admin("DELETE", fmt.Sprintf("/api/v1/status/notices/%d", major.ID), "")
	if code, _ := admin("POST", fmt.Sprintf("/api/v1/status/notices/%d/updates", n.ID), `{"state":"maybe","message":"x"}`); code != 400 {
		t.Errorf("bad state: %d", code)
	}
	admin("POST", fmt.Sprintf("/api/v1/status/notices/%d/updates", n.ID), `{"state":"resolved","message":"Payments are fast again."}`)
	if ns := status()["notices"].([]any); len(ns) != 1 || ns[0].(map[string]any)["resolved"] == nil ||
		len(ns[0].(map[string]any)["updates"].([]any)) != 2 {
		t.Errorf("notices: %v", ns)
	}

	// Public: anyone sees the page, and nothing internal is on it.
	if code, _ := admin("PUT", "/api/v1/status/config", "public: true\n"+cfg); code != 204 {
		t.Fatal("public")
	}
	code, page := anon("/status")
	if code != 200 || !strings.Contains(page, "Shop status") || !strings.Contains(page, "API upgrade") ||
		!strings.Contains(page, "Payments are fast again.") {
		t.Errorf("public page: %d %s", code, page)
	}
	_, js := anon("/api/v1/status")
	for _, leak := range []string{"shop-api", "service=", "shop-home", "ApiDown", "matchers", "admin-token"} {
		if strings.Contains(page, leak) || strings.Contains(js, leak) {
			t.Errorf("the public page shows %q", leak)
		}
	}
	if code, _ := anon("/api/v1/status/config"); code != 401 {
		t.Errorf("config is admin only: %d", code)
	}

	// An internal component (the parts behind the services) shows only to
	// signed-in users; its outage does not reach the public banner.
	internal := "public: true\ncomponents:\n  - {name: web, title: Website, matchers: [probe=shop-home]}\n" +
		"  - {name: vault, title: Secrets store, internal: true, matchers: [service=vault]}\n"
	if code, body := admin("PUT", "/api/v1/status/config", internal); code != 204 {
		t.Fatalf("internal config: %d %s", code, body)
	}
	post(`{"alertname":"VaultSealed","service":"vault","severity":"critical"}`)
	for _, n := range []int64{1, 2, 3, 4} { // the earlier notices would raise the banner: resolve them
		admin("DELETE", fmt.Sprintf("/api/v1/status/notices/%d", n), "")
	}
	_, js = anon("/api/v1/status")
	_, page = anon("/status")
	if strings.Contains(js, "vault") || strings.Contains(js, "Secrets store") || strings.Contains(page, "Secrets store") {
		t.Errorf("the public page shows the internal component: %s", js)
	}
	if !strings.Contains(page, `<meta name="robots" content="noindex">`) {
		t.Error("the page asks search engines to list it")
	}
	if strings.Contains(js, `"overall":"outage"`) {
		t.Errorf("the internal outage reached the public banner: %s", js)
	}
	if comp("vault") != "outage" {
		t.Errorf("signed in, the internal component: %s", comp("vault"))
	}
	// A private page (sign-in checked before the handler) shows them too.
	admin("PUT", "/api/v1/status/config", strings.Replace(internal, "public: true", "public: false", 1))
	if comp("vault") != "outage" {
		t.Errorf("signed in on a private page, the internal component: %s", comp("vault"))
	}
}
