// Package oidc is a small OpenID Connect client for signing people in to
// vigil's interface through an identity provider: the authorization code
// flow with PKCE (S256), ID tokens checked against the provider's keys, and
// back-channel logout tokens. Any provider that publishes a discovery
// document works; nothing here knows a particular one.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// LogoutEvent is the event a back-channel logout token carries.
const LogoutEvent = "http://schemas.openid.net/event/backchannel-logout"

const (
	discoveryTTL = time.Hour
	keysTTL      = time.Hour
	leeway       = time.Minute
	// A refetch of the keys for an unknown key id is allowed this often, so
	// tokens with made-up key ids cannot make vigil hammer the provider.
	keysRefetch = time.Minute
)

// Discovery is the part of the provider's discovery document vigil uses.
type Discovery struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	EndSessionEndpoint    string   `json:"end_session_endpoint,omitempty"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported,omitempty"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	SigningAlgs           []string `json:"id_token_signing_alg_values_supported,omitempty"`
	BackchannelLogout     bool     `json:"backchannel_logout_supported,omitempty"`
}

// Provider is one identity provider and vigil's client registration there.
type Provider struct {
	Issuer       string
	ClientID     string
	ClientSecret string // empty for a public client
	RedirectURI  string
	Scopes       []string // besides openid
	HTTP         *http.Client

	mu        sync.Mutex
	disc      *Discovery
	discAt    time.Time
	keys      map[string]crypto.PublicKey
	keysAt    time.Time
	refetchAt time.Time
}

// CheckIssuer refuses an issuer that is not an absolute https URL. Plain
// http is allowed only on the machine itself, for tests.
func CheckIssuer(issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("the issuer must be an absolute URL without a query, as the provider names itself")
	}
	if u.Scheme == "https" {
		return nil
	}
	if host := u.Hostname(); u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	return errors.New("the issuer must use https")
}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (p *Provider) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered HTTP %d", u, resp.StatusCode)
	}
	return json.Unmarshal(body, v)
}

// Discover reads the provider's discovery document (cached for an hour)
// and checks that it is about this issuer and supports what vigil needs.
func (p *Provider) Discover(ctx context.Context) (*Discovery, error) {
	p.mu.Lock()
	if p.disc != nil && time.Since(p.discAt) < discoveryTTL {
		d := p.disc
		p.mu.Unlock()
		return d, nil
	}
	p.mu.Unlock()
	if err := CheckIssuer(p.Issuer); err != nil {
		return nil, err
	}
	var d Discovery
	if err := p.getJSON(ctx, strings.TrimSuffix(p.Issuer, "/")+"/.well-known/openid-configuration", &d); err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	switch {
	case d.Issuer != p.Issuer:
		// A document naming another issuer is someone else's tokens.
		return nil, fmt.Errorf("discovery: the provider calls itself %q, not %q", d.Issuer, p.Issuer)
	case d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" || d.JWKSURI == "":
		return nil, errors.New("discovery: the document lacks the authorization, token or key endpoint")
	case len(d.CodeChallengeMethods) > 0 && !slices.Contains(d.CodeChallengeMethods, "S256"):
		return nil, errors.New("discovery: the provider does not offer PKCE with S256")
	}
	for _, e := range []string{d.AuthorizationEndpoint, d.TokenEndpoint, d.JWKSURI} {
		if CheckIssuer(e) != nil {
			return nil, fmt.Errorf("discovery: endpoint %q is not https", e)
		}
	}
	p.mu.Lock()
	p.disc, p.discAt = &d, time.Now()
	p.mu.Unlock()
	return &d, nil
}

// Start is what a sign-in needs to remember until the provider sends the
// person back: State and Nonce are compared then, Verifier proves the code
// is ours.
type Start struct {
	State    string
	Nonce    string
	Verifier string
	URL      string // where to send the browser
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Begin makes the authorization request.
func (p *Provider) Begin(ctx context.Context) (*Start, error) {
	d, err := p.Discover(ctx)
	if err != nil {
		return nil, err
	}
	st := &Start{State: random(), Nonce: random(), Verifier: random()}
	sum := sha256.Sum256([]byte(st.Verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {p.ClientID},
		"redirect_uri":          {p.RedirectURI},
		"scope":                 {strings.Join(append([]string{"openid"}, p.Scopes...), " ")},
		"state":                 {st.State},
		"nonce":                 {st.Nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	sep := "?"
	if strings.Contains(d.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	st.URL = d.AuthorizationEndpoint + sep + q.Encode()
	return st, nil
}

// Claims are what vigil reads from an ID token.
type Claims struct {
	jwt.RegisteredClaims
	Nonce             string `json:"nonce,omitempty"`
	AuthorizedParty   string `json:"azp,omitempty"`
	SessionID         string `json:"sid,omitempty"`
	Name              string `json:"name,omitempty"`
	PreferredUsername string `json:"preferred_username,omitempty"`
	Email             string `json:"email,omitempty"`
	EmailVerified     *bool  `json:"email_verified,omitempty"`
	// Raw holds every claim, for the groups claim, whose name is set up.
	Raw map[string]any `json:"-"`
}

// Strings returns a claim as a list of strings: a list, or one string.
func (c *Claims) Strings(name string) []string {
	switch v := c.Raw[name].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// Finish trades the code for tokens and checks the ID token.
func (p *Provider) Finish(ctx context.Context, st *Start, code string) (*Claims, error) {
	d, err := p.Discover(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.RedirectURI},
		"code_verifier": {st.Verifier},
	}
	post := p.ClientSecret != "" && len(d.TokenAuthMethods) > 0 &&
		!slices.Contains(d.TokenAuthMethods, "client_secret_basic") && slices.Contains(d.TokenAuthMethods, "client_secret_post")
	if p.ClientSecret == "" || post {
		form.Set("client_id", p.ClientID)
	}
	if post {
		form.Set("client_secret", p.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.ClientSecret != "" && !post {
		// RFC 6749 2.3.1: both parts form-encoded before the basic scheme.
		req.SetBasicAuth(url.QueryEscape(p.ClientID), url.QueryEscape(p.ClientSecret))
	}
	resp, err := p.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("token endpoint: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var tok struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	json.Unmarshal(body, &tok)
	if resp.StatusCode != http.StatusOK || tok.IDToken == "" {
		msg := tok.Error
		if tok.Desc != "" {
			msg += ": " + tok.Desc
		}
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d without an ID token", resp.StatusCode)
		}
		return nil, fmt.Errorf("token endpoint: %.300s", msg)
	}
	c := &Claims{}
	if err := p.verify(ctx, d, tok.IDToken, c); err != nil {
		return nil, fmt.Errorf("ID token: %w", err)
	}
	if c.Nonce == "" || c.Nonce != st.Nonce {
		return nil, errors.New("ID token: the nonce does not match this sign-in")
	}
	if c.Subject == "" {
		return nil, errors.New("ID token: no subject")
	}
	if c.ExpiresAt == nil {
		return nil, errors.New("ID token: no expiry")
	}
	return c, nil
}

// LogoutClaims are those of a back-channel logout token.
type LogoutClaims struct {
	jwt.RegisteredClaims
	SessionID string         `json:"sid,omitempty"`
	Events    map[string]any `json:"events,omitempty"`
	Nonce     *string        `json:"nonce,omitempty"`
}

// VerifyLogout checks a back-channel logout token (OpenID Connect
// Back-Channel Logout 1.0, 2.6) and returns its subject and session.
func (p *Provider) VerifyLogout(ctx context.Context, token string) (sub, sid string, err error) {
	d, err := p.Discover(ctx)
	if err != nil {
		return "", "", err
	}
	c := &LogoutClaims{}
	if err := p.verify(ctx, d, token, c); err != nil {
		return "", "", err
	}
	switch {
	case c.Events == nil || c.Events[LogoutEvent] == nil:
		return "", "", errors.New("not a logout token: the logout event is missing")
	case c.Nonce != nil:
		return "", "", errors.New("a logout token must not carry a nonce")
	case c.Subject == "" && c.SessionID == "":
		return "", "", errors.New("the logout token names neither a subject nor a session")
	case c.IssuedAt == nil:
		return "", "", errors.New("the logout token has no issue time")
	case time.Since(c.IssuedAt.Time) > 10*time.Minute:
		return "", "", errors.New("the logout token is too old")
	}
	return c.Subject, c.SessionID, nil
}

// verify checks a token's signature against the provider's keys and its
// issuer, audience, authorized party and times. claims must embed
// jwt.RegisteredClaims; Claims also gets every claim in Raw.
func (p *Provider) verify(ctx context.Context, d *Discovery, token string, claims jwt.Claims) error {
	algs := []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512"}
	if len(d.SigningAlgs) > 0 {
		algs = slices.DeleteFunc(algs, func(a string) bool { return !slices.Contains(d.SigningAlgs, a) })
	}
	parser := jwt.NewParser(jwt.WithValidMethods(algs), jwt.WithIssuer(p.Issuer), jwt.WithAudience(p.ClientID),
		jwt.WithLeeway(leeway), jwt.WithIssuedAt())
	_, err := parser.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		return p.key(ctx, d, kid)
	})
	if err != nil {
		return err
	}
	// More than one audience: the token must say it was issued for vigil.
	var reg *jwt.RegisteredClaims
	var azp string
	switch c := claims.(type) {
	case *Claims:
		reg, azp = &c.RegisteredClaims, c.AuthorizedParty
		parts := strings.Split(token, ".")
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			json.Unmarshal(raw, &c.Raw)
		}
	case *LogoutClaims:
		reg = &c.RegisteredClaims
	}
	if reg != nil && len(reg.Audience) > 1 && azp != p.ClientID {
		return errors.New("the token has several audiences and was not issued to vigil (azp)")
	}
	return nil
}

// key finds the provider's public key by id, fetching the key set again
// when the id is unknown (keys are rotated), at most once a minute.
func (p *Provider) key(ctx context.Context, d *Discovery, kid string) (crypto.PublicKey, error) {
	p.mu.Lock()
	k, ok := p.keys[kid]
	fresh := p.keys != nil && time.Since(p.keysAt) < keysTTL
	// Only fetches caused by an unknown key id are limited; the first one
	// and the hourly one are not.
	unknown := fresh && !ok
	if unknown && time.Since(p.refetchAt) < keysRefetch {
		p.mu.Unlock()
		return nil, fmt.Errorf("no key %q", kid)
	}
	if unknown {
		p.refetchAt = time.Now()
	}
	p.mu.Unlock()
	if ok && fresh {
		return k, nil
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := p.getJSON(ctx, d.JWKSURI, &set); err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	keys := map[string]crypto.PublicKey{}
	for _, raw := range set.Keys {
		id, k, err := parseJWK(raw)
		if err == nil {
			keys[id] = k
		}
	}
	p.mu.Lock()
	p.keys, p.keysAt = keys, time.Now()
	p.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	if kid == "" && len(keys) == 1 { // a single key and a token that names none
		for _, k := range keys {
			return k, nil
		}
	}
	return nil, fmt.Errorf("no key %q among the provider's keys", kid)
}

func parseJWK(raw json.RawMessage) (string, crypto.PublicKey, error) {
	var k struct {
		Kty, Kid, Use, Crv, N, E, X, Y string
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return "", nil, err
	}
	if k.Use != "" && k.Use != "sig" {
		return "", nil, errors.New("not a signing key")
	}
	b := func(s string) *big.Int {
		v, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil || len(v) == 0 {
			return nil
		}
		return new(big.Int).SetBytes(v)
	}
	switch k.Kty {
	case "RSA":
		n, e := b(k.N), b(k.E)
		if n == nil || e == nil || !e.IsInt64() || n.BitLen() < 2048 {
			return "", nil, errors.New("bad RSA key")
		}
		return k.Kid, &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return "", nil, errors.New("unknown curve")
		}
		x, y := b(k.X), b(k.Y)
		if x == nil || y == nil || !curve.IsOnCurve(x, y) {
			return "", nil, errors.New("bad EC key")
		}
		return k.Kid, &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
	}
	return "", nil, errors.New("unknown key type")
}
