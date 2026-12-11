package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/mail"
)

// Email subscriptions to the status page. Someone types an address on
// /status; vigil mails a signed link, and only an address whose owner
// followed it is stored (double opt-in: nothing is kept for an address
// that never confirms). Subscribers get one mail per burst of changes the
// page shows: a component going down, degraded or back, and notices
// posted, updated or resolved. Every mail carries a link that stops them,
// usable without signing in.
//
// Only a public page offers the form: an internal page is for signed-in
// users, who have vigil's own alerts, and a mail about it would carry its
// state to an address nobody checked. Internal components are never in a
// mail, and nothing is sent while the page is internal.
//
// Mail goes through an outbox table, sent by its own loop with retries,
// so neither the alert path nor the subscribe request waits for a relay.

const (
	statusSubsMax      = 5000           // confirmed subscribers at most
	statusConfirmLife  = 48 * time.Hour // how long a confirmation link works
	statusMailHold     = 2 * time.Minute
	statusMailGap      = 5 * time.Minute // at least this between two update mails
	statusMailTries    = 6
	statusMailKeyName  = "status_mail_key"
	statusMailSeenName = "status_mail_seen"
)

// Retry waits after the first, second, ... failed try.
var statusMailBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour}

func initStatusSubs(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS status_subscribers (id INTEGER PRIMARY KEY AUTOINCREMENT,
		email TEXT NOT NULL UNIQUE, components TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL)`)
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS status_mail_outbox (id INTEGER PRIMARY KEY AUTOINCREMENT,
			email TEXT NOT NULL, subject TEXT NOT NULL, body TEXT NOT NULL, unsubscribe TEXT NOT NULL DEFAULT '',
			tries INTEGER NOT NULL DEFAULT 0, next INTEGER NOT NULL, last_error TEXT NOT NULL DEFAULT '')`)
	}
	return err
}

// StatusSubscriber is a confirmed address.
type StatusSubscriber struct {
	ID         int64     `json:"id"`
	Email      string    `json:"email"`
	Components []string  `json:"components"` // empty: all
	Since      time.Time `json:"since"`
}

var errSubsFull = errors.New("the status page is not taking more subscribers")

// AddStatusSubscriber stores a confirmed address, or changes the
// components of one already there.
func (s *Store) AddStatusSubscriber(email string, comps []string, max int, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	list := strings.Join(comps, ",")
	res, err := tx.Exec(`UPDATE status_subscribers SET components = ? WHERE email = ?`, list, email)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var count int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM status_subscribers`).Scan(&count); err != nil {
			return err
		}
		if count >= max {
			return errSubsFull
		}
		if _, err := tx.Exec(`INSERT INTO status_subscribers (email, components, created) VALUES (?, ?, ?)`, email, list, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RemoveStatusSubscriber removes an address (by id when email is empty)
// and the mail still waiting for it; it says whether one was there.
func (s *Store) RemoveStatusSubscriber(id int64, email string) (bool, error) {
	if email == "" {
		if err := s.db.QueryRow(`SELECT email FROM status_subscribers WHERE id = ?`, id).Scan(&email); errors.Is(err, sql.ErrNoRows) {
			return false, nil
		} else if err != nil {
			return false, err
		}
	}
	res, err := s.db.Exec(`DELETE FROM status_subscribers WHERE email = ?`, email)
	if err != nil {
		return false, err
	}
	if _, err := s.db.Exec(`DELETE FROM status_mail_outbox WHERE email = ?`, email); err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) StatusSubscribers() ([]StatusSubscriber, error) {
	rows, err := s.db.Query(`SELECT id, email, components, created FROM status_subscribers ORDER BY email`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StatusSubscriber{}
	for rows.Next() {
		var sub StatusSubscriber
		var comps string
		var created int64
		if err := rows.Scan(&sub.ID, &sub.Email, &comps, &created); err != nil {
			return nil, err
		}
		sub.Components = []string{}
		if comps != "" {
			sub.Components = strings.Split(comps, ",")
		}
		sub.Since = time.Unix(created, 0).UTC()
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (s *Store) StatusSubscriberCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM status_subscribers`).Scan(&n)
	return n, err
}

type outboxMail struct {
	ID          int64
	Email       string
	Subject     string
	Body        string
	Unsubscribe string // the link for List-Unsubscribe; empty on a confirmation
	Tries       int
}

func (s *Store) QueueStatusMail(list []outboxMail, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range list {
		if _, err := tx.Exec(`INSERT INTO status_mail_outbox (email, subject, body, unsubscribe, next) VALUES (?, ?, ?, ?, ?)`,
			m.Email, m.Subject, m.Body, m.Unsubscribe, now.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DueStatusMail(now time.Time, limit int) ([]outboxMail, error) {
	rows, err := s.db.Query(`SELECT id, email, subject, body, unsubscribe, tries FROM status_mail_outbox WHERE next <= ? ORDER BY id LIMIT ?`, now.Unix(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outboxMail
	for rows.Next() {
		var m outboxMail
		if err := rows.Scan(&m.ID, &m.Email, &m.Subject, &m.Body, &m.Unsubscribe, &m.Tries); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) StatusMailDone(id int64) error {
	_, err := s.db.Exec(`DELETE FROM status_mail_outbox WHERE id = ?`, id)
	return err
}

func (s *Store) StatusMailFailed(id int64, tries int, next time.Time, msg string) error {
	_, err := s.db.Exec(`UPDATE status_mail_outbox SET tries = ?, next = ?, last_error = ? WHERE id = ?`, tries, next.Unix(), msg, id)
	return err
}

// StatusMailQueued is how many mails wait, and the last error among them.
func (s *Store) StatusMailQueued() (int, string, error) {
	var n int
	var last sql.NullString
	err := s.db.QueryRow(`SELECT COUNT(*), (SELECT last_error FROM status_mail_outbox WHERE last_error != '' ORDER BY id DESC LIMIT 1) FROM status_mail_outbox`).Scan(&n, &last)
	return n, last.String, err
}

// statusClaim is what a confirmation ("c") or unsubscribe ("u") link
// carries. An unsubscribe link does not expire: it has to work in a mail
// read months later.
type statusClaim struct {
	Purpose    string   `json:"p"`
	Email      string   `json:"a"`
	Components []string `json:"c,omitempty"`
	Expires    int64    `json:"e,omitempty"`
}

func (s *Server) statusLink(c statusClaim) string {
	path := map[string]string{"c": "/status/confirm/", "u": "/status/unsubscribe/"}[c.Purpose]
	return strings.TrimRight(s.cfg.ExternalURL, "/") + path + signLink(s.linkKey(statusMailKeyName), c)
}

func (s *Server) readStatusLink(token, purpose string, now time.Time) (statusClaim, bool) {
	var c statusClaim
	if !readLink(s.linkKey(statusMailKeyName), token, &c) || c.Purpose != purpose || c.Email == "" {
		return c, false
	}
	if c.Expires != 0 && now.Unix() > c.Expires || purpose == "c" && c.Expires == 0 {
		return c, false
	}
	return c, true
}

// statusMailReady says whether subscriptions are offered: a public page
// and email set up.
func (s *Server) statusMailReady(cfg StatusConfig) (bool, string) {
	if !cfg.Public {
		return false, "the status page is internal (public: false): subscriptions are offered on a public page only"
	}
	if _, ok := s.smtpSettings(); !ok {
		return false, "email is not set up (Settings > Email)"
	}
	if s.cfg.ExternalURL == "" {
		return false, "external_url is not set: the mails' links need it"
	}
	return true, ""
}

// windowCounter counts events per key over a sliding window.
type windowCounter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

// allow records an event for key and says whether it is within limit
// events per window; a refused event is not counted.
func (c *windowCounter) allow(key string, limit int, window time.Duration, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hits == nil {
		c.hits = map[string][]time.Time{}
	}
	if len(c.hits) > 20000 { // many keys: forget the idle ones
		for k, ts := range c.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > 24*time.Hour {
				delete(c.hits, k)
			}
		}
	}
	kept := c.hits[key][:0]
	for _, t := range c.hits[key] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		c.hits[key] = kept
		return false
	}
	c.hits[key] = append(kept, now)
	return true
}

// Subscribe limits: per client address, per mail address (so nobody's
// inbox is filled with confirmations), and for all together (so many
// client addresses cannot make the server a source of spam).
const (
	subsPerClient  = 10 // an hour
	subsPerAddress = 3  // a day
	subsAll        = 300
)

var statusMailPage = template.Must(template.New("statusmail").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><meta name="robots" content="noindex"><title>{{.Page}}</title>
<style>body{font:16px/1.5 -apple-system,"Segoe UI",Roboto,sans-serif;max-width:520px;margin:40px auto;padding:0 16px;color:#1b1f24}
@media (prefers-color-scheme: dark){body{background:#111418;color:#e6e9ed}a{color:#8ab4f8}}
button{font:inherit;padding:10px 18px;border-radius:6px;border:0;background:#1f9d55;color:#fff;cursor:pointer}
.muted{color:#5f6b7a;font-size:14px}</style></head><body>
<h1>{{.Heading}}</h1><p>{{.Message}}</p>
{{if .Button}}<form method="post"><button>{{.Button}}</button></form>{{end}}
<p class="muted"><a href="/status">Back to the status page</a></p>
</body></html>`))

type statusMailView struct {
	Page, Heading, Message, Button string
}

func (s *Server) statusMailReply(w http.ResponseWriter, code int, v statusMailView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.WriteHeader(code)
	statusMailPage.Execute(w, v)
}

func (s *Server) statusSubsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /status/subscribe", s.handleStatusSubscribe)
	// GET shows a button and POST does it: mail scanners and link previews
	// fetch links, and a fetch must not subscribe or unsubscribe anyone.
	mux.HandleFunc("GET /status/confirm/{token}", s.handleStatusConfirm)
	mux.HandleFunc("POST /status/confirm/{token}", s.handleStatusConfirm)
	// POST is also the one-click unsubscribe of RFC 8058, which mail
	// programs send with List-Unsubscribe=One-Click in the body.
	mux.HandleFunc("GET /status/unsubscribe/{token}", s.handleStatusUnsubscribe)
	mux.HandleFunc("POST /status/unsubscribe/{token}", s.handleStatusUnsubscribe)

	mux.HandleFunc("GET /api/v1/status/subscribers", s.admin(func(w http.ResponseWriter, r *http.Request) {
		cfg, _ := s.statusConfig()
		ready, why := s.statusMailReady(cfg)
		subs, err := s.store.StatusSubscribers()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		queued, lastErr, err := s.store.StatusMailQueued()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"offered": ready, "why_not": why, "count": len(subs), "max": statusSubsMax,
			"queued": queued, "last_error": lastErr, "subscribers": subs})
	}))
	mux.HandleFunc("DELETE /api/v1/status/subscribers/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		found, err := s.store.RemoveStatusSubscriber(id, "")
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !found:
			http.Error(w, "no such subscriber", http.StatusNotFound)
		default:
			s.log.Info("status page subscriber removed", "id", id, "by", caller(r).User)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

// handleStatusSubscribe takes the form on /status. Its answer is the same
// whether the address is new, already subscribed or over its limit, so
// nobody learns who is subscribed.
func (s *Server) handleStatusSubscribe(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.statusConfig()
	if ready, _ := s.statusMailReady(cfg); !ready {
		s.statusMailReply(w, http.StatusNotFound, statusMailView{Page: cfg.Title, Heading: "Not available",
			Message: "This status page does not offer email updates."})
		return
	}
	now := time.Now()
	if !s.subLimits.allow("client|"+s.clientAddr(r), subsPerClient, time.Hour, now) {
		s.statusMailReply(w, http.StatusTooManyRequests, statusMailView{Page: cfg.Title, Heading: "Too many requests",
			Message: "Too many subscriptions from your network in the last hour. Try again later."})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	addr, err := mail.Address(r.PostFormValue("email"))
	if err != nil || len(addr) > 254 {
		s.statusMailReply(w, http.StatusBadRequest, statusMailView{Page: cfg.Title, Heading: "Not an address",
			Message: "That does not look like an email address. Go back and check it."})
		return
	}
	addr = strings.ToLower(addr)
	var comps []string
	for _, name := range r.PostForm["components"] {
		for _, c := range cfg.Components {
			if c.Name == name && !c.Internal && !slices.Contains(comps, name) {
				comps = append(comps, name)
			}
		}
	}
	if n, err := s.store.StatusSubscriberCount(); err != nil || n >= statusSubsMax {
		s.statusMailReply(w, http.StatusServiceUnavailable, statusMailView{Page: cfg.Title, Heading: "Not taking subscribers",
			Message: "This status page is not taking new subscribers right now."})
		return
	}
	done := statusMailView{Page: cfg.Title, Heading: "Check your inbox",
		Message: "If the address is right, a mail with a link to confirm is on its way. Nothing else is sent until you confirm; the link works for two days."}
	if !s.subLimits.allow("address|"+addr, subsPerAddress, 24*time.Hour, now) || !s.subLimits.allow("all", subsAll, time.Hour, now) {
		s.log.Info("status page subscription not mailed: over the limit", "client", s.clientAddr(r))
		s.statusMailReply(w, http.StatusOK, done)
		return
	}
	link := s.statusLink(statusClaim{Purpose: "c", Email: addr, Components: comps, Expires: now.Add(statusConfirmLife).Unix()})
	which := "every component"
	if len(comps) > 0 {
		which = strings.Join(componentTitles(cfg, comps), ", ")
	}
	body := fmt.Sprintf("Someone, probably you, asked for email updates from %s (%s) for this address.\n\n"+
		"To confirm, open this link within two days:\n%s\n\n"+
		"You will get a mail when the status page shows %s going down, degraded or back, and when a notice is posted or updated. "+
		"Every mail has a link to stop them.\n\n"+
		"If you did not ask for this, ignore this mail: nothing more is sent.\n",
		cfg.Title, strings.TrimRight(s.cfg.ExternalURL, "/")+"/status", link, which)
	if err := s.store.QueueStatusMail([]outboxMail{{Email: addr, Subject: oneLine("Confirm email updates from " + cfg.Title), Body: body}}, now); err != nil {
		s.log.Warn("queueing a status confirmation failed", "err", err)
		s.statusMailReply(w, http.StatusInternalServerError, statusMailView{Page: cfg.Title, Heading: "Something went wrong", Message: "Try again in a minute."})
		return
	}
	s.kickStatusMail()
	s.statusMailReply(w, http.StatusOK, done)
}

func (s *Server) handleStatusConfirm(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.statusConfig()
	now := time.Now()
	c, ok := s.readStatusLink(r.PathValue("token"), "c", now)
	if !ok {
		s.statusMailReply(w, http.StatusForbidden, statusMailView{Page: cfg.Title, Heading: "Link not valid",
			Message: "This link is not valid or has expired. Subscribe again on the status page."})
		return
	}
	if r.Method == http.MethodGet {
		s.statusMailReply(w, http.StatusOK, statusMailView{Page: cfg.Title, Heading: "Confirm email updates",
			Message: "Send updates from " + cfg.Title + " to " + c.Email + "?", Button: "Confirm"})
		return
	}
	err := s.store.AddStatusSubscriber(c.Email, c.Components, statusSubsMax, now)
	switch {
	case errors.Is(err, errSubsFull):
		s.statusMailReply(w, http.StatusServiceUnavailable, statusMailView{Page: cfg.Title, Heading: "Not taking subscribers",
			Message: "This status page is not taking new subscribers right now."})
	case err != nil:
		s.log.Warn("confirming a status subscription failed", "err", err)
		s.statusMailReply(w, http.StatusInternalServerError, statusMailView{Page: cfg.Title, Heading: "Something went wrong", Message: "Try again in a minute."})
	default:
		s.log.Info("status page subscription confirmed", "email", maskEmail(c.Email))
		s.statusMailReply(w, http.StatusOK, statusMailView{Page: cfg.Title, Heading: "Subscribed",
			Message: c.Email + " gets updates from " + cfg.Title + ". Every mail has a link to stop them."})
	}
}

func (s *Server) handleStatusUnsubscribe(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.statusConfig()
	c, ok := s.readStatusLink(r.PathValue("token"), "u", time.Now())
	if !ok {
		s.statusMailReply(w, http.StatusForbidden, statusMailView{Page: cfg.Title, Heading: "Link not valid",
			Message: "This link is not valid. Use the link in the latest mail."})
		return
	}
	if r.Method == http.MethodGet {
		s.statusMailReply(w, http.StatusOK, statusMailView{Page: cfg.Title, Heading: "Stop email updates",
			Message: "Stop sending updates from " + cfg.Title + " to " + c.Email + "?", Button: "Unsubscribe"})
		return
	}
	if _, err := s.store.RemoveStatusSubscriber(0, c.Email); err != nil {
		s.log.Warn("unsubscribing failed", "err", err)
		s.statusMailReply(w, http.StatusInternalServerError, statusMailView{Page: cfg.Title, Heading: "Something went wrong", Message: "Try again in a minute."})
		return
	}
	s.log.Info("status page subscription ended by its link", "email", maskEmail(c.Email))
	s.statusMailReply(w, http.StatusOK, statusMailView{Page: cfg.Title, Heading: "Unsubscribed",
		Message: c.Email + " gets no more updates from " + cfg.Title + "."})
}

// maskEmail keeps logs from holding whole addresses: "a***@example.com".
func maskEmail(a string) string {
	at := strings.LastIndexByte(a, '@')
	if at < 1 {
		return "***"
	}
	return a[:1] + "***" + a[at:]
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func componentTitles(cfg StatusConfig, names []string) []string {
	var out []string
	for _, c := range cfg.Components {
		if slices.Contains(names, c.Name) {
			out = append(out, c.Title)
		}
	}
	return out
}

// statusSeen is the page as the subscribers last heard of it.
type statusSeen struct {
	Components map[string]string `json:"components"` // name -> state
	Notices    map[int64]int     `json:"notices"`    // id -> updates
	LastSent   int64             `json:"last_sent"`
}

// statusChange is one thing a mail tells.
type statusChange struct {
	Component string // a component's name, or "" for a notice
	Title     string
	From, To  string
	Notice    *Notice
}

// mailWorthy says whether a component going from one state to another is
// news: down, degraded, or back from either. Maintenance comes and goes
// on its schedule and is not mailed.
func mailWorthy(from, to string) bool {
	switch to {
	case "outage", "degraded":
		return from != to
	case "operational":
		return from == "outage" || from == "degraded"
	}
	return false
}

// statusMailLoop looks for news every 30 seconds and sends the outbox;
// a subscribe request kicks it to send a confirmation at once.
func (s *Server) statusMailLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := s.statusNewsOnce(ctx, now); err != nil && ctx.Err() == nil {
				s.log.Warn("status page mail: looking for changes failed", "err", err)
			}
			s.deliverStatusMail(ctx, time.Now())
		case <-s.statusKick:
			s.deliverStatusMail(ctx, time.Now())
		}
	}
}

func (s *Server) kickStatusMail() {
	select {
	case s.statusKick <- struct{}{}:
	default:
	}
}

// statusNewsOnce compares the public page with what subscribers last
// heard and queues one mail per subscriber when there is news. A change
// waits statusMailHold (one that undoes itself in that time is never
// mailed, and changes close together go in one mail), and two mails are
// at least statusMailGap apart. The first look, and every look while the
// page is internal, only records the page.
func (s *Server) statusNewsOnce(ctx context.Context, now time.Time) error {
	cfg, _ := s.statusConfig()
	if !cfg.Public {
		s.statusPending = time.Time{}
		if v, _ := s.store.Setting(statusMailSeenName, ""); v != "" {
			return s.store.SetSetting(statusMailSeenName, "")
		}
		return nil
	}
	view, err := s.statusView(ctx, now, false)
	if err != nil {
		return err
	}
	var seen statusSeen
	raw, _ := s.store.Setting(statusMailSeenName, "")
	first := raw == "" || json.Unmarshal([]byte(raw), &seen) != nil
	if first {
		seen = statusSeen{Components: map[string]string{}, Notices: map[int64]int{}}
	}
	changed := false
	var news []statusChange
	present := map[string]bool{}
	for _, c := range view.Components {
		present[c.Name] = true
		old, known := seen.Components[c.Name]
		switch {
		case !known || first || old != c.State && !mailWorthy(old, c.State):
			changed = changed || old != c.State
			seen.Components[c.Name] = c.State
		case old != c.State:
			news = append(news, statusChange{Component: c.Name, Title: c.Title, From: old, To: c.State})
		}
	}
	for name := range seen.Components {
		if !present[name] {
			delete(seen.Components, name)
			changed = true
		}
	}
	shown := map[int64]bool{}
	for i := range view.Notices {
		n := &view.Notices[i]
		shown[n.ID] = true
		old, known := seen.Notices[n.ID]
		switch {
		case first:
			seen.Notices[n.ID] = len(n.Updates)
			changed = true
		case !known || len(n.Updates) > old:
			news = append(news, statusChange{Title: n.Title, Notice: n})
		}
	}
	for id := range seen.Notices {
		if !shown[id] {
			delete(seen.Notices, id)
			changed = true
		}
	}
	save := func() error {
		b, _ := json.Marshal(seen)
		return s.store.SetSetting(statusMailSeenName, string(b))
	}
	if len(news) == 0 {
		s.statusPending = time.Time{}
	} else if s.statusPending.IsZero() {
		s.statusPending = now
	}
	if len(news) == 0 || now.Sub(s.statusPending) < statusMailHold || now.Sub(time.Unix(seen.LastSent, 0)) < statusMailGap {
		if changed || first {
			return save()
		}
		return nil
	}
	for _, c := range news {
		if c.Notice != nil {
			seen.Notices[c.Notice.ID] = len(c.Notice.Updates)
		} else {
			seen.Components[c.Component] = c.To
		}
	}
	seen.LastSent = now.Unix()
	s.statusPending = time.Time{}
	if err := save(); err != nil {
		return err
	}
	if _, ok := s.smtpSettings(); !ok {
		return nil
	}
	subs, err := s.store.StatusSubscribers()
	if err != nil || len(subs) == 0 {
		return err
	}
	var queue []outboxMail
	for _, sub := range subs {
		var mine []statusChange
		for _, c := range news {
			if statusChangeFor(sub, c) {
				mine = append(mine, c)
			}
		}
		if len(mine) == 0 {
			continue
		}
		unsub := s.statusLink(statusClaim{Purpose: "u", Email: sub.Email})
		subject, body := s.statusMailText(view, mine, unsub)
		queue = append(queue, outboxMail{Email: sub.Email, Subject: subject, Body: body, Unsubscribe: unsub})
	}
	if err := s.store.QueueStatusMail(queue, now); err != nil {
		return err
	}
	s.log.Info("status page update queued", "changes", len(news), "mails", len(queue))
	return nil
}

// statusChangeFor says whether a subscriber asked about a change: all of
// them without a choice of components, otherwise the components chosen
// and the notices about one of them or about none in particular.
func statusChangeFor(sub StatusSubscriber, c statusChange) bool {
	if len(sub.Components) == 0 {
		return true
	}
	if c.Notice == nil {
		return slices.Contains(sub.Components, c.Component)
	}
	if len(c.Notice.Components) == 0 {
		return true
	}
	for _, name := range c.Notice.Components {
		if slices.Contains(sub.Components, name) {
			return true
		}
	}
	return false
}

// How a mail says a component's new state, and its old one.
var (
	stateWords = map[string]string{"outage": "down", "degraded": "degraded", "operational": "back to normal", "maintenance": "in maintenance"}
	wasWords   = map[string]string{"outage": "down", "degraded": "degraded", "operational": "working", "maintenance": "in maintenance"}
)

var overallWords = map[string]string{"operational": "All systems operational", "maintenance": "Maintenance in progress",
	"degraded": "Some systems are degraded", "outage": "Some systems are down"}

func (s *Server) statusMailText(view StatusView, list []statusChange, unsub string) (string, string) {
	var b strings.Builder
	var lines []string
	for _, c := range list {
		if c.Notice == nil {
			line := c.Title + " is " + stateWords[c.To]
			lines = append(lines, line)
			fmt.Fprintf(&b, "%s (was %s)\n", line, wasWords[c.From])
		}
	}
	for _, c := range list {
		if n := c.Notice; n != nil {
			last := n.Updates[len(n.Updates)-1]
			lines = append(lines, n.Title+": "+last.State)
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "%s: %s\n%s\n(%s)\n", n.Title, last.State, last.Message, last.Time.UTC().Format("2 Jan 2006 15:04 UTC"))
		}
	}
	subject := view.Title + ": " + lines[0]
	if len(lines) > 1 {
		subject = fmt.Sprintf("%s: %s and %d more", view.Title, lines[0], len(lines)-1)
	}
	base := strings.TrimRight(s.cfg.ExternalURL, "/")
	fmt.Fprintf(&b, "\nNow: %s.\nThe status page: %s/status\n\n-- \nYou get this because you subscribed to updates from %s.\nStop these mails: %s\n",
		overallWords[view.Overall], base, view.Title, unsub)
	return oneLine(subject), b.String()
}

// deliverStatusMail sends what is due in the outbox; a failed mail is
// tried again later, up to statusMailTries times.
func (s *Server) deliverStatusMail(ctx context.Context, now time.Time) {
	if _, ok := s.smtpSettings(); !ok {
		return
	}
	due, err := s.store.DueStatusMail(now, 50)
	if err != nil {
		s.log.Warn("status page mail: reading the outbox failed", "err", err)
		return
	}
	for _, m := range due {
		if ctx.Err() != nil {
			return
		}
		msg := mail.Message{To: []string{m.Email}, Subject: m.Subject, Body: m.Body}
		if m.Unsubscribe != "" {
			msg.Headers = map[string]string{"List-Unsubscribe": "<" + m.Unsubscribe + ">", "List-Unsubscribe-Post": "List-Unsubscribe=One-Click"}
		}
		sctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := s.SendMail(sctx, msg)
		cancel()
		if err == nil {
			if err := s.store.StatusMailDone(m.ID); err != nil {
				s.log.Warn("status page mail: sent but not taken off the outbox", "err", err)
			}
			continue
		}
		tries := m.Tries + 1
		if tries >= statusMailTries {
			s.log.Warn("status page mail given up", "to", maskEmail(m.Email), "tries", tries, "err", err)
			s.store.StatusMailDone(m.ID)
			continue
		}
		s.log.Info("status page mail failed, trying again later", "to", maskEmail(m.Email), "tries", tries, "err", err)
		if err := s.store.StatusMailFailed(m.ID, tries, now.Add(statusMailBackoff[tries-1]), err.Error()); err != nil {
			s.log.Warn("status page mail: recording a failure failed", "err", err)
		}
	}
}
