package server_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

// relay is just enough of an SMTP server to take messages; it records the
// login and the message text.
func relay(t *testing.T) (port int, logins func() []string, messages func() []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var auths, msgs []string
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				say := func(s string) { c.Write([]byte(s + "\r\n")) }
				say("220 relay")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					switch cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0]); cmd {
					case "EHLO":
						say("250-relay")
						say("250 AUTH PLAIN")
					case "AUTH":
						raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(line, "AUTH PLAIN "))
						mu.Lock()
						auths = append(auths, string(raw))
						mu.Unlock()
						say("235 ok")
					case "DATA":
						say("354 go on")
						var b strings.Builder
						for {
							l, err := r.ReadString('\n')
							if err != nil || l == ".\r\n" {
								break
							}
							b.WriteString(l)
						}
						mu.Lock()
						msgs = append(msgs, b.String())
						mu.Unlock()
						say("250 queued")
					case "QUIT":
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}(c)
		}
	}()
	get := func(p *[]string) func() []string {
		return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), *p...) }
	}
	return ln.Addr().(*net.TCPAddr).Port, get(&auths), get(&msgs)
}

// An admin sets up email: the typed SMTP password goes into OpenBao, never
// into vigil's database or an answer, and the test message logs in with it.
func TestEmailPasswordLivesInTheStore(t *testing.T) {
	smtpPassword := "relay-" + strings.Repeat("p", 12) + "w0rd" // built here, so nothing secret-looking sits in the source
	var mu sync.Mutex
	kv := map[string]map[string]any{}
	bao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		mu.Lock()
		defer mu.Unlock()
		switch p := strings.TrimPrefix(r.URL.Path, "/v1/"); {
		case p == "auth/token/lookup-self" && r.Header.Get("X-Vault-Token") == "bao-token-1":
			reply(map[string]any{"data": map[string]any{"ttl": 0, "renewable": false, "policies": []string{"vigil"}}})
		case r.Header.Get("X-Vault-Token") != "bao-token-1":
			w.WriteHeader(403)
		case p == "sys/internal/ui/mounts/vigil":
			reply(map[string]any{"data": map[string]any{"options": map[string]string{"version": "2"}}})
		case p == "sys/capabilities-self":
			reply(map[string]any{"vigil/metadata/": []string{"list"}, "vigil/data/vigil-capability-probe": []string{"create", "update"}})
		case strings.HasPrefix(p, "vigil/data/") && r.Method == http.MethodPost:
			var in struct{ Data map[string]any }
			json.Unmarshal(body, &in)
			kv[strings.TrimPrefix(p, "vigil/data/")] = in.Data
			reply(map[string]any{"data": map[string]any{"version": 1}})
		case strings.HasPrefix(p, "vigil/data/"):
			d, ok := kv[strings.TrimPrefix(p, "vigil/data/")]
			if !ok {
				w.WriteHeader(404)
				reply(map[string]any{"errors": []string{}})
				return
			}
			reply(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": 1}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer bao.Close()
	port, logins, messages := relay(t)

	dataDir := t.TempDir()
	cfg := &config.Server{DataDir: dataDir, IngestToken: "ingest", AdminToken: "admin-token-secret", HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	central := httptest.NewServer(srv.Handler())
	defer func() { central.Close(); srv.Close() }()
	admin := newClient(t, central.URL)
	admin.login("admin", "admin-token-secret")
	body := func(v map[string]any) string { b, _ := json.Marshal(v); return string(b) }

	settings := map[string]any{"host": "127.0.0.1", "port": port, "security": "none", "username": "vigil", "from": "vigil <vigil@example.com>"}
	// Without a store there is nowhere to keep the password.
	if code, out, _ := admin.do("PUT", "/api/v1/email", body(map[string]any{"settings": settings, "password_action": "write", "value": smtpPassword, "password": "admin-token-secret"})); code != 409 {
		t.Errorf("write without a store: %d %s", code, out)
	}
	store := map[string]any{"kind": "openbao", "address": bao.URL, "auth": "token", "mount": "vigil"}
	if code, out, _ := admin.do("PUT", "/api/v1/secrets/store", body(map[string]any{"store": store, "credential": "bao-token-1", "password": "admin-token-secret"})); code != 204 {
		t.Fatalf("store: %d %s", code, out)
	}
	if code, _, _ := admin.do("PUT", "/api/v1/email", body(map[string]any{"settings": settings, "password_action": "write", "value": smtpPassword, "password": "guess"})); code != 403 {
		t.Errorf("saved without the person's password: %d", code)
	}
	if code, out, _ := admin.do("PUT", "/api/v1/email", body(map[string]any{"settings": settings, "password_action": "write", "value": smtpPassword, "password": "admin-token-secret"})); code != 204 {
		t.Fatalf("save: %d %s", code, out)
	}
	mu.Lock()
	stored := kv["smtp"]["password"]
	mu.Unlock()
	if stored != smtpPassword {
		t.Errorf("the store holds %v", stored)
	}
	_, out, _ := admin.do("GET", "/api/v1/email", "")
	if !strings.Contains(out, `"found":true`) || !strings.Contains(out, `"path":"smtp"`) || strings.Contains(out, smtpPassword) {
		t.Errorf("email page data: %s", out)
	}
	if _, out, _ = admin.do("GET", "/api/v1/secrets", ""); !strings.Contains(out, `"name":"smtp_password"`) || strings.Contains(out, smtpPassword) {
		t.Errorf("secrets page: %s", out)
	}

	if _, out, _ = admin.do("POST", "/api/v1/email/test", `{"to":"Ops <ops@example.com>"}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("test message: %s", out)
	}
	if l := logins(); len(l) != 1 || l[0] != "\x00vigil\x00"+smtpPassword {
		t.Errorf("relay login: %q", l)
	}
	if m := messages(); len(m) != 1 || !strings.Contains(m[0], "To: ops@example.com") || !strings.Contains(m[0], "Subject: Test message from vigil") {
		t.Errorf("message: %q", m)
	}
	if _, out, _ = admin.do("POST", "/api/v1/email/test", `{"to":"not an address"}`); !strings.Contains(out, "not an address") {
		t.Errorf("bad recipient: %s", out)
	}

	// A relay without a login: the password is no longer used (it stays in the store).
	if code, out, _ := admin.do("PUT", "/api/v1/email", body(map[string]any{"settings": map[string]any{"host": "127.0.0.1", "port": port, "security": "none", "from": "vigil@example.com"}, "password_action": "none", "password": "admin-token-secret"})); code != 204 {
		t.Fatalf("save without login: %d %s", code, out)
	}
	if _, out, _ = admin.do("POST", "/api/v1/email/test", `{"to":"ops@example.com"}`); !strings.Contains(out, `"ok":true`) || len(logins()) != 1 {
		t.Errorf("test without login: %s, logins %d", out, len(logins()))
	}

	if code, _, _ := admin.do("POST", "/api/v1/email/remove", `{"password":"admin-token-secret"}`); code != 204 {
		t.Errorf("remove: %d", code)
	}
	if _, out, _ = admin.do("POST", "/api/v1/email/test", `{"to":"ops@example.com"}`); !strings.Contains(out, "not set up") {
		t.Errorf("after remove: %s", out)
	}
}
