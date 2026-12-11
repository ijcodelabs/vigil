package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

// People working an incident: declaring one by hand, naming who leads it,
// changing its severity, writing updates, resolving a declared one; a
// timeline that merges its history with the changes made around it; and
// an "I'm on it" link in every alert's notification, signed, expiring and
// usable without signing in.

var severities = []string{"info", "warning", "critical"}

const ackLinkLife = 7 * 24 * time.Hour

func (s *Server) incidentWorkRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/incidents", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Title, Severity string }
		if !readJSON(w, r, &in) {
			return
		}
		in.Title = strings.TrimSpace(in.Title)
		if in.Title == "" || len(in.Title) > 200 {
			http.Error(w, "an incident needs a title (up to 200 characters)", http.StatusBadRequest)
			return
		}
		if in.Severity == "" {
			in.Severity = "warning"
		}
		if !slices.Contains(severities, in.Severity) {
			http.Error(w, "severity is info, warning or critical", http.StatusBadRequest)
			return
		}
		id, err := s.incidents.Declare(r.Context(), in.Title, in.Severity, caller(r).User, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]int64{"id": id})
	}))
	// change runs one of the tracker's edits with the JSON body's field.
	change := func(field string, check func(string) string, do func(r *http.Request, id int64, v string) error) http.HandlerFunc {
		return s.admin(func(w http.ResponseWriter, r *http.Request) {
			id, ok := incidentID(w, r)
			if !ok {
				return
			}
			var in map[string]string
			if !readJSON(w, r, &in) {
				return
			}
			v := strings.TrimSpace(in[field])
			if msg := check(v); msg != "" {
				http.Error(w, msg, http.StatusBadRequest)
				return
			}
			err := do(r, id, v)
			switch {
			case errors.Is(err, incidents.ErrNotFound):
				http.Error(w, "no such incident (or, to resolve, not an open declared one)", http.StatusNotFound)
			case err != nil:
				http.Error(w, err.Error(), http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		})
	}
	short := func(max int) func(string) string {
		return func(v string) string {
			if len(v) > max {
				return "too long"
			}
			return ""
		}
	}
	mux.HandleFunc("POST /api/v1/incidents/{id}/owner", change("owner", short(100), func(r *http.Request, id int64, v string) error {
		return s.incidents.SetOwner(r.Context(), id, v, caller(r).User, time.Now())
	}))
	mux.HandleFunc("POST /api/v1/incidents/{id}/severity", change("severity", func(v string) string {
		if !slices.Contains(severities, v) {
			return "severity is info, warning or critical"
		}
		return ""
	}, func(r *http.Request, id int64, v string) error {
		return s.incidents.SetSeverity(r.Context(), id, v, caller(r).User, time.Now())
	}))
	mux.HandleFunc("POST /api/v1/incidents/{id}/notes", change("text", func(v string) string {
		if v == "" || len(v) > 2000 {
			return "a note is 1 to 2000 characters"
		}
		return ""
	}, func(r *http.Request, id int64, v string) error {
		return s.incidents.Note(r.Context(), id, v, caller(r).User, time.Now())
	}))
	mux.HandleFunc("POST /api/v1/incidents/{id}/resolve", change("comment", short(500), func(r *http.Request, id int64, v string) error {
		return s.incidents.ResolveManual(r.Context(), id, caller(r).User, v, time.Now())
	}))
	mux.HandleFunc("GET /api/v1/incidents/{id}/timeline", s.viewer(s.handleTimeline))
	// Response numbers over the last ?days (default 30, at most 30: the
	// incidents are kept that long).
	mux.HandleFunc("GET /api/v1/incidents/stats", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		days := 30
		if v := r.URL.Query().Get("days"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 30 {
				http.Error(w, "days is 1 to 30", http.StatusBadRequest)
				return
			}
			days = n
		}
		st, err := s.incidents.StatsSince(r.Context(), time.Now().AddDate(0, 0, -days))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, st)
	}))

	// The acknowledge link: GET shows a page with a button (chat apps
	// fetch links to preview them, and a fetch must change nothing), POST
	// acknowledges.
	mux.HandleFunc("GET /ack/{token}", s.handleAckLink)
	mux.HandleFunc("POST /ack/{token}", s.handleAckLink)
}

// TimelineEntry is one thing on an incident's timeline.
type TimelineEntry struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"` // event (of the incident) or change (made around it)
	Type   string    `json:"type"`
	Detail string    `json:"detail,omitempty"`
}

// handleTimeline merges the incident's history with the configuration
// changes from an hour before it began until it ended (or now).
func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	id, ok := incidentID(w, r)
	if !ok {
		return
	}
	in, events, err := s.incidents.Get(r.Context(), id)
	if errors.Is(err, incidents.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	end := time.Now()
	if !in.ResolvedAt.IsZero() {
		end = in.ResolvedAt
	}
	out := make([]TimelineEntry, 0, len(events))
	for _, e := range events {
		out = append(out, TimelineEntry{Time: e.Time, Kind: "event", Type: e.Type, Detail: e.Detail})
	}
	for _, m := range s.configMarkers(r.Context(), in.FirstSeen.Add(-time.Hour), end) {
		out = append(out, TimelineEntry{Time: m.Time, Kind: "change", Type: m.Kind, Detail: m.Title})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	writeJSON(w, out)
}

// ackKey is the secret the acknowledge links are signed with.
func (s *Server) ackKey() []byte { return s.linkKey("ack_link_key") }

// linkKey is a secret for signing links, made once per server and kept
// in the setting named; each kind of link has its own, so one kind of
// token is never taken for another.
func (s *Server) linkKey(setting string) []byte {
	k, err := s.store.Setting(setting, "")
	if err == nil && k == "" {
		k = randomToken() + randomToken()
		if s.store.SetSetting(setting, k) != nil {
			return nil
		}
	}
	if err != nil {
		return nil
	}
	return []byte(k)
}

type ackClaim struct {
	Key     string `json:"k"` // the incident key the alert makes
	Expires int64  `json:"e"`
}

func signAck(key []byte, c ackClaim) string { return signLink(key, c) }

func verifyAck(key []byte, token string, now time.Time) (ackClaim, bool) {
	var c ackClaim
	if !readLink(key, token, &c) || now.Unix() > c.Expires {
		return c, false
	}
	return c, true
}

// signLink makes a token of a claim: its JSON and an HMAC-SHA256 of it,
// both base64url, joined by a dot.
func signLink(key []byte, claim any) string {
	body, _ := json.Marshal(claim)
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(body) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// readLink checks a token's signature and reads its claim into out.
func readLink(key []byte, token string, out any) bool {
	body64, sig64, ok := strings.Cut(token, ".")
	if !ok || len(key) == 0 {
		return false
	}
	body, err1 := base64.RawURLEncoding.DecodeString(body64)
	sig, err2 := base64.RawURLEncoding.DecodeString(sig64)
	if err1 != nil || err2 != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	return hmac.Equal(sig, mac.Sum(nil)) && json.Unmarshal(body, out) == nil
}

// ackAnnotations gives each alert its acknowledge link, as the annotation
// ack_url (put {{ .Annotations.ack_url }} in a message template). The
// expiry moves once a day, so an alert's annotation does not change on
// every evaluation.
func (s *Server) ackAnnotations(labels map[string]string) map[string]string {
	if s.cfg.ExternalURL == "" || labels["alertname"] == "AlertsSilenced" {
		return nil
	}
	key := s.ackKey()
	if key == nil {
		return nil
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	sig := incidents.FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels}})
	tok := signAck(key, ackClaim{Key: sig.Key, Expires: day.Add(ackLinkLife).Unix()})
	return map[string]string{"ack_url": strings.TrimRight(s.cfg.ExternalURL, "/") + "/ack/" + tok}
}

var ackPage = template.Must(template.New("ack").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>vigil</title>
<style>body{font:16px/1.5 -apple-system,"Segoe UI",Roboto,sans-serif;max-width:520px;margin:40px auto;padding:0 16px;color:#1b1f24}
@media (prefers-color-scheme: dark){body{background:#111418;color:#e6e9ed}input{background:#1a1e24;color:#e6e9ed;border-color:#2a3038}}
button{font:inherit;padding:10px 18px;border-radius:6px;border:0;background:#1f9d55;color:#fff;cursor:pointer}
input{font:inherit;padding:8px;border:1px solid #cfd5dc;border-radius:6px;width:100%;box-sizing:border-box;margin:6px 0 14px}
.muted{color:#5f6b7a;font-size:14px}</style></head><body>
{{if .Done}}<h1>Thanks</h1><p>{{.Message}}</p>
{{else if .Error}}<h1>Cannot do that</h1><p>{{.Error}}</p>
{{else}}<h1>{{.Title}}</h1><p class="muted">{{.Resource}} · {{.State}}{{if .AckBy}} · {{.AckBy}} is on it{{end}}</p>
<form method="post"><label>Your name<input name="name" maxlength="60" required autocomplete="name"></label>
<label>Note (optional)<input name="comment" maxlength="300"></label>
<button>I'm on it</button>{{if .Escalate}} <button name="action" value="escalate" style="background:#b42318">Escalate</button>{{end}}</form>
<p class="muted">This marks the incident as acknowledged in vigil, so others know someone has it.{{if .Escalate}} Escalate pages the next people on call now.{{end}}</p>{{end}}
</body></html>`))

// handleAckLink serves the acknowledge page (GET) and acknowledges (POST).
// The token names the incident the alert belongs to; whoever has the link
// may acknowledge it, and says who they are.
func (s *Server) handleAckLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	page := map[string]any{}
	claim, ok := verifyAck(s.ackKey(), r.PathValue("token"), time.Now())
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		page["Error"] = "This link is not valid or has expired. Open vigil to acknowledge the incident."
		ackPage.Execute(w, page)
		return
	}
	in, err := s.incidents.ByKey(r.Context(), claim.Key)
	if err != nil || in.State == incidents.StateResolved {
		w.WriteHeader(http.StatusNotFound)
		page["Error"] = "There is no open incident for this alert (it may have ended, or not been recorded yet: try again in a minute)."
		ackPage.Execute(w, page)
		return
	}
	if r.Method == http.MethodGet {
		page["Title"], page["Resource"], page["State"], page["AckBy"] = in.Title, in.Resource, in.State, in.AckBy
		page["Escalate"] = s.escalatable(r.Context(), claim.Key)
		ackPage.Execute(w, page)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" || len(name) > 60 {
		w.WriteHeader(http.StatusBadRequest)
		page["Error"] = "Say who you are (up to 60 characters)."
		ackPage.Execute(w, page)
		return
	}
	comment := strings.TrimSpace(r.PostFormValue("comment"))
	if len(comment) > 300 {
		comment = comment[:300]
	}
	by := name + " (via link from " + s.clientAddr(r) + ")"
	if r.PostFormValue("action") == "escalate" {
		if !s.escalatable(r.Context(), claim.Key) {
			w.WriteHeader(http.StatusConflict)
			page["Error"] = "No on-call schedule escalates this alert (or it is no longer firing)."
			ackPage.Execute(w, page)
			return
		}
		now := time.Now()
		if err := s.store.RequestEscalation(claim.Key, name, now); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			page["Error"] = err.Error()
			ackPage.Execute(w, page)
			return
		}
		note := "asked to escalate"
		if comment != "" {
			note += ": " + comment
		}
		s.incidents.Note(r.Context(), in.ID, note, by, now)
		s.log.Info("escalation asked", "incident", in.ID, "by", by)
		go func() {
			if err := s.pageOnce(context.Background(), time.Now()); err != nil {
				s.log.Warn("escalating failed", "err", err)
			}
		}()
		page["Done"], page["Message"] = true, "The next people on call for “"+in.Title+"” are being paged now."
		ackPage.Execute(w, page)
		return
	}
	if err := s.incidents.Acknowledge(r.Context(), in.ID, by, comment, time.Now()); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		page["Error"] = err.Error()
		ackPage.Execute(w, page)
		return
	}
	page["Done"], page["Message"] = true, "The incident “"+in.Title+"” is marked as yours."
	ackPage.Execute(w, page)
}
