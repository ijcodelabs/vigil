package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

// Nobody acknowledges: after the wait the escalation pages the next
// people, once per level, `repeat` more times; acknowledging stops it;
// asking to escalate pages the next level at once.
func TestEscalation(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]string{} // chat id -> texts
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		mu.Lock()
		got[r.PostForm.Get("chat_id")] = append(got[r.PostForm.Get("chat_id")], r.PostForm.Get("text"))
		mu.Unlock()
		io.WriteString(w, `{"ok":true}`)
	}))
	defer tg.Close()
	count := func(chat string) int { mu.Lock(); defer mu.Unlock(); return len(got[chat]) }
	last := func(chat string) string { mu.Lock(); defer mu.Unlock(); l := got[chat]; return l[len(l)-1] }
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		switch p := strings.TrimPrefix(r.URL.Path, "/v1/"); {
		case p == "auth/token/lookup-self":
			reply(map[string]any{"data": map[string]any{"ttl": 0}})
		case p == "sys/internal/ui/mounts/vigil":
			reply(map[string]any{"data": map[string]any{"options": map[string]string{"version": "2"}}})
		case p == "sys/capabilities-self":
			reply(map[string]any{})
		case p == "vigil/data/telegram":
			reply(map[string]any{"data": map[string]any{"data": map[string]any{"token": "1:" + strings.Repeat("x", 20)}, "metadata": map[string]any{"version": 1}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer bao.Close()

	srv, central := startServer(t, "http://127.0.0.1:1")
	srv.SetTelegramAPI(tg.URL)
	boot := newClient(t, central.URL)
	boot.login("admin", "admin-token-secret")
	boot.do("PUT", "/api/v1/users/ada", `{"password":"a-long-password-1","role":"admin"}`)
	ada := newClient(t, central.URL)
	ada.login("ada", "a-long-password-1")
	for _, u := range []string{"vera", "otto"} {
		ada.do("PUT", "/api/v1/users/"+u, `{"password":"a-long-password-1","role":"viewer"}`)
	}
	ok := func(code int, body, what string) {
		t.Helper()
		if code >= 300 {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	code, out, _ := ada.do("PUT", "/api/v1/secrets/store", `{"store":{"kind":"openbao","address":"`+bao.URL+`","auth":"token","mount":"vigil"},"credential":"bao-token-1","password":"a-long-password-1"}`)
	ok(code, out, "store")
	code, out, _ = ada.do("PUT", "/api/v1/secrets/uses/telegram_bot_token", `{"path":"telegram","field":"token"}`)
	ok(code, out, "bot token")
	for u, chat := range map[string]string{"vera": "1", "ada": "2", "otto": "3"} {
		code, out, _ = ada.do("PUT", "/api/v1/oncall/contacts/"+u, `{"telegram":"`+chat+`"}`)
		ok(code, out, "contacts "+u)
	}
	start := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	// A backup schedule with otto, and the shop schedule (vera) escalating
	// to ada and to whoever is on backup.
	code, out, _ = ada.do("PUT", "/api/v1/oncall/backup", `{"layers":[{"users":["otto"],"rotation":"daily","start":"`+start+`","handoff":"00:00"}]}`)
	ok(code, out, "backup")
	if code, _, _ = ada.do("PUT", "/api/v1/oncall/shop", `{"page":"critical","escalation":{"after":15,"schedule":"nope"},"layers":[{"users":["vera"],"rotation":"daily","start":"`+start+`"}]}`); code != 400 {
		t.Errorf("escalation to a schedule that does not exist: %d", code)
	}
	if code, _, _ = ada.do("PUT", "/api/v1/oncall/shop", `{"escalation":{"after":15,"users":["ada"]},"layers":[{"users":["vera"],"rotation":"daily","start":"`+start+`"}]}`); code != 400 {
		t.Errorf("escalation without paging: %d", code)
	}
	code, out, _ = ada.do("PUT", "/api/v1/oncall/shop", `{"page":"critical","escalation":{"after":15,"users":["ada"],"schedule":"backup","repeat":1},
		"layers":[{"users":["vera"],"rotation":"daily","start":"`+start+`","handoff":"00:00"}]}`)
	ok(code, out, "shop")

	ctx := context.Background()
	t0 := time.Now().Add(time.Second)
	fire := func(name string) alerting.Alert {
		a := alerting.Alert{Labels: map[string]string{"alertname": name, "agent": strings.ToLower(name), "severity": "critical"}, StartsAt: t0, EndsAt: t0.Add(3 * time.Hour)}
		srv.SendAlerts(ctx, []alerting.Alert{a})
		return a
	}
	fire("CartDown")
	at := func(min int) { t.Helper(); srv.PageOnce(ctx, t0.Add(time.Duration(min)*time.Minute)) }
	at(0)
	if count("1") != 1 || count("2") != 0 {
		t.Fatalf("first page: vera %d, ada %d", count("1"), count("2"))
	}
	at(10)
	if count("2") != 0 {
		t.Errorf("escalated before the wait: %d", count("2"))
	}
	at(16)
	if count("2") != 1 || count("3") != 1 || !strings.Contains(last("2"), "Escalated to you (level 1)") || !strings.Contains(last("3"), "CartDown") {
		t.Fatalf("level 1: ada %d, otto %d: %q", count("2"), count("3"), last("2"))
	}
	at(17)
	at(31)
	if count("2") != 2 {
		t.Errorf("level 2 (repeat 1): ada %d", count("2"))
	}
	at(60)
	at(90)
	if count("2") != 2 || count("1") != 1 {
		t.Errorf("beyond repeat: ada %d, vera %d", count("2"), count("1"))
	}

	// Acknowledged: no escalation. The incident exists once incidents sync.
	a := fire("DbDown")
	srv.SyncIncidents(ctx, t0)
	at(0)
	inc := incidents.FromAlert(alerting.ActiveAlert{Alert: a})
	_, out, _ = ada.do("GET", "/api/v1/briefing", "")
	id := int64(0)
	for _, m := range regexp.MustCompile(`"id":(\d+),"key":"([^"]*)"`).FindAllStringSubmatch(out, -1) {
		if m[2] == inc.Key {
			fmt.Sscan(m[1], &id)
		}
	}
	if id == 0 {
		t.Fatalf("no incident for DbDown in %s", out)
	}
	code, out, _ = ada.do("POST", fmt.Sprintf("/api/v1/incidents/%d/ack", id), "")
	ok(code, out, "ack")
	before := count("2")
	at(20)
	if count("2") != before {
		t.Errorf("escalated an acknowledged incident: ada %d -> %d", before, count("2"))
	}
	// Asked to escalate (the link's Escalate): the next level goes at once,
	// acknowledged or not, and only once.
	srv.AskEscalation(inc.Key, "vera", t0.Add(21*time.Minute))
	at(21)
	if count("2") != before+1 || !strings.Contains(last("2"), "escalated by vera") {
		t.Errorf("asked to escalate: ada %d -> %d %q", before, count("2"), last("2"))
	}
	at(22)
	if count("2") != before+1 {
		t.Errorf("escalated twice for one ask: %d", count("2"))
	}
	_, out, _ = ada.do("GET", "/api/v1/oncall/pages", "")
	if !strings.Contains(out, "escalation 1") || !strings.Contains(out, "escalated by vera") {
		t.Errorf("page log: %.600s", out)
	}
}
