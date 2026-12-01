package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/mail"
	"github.com/ijcodelabs/vigil/internal/oncall"
)

// Paging (step 2 of on-call): each user says how to reach them (email,
// Telegram), and a schedule with `page` set sends the person on call a
// message when an alert it covers starts firing, once per alert. Alerts
// that start together go out as one message. Every page is recorded, with
// how each way of sending went. Email goes through the Email settings,
// Telegram through a bot whose token is in the secret store
// (telegram_bot_token). Escalation (step 3) reads the same records.

const defaultTelegramAPI = "https://api.telegram.org"

var telegramChatRe = regexp.MustCompile(`^-?[0-9]{1,20}$`)

// Contacts are the ways to reach one user.
type Contacts struct {
	Email    string `json:"email,omitempty"`
	Telegram string `json:"telegram,omitempty"` // a chat id
}

func (c *Contacts) check() error {
	c.Email, c.Telegram = strings.TrimSpace(c.Email), strings.TrimSpace(c.Telegram)
	if c.Email != "" {
		a, err := mail.Address(c.Email)
		if err != nil {
			return err
		}
		c.Email = a
	}
	if c.Telegram != "" && !telegramChatRe.MatchString(c.Telegram) {
		return errors.New("telegram is a chat id: the number the bot's getUpdates shows for your chat")
	}
	return nil
}

func (c Contacts) kinds() []string {
	var k []string
	if c.Email != "" {
		k = append(k, "email")
	}
	if c.Telegram != "" {
		k = append(k, "telegram")
	}
	return k
}

// Page is one alert's page as recorded.
type Page struct {
	ID       int64     `json:"id"`
	Schedule string    `json:"schedule"`
	User     string    `json:"user"` // "" when nobody was on call
	Alert    string    `json:"alert"`
	Severity string    `json:"severity"`
	Summary  string    `json:"summary,omitempty"`
	Sent     time.Time `json:"sent"`
	Result   string    `json:"result"` // per way of sending: "email ok; telegram: refused"
	OK       bool      `json:"ok"`     // at least one way worked
}

func initPaging(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS user_contacts (user TEXT PRIMARY KEY, doc TEXT NOT NULL);
	CREATE TABLE IF NOT EXISTS oncall_pages (id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL UNIQUE,
		schedule TEXT NOT NULL, user TEXT NOT NULL, alert TEXT NOT NULL, severity TEXT NOT NULL DEFAULT '',
		summary TEXT NOT NULL DEFAULT '', sent INTEGER NOT NULL, result TEXT NOT NULL DEFAULT '', ok INTEGER NOT NULL DEFAULT 0);
	CREATE INDEX IF NOT EXISTS oncall_pages_sent ON oncall_pages (sent)`)
	return err
}

func (s *Store) UserContacts(user string) (Contacts, error) {
	var doc string
	err := s.db.QueryRow(`SELECT doc FROM user_contacts WHERE user = ?`, user).Scan(&doc)
	var c Contacts
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(doc), &c)
	}
	return c, err
}

func (s *Store) AllUserContacts() (map[string]Contacts, error) {
	rows, err := s.db.Query(`SELECT user, doc FROM user_contacts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Contacts{}
	for rows.Next() {
		var u, doc string
		if err := rows.Scan(&u, &doc); err != nil {
			return nil, err
		}
		var c Contacts
		if json.Unmarshal([]byte(doc), &c) == nil {
			out[u] = c
		}
	}
	return out, rows.Err()
}

func (s *Store) PutUserContacts(user string, c Contacts) error {
	if c.Email == "" && c.Telegram == "" {
		_, err := s.db.Exec(`DELETE FROM user_contacts WHERE user = ?`, user)
		return err
	}
	doc, _ := json.Marshal(c)
	_, err := s.db.Exec(`INSERT INTO user_contacts (user, doc) VALUES (?, ?) ON CONFLICT(user) DO UPDATE SET doc = excluded.doc`, user, string(doc))
	return err
}

func (s *Store) PageSent(key string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM oncall_pages WHERE key = ?`, key).Scan(&n)
	return n > 0, err
}

func (s *Store) RecordPage(key string, p Page) error {
	ok := 0
	if p.OK {
		ok = 1
	}
	s.db.Exec(`DELETE FROM oncall_pages WHERE sent < ?`, time.Now().AddDate(0, 0, -90).Unix())
	_, err := s.db.Exec(`INSERT OR IGNORE INTO oncall_pages (key, schedule, user, alert, severity, summary, sent, result, ok)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, key, p.Schedule, p.User, p.Alert, p.Severity, p.Summary, p.Sent.Unix(), p.Result, ok)
	return err
}

func (s *Store) Pages(limit int) ([]Page, error) {
	rows, err := s.db.Query(`SELECT id, schedule, user, alert, severity, summary, sent, result, ok FROM oncall_pages ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Page{}
	for rows.Next() {
		var p Page
		var sent int64
		var ok int
		if err := rows.Scan(&p.ID, &p.Schedule, &p.User, &p.Alert, &p.Severity, &p.Summary, &sent, &p.Result, &ok); err != nil {
			return nil, err
		}
		p.Sent, p.OK = time.Unix(sent, 0).UTC(), ok == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// pageKey names one firing of one alert under one schedule.
func pageKey(schedule string, a alerting.ActiveAlert) string {
	keys := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(schedule)
	for _, k := range keys {
		b.WriteString("|" + k + "=" + a.Labels[k])
	}
	fmt.Fprintf(&b, "|%d", a.StartsAt.Unix())
	return b.String()
}

// pagingLoop looks for alerts to page about every 30 seconds.
func (s *Server) pagingLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if err := s.pageOnce(ctx, time.Now()); err != nil && ctx.Err() == nil {
			s.log.Warn("paging failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type pending struct {
	key   string
	sched oncall.Schedule
	alert alerting.ActiveAlert
}

// pageOnce pages the person on call for every alert that started firing
// since paging was switched on and has not been paged yet.
func (s *Server) pageOnce(ctx context.Context, now time.Time) error {
	st := s.oncall.Load()
	if st == nil || s.am == nil {
		return nil
	}
	paging := false
	for _, sc := range st.schedules {
		paging = paging || sc.Page != ""
	}
	if !paging {
		return nil
	}
	alerts, _, err := s.am.Active(ctx)
	if err != nil {
		return err
	}
	// One look at a time: the loop and an Escalate click must not both
	// send the same page.
	s.pageMu.Lock()
	defer s.pageMu.Unlock()
	// Alerts posted to the Alertmanager API (not from a rule) were never
	// annotated by the server: add the acknowledge link and the on-call
	// name for the page.
	for i := range alerts {
		for k, v := range s.alertAnnotations(alerts[i].Labels) {
			if alerts[i].Annotations[k] == "" {
				if alerts[i].Annotations == nil {
					alerts[i].Annotations = map[string]string{}
				}
				alerts[i].Annotations[k] = v
			}
		}
	}
	defer s.escalateOnce(ctx, st, alerts, now)
	byUser := map[string][]pending{}
	var order []string
	for _, a := range alerts {
		if a.Silenced || !a.StartsAt.Before(now.Add(time.Minute)) {
			continue
		}
		for i, sc := range st.schedules {
			if !sc.Pages(a.Labels["severity"]) || (len(sc.Matchers) > 0 && !alerting.Matches(st.matchers[i], a.Labels)) {
				continue
			}
			if sc.PageSince != nil && a.StartsAt.Before(*sc.PageSince) {
				continue
			}
			key := pageKey(sc.Name, a)
			if sent, err := s.store.PageSent(key); err != nil || sent {
				continue
			}
			who := sc.Now(st.overrides[sc.Name], now).User
			if _, ok := byUser[who]; !ok {
				order = append(order, who)
			}
			byUser[who] = append(byUser[who], pending{key, sc, a})
		}
	}
	for _, who := range order {
		list := byUser[who]
		result, ok := "nobody on call", false
		if who != "" {
			result, ok = s.sendPage(ctx, who, list)
		}
		// Nothing got through: try again at the next look, for ten minutes
		// after the alert started (a relay or Telegram that hiccups).
		if !ok && who != "" && now.Sub(list[0].alert.StartsAt) < 10*time.Minute {
			s.log.Warn("page not delivered, trying again", "user", who, "result", result)
			continue
		}
		for _, p := range list {
			s.store.RecordPage(p.key, Page{Schedule: p.sched.Name, User: who, Alert: p.alert.Labels["alertname"],
				Severity: p.alert.Labels["severity"], Summary: p.alert.Annotations["summary"], Sent: now, Result: result, OK: ok})
		}
		s.log.Info("paged", "user", who, "alerts", len(list), "result", result)
	}
	return nil
}

// pageText is the message: one block per alert, with its acknowledge link.
func pageText(list []pending) (subject, body string) {
	line := func(a alerting.ActiveAlert) string {
		l := strings.ToUpper(a.Labels["severity"]) + " " + a.Labels["alertname"]
		if a.Labels["agent"] != "" {
			l += " on " + a.Labels["agent"]
		}
		return strings.TrimSpace(l)
	}
	subject = "[vigil] " + line(list[0].alert)
	if len(list) > 1 {
		subject += fmt.Sprintf(" (+%d more)", len(list)-1)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are on call (%s).\n", list[0].sched.Title)
	for i, p := range list {
		if i == 10 {
			fmt.Fprintf(&b, "\n... and %d more.\n", len(list)-10)
			break
		}
		b.WriteString("\n" + line(p.alert) + "\n")
		if sum := p.alert.Annotations["summary"]; sum != "" {
			b.WriteString(sum + "\n")
		}
		if ack := p.alert.Annotations["ack_url"]; ack != "" {
			b.WriteString("I'm on it: " + ack + "\n")
		}
	}
	return subject, b.String()
}

// sendPage sends one message to every way of reaching a user.
func (s *Server) sendPage(ctx context.Context, user string, list []pending) (string, bool) {
	c, err := s.store.UserContacts(user)
	if err != nil {
		return "contacts unreadable: " + err.Error(), false
	}
	subject, body := pageText(list)
	return s.deliver(ctx, c, subject, body)
}

func (s *Server) deliver(ctx context.Context, c Contacts, subject, body string) (string, bool) {
	if c.Email == "" && c.Telegram == "" {
		return "no contact method", false
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var parts []string
	ok := false
	if c.Email != "" {
		if err := s.SendMail(ctx, mail.Message{To: []string{c.Email}, Subject: subject, Body: body}); err != nil {
			parts = append(parts, "email: "+err.Error())
		} else {
			parts, ok = append(parts, "email ok"), true
		}
	}
	if c.Telegram != "" {
		if err := s.sendTelegram(ctx, c.Telegram, subject+"\n\n"+body); err != nil {
			parts = append(parts, "telegram: "+err.Error())
		} else {
			parts, ok = append(parts, "telegram ok"), true
		}
	}
	return strings.Join(parts, "; "), ok
}

// sendTelegram sends a plain message through the bot whose token is in
// the secret store. Errors never carry the URL: it holds the token.
func (s *Server) sendTelegram(ctx context.Context, chat, text string) error {
	token, err := s.secret(ctx, "telegram_bot_token")
	if err != nil {
		return err
	}
	api := s.telegramAPI
	if api == "" {
		api = strings.TrimRight(s.cfg.TelegramAPI, "/")
	}
	if api == "" {
		api = defaultTelegramAPI
	}
	if len(text) > 4000 {
		text = text[:4000] + "…"
	}
	form := url.Values{"chat_id": {chat}, "text": {text}, "disable_web_page_preview": {"true"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/bot"+token+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("the bot token cannot be used in a URL")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram did not answer: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	if !out.OK {
		if out.Description == "" {
			out.Description = resp.Status
		}
		return errors.New(out.Description)
	}
	return nil
}

func (s *Server) pagingRoutes(mux *http.ServeMux) {
	// Everyone sees and sets their own ways of being reached; admins anyone's.
	mux.HandleFunc("GET /api/v1/oncall/contacts", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		p := caller(r)
		if p.Role == RoleAdmin {
			all, err := s.store.AllUserContacts()
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, all)
			return
		}
		c, err := s.store.UserContacts(p.User)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]Contacts{p.User: c})
	}))
	mux.HandleFunc("PUT /api/v1/oncall/contacts/{user}", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		user, p := r.PathValue("user"), caller(r)
		if user != p.User && p.Role != RoleAdmin {
			http.Error(w, "you can set only your own contact methods", http.StatusForbidden)
			return
		}
		if !s.knownUser(user) {
			http.Error(w, user+" is not a user of this server", http.StatusNotFound)
			return
		}
		var c Contacts
		if !readJSON(w, r, &c) {
			return
		}
		if err := c.check(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.store.PutUserContacts(user, c); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.log.Info("contact methods saved", "user", user, "kinds", strings.Join(c.kinds(), ","), "by", p.User)
		writeJSON(w, c)
	}))
	// A test page to yourself, through every way you have set.
	mux.HandleFunc("POST /api/v1/oncall/contacts/test", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		p := caller(r)
		c, err := s.store.UserContacts(p.User)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		result, ok := s.deliver(r.Context(), c, "[vigil] Test page",
			"This is a test page from vigil, sent by "+p.User+" from Alerts > On-call.\n\nWhen an alert pages you, it comes like this.\n")
		s.log.Info("test page", "user", p.User, "result", result)
		writeJSON(w, map[string]any{"ok": ok, "result": result})
	}))
	mux.HandleFunc("GET /api/v1/oncall/pages", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.store.Pages(100)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, list)
	}))
}
