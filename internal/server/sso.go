package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ijcodelabs/vigil/internal/oidc"
	"github.com/ijcodelabs/vigil/internal/secrets"
)

// Single sign-on through an OpenID Connect provider (Users > Single
// sign-on). People press "Sign in with …", sign in at the provider and come
// back with an account in vigil that has no password of its own; its role
// comes from the provider's groups at every sign-in. vigil's own password
// accounts stay: at least one admin with a password must exist, so the
// provider is never the only way in. The client secret lives in the secret
// store (use oidc_client_secret), like the SMTP password.

const (
	settingSSO = "sso"
	// ssoSessionTTL is shorter than a password session's: group changes at
	// the provider take effect at the next sign-in.
	ssoSessionTTL = 24 * time.Hour
	ssoPending    = 10 * time.Minute
	ssoCookie     = "vigil_sso"
	// ssoConfirmWindow: how recently an SSO account must have signed in to
	// confirm a change that asks a password account for its password.
	ssoConfirmWindow = 10 * time.Minute

	ssoCallbackPath = "/auth/oidc/callback"
	ssoLogoutPath   = "/auth/oidc/backchannel-logout"
)

var defaultSSORef = secrets.Ref{Path: "sso", Field: "client_secret"}

// ssoSettings is the provider and how its people become vigil users.
type ssoSettings struct {
	Issuer   string   `json:"issuer"`
	ClientID string   `json:"client_id"`
	Label    string   `json:"label"`  // the button: "Sign in with <Label>"
	Scopes   []string `json:"scopes"` // besides openid, profile and email
	// UsernameClaim names the claim that becomes the user name
	// (preferred_username by default; email and the subject are fallbacks).
	UsernameClaim string `json:"username_claim"`
	GroupsClaim   string `json:"groups_claim"`
	// AdminGroups makes a member an admin. ViewerGroups, when set, are the
	// only groups let in as viewers; empty lets everyone the provider
	// signs in be a viewer.
	AdminGroups  []string `json:"admin_groups"`
	ViewerGroups []string `json:"viewer_groups"`
}

func (c *ssoSettings) check() error {
	c.Issuer, c.ClientID, c.Label = strings.TrimSpace(c.Issuer), strings.TrimSpace(c.ClientID), strings.TrimSpace(c.Label)
	if err := oidc.CheckIssuer(c.Issuer); err != nil {
		return err
	}
	if c.ClientID == "" || len(c.ClientID) > 200 {
		return errors.New("a client id is needed")
	}
	if c.Label == "" {
		c.Label = "single sign-on"
	}
	if len(c.Label) > 60 {
		return errors.New("the button label is at most 60 characters")
	}
	if c.UsernameClaim == "" {
		c.UsernameClaim = "preferred_username"
	}
	clean := func(in []string) []string {
		var out []string
		for _, s := range in {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
		return out
	}
	c.Scopes, c.AdminGroups, c.ViewerGroups = clean(c.Scopes), clean(c.AdminGroups), clean(c.ViewerGroups)
	c.Scopes = slices.DeleteFunc(c.Scopes, func(s string) bool { return s == "openid" })
	for _, s := range c.Scopes {
		if strings.ContainsAny(s, " \"\\") {
			return fmt.Errorf("scope %q has a space or quote", s)
		}
	}
	if (len(c.AdminGroups) > 0 || len(c.ViewerGroups) > 0) && c.GroupsClaim == "" {
		return errors.New("groups are named but not the claim that carries them")
	}
	return nil
}

// ssoState is the provider client (its discovery and keys cached) and the
// sign-ins on their way through the provider.
type ssoState struct {
	mu      sync.Mutex
	prov    *oidc.Provider
	key     string // what prov was made from
	pending map[string]ssoStart
}

type ssoStart struct {
	start *oidc.Start
	at    time.Time
}

func (s *Server) ssoSettings() (ssoSettings, bool) {
	var c ssoSettings
	raw, err := s.store.Setting(settingSSO, "")
	if err != nil || raw == "" || json.Unmarshal([]byte(raw), &c) != nil || c.Issuer == "" {
		return c, false
	}
	return c, true
}

func (s *Server) ssoRedirectURI() string {
	return strings.TrimSuffix(s.cfg.ExternalURL, "/") + ssoCallbackPath
}

// ssoProvider returns the provider client for the saved settings, reading
// the client secret from the store.
func (s *Server) ssoProvider(ctx context.Context) (*oidc.Provider, ssoSettings, error) {
	c, ok := s.ssoSettings()
	if !ok {
		return nil, c, errors.New("single sign-on is not set up")
	}
	secret := ""
	s.vault.mu.Lock()
	_, chosen := s.vault.refs["oidc_client_secret"]
	s.vault.mu.Unlock()
	if chosen {
		var err error
		if secret, err = s.secret(ctx, "oidc_client_secret"); err != nil {
			return nil, c, errors.New("the client secret cannot be read from the secret store: " + err.Error())
		}
	}
	// profile and email always: without them a provider sends neither a
	// name nor an email, and the account gets a made-up name. The setting
	// adds the scope that sends the groups.
	scopes := []string{"profile", "email"}
	for _, sc := range c.Scopes {
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	sum := sha256.Sum256([]byte(fmt.Sprint(c.Issuer, "\x00", c.ClientID, "\x00", secret, "\x00", scopes, "\x00", s.ssoRedirectURI())))
	key := hex.EncodeToString(sum[:])
	s.sso.mu.Lock()
	defer s.sso.mu.Unlock()
	if s.sso.prov == nil || s.sso.key != key {
		s.sso.prov = &oidc.Provider{Issuer: c.Issuer, ClientID: c.ClientID, ClientSecret: secret,
			RedirectURI: s.ssoRedirectURI(), Scopes: scopes, HTTP: &http.Client{Timeout: 10 * time.Second}}
		s.sso.key = key
	}
	return s.sso.prov, c, nil
}

func (s *Server) ssoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/auth/methods", s.handleAuthMethods)
	mux.HandleFunc("GET /auth/oidc/login", s.handleSSOLogin)
	mux.HandleFunc("GET "+ssoCallbackPath, s.handleSSOCallback)
	mux.HandleFunc("POST "+ssoLogoutPath, s.handleSSOBackchannel)
	mux.HandleFunc("GET /api/v1/sso", s.admin(s.handleSSO))
	mux.HandleFunc("PUT /api/v1/sso", s.admin(s.handleSSOSave))
	mux.HandleFunc("POST /api/v1/sso/remove", s.admin(s.handleSSORemove))
	mux.HandleFunc("POST /api/v1/sso/test", s.admin(s.handleSSOTest))
}

// handleAuthMethods tells the sign-in page whether to offer the provider.
func (s *Server) handleAuthMethods(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{"sso": nil}
	if c, ok := s.ssoSettings(); ok {
		out["sso"] = map[string]string{"label": c.Label}
	}
	writeJSON(w, out)
}

func (s *Server) handleSSOLogin(w http.ResponseWriter, r *http.Request) {
	p, _, err := s.ssoProvider(r.Context())
	if err != nil {
		s.ssoFail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	st, err := p.Begin(r.Context())
	if err != nil {
		s.log.Warn("single sign-on: cannot reach the provider", "err", err)
		s.ssoFail(w, http.StatusBadGateway, "The identity provider cannot be reached: "+err.Error())
		return
	}
	s.sso.mu.Lock()
	if s.sso.pending == nil {
		s.sso.pending = map[string]ssoStart{}
	}
	for k, v := range s.sso.pending {
		if time.Since(v.at) > ssoPending {
			delete(s.sso.pending, k)
		}
	}
	if len(s.sso.pending) > 10000 { // someone keeps starting sign-ins
		s.sso.mu.Unlock()
		s.ssoFail(w, http.StatusTooManyRequests, "Too many sign-ins are under way; try again in a few minutes.")
		return
	}
	s.sso.pending[st.State] = ssoStart{start: st, at: time.Now()}
	s.sso.mu.Unlock()
	// The state also goes into a cookie of this browser, so a sign-in
	// started elsewhere cannot be finished here (login CSRF). Lax: the
	// provider's redirect back is a top-level navigation from its site.
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Value: st.State, Path: "/auth/oidc", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(ssoPending.Seconds()), Secure: s.viaTLS(r)})
	http.Redirect(w, r, st.URL, http.StatusFound)
}

func (s *Server) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Path: "/auth/oidc", MaxAge: -1})
	c, err := r.Cookie(ssoCookie)
	state := q.Get("state")
	if err != nil || state == "" || c.Value != state {
		s.ssoFail(w, http.StatusBadRequest, "This sign-in was not started in this browser, or it took longer than ten minutes. Start again.")
		return
	}
	s.sso.mu.Lock()
	pend, ok := s.sso.pending[state]
	delete(s.sso.pending, state)
	s.sso.mu.Unlock()
	if !ok || time.Since(pend.at) > ssoPending {
		s.ssoFail(w, http.StatusBadRequest, "This sign-in has expired. Start again.")
		return
	}
	if e := q.Get("error"); e != "" {
		s.ssoFail(w, http.StatusUnauthorized, "The identity provider did not sign you in: "+e+" "+q.Get("error_description"))
		return
	}
	p, set, err := s.ssoProvider(r.Context())
	if err != nil {
		s.ssoFail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	claims, err := p.Finish(r.Context(), pend.start, q.Get("code"))
	if err != nil {
		s.log.Warn("single sign-on refused", "err", err, "from", s.clientAddr(r))
		s.ssoFail(w, http.StatusUnauthorized, "The sign-in could not be checked: "+err.Error())
		return
	}
	user, role, err := s.ssoAccount(set, claims)
	if err != nil {
		s.log.Warn("single sign-on refused", "subject", claims.Subject, "err", err)
		s.ssoFail(w, http.StatusForbidden, err.Error())
		return
	}
	id := randomToken()
	if err := s.store.CreateSSOSession(id, user, claims.SessionID, time.Now().Add(ssoSessionTTL)); err != nil {
		s.ssoFail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.log.Info("signed in through single sign-on", "user", user, "role", role, "from", s.clientAddr(r))
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(ssoSessionTTL.Seconds()), Secure: s.viaTLS(r)})
	// A page instead of a redirect: the browser does not send a Strict
	// cookie on a redirect that began at another site, so the interface
	// would load signed out. A navigation started by this page is ours.
	ssoPage(w, http.StatusOK, "Signed in", "", true)
}

// ssoAccount finds or makes the vigil account for a provider account and
// works out its role from the groups.
func (s *Server) ssoAccount(set ssoSettings, c *oidc.Claims) (user, role string, err error) {
	if n, err := s.store.PasswordAdmins(""); err != nil {
		return "", "", err
	} else if n == 0 {
		return "", "", errors.New("Single sign-on is switched off until vigil has an admin account with a password of its own.")
	}
	groups := c.Strings(set.GroupsClaim)
	in := func(list []string) bool {
		return slices.ContainsFunc(groups, func(g string) bool { return slices.Contains(list, g) })
	}
	switch {
	case in(set.AdminGroups):
		role = RoleAdmin
	case len(set.ViewerGroups) == 0 || in(set.ViewerGroups):
		role = RoleViewer
	default:
		return "", "", errors.New("Your account is not in a group that may use vigil. Ask an admin.")
	}
	key := set.Issuer + "\x00" + c.Subject
	name, _, err := s.store.SSOUser(key)
	if err != nil {
		return "", "", err
	}
	if name == "" {
		if name, err = s.ssoName(set, c); err != nil {
			return "", "", err
		}
	}
	if err := s.store.PutSSOUser(name, role, key, ssoDisplay(c)); err != nil {
		return "", "", err
	}
	if got, _, err := s.store.SSOUser(key); err != nil || got != name {
		return "", "", errors.New("the account could not be saved")
	}
	return name, role, nil
}

// ssoDisplay is the person's full name from the provider's name claim, for
// greeting them: control characters dropped, at most 100 characters. The
// user name can't carry it (no spaces), and the provider may rename people.
func ssoDisplay(c *oidc.Claims) string {
	n := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, c.Name)), " ")
	if r := []rune(n); len(r) > 100 {
		n = string(r[:100])
	}
	return n
}

// ssoName picks a user name for a new provider account: the configured
// claim, the email, then the subject. A name a password account has is
// never taken over: the provider's account gets the issuer's host added.
func (s *Server) ssoName(set ssoSettings, c *oidc.Claims) (string, error) {
	var cands []string
	if v, ok := c.Raw[set.UsernameClaim].(string); ok {
		cands = append(cands, v)
	}
	cands = append(cands, c.PreferredUsername, c.Email)
	host := ""
	if u, err := url.Parse(set.Issuer); err == nil {
		host = u.Hostname()
	}
	sum := sha256.Sum256([]byte(set.Issuer + "\x00" + c.Subject))
	for _, n := range cands {
		if !userNameRe.MatchString(n) {
			continue
		}
		for _, name := range []string{n, n + "@" + host} {
			if !userNameRe.MatchString(name) {
				continue
			}
			if _, _, found, err := s.store.UserAuth(name); err != nil {
				return "", err
			} else if !found {
				return name, nil
			}
		}
	}
	return "sso-" + hex.EncodeToString(sum[:6]), nil
}

// handleSSOBackchannel ends the sessions of a provider session the provider
// says has ended (OpenID Connect Back-Channel Logout).
func (s *Server) handleSSOBackchannel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	p, set, err := s.ssoProvider(r.Context())
	if err != nil {
		http.Error(w, "single sign-on is not set up", http.StatusBadRequest)
		return
	}
	sub, sid, err := p.VerifyLogout(r.Context(), r.PostForm.Get("logout_token"))
	if err != nil {
		s.log.Warn("back-channel logout refused", "err", err, "from", s.clientAddr(r))
		http.Error(w, "invalid logout token", http.StatusBadRequest)
		return
	}
	var n int64
	if sub != "" {
		n, err = s.store.EndSSOSessions(set.Issuer+"\x00"+sub, sid)
	} else {
		n, err = s.store.EndSSOSessionsBySID(sid)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("signed out by the identity provider", "sessions", n)
	w.WriteHeader(http.StatusOK)
}

var ssoTmpl = template.Must(template.New("sso").Parse(`<!doctype html><html><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>vigil · {{.Title}}</title>
{{if .Go}}<meta http-equiv="refresh" content="0;url=/">{{end}}
<style>body{font:15px/1.5 system-ui,sans-serif;max-width:520px;margin:12vh auto;padding:0 16px;color:#222;background:#fafafa}
@media (prefers-color-scheme:dark){body{color:#ddd;background:#16181d}a{color:#7aa7ff}}</style></head><body>
<h1>{{.Title}}</h1>{{if .Msg}}<p>{{.Msg}}</p>{{end}}<p><a href="/">{{if .Go}}Continue to vigil{{else}}Back to the sign-in page{{end}}</a></p>
</body></html>`))

func ssoPage(w http.ResponseWriter, status int, title, msg string, goOn bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	ssoTmpl.Execute(w, map[string]any{"Title": title, "Msg": msg, "Go": goOn})
}

func (s *Server) ssoFail(w http.ResponseWriter, status int, msg string) {
	if len(msg) > 400 {
		msg = msg[:400]
	}
	ssoPage(w, status, "Not signed in", msg, false)
}

// The settings page.

func (s *Server) handleSSO(w http.ResponseWriter, r *http.Request) {
	set, ok := s.ssoSettings()
	s.vault.mu.Lock()
	store := s.vault.store
	ref, chosen := s.vault.refs["oidc_client_secret"]
	s.vault.mu.Unlock()
	out := map[string]any{"settings": nil, "store": store != nil, "default_ref": defaultSSORef,
		"redirect_uri": s.ssoRedirectURI(), "logout_uri": strings.TrimSuffix(s.cfg.ExternalURL, "/") + ssoLogoutPath}
	if n, err := s.store.PasswordAdmins(""); err == nil {
		out["password_admins"] = n
	}
	if ok {
		out["settings"] = set
	}
	if store != nil {
		out["mount"] = store.Settings().Mount
	}
	if chosen {
		sec := map[string]any{"ref": ref}
		if store != nil {
			sec["status"] = store.Describe(r.Context(), ref)
		}
		out["secret"] = sec
	}
	writeJSON(w, out)
}

type ssoRequest struct {
	Settings ssoSettings `json:"settings"`
	// What to do about the client secret, as for the SMTP password:
	// "keep", "write" Value at Ref, "choose" Ref, or "none" (a public client).
	SecretAction string      `json:"secret_action"`
	Value        string      `json:"value,omitempty"`
	Ref          secrets.Ref `json:"ref"`
	Password     string      `json:"password"`
}

func (s *Server) handleSSOSave(w http.ResponseWriter, r *http.Request) {
	var in ssoRequest
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.Settings.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Whoever sets the provider decides who becomes an admin: the password
	// is asked for every save, as for the secret store.
	if !s.confirmPassword(w, r, in.Password) {
		return
	}
	if n, err := s.store.PasswordAdmins(""); err != nil || n == 0 {
		http.Error(w, "make an admin account with a password first (Users): single sign-on must never be the only way in", http.StatusConflict)
		return
	}
	s.vault.mu.Lock()
	store := s.vault.store
	s.vault.mu.Unlock()
	switch in.SecretAction {
	case "", "keep":
	case "none":
		if err := s.forgetSecret("oidc_client_secret"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	case "write", "choose":
		if store == nil {
			http.Error(w, "set up a secret store first (Settings > Secrets): the client secret is kept there", http.StatusConflict)
			return
		}
		if in.Ref.Path == "" && in.Ref.Field == "" {
			in.Ref = defaultSSORef
		}
		if err := in.Ref.Check(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.SecretAction == "write" {
			if in.Value == "" || len(in.Value) > 1024 || strings.ContainsAny(in.Value, "\r\n\x00") {
				http.Error(w, "the client secret is empty, too long or has line breaks", http.StatusBadRequest)
				return
			}
			if err := store.Put(r.Context(), in.Ref, in.Value); err != nil {
				http.Error(w, "not saved: the store did not take the secret: "+err.Error(), http.StatusBadGateway)
				return
			}
			s.log.Info("single sign-on client secret written to the secret store", "path", in.Ref.Path, "field", in.Ref.Field, "by", caller(r).User)
		}
		if err := s.chooseSecret("oidc_client_secret", in.Ref); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	default:
		http.Error(w, "secret_action is keep, write, choose or none", http.StatusBadRequest)
		return
	}
	raw, _ := json.Marshal(in.Settings)
	if err := s.store.SetSetting(settingSSO, string(raw)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("single sign-on settings saved", "issuer", in.Settings.Issuer, "client", in.Settings.ClientID,
		"admin_groups", in.Settings.AdminGroups, "by", caller(r).User)
	w.WriteHeader(http.StatusNoContent)
}

// handleSSORemove switches single sign-on off. The accounts it made stay,
// unable to sign in, and their sessions end.
func (s *Server) handleSSORemove(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password string }
	if !readJSON(w, r, &in) || !s.confirmPassword(w, r, in.Password) {
		return
	}
	err := s.store.SetSetting(settingSSO, "")
	if err == nil {
		err = s.forgetSecret("oidc_client_secret")
	}
	if err == nil {
		_, err = s.store.EndAllSSOSessions()
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("single sign-on switched off (the client secret stays in the store)", "by", caller(r).User)
	w.WriteHeader(http.StatusNoContent)
}

// handleSSOTest reads the provider's discovery document and keys with the
// settings given (saved or not), without signing anyone in.
func (s *Server) handleSSOTest(w http.ResponseWriter, r *http.Request) {
	var in ssoSettings
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	p := &oidc.Provider{Issuer: in.Issuer, ClientID: in.ClientID, HTTP: &http.Client{Timeout: 10 * time.Second}}
	d, err := p.Discover(ctx)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "authorization_endpoint": d.AuthorizationEndpoint,
		"backchannel_logout": d.BackchannelLogout, "end_session": d.EndSessionEndpoint != ""})
}
