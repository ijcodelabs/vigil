package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

// kvBao is a writable OpenBao (KV v2, token login) that can be taken down.
type kvBao struct {
	mu   sync.Mutex
	kv   map[string]map[string]any
	vers map[string]int
	down bool
}

func (b *kvBao) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		reply(map[string]any{"errors": []string{"Vault is sealed"}})
		return
	}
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
		path := strings.TrimPrefix(p, "vigil/data/")
		b.kv[path] = in.Data
		b.vers[path]++
		reply(map[string]any{"data": map[string]any{"version": b.vers[path]}})
	case strings.HasPrefix(p, "vigil/data/"):
		path := strings.TrimPrefix(p, "vigil/data/")
		d, ok := b.kv[path]
		if !ok {
			w.WriteHeader(404)
			reply(map[string]any{"errors": []string{}})
			return
		}
		reply(map[string]any{"data": map[string]any{"data": d, "metadata": map[string]any{"version": b.vers[path]}}})
	default:
		w.WriteHeader(404)
	}
}

func (b *kvBao) set(path, field, value string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.kv[path] == nil {
		b.kv[path] = map[string]any{}
	}
	b.kv[path][field] = value
	b.vers[path]++
}

func (b *kvBao) get(path, field string) any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.kv[path][field]
}

func (b *kvBao) setDown(down bool) {
	b.mu.Lock()
	b.down = down
	b.mu.Unlock()
}

// sink takes webhook posts and remembers their paths.
type sink struct {
	mu    sync.Mutex
	paths []string
}

func (s *sink) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	s.mu.Unlock()
}

// waitFor waits until a post to path arrives.
func (s *sink) waitFor(t *testing.T, path string) {
	t.Helper()
	for range 100 {
		s.mu.Lock()
		for _, p := range s.paths {
			if p == path {
				s.mu.Unlock()
				return
			}
		}
		s.mu.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Fatalf("no post to %s; got %v", path, s.paths)
}

// A contact's webhook URL, with its token, moves from the alerting
// configuration into the secret store. Alerts keep arriving with the value
// from the store, a changed value is picked up, a store that goes down
// changes nothing, and a restart with the store down leaves only that
// integration out until the store is back. No data file holds the value.
func TestContactSecretsFromTheStore(t *testing.T) {
	// Built here, so nothing secret-looking sits in the source.
	tok1, tok2, tok3 := "tok"+strings.Repeat("a", 16)+"1", "tok"+strings.Repeat("b", 16)+"2", "tok"+strings.Repeat("c", 16)+"3"
	bao := &kvBao{kv: map[string]map[string]any{}, vers: map[string]int{}}
	baoSrv := httptest.NewServer(bao)
	defer baoSrv.Close()
	hooks := &sink{}
	hookSrv := httptest.NewServer(hooks)
	defer hookSrv.Close()

	dataDir := t.TempDir()
	cfg := &config.Server{DataDir: dataDir, IngestToken: "ingest", AdminToken: "admin-token-secret", HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	start := func() (*server.Server, *client, func()) {
		srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		central := httptest.NewServer(srv.Handler())
		c := newClient(t, central.URL)
		c.login("admin", "admin-token-secret")
		return srv, c, func() { central.Close(); srv.Close() }
	}
	srv, admin, stop := start()
	body := func(v map[string]any) string { b, _ := json.Marshal(v); return string(b) }
	ctx := context.Background()
	n := 0
	alert := func(s *server.Server) {
		n++
		now := time.Now()
		if err := s.SendAlerts(ctx, []alerting.Alert{{Labels: map[string]string{"alertname": fmt.Sprintf("A%d", n), "severity": "warning"}, StartsAt: now, EndsAt: now.Add(time.Hour)}}); err != nil {
			t.Fatal(err)
		}
	}

	conf := `# contacts
route:
  receiver: hooks
  group_by: [alertname]
  group_wait: 50ms
  group_interval: 1s
  routes:
    - receiver: hooks
      continue: true
    - receiver: plain
receivers:
  - name: hooks
    webhook_configs:
      - url: ` + hookSrv.URL + `/hook/` + tok1 + ` # the token is in the path
  - name: plain
    webhook_configs:
      - url: ` + hookSrv.URL + `/plain
`
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/config", conf); code != 204 {
		t.Fatalf("config: %d %s", code, out)
	}
	var page struct {
		Store  bool
		Digest string
		Fields []struct {
			Location  string
			Receiver  string
			Ref       *struct{ Path, Field string }
			Suggested struct{ Path, Field string }
			LeftOut   bool `json:"left_out"`
			Status    *struct{ Found bool }
		}
	}
	read := func(c *client) {
		t.Helper()
		code, out, _ := c.do("GET", "/api/v1/alerting/secrets", "")
		if code != 200 || strings.Contains(out, tok1) || strings.Contains(out, tok2) || strings.Contains(out, tok3) {
			t.Fatalf("secrets list: %d %s", code, out)
		}
		page.Fields = nil
		json.Unmarshal([]byte(out), &page)
	}
	read(admin)
	if len(page.Fields) != 2 || page.Fields[0].Location != "receivers/0/webhook_configs/0/url" || page.Fields[0].Ref != nil ||
		page.Fields[0].Suggested.Path != "alerts/hooks" || page.Fields[0].Suggested.Field != "webhook_url" {
		t.Fatalf("fields: %+v", page)
	}
	move := map[string]any{"location": "receivers/0/webhook_configs/0/url", "action": "move", "digest": page.Digest, "password": "admin-token-secret"}
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(move)); code != 409 || !strings.Contains(out, "secret store") {
		t.Errorf("move without a store: %d %s", code, out)
	}
	store := map[string]any{"kind": "openbao", "address": baoSrv.URL, "auth": "token", "mount": "vigil"}
	if code, out, _ := admin.do("PUT", "/api/v1/secrets/store", body(map[string]any{"store": store, "credential": "bao-token-1", "password": "admin-token-secret"})); code != 204 {
		t.Fatalf("store: %d %s", code, out)
	}
	move["password"] = "guess"
	if code, _, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(move)); code != 403 {
		t.Errorf("moved without the person's password: %d", code)
	}
	move["password"], move["digest"] = "admin-token-secret", "stale"
	if code, _, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(move)); code != 409 {
		t.Errorf("moved on a configuration that changed: %d", code)
	}
	move["digest"] = page.Digest
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(move)); code != 200 {
		t.Fatalf("move: %d %s", code, out)
	}
	if got := bao.get("alerts/hooks", "webhook_url"); got != hookSrv.URL+"/hook/"+tok1 {
		t.Fatalf("the store holds %v", got)
	}
	_, saved, _ := admin.do("GET", "/api/v1/alerting/config", "")
	if strings.Contains(saved, tok1) || !strings.Contains(saved, "      - url_secret: alerts/hooks#webhook_url # the token is in the path\n") || !strings.HasPrefix(saved, "# contacts\n") {
		t.Fatalf("saved text:\n%s", saved)
	}
	_, versions, _ := admin.do("GET", "/api/v1/alerting/config/versions", "")
	var list []struct{ Version int }
	json.Unmarshal([]byte(versions), &list)
	for _, v := range list {
		if _, doc, _ := admin.do("GET", fmt.Sprintf("/api/v1/alerting/config/versions/%d", v.Version), ""); strings.Contains(doc, tok1) {
			t.Errorf("version %d still holds the value:\n%s", v.Version, doc)
		}
	}
	// Alertmanager's own view of its configuration masks the value.
	if _, status, _ := admin.do("GET", "/alertmanager/api/v2/status", ""); strings.Contains(status, tok1) || !strings.Contains(status, "\\u003csecret\\u003e") && !strings.Contains(status, "<secret>") {
		t.Errorf("status: %.400s", status)
	}
	alert(srv)
	hooks.waitFor(t, "/hook/"+tok1)
	hooks.waitFor(t, "/plain")

	// A changed value is applied by the next reload.
	bao.set("alerts/hooks", "webhook_url", hookSrv.URL+"/hook/"+tok2)
	srv.RefreshContacts(ctx)
	alert(srv)
	hooks.waitFor(t, "/hook/"+tok2)

	// The store goes down: the value read last stays in use.
	bao.setDown(true)
	srv.RefreshContacts(ctx)
	alert(srv)
	hooks.waitFor(t, fmt.Sprintf("/hook/%s", tok2))
	// A configuration naming a secret that cannot be read is refused.
	dangling := strings.Replace(saved, "alerts/hooks#webhook_url", "alerts/none#url", 1)
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/config", dangling); code != 400 || !strings.Contains(out, "alerts/none#url") {
		t.Errorf("a dangling reference was saved: %d %s", code, out)
	}
	if code, out, _ := admin.do("POST", "/api/v1/secrets/store/remove", `{"password":"admin-token-secret"}`); code != 409 {
		t.Errorf("the store was removed while contacts use it: %d %s", code, out)
	}

	// A restart while the store is down: the server starts, the other
	// contact works, this integration waits for the store.
	stop()
	srv, admin, stop = start()
	defer func() { stop() }()
	read(admin)
	if !page.Fields[0].LeftOut || page.Fields[0].Ref == nil {
		t.Errorf("after a restart with the store down: %+v", page.Fields)
	}
	alert(srv)
	hooks.waitFor(t, "/plain")
	bao.setDown(false)
	srv.RefreshContacts(ctx)
	read(admin)
	if page.Fields[0].LeftOut || page.Fields[0].Status == nil || !page.Fields[0].Status.Found {
		t.Errorf("after the store came back: %+v", page.Fields)
	}
	alert(srv)
	hooks.waitFor(t, "/hook/"+tok2)

	// A value the configuration would not take never reaches the store.
	bad := map[string]any{"location": "receivers/0/webhook_configs/0/url", "action": "write", "value": "not a url " + tok3, "digest": page.Digest, "password": "admin-token-secret"}
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(bad)); code != 400 || strings.Contains(out, tok3) {
		t.Errorf("a bad value: %d %s", code, out)
	}
	if got := bao.get("alerts/hooks", "webhook_url"); got != hookSrv.URL+"/hook/"+tok2 {
		t.Errorf("a bad value reached the store: %v", got)
	}
	// A new value typed in goes to the store; the text stays the same.
	write := map[string]any{"location": "receivers/0/webhook_configs/0/url", "action": "write", "value": hookSrv.URL + "/hook/" + tok3, "digest": page.Digest, "password": "admin-token-secret"}
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(write)); code != 200 {
		t.Fatalf("write: %d %s", code, out)
	}
	alert(srv)
	hooks.waitFor(t, "/hook/"+tok3)
	// Choosing a secret that is not there is refused, and changes nothing.
	read(admin)
	choose := map[string]any{"location": "receivers/0/webhook_configs/0/url", "action": "choose", "ref": map[string]string{"path": "alerts/other", "field": "url"}, "digest": page.Digest, "password": "admin-token-secret"}
	if code, _, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(choose)); code != 400 {
		t.Errorf("chose a missing secret: %d", code)
	}
	bao.set("alerts/other", "url", hookSrv.URL+"/hook/"+tok1)
	if code, out, _ := admin.do("PUT", "/api/v1/alerting/secrets", body(choose)); code != 200 {
		t.Errorf("choose: %d %s", code, out)
	}
	if _, saved, _ = admin.do("GET", "/api/v1/alerting/config", ""); !strings.Contains(saved, "url_secret: alerts/other#url") {
		t.Errorf("after choose:\n%s", saved)
	}

	// No data file holds any of the values, the one that was written in
	// before the move included.
	stop()
	stop = func() {}
	filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, _ := os.ReadFile(path)
		for _, tok := range []string{tok1, tok2, tok3} {
			if strings.Contains(string(raw), tok) {
				t.Errorf("%s holds a contact's token in clear", strings.TrimPrefix(path, dataDir))
			}
		}
		return nil
	})
}
