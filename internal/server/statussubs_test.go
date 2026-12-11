package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

// Subscribing to the status page by email: the form, the confirmation
// mail, one mail for a burst of changes, the unsubscribe link, the limits.
func TestStatusSubscriptions(t *testing.T) {
	stores := httptest.NewServer(&alertStores{})
	defer stores.Close()
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute), ExternalURL: "https://status.example.com/"}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = stores.URL, stores.URL
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	central := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { central.Close(); srv.Close() })
	port, _, messages := relay(t)
	admin := newClient(t, central.URL)
	if code := admin.login("admin", "admin-token-secret"); code != 204 {
		t.Fatalf("login: %d", code)
	}
	anon := newClient(t, central.URL)
	anon.csrf = false
	form := func(path string, v url.Values) (int, string) {
		code, body, _ := anon.do("POST", path, v.Encode(), "Content-Type", "application/x-www-form-urlencoded")
		return code, body
	}
	ctx := context.Background()
	deliver := func() { srv.DeliverStatusMail(ctx, time.Now().Add(time.Hour)) }
	count := func() int {
		_, body, _ := admin.do("GET", "/api/v1/status/subscribers", "")
		var v struct{ Count int }
		json.Unmarshal([]byte(body), &v)
		return v.Count
	}

	doc := "title: Shop status\npublic: true\ncomponents:\n  - {name: api, title: API, matchers: [service=shop-api]}\n" +
		"  - {name: web, title: Website, matchers: [probe=shop-home]}\n  - {name: vault, title: Secrets, internal: true, matchers: [service=vault]}\n"
	if code, body, _ := admin.do("PUT", "/api/v1/status/config", doc); code != 204 {
		t.Fatalf("config: %d %s", code, body)
	}
	// No email yet: the page says so, and the form is refused.
	if _, page, _ := anon.do("GET", "/status", ""); !strings.Contains(page, "not available") || strings.Contains(page, `action="/status/subscribe"`) {
		t.Errorf("without email the page offers the form")
	}
	if code, _ := form("/status/subscribe", url.Values{"email": {"pat@example.com"}}); code != 404 {
		t.Errorf("subscribe without email: %d", code)
	}
	email := fmt.Sprintf(`{"settings":{"host":"127.0.0.1","port":%d,"security":"none","from":"vigil <vigil@example.com>"},"password_action":"none","password":"admin-token-secret"}`, port)
	if code, body, _ := admin.do("PUT", "/api/v1/email", email); code != 204 {
		t.Fatalf("email: %d %s", code, body)
	}
	_, page, h := anon.do("GET", "/status", "")
	if !strings.Contains(page, `action="/status/subscribe"`) || !strings.Contains(page, `value="api"`) || strings.Contains(page, `value="vault"`) ||
		!strings.Contains(h.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Errorf("the form, without internal components:\n%s", page)
	}

	// Subscribe: the same answer for every address; a confirmation mail.
	if code, body := form("/status/subscribe", url.Values{"email": {"nope"}}); code != 400 {
		t.Errorf("bad address: %d %s", code, body)
	}
	code, body := form("/status/subscribe", url.Values{"email": {"Pat@Example.com"}, "components": {"api", "vault", "ghost"}})
	if code != 200 || !strings.Contains(body, "Check your inbox") {
		t.Fatalf("subscribe: %d %s", code, body)
	}
	form("/status/subscribe", url.Values{"email": {"all@example.com"}})
	deliver()
	confirmRe := regexp.MustCompile(`https://status\.example\.com(/status/confirm/\S+)`)
	links := map[string]string{}
	for _, m := range messages() {
		to := regexp.MustCompile(`(?m)^To: (\S+)\r$`).FindStringSubmatch(m)
		l := confirmRe.FindStringSubmatch(m)
		if to == nil || l == nil || strings.Contains(m, "List-Unsubscribe") {
			t.Fatalf("confirmation mail:\n%s", m)
		}
		links[to[1]] = l[1]
	}
	if len(links) != 2 || links["pat@example.com"] == "" || count() != 0 {
		t.Fatalf("confirmations: %v, subscribers before confirming: %d", links, count())
	}
	// GET only shows (scanners fetch links); POST confirms.
	if code, body, _ := anon.do("GET", links["pat@example.com"], ""); code != 200 || !strings.Contains(body, "Confirm") || count() != 0 {
		t.Errorf("GET confirm: %d %s, count %d", code, body, count())
	}
	for _, l := range links {
		if code, body := form(l, nil); code != 200 || !strings.Contains(body, "Subscribed") {
			t.Errorf("confirm: %d %s", code, body)
		}
	}
	if code, _ := form(links["pat@example.com"][:len(links["pat@example.com"])-3]+"abc", nil); code != 403 {
		t.Errorf("tampered link: %d", code)
	}
	_, body, _ = admin.do("GET", "/api/v1/status/subscribers", "")
	if !strings.Contains(body, `"email":"pat@example.com","components":["api"]`) || count() != 2 {
		t.Errorf("subscribers: %s", body)
	}

	// The first look only records the page; a change waits, then one mail
	// per subscriber tells all that changed in the window.
	now := time.Now()
	if err := srv.StatusNewsOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	post := func(labels string, ended bool) {
		end := ""
		if ended {
			end = fmt.Sprintf(`,"endsAt":%q`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339))
		}
		code, body, _ := admin.do("POST", "/alertmanager/api/v2/alerts", `[{"labels":`+labels+end+`}]`, "Content-Type", "application/json")
		if code != 200 {
			t.Fatalf("alert: %d %s", code, body)
		}
	}
	apiDown := `{"alertname":"ApiDown","service":"shop-api","severity":"critical"}`
	post(apiDown, false)
	post(`{"alertname":"VaultSealed","service":"vault","severity":"critical"}`, false) // internal: never mailed
	admin.do("POST", "/api/v1/status/notices", `{"title":"Slow checkout","impact":"minor","message":"We are looking into it."}`)
	before := len(messages())
	srv.StatusNewsOnce(ctx, now.Add(30*time.Second))
	deliver()
	if len(messages()) != before {
		t.Errorf("mailed before the hold ended")
	}
	srv.StatusNewsOnce(ctx, now.Add(3*time.Minute))
	deliver()
	mails := messages()[before:]
	if len(mails) != 2 {
		t.Fatalf("one mail per subscriber, got %d", len(mails))
	}
	var unsub string
	for _, m := range mails {
		if !strings.Contains(m, "API is down (was working)") || !strings.Contains(m, "Slow checkout: investigating") ||
			strings.Contains(m, "Secrets") || !strings.Contains(m, "List-Unsubscribe-Post: List-Unsubscribe=One-Click") ||
			!strings.Contains(m, "Subject: Shop status: API is down and 1 more") {
			t.Errorf("update mail:\n%s", m)
		}
		if strings.Contains(m, "To: pat@example.com") {
			unsub = regexp.MustCompile(`(?m)^List-Unsubscribe: <https?://[^/]+(/status/unsubscribe/[^>]+)>`).FindStringSubmatch(m)[1]
		}
	}
	srv.StatusNewsOnce(ctx, now.Add(4*time.Minute))
	deliver()
	if len(messages()) != before+2 {
		t.Errorf("mailed the same news twice")
	}

	// A change to a component pat did not choose: only the other address.
	post(`{"alertname":"SiteSlow","probe":"shop-home","severity":"warning"}`, false)
	srv.StatusNewsOnce(ctx, now.Add(10*time.Minute))
	srv.StatusNewsOnce(ctx, now.Add(13*time.Minute))
	deliver()
	if got := messages()[before+2:]; len(got) != 1 || !strings.Contains(got[0], "To: all@example.com") || !strings.Contains(got[0], "Website is degraded") {
		t.Errorf("website change: %q", got)
	}

	// A change that undoes itself within the hold is not mailed.
	before = len(messages())
	post(apiDown, true)
	srv.StatusNewsOnce(ctx, now.Add(20*time.Minute))
	post(apiDown, false)
	srv.StatusNewsOnce(ctx, now.Add(23*time.Minute))
	deliver()
	if len(messages()) != before {
		t.Errorf("a blip was mailed: %q", messages()[before:])
	}

	// Unsubscribe with the mail's one-click POST: pat gets nothing more.
	if code, body, _ := anon.do("GET", unsub, ""); code != 200 || !strings.Contains(body, "Unsubscribe") || count() != 2 {
		t.Errorf("GET unsubscribe: %d %s", code, body)
	}
	if code, body := form(unsub, url.Values{"List-Unsubscribe": {"One-Click"}}); code != 200 || !strings.Contains(body, "Unsubscribed") || count() != 1 {
		t.Errorf("unsubscribe: %d %s, count %d", code, body, count())
	}
	if code, _ := form(strings.Replace(unsub, "unsubscribe", "confirm", 1), nil); code != 403 {
		t.Errorf("an unsubscribe token taken as a confirmation: %d", code)
	}
	post(apiDown, true)
	srv.StatusNewsOnce(ctx, now.Add(30*time.Minute))
	srv.StatusNewsOnce(ctx, now.Add(33*time.Minute))
	deliver()
	if got := messages()[before:]; len(got) != 1 || !strings.Contains(got[0], "To: all@example.com") || !strings.Contains(got[0], "API is back to normal (was down)") {
		t.Errorf("after unsubscribing: %q", got)
	}

	// Limits: an address gets at most three confirmations a day, and the
	// answer does not change.
	before = len(messages())
	for i := 0; i < 5; i++ {
		if code, body := form("/status/subscribe", url.Values{"email": {"many@example.com"}}); code != 200 || !strings.Contains(body, "Check your inbox") {
			t.Errorf("subscribe %d: %d", i, code)
		}
	}
	deliver()
	if n := len(messages()) - before; n != 3 {
		t.Errorf("confirmations to one address: %d", n)
	}

	// Admins remove one; an internal page offers nothing.
	_, body, _ = admin.do("GET", "/api/v1/status/subscribers", "")
	var list struct{ Subscribers []struct{ ID int64 } }
	json.Unmarshal([]byte(body), &list)
	if code, _, _ := admin.do("DELETE", fmt.Sprintf("/api/v1/status/subscribers/%d", list.Subscribers[0].ID), ""); code != 204 || count() != 0 {
		t.Errorf("remove: %d, count %d", code, count())
	}
	if code, _, _ := anon.do("GET", "/api/v1/status/subscribers", ""); code != 401 {
		t.Errorf("anonymous list: %d", code)
	}
	admin.do("PUT", "/api/v1/status/config", strings.Replace(doc, "public: true", "public: false", 1))
	if code, _ := form("/status/subscribe", url.Values{"email": {"pat@example.com"}}); code != 404 {
		t.Errorf("subscribe on an internal page: %d", code)
	}
}
