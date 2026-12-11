package oidc_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/ijcodelabs/vigil/internal/oidc"
	"github.com/ijcodelabs/vigil/internal/oidc/oidctest"
)

// signIn runs the browser's part: the authorization request, and the code
// the provider redirects back with.
func signIn(t *testing.T, p *oidc.Provider) (*oidc.Start, string) {
	t.Helper()
	st, err := p.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(st.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc == nil || loc.Query().Get("state") != st.State {
		t.Fatalf("redirect %v (status %d)", loc, resp.StatusCode)
	}
	return st, loc.Query().Get("code")
}

func setup(t *testing.T) (*oidctest.Provider, *oidc.Provider) {
	fake := oidctest.Start("vigil", "s3cret: with/odd+chars", "http://127.0.0.1:1/auth/oidc/callback")
	t.Cleanup(fake.Close)
	return fake, &oidc.Provider{Issuer: fake.URL, ClientID: "vigil", ClientSecret: "s3cret: with/odd+chars",
		RedirectURI: fake.RedirectURI, Scopes: []string{"profile", "groups"}}
}

func TestSignIn(t *testing.T) {
	fake, p := setup(t)
	fake.SignIn(map[string]any{"sub": "u-1", "preferred_username": "ana", "sid": "s-1", "groups": []string{"ops", "vigil-admins"}})
	st, code := signIn(t, p)
	if !strings.Contains(st.URL, "scope=openid+profile+groups") {
		t.Errorf("scope in %s", st.URL)
	}
	c, err := p.Finish(context.Background(), st, code)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "u-1" || c.PreferredUsername != "ana" || c.SessionID != "s-1" {
		t.Errorf("claims %+v", c)
	}
	if g := c.Strings("groups"); len(g) != 2 || g[1] != "vigil-admins" {
		t.Errorf("groups %v", g)
	}
	// A code is good once.
	if _, err := p.Finish(context.Background(), st, code); err == nil {
		t.Error("a used code was accepted")
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		edit func(map[string]any)
		want string
	}{
		"other audience":  {func(c map[string]any) { c["aud"] = "someone-else" }, "aud"},
		"other issuer":    {func(c map[string]any) { c["iss"] = "https://evil.example.com" }, "iss"},
		"expired":         {func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, "expired"},
		"no expiry":       {func(c map[string]any) { delete(c, "exp") }, "expiry"},
		"wrong nonce":     {func(c map[string]any) { c["nonce"] = "replayed" }, "nonce"},
		"two audiences":   {func(c map[string]any) { c["aud"] = []string{"vigil", "other"} }, "azp"},
		"from the future": {func(c map[string]any) { c["iat"] = time.Now().Add(time.Hour).Unix() }, "before issued"},
	} {
		t.Run(name, func(t *testing.T) {
			fake, p := setup(t)
			fake.SignIn(map[string]any{"sub": "u-1"})
			fake.Edit = c.edit
			st, code := signIn(t, p)
			if _, err := p.Finish(ctx, st, code); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want an error about %s", err, c.want)
			}
		})
	}

	// Signed by another key with the same key id: refused.
	fake, p := setup(t)
	fake.SignIn(map[string]any{"sub": "u-1"})
	st, code := signIn(t, p)
	if _, err := p.Finish(ctx, st, code); err != nil { // keys fetched
		t.Fatal(err)
	}
	other := oidctest.Start("vigil", "x", fake.RedirectURI)
	defer other.Close()
	forged := other.Sign(jwt.MapClaims{"iss": fake.URL, "aud": "vigil", "sub": "u-1", "iat": time.Now().Unix(),
		"events": map[string]any{oidc.LogoutEvent: map[string]any{}}})
	if _, _, err := p.VerifyLogout(ctx, forged); err == nil {
		t.Error("a token signed by another key was accepted")
	}

	// A wrong client secret is the provider's refusal, shown as it is.
	p.ClientSecret = "wrong"
	st, code = signIn(t, p)
	if _, err := p.Finish(ctx, st, code); err == nil || !strings.Contains(err.Error(), "invalid_client") {
		t.Errorf("wrong secret: %v", err)
	}
}

func TestKeyRotation(t *testing.T) {
	ctx := context.Background()
	fake, p := setup(t)
	fake.SignIn(map[string]any{"sub": "u-1"})
	st, code := signIn(t, p)
	if _, err := p.Finish(ctx, st, code); err != nil {
		t.Fatal(err)
	}
	// A new key id makes vigil fetch the keys again, at most once a minute:
	// the first token after the rotation is still accepted.
	fake.Rotate("k2")
	st, code = signIn(t, p)
	if _, err := p.Finish(ctx, st, code); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
}

func TestLogoutToken(t *testing.T) {
	ctx := context.Background()
	fake, p := setup(t)
	sub, sid, err := p.VerifyLogout(ctx, fake.LogoutToken("u-1", "s-1"))
	if err != nil || sub != "u-1" || sid != "s-1" {
		t.Fatalf("%q %q %v", sub, sid, err)
	}
	// An ID token is not a logout token.
	idToken := fake.Sign(jwt.MapClaims{"iss": fake.URL, "aud": "vigil", "sub": "u-1", "iat": time.Now().Unix(), "nonce": "n"})
	if _, _, err := p.VerifyLogout(ctx, idToken); err == nil {
		t.Error("an ID token was taken for a logout token")
	}
	withNonce := fake.Sign(jwt.MapClaims{"iss": fake.URL, "aud": "vigil", "sub": "u-1", "iat": time.Now().Unix(), "nonce": "n",
		"events": map[string]any{oidc.LogoutEvent: map[string]any{}}})
	if _, _, err := p.VerifyLogout(ctx, withNonce); err == nil {
		t.Error("a logout token with a nonce was accepted")
	}
}

func TestDiscoveryChecks(t *testing.T) {
	for _, bad := range []string{"http://idp.example.com", "idp.example.com", "https://idp.example.com/?x=1"} {
		if oidc.CheckIssuer(bad) == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for _, ok := range []string{"https://idp.example.com/t/abc", "http://127.0.0.1:5556"} {
		if err := oidc.CheckIssuer(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	// An issuer that is not the one the document names is refused.
	fake, _ := setup(t)
	p := &oidc.Provider{Issuer: fake.URL + "/", ClientID: "vigil"}
	if _, err := p.Discover(context.Background()); err == nil || !strings.Contains(err.Error(), "calls itself") {
		t.Errorf("issuer mismatch: %v", err)
	}
}
