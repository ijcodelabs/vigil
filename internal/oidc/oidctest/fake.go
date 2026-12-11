// Package oidctest is a fake OpenID Connect provider for tests: it signs
// people in at once as whoever the test says, and checks what a real
// provider checks (client secret, redirect URI, PKCE).
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Provider is a running fake provider.
type Provider struct {
	*httptest.Server
	ClientID, ClientSecret, RedirectURI string
	Key                                 *rsa.PrivateKey
	KeyID                               string

	mu sync.Mutex
	// Next is who the next authorization request signs in: its claims go
	// into the ID token as they are (sub, preferred_username, groups…).
	Next  map[string]any
	codes map[string]grant
	// Edit, if set, changes the ID token's claims just before signing.
	Edit func(map[string]any)
	// Tokens counts token requests.
	Tokens int
	// Scope is the scope of the last authorization request.
	Scope string
}

type grant struct {
	claims    map[string]any
	nonce     string
	challenge string
	redirect  string
}

// Start runs a provider for one client.
func Start(clientID, clientSecret, redirectURI string) *Provider {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := &Provider{ClientID: clientID, ClientSecret: clientSecret, RedirectURI: redirectURI,
		Key: key, KeyID: "k1", codes: map[string]grant{}}
	mux := http.NewServeMux()
	p.Server = httptest.NewServer(mux)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "end_session_endpoint": p.URL + "/end_session",
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"backchannel_logout_supported":          true,
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		k, kid := p.Key, p.KeyID
		p.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != p.ClientID || q.Get("redirect_uri") != p.RedirectURI ||
			q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "bad authorization request", http.StatusBadRequest)
			return
		}
		code := random()
		p.mu.Lock()
		p.codes[code] = grant{claims: p.Next, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri")}
		p.Scope = q.Get("scope")
		p.mu.Unlock()
		http.Redirect(w, r, p.RedirectURI+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.mu.Lock()
		p.Tokens++
		g, ok := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		p.mu.Unlock()
		id, secret, basic := r.BasicAuth()
		if basic {
			id, _ = url.QueryUnescape(id)
			secret, _ = url.QueryUnescape(secret)
		} else {
			id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		switch {
		case id != p.ClientID || secret != p.ClientSecret:
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		case !ok || g.redirect != r.Form.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		c := jwt.MapClaims{"iss": p.URL, "aud": p.ClientID, "iat": time.Now().Unix(),
			"exp": time.Now().Add(5 * time.Minute).Unix(), "nonce": g.nonce}
		for k, v := range g.claims {
			c[k] = v
		}
		if p.Edit != nil {
			p.Edit(c)
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": p.Sign(c)})
	})
	return p
}

// Sign signs claims with the provider's key.
func (p *Provider) Sign(c jwt.MapClaims) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	t := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
	t.Header["kid"] = p.KeyID
	s, _ := t.SignedString(p.Key)
	return s
}

// SignIn sets who the next sign-in is.
func (p *Provider) SignIn(claims map[string]any) {
	p.mu.Lock()
	p.Next = claims
	p.mu.Unlock()
}

// Rotate replaces the signing key, as a provider does from time to time.
// LastScope returns the scope of the last authorization request.
func (p *Provider) LastScope() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Scope
}

func (p *Provider) Rotate(kid string) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p.mu.Lock()
	p.Key, p.KeyID = key, kid
	p.mu.Unlock()
}

// LogoutToken is a back-channel logout token for a subject and session.
func (p *Provider) LogoutToken(sub, sid string) string {
	c := jwt.MapClaims{"iss": p.URL, "aud": p.ClientID, "iat": time.Now().Unix(), "jti": random(),
		"events": map[string]any{"http://schemas.openid.net/event/backchannel-logout": map[string]any{}}}
	if sub != "" {
		c["sub"] = sub
	}
	if sid != "" {
		c["sid"] = sid
	}
	return p.Sign(c)
}

func random() string {
	b := make([]byte, 16)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
