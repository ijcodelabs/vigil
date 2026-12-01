package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// A schedule that pages: the person on call gets one message (email and
// Telegram) when a covered alert starts firing, once; alerts below the
// schedule's severity, or already firing when paging was switched on, do
// not page. The bot token comes from the secret store and never shows.
func TestPaging(t *testing.T) {
	botToken := "12345:" + strings.Repeat("t", 20) // built here, so nothing token-like sits in the source
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		switch p := strings.TrimPrefix(r.URL.Path, "/v1/"); {
		case r.Header.Get("X-Vault-Token") != "bao-token-1":
			w.WriteHeader(403)
		case p == "auth/token/lookup-self":
			reply(map[string]any{"data": map[string]any{"ttl": 0, "renewable": false}})
		case p == "sys/internal/ui/mounts/vigil":
			reply(map[string]any{"data": map[string]any{"options": map[string]string{"version": "2"}}})
		case p == "sys/capabilities-self":
			reply(map[string]any{})
		case p == "vigil/data/telegram":
			reply(map[string]any{"data": map[string]any{"data": map[string]any{"token": botToken}, "metadata": map[string]any{"version": 1}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer bao.Close()
	var mu sync.Mutex
	var sent []url.Values
	failTelegram := false
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/bot"+botToken+"/sendMessage" {
			w.WriteHeader(404)
			io.WriteString(w, `{"ok":false,"description":"Not Found"}`)
			return
		}
		if failTelegram {
			w.WriteHeader(400)
			io.WriteString(w, `{"ok":false,"description":"Bad Request: chat not found"}`)
			return
		}
		r.ParseForm()
		sent = append(sent, r.PostForm)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer tg.Close()
	telegrams := func() []url.Values { mu.Lock(); defer mu.Unlock(); return append([]url.Values(nil), sent...) }
	port, _, messages := relay(t)

	srv, central := startServer(t, "http://127.0.0.1:1")
	srv.SetTelegramAPI(tg.URL)
	boot := newClient(t, central.URL)
	boot.login("admin", "admin-token-secret")
	boot.do("PUT", "/api/v1/users/ada", `{"password":"a-long-password-1","role":"admin"}`)
	ada, vera := newClient(t, central.URL), newClient(t, central.URL)
	ada.login("ada", "a-long-password-1")
	ada.do("PUT", "/api/v1/users/vera", `{"password":"a-long-password-1","role":"viewer"}`)
	vera.login("vera", "a-long-password-1")
	must := func(code int, body string, want int, what string) {
		t.Helper()
		if code != want {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	call := func(c interface {
		do(string, string, string, ...string) (int, string, http.Header)
	}, method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body)
		return code, out
	}

	code, out := call(ada, "PUT", "/api/v1/secrets/store", `{"store":{"kind":"openbao","address":"`+bao.URL+`","auth":"token","mount":"vigil"},"credential":"bao-token-1","password":"a-long-password-1"}`)
	must(code, out, 204, "store")
	code, out = call(ada, "PUT", "/api/v1/secrets/uses/telegram_bot_token", `{"path":"telegram","field":"token"}`)
	must(code, out, 204, "bot token")
	code, out = call(ada, "PUT", "/api/v1/email", fmt.Sprintf(`{"settings":{"host":"127.0.0.1","port":%d,"security":"none","from":"vigil@example.com"},"password_action":"none","password":"a-long-password-1"}`, port))
	must(code, out, 204, "email")

	// Contact methods: your own; an admin anyone's.
	code, out = call(vera, "PUT", "/api/v1/oncall/contacts/vera", `{"email":"Vera <vera@example.com>","telegram":"12345"}`)
	must(code, out, 200, "vera's contacts")
	if code, _ = call(vera, "PUT", "/api/v1/oncall/contacts/ada", `{"email":"x@example.com"}`); code != 403 {
		t.Errorf("vera set ada's contacts: %d", code)
	}
	if code, _ = call(vera, "PUT", "/api/v1/oncall/contacts/vera", `{"telegram":"@vera"}`); code != 400 {
		t.Errorf("a chat id that is not a number: %d", code)
	}
	code, out = call(vera, "POST", "/api/v1/oncall/contacts/test", "")
	if !strings.Contains(out, `"ok":true`) || len(telegrams()) != 1 || len(messages()) != 1 {
		t.Fatalf("test page: %s (telegram %d, email %d)", out, len(telegrams()), len(messages()))
	}

	// An alert already firing when paging is switched on does not page.
	before := time.Now().Add(-time.Hour)
	srv.SendAlerts(context.Background(), []alerting.Alert{{Labels: map[string]string{"alertname": "OldTrouble", "team": "shop", "severity": "critical"},
		StartsAt: before, EndsAt: time.Now().Add(time.Hour)}})
	start := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	code, out = call(ada, "PUT", "/api/v1/oncall/shop", `{"title":"Shop","matchers":["team=shop"],"page":"critical",
		"layers":[{"users":["vera"],"rotation":"daily","start":"`+start+`","handoff":"00:00"}]}`)
	must(code, out, 200, "schedule")

	now := time.Now()
	srv.SendAlerts(context.Background(), []alerting.Alert{
		{Labels: map[string]string{"alertname": "CartDown", "team": "shop", "severity": "critical", "agent": "web-1"},
			Annotations: map[string]string{"summary": "the cart answers 503"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
		{Labels: map[string]string{"alertname": "CartSlow", "team": "shop", "severity": "warning"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
		{Labels: map[string]string{"alertname": "DbDown", "team": "db", "severity": "critical"}, StartsAt: now, EndsAt: now.Add(time.Hour)},
	})
	if err := srv.PageOnce(context.Background(), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	tgs, mails := telegrams(), messages()
	if len(tgs) != 2 || len(mails) != 2 {
		t.Fatalf("after the page: telegram %d, email %d", len(tgs), len(mails))
	}
	text := tgs[1].Get("text")
	if tgs[1].Get("chat_id") != "12345" || !strings.Contains(text, "CRITICAL CartDown on web-1") || !strings.Contains(text, "the cart answers 503") ||
		strings.Contains(text, "CartSlow") || strings.Contains(text, "OldTrouble") || strings.Contains(text, "DbDown") {
		t.Errorf("page text: %q", text)
	}
	if !strings.Contains(mails[1], "To: vera@example.com") || !strings.Contains(mails[1], "Subject: [vigil] CRITICAL CartDown on web-1") {
		t.Errorf("page email: %q", mails[1])
	}
	// Once per alert.
	srv.PageOnce(context.Background(), now.Add(time.Minute))
	if len(telegrams()) != 2 || len(messages()) != 2 {
		t.Errorf("paged twice: telegram %d, email %d", len(telegrams()), len(messages()))
	}
	_, out = call(vera, "GET", "/api/v1/oncall/pages", "")
	var pages []struct {
		User, Alert, Result string
		OK                  bool
	}
	json.Unmarshal([]byte(out), &pages)
	if len(pages) != 1 || pages[0].User != "vera" || pages[0].Alert != "CartDown" || !pages[0].OK || pages[0].Result != "email ok; telegram ok" {
		t.Errorf("page log: %s", out)
	}

	// Telegram refuses: the reason is recorded, the token never.
	mu.Lock()
	failTelegram = true
	mu.Unlock()
	code, out = call(vera, "POST", "/api/v1/oncall/contacts/test", "")
	if !strings.Contains(out, "chat not found") || !strings.Contains(out, "email ok") || strings.Contains(out, botToken) {
		t.Errorf("test page with Telegram refusing: %s", out)
	}
	_, out = call(ada, "GET", "/api/v1/oncall", "")
	if !strings.Contains(out, `"reachable":{"vera":["email","telegram"]}`) || strings.Contains(out, "vera@example.com") {
		t.Errorf("reachable: %s", out)
	}
}
