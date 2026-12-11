package server_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/oidc/oidctest"
	"github.com/ijcodelabs/vigil/internal/server"
)

// ssoSetup runs a server and a fake provider that know each other, with a
// password admin "nora" signed in on the returned client.
func ssoSetup(t *testing.T) (*httptest.Server, *oidctest.Provider, *client) {
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	central := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { central.Close(); srv.Close() })
	cfg.ExternalURL = central.URL
	// A public client: no secret store is needed for the test.
	fake := oidctest.Start("vigil", "", central.URL+"/auth/oidc/callback")
	t.Cleanup(fake.Close)

	admin := newClient(t, central.URL)
	if code := admin.login("admin", "admin-token-secret"); code != 204 {
		t.Fatalf("bootstrap login: %d", code)
	}
	// No admin with a password yet: single sign-on cannot be set up.
	if code, msg, _ := admin.do("PUT", "/api/v1/sso", ssoBody(fake.URL, nil, "admin-token-secret")); code != http.StatusConflict {
		t.Errorf("without a password admin: %d %s", code, msg)
	}
	if code, msg, _ := admin.do("PUT", "/api/v1/users/nora", `{"password":"longenough-pw","role":"admin"}`); code != 204 {
		t.Fatalf("create admin: %d %s", code, msg)
	}
	c := newClient(t, central.URL)
	if code := c.login("nora", "longenough-pw"); code != 204 {
		t.Fatal("nora cannot sign in")
	}
	return central, fake, c
}

func ssoBody(issuer string, viewerGroups []string, password string) string {
	b, _ := json.Marshal(map[string]any{
		"settings": map[string]any{"issuer": issuer, "client_id": "vigil", "label": "Example ID",
			"scopes": []string{"profile", "groups"}, "groups_claim": "groups",
			"admin_groups": []string{"vigil-admins"}, "viewer_groups": viewerGroups},
		"secret_action": "none", "password": password})
	return string(b)
}

// ssoSignIn signs a new browser in through the provider as claims.
func ssoSignIn(t *testing.T, central *httptest.Server, fake *oidctest.Provider, claims map[string]any) (*client, int, string) {
	t.Helper()
	fake.SignIn(claims)
	b := newClient(t, central.URL)
	code, body, _ := b.do("GET", "/auth/oidc/login", "")
	return b, code, body
}

func me(t *testing.T, c *client) map[string]any {
	t.Helper()
	code, body, _ := c.do("GET", "/api/v1/me", "")
	if code != 200 {
		return nil
	}
	var m map[string]any
	json.Unmarshal([]byte(body), &m)
	return m
}

func TestSSO(t *testing.T) {
	central, fake, nora := ssoSetup(t)

	// Not set up: the sign-in page offers no button, and the route says so.
	if _, body, _ := nora.do("GET", "/api/v1/auth/methods", ""); body != `{"sso":null}` {
		t.Errorf("methods before setup: %s", body)
	}
	if code, msg, _ := nora.do("PUT", "/api/v1/sso", ssoBody(fake.URL, nil, "wrong-password")); code != http.StatusForbidden {
		t.Errorf("wrong password: %d %s", code, msg)
	}
	if code, msg, _ := nora.do("PUT", "/api/v1/sso", ssoBody(fake.URL, nil, "longenough-pw")); code != 204 {
		t.Fatalf("save: %d %s", code, msg)
	}
	if _, body, _ := newClient(t, central.URL).do("GET", "/api/v1/auth/methods", ""); !strings.Contains(body, "Example ID") {
		t.Errorf("methods: %s", body)
	}
	if code, body, _ := nora.do("POST", "/api/v1/sso/test", `{"issuer":"`+fake.URL+`","client_id":"vigil"}`); code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Errorf("test: %d %s", code, body)
	}

	// An admin through the group, a viewer without it.
	ana, code, body := ssoSignIn(t, central, fake, map[string]any{"sub": "u-ana", "preferred_username": "ana", "sid": "s-ana", "groups": []string{"vigil-admins"}})
	if code != 200 || !strings.Contains(body, "Signed in") {
		t.Fatalf("ana: %d %s", code, body)
	}
	if m := me(t, ana); m == nil || m["user"] != "ana" || m["role"] != "admin" || m["sso"] != true {
		t.Errorf("ana: %v", m)
	}
	bob, _, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-bob", "preferred_username": "bob"})
	if m := me(t, bob); m == nil || m["role"] != "viewer" {
		t.Errorf("bob: %v", m)
	}
	// A provider account named like a password account gets another name.
	other, _, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-x", "preferred_username": "nora"})
	host := strings.Split(strings.TrimPrefix(fake.URL, "http://"), ":")[0]
	if m := me(t, other); m == nil || m["user"] != "nora@"+host || m["role"] != "viewer" {
		t.Errorf("name clash: %v", m)
	}
	// The same subject is the same account, whatever it is called now; the
	// group taken away makes it a viewer at the next sign-in.
	ana2, _, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-ana", "preferred_username": "ana-renamed", "sid": "s-ana2"})
	if m := me(t, ana2); m == nil || m["user"] != "ana" || m["role"] != "viewer" {
		t.Errorf("ana again: %v", m)
	}
	if m := me(t, ana); m == nil || m["role"] != "viewer" {
		t.Errorf("ana's first session after the role change: %v", m)
	}

	// SSO accounts are not managed in vigil, and have no password here.
	if code, msg, _ := nora.do("PUT", "/api/v1/users/bob", `{"role":"admin"}`); code != http.StatusConflict {
		t.Errorf("promote bob: %d %s", code, msg)
	}
	if code, msg, _ := bob.do("POST", "/api/v1/me/password", `{"current":"","password":"longenough-pw"}`); code != 400 || !strings.Contains(msg, "single sign-on") {
		t.Errorf("an SSO account set a password: %d %s", code, msg)
	}
	if code := newClient(t, central.URL).login("bob", ""); code == 204 {
		t.Error("an SSO account signed in with an empty password")
	}

	// The last admin with a password stays, whatever the provider says.
	ssoSignIn(t, central, fake, map[string]any{"sub": "u-ana", "sid": "s-ana3", "groups": []string{"vigil-admins"}})
	if code, msg, _ := nora.do("DELETE", "/api/v1/users/nora", ""); code == 204 {
		t.Errorf("deleted the last password admin: %s", msg)
	}

	// Back-channel logout of one provider session ends only that one.
	post := func(token string) int {
		resp, err := http.PostForm(central.URL+"/auth/oidc/backchannel-logout", url.Values{"logout_token": {token}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(fake.LogoutToken("u-ana", "s-ana")); code != 200 {
		t.Fatalf("logout: %d", code)
	}
	if me(t, ana) != nil {
		t.Error("ana's session s-ana survived its logout")
	}
	if me(t, ana2) == nil {
		t.Error("ana's other session ended too")
	}
	if code := post("not.a.token"); code != 400 {
		t.Errorf("bad logout token: %d", code)
	}
	if code := post(fake.LogoutToken("u-ana", "")); code != 200 || me(t, ana2) != nil {
		t.Errorf("logout of every session: %d", code)
	}

	// Only members of a viewer group may come in once those are named.
	if code, msg, _ := nora.do("PUT", "/api/v1/sso", ssoBody(fake.URL, []string{"ops"}, "longenough-pw")); code != 204 {
		t.Fatalf("save: %d %s", code, msg)
	}
	if _, code, body := ssoSignIn(t, central, fake, map[string]any{"sub": "u-carl", "preferred_username": "carl"}); code != 403 || !strings.Contains(body, "not in a group") {
		t.Errorf("carl: %d %s", code, body)
	}

	// Switching it off signs the SSO accounts out.
	if code, msg, _ := nora.do("POST", "/api/v1/sso/remove", `{"password":"longenough-pw"}`); code != 204 {
		t.Fatalf("remove: %d %s", code, msg)
	}
	if me(t, bob) != nil {
		t.Error("bob is still signed in after single sign-on was switched off")
	}
	if me(t, nora) == nil {
		t.Error("nora was signed out")
	}
}

// A provider account is greeted by the full name the provider sends, kept
// fresh at each sign-in, and profile and email are asked for even when the
// setting names only the groups scope (else the account gets a made-up name).
func TestSSODisplayName(t *testing.T) {
	central, fake, nora := ssoSetup(t)
	b, _ := json.Marshal(map[string]any{
		"settings": map[string]any{"issuer": fake.URL, "client_id": "vigil", "label": "Example ID",
			"scopes": []string{"groups"}, "groups_claim": "groups", "admin_groups": []string{"vigil-admins"}},
		"secret_action": "none", "password": "longenough-pw"})
	if code, msg, _ := nora.do("PUT", "/api/v1/sso", string(b)); code != 204 {
		t.Fatalf("save: %d %s", code, msg)
	}
	ana, _, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-ana", "preferred_username": "ana@example.com",
		"name": "Ana\nExample ", "groups": []string{"vigil-admins"}})
	if got := fake.LastScope(); got != "openid profile email groups" {
		t.Errorf("scope: %q", got)
	}
	if m := me(t, ana); m == nil || m["user"] != "ana@example.com" || m["display"] != "Ana Example" {
		t.Errorf("ana: %v", m)
	}
	ana2, _, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-ana", "preferred_username": "ana@example.com",
		"name": "Ana Renamed", "groups": []string{"vigil-admins"}})
	if m := me(t, ana2); m == nil || m["user"] != "ana@example.com" || m["display"] != "Ana Renamed" {
		t.Errorf("renamed: %v", m)
	}
	if _, body, _ := nora.do("GET", "/api/v1/users", ""); !strings.Contains(body, `"display":"Ana Renamed"`) {
		t.Errorf("users: %s", body)
	}
	if m := me(t, nora); m == nil || m["display"] != nil {
		t.Errorf("a password account has no display name: %v", m)
	}
}

func TestSSOCallbackChecks(t *testing.T) {
	central, fake, nora := ssoSetup(t)
	if code, msg, _ := nora.do("PUT", "/api/v1/sso", ssoBody(fake.URL, nil, "longenough-pw")); code != 204 {
		t.Fatalf("save: %d %s", code, msg)
	}
	// A callback this browser did not start (login CSRF) is refused.
	stranger := newClient(t, central.URL)
	if code, _, _ := stranger.do("GET", "/auth/oidc/callback?code=x&state=y", ""); code != 400 {
		t.Errorf("callback without a sign-in: %d", code)
	}
	// A token for someone else's client is refused.
	fake.Edit = func(c map[string]any) { c["aud"] = "another-client" }
	if _, code, _ := ssoSignIn(t, central, fake, map[string]any{"sub": "u-1"}); code != 401 {
		t.Errorf("wrong audience: %d", code)
	}
}
