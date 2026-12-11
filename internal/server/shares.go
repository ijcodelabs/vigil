package server

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Share links: a read-only view of one dashboard for someone without an
// account, at /share/<token>. The token is shown once and kept only as its
// SHA-256. The page is drawn here, without script: the visitor's browser
// never asks vigil's API anything, so it can neither run a query of its own
// nor see another dashboard. The server runs that dashboard's stored panel
// queries with the variable values fixed in the link, over the link's range;
// maps are left out, as for viewers. A link ends at its expiry (at most 90
// days) or when an admin removes it; after that, and for any token that is
// not one, the answer is the same 404.

const (
	sharePrefix     = "vsh_"
	shareRate       = 30               // page views per token and minute
	shareCacheFor   = 30 * time.Second // a page is drawn at most this often per token
	maxShares       = 500
	shareKeepExpiry = 30 * 24 * time.Hour // an expired link stays listed this long
)

var shareExpiries = map[int]bool{1: true, 7: true, 30: true, 90: true}

// DashboardShare is one link. The token itself is never stored.
type DashboardShare struct {
	ID        int64  `json:"id"`
	Dashboard string `json:"dashboard"`
	Title     string `json:"title,omitempty"` // the dashboard's, when listed
	Note      string `json:"note,omitempty"`  // who it is for
	// The range: the last N seconds up to each view, or From-To fixed.
	Last      int64             `json:"last,omitempty"`
	From      *time.Time        `json:"from,omitempty"`
	To        *time.Time        `json:"to,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`

	CreatedBy string     `json:"created_by"`
	Created   time.Time  `json:"created"`
	Expires   time.Time  `json:"expires"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
	Uses      int64      `json:"uses"`
	Expired   bool       `json:"expired,omitempty"`
}

type shareDoc struct {
	Note      string            `json:"note,omitempty"`
	Last      int64             `json:"last,omitempty"`
	From      *time.Time        `json:"from,omitempty"`
	To        *time.Time        `json:"to,omitempty"`
	Variables map[string]string `json:"variables,omitempty"`
}

func initShares(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS dashboard_shares (id INTEGER PRIMARY KEY AUTOINCREMENT,
		token_hash TEXT NOT NULL UNIQUE, dashboard TEXT NOT NULL, doc TEXT NOT NULL, created_by TEXT NOT NULL,
		created INTEGER NOT NULL, expires INTEGER NOT NULL, last_used INTEGER NOT NULL DEFAULT 0, uses INTEGER NOT NULL DEFAULT 0)`)
	return err
}

const shareCols = `id, dashboard, doc, created_by, created, expires, last_used, uses`

func scanShare(sc interface{ Scan(...any) error }, now time.Time) (DashboardShare, error) {
	var sh DashboardShare
	var doc string
	var created, expires, used int64
	if err := sc.Scan(&sh.ID, &sh.Dashboard, &doc, &sh.CreatedBy, &created, &expires, &used, &sh.Uses); err != nil {
		return sh, err
	}
	var d shareDoc
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		return sh, err
	}
	sh.Note, sh.Last, sh.From, sh.To, sh.Variables = d.Note, d.Last, d.From, d.To, d.Variables
	sh.Created, sh.Expires = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	if used > 0 {
		t := time.Unix(used, 0).UTC()
		sh.LastUsed = &t
	}
	sh.Expired = !now.Before(sh.Expires)
	return sh, nil
}

func (s *Store) Shares(now time.Time) ([]DashboardShare, error) {
	rows, err := s.db.Query(`SELECT ` + shareCols + ` FROM dashboard_shares ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DashboardShare{}
	for rows.Next() {
		sh, err := scanShare(rows, now)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// ShareByToken finds a link that has not expired by its token's hash.
func (s *Store) ShareByToken(hash string, now time.Time) (*DashboardShare, error) {
	sh, err := scanShare(s.db.QueryRow(`SELECT `+shareCols+` FROM dashboard_shares WHERE token_hash = ? AND expires > ?`, hash, now.Unix()), now)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sh, nil
}

func (s *Store) AddShare(sh DashboardShare, hash string) (int64, error) {
	doc, _ := json.Marshal(shareDoc{Note: sh.Note, Last: sh.Last, From: sh.From, To: sh.To, Variables: sh.Variables})
	// Links that ended long ago go when a new one is made.
	if _, err := s.db.Exec(`DELETE FROM dashboard_shares WHERE expires < ?`, sh.Created.Add(-shareKeepExpiry).Unix()); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO dashboard_shares (token_hash, dashboard, doc, created_by, created, expires) VALUES (?, ?, ?, ?, ?, ?)`,
		hash, sh.Dashboard, string(doc), sh.CreatedBy, sh.Created.Unix(), sh.Expires.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteShare(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM dashboard_shares WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) shareUsed(id int64, at time.Time, views int64) error {
	_, err := s.db.Exec(`UPDATE dashboard_shares SET last_used = ?, uses = uses + ? WHERE id = ?`, at.Unix(), views, id)
	return err
}

// shareState limits views per link and keeps each link's page for a
// moment, so a link passed around (or a page left open) does not turn
// into load on the stores.
type shareState struct {
	mu    sync.Mutex
	hits  map[int64]*shareHits
	pages map[int64]sharePage
}

type shareHits struct {
	start time.Time
	n     int
}

type sharePage struct {
	at   time.Time
	body []byte
}

func (st *shareState) allow(id int64, now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.hits == nil {
		st.hits = map[int64]*shareHits{}
	}
	h := st.hits[id]
	if h == nil || now.Sub(h.start) >= time.Minute {
		// Forget windows that are over, so the map does not grow.
		for k, v := range st.hits {
			if now.Sub(v.start) >= time.Minute {
				delete(st.hits, k)
			}
		}
		h = &shareHits{start: now}
		st.hits[id] = h
	}
	h.n++
	return h.n <= shareRate
}

func (st *shareState) cached(id int64, now time.Time) []byte {
	st.mu.Lock()
	defer st.mu.Unlock()
	if p, ok := st.pages[id]; ok && now.Sub(p.at) < shareCacheFor {
		return p.body
	}
	return nil
}

func (st *shareState) keep(id int64, now time.Time, body []byte) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.pages == nil {
		st.pages = map[int64]sharePage{}
	}
	for k, p := range st.pages {
		if now.Sub(p.at) >= shareCacheFor {
			delete(st.pages, k)
		}
	}
	st.pages[id] = sharePage{at: now, body: body}
}

func (st *shareState) forget(id int64) {
	st.mu.Lock()
	delete(st.pages, id)
	st.mu.Unlock()
}

func newShareToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return sharePrefix + base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) shareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/shares", s.admin(func(w http.ResponseWriter, r *http.Request) {
		list, err := s.store.Shares(time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		titles := map[string]string{}
		if rows, err := s.store.Dashboards(); err == nil {
			for _, d := range rows {
				titles[d.ID] = d.Title
			}
		}
		out := []DashboardShare{}
		dash := r.URL.Query().Get("dashboard")
		for _, sh := range list {
			if dash == "" || sh.Dashboard == dash {
				sh.Title = titles[sh.Dashboard]
				out = append(out, sh)
			}
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("POST /api/v1/shares", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Dashboard   string            `json:"dashboard"`
			Note        string            `json:"note"`
			Last        int64             `json:"last"`
			From        *time.Time        `json:"from"`
			To          *time.Time        `json:"to"`
			Variables   map[string]string `json:"variables"`
			ExpiresDays int               `json:"expires_days"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		now := time.Now()
		sh, err := s.checkShare(in.Dashboard, in.Note, in.Last, in.From, in.To, in.Variables, in.ExpiresDays, now)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if list, err := s.store.Shares(now); err == nil && len(list) >= maxShares {
			http.Error(w, fmt.Sprintf("at most %d links; remove some first", maxShares), http.StatusConflict)
			return
		}
		sh.CreatedBy = caller(r).User
		token := newShareToken()
		if sh.ID, err = s.store.AddShare(sh, hashToken(token)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.log.Info("dashboard share link made", "id", sh.ID, "dashboard", sh.Dashboard, "expires", sh.Expires, "by", sh.CreatedBy)
		path := "/share/" + token
		out := map[string]any{"id": sh.ID, "token": token, "path": path}
		if ext := s.externalURL(); ext != "" {
			out["url"] = ext + path
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("DELETE /api/v1/shares/{id}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		ok, err := s.store.DeleteShare(id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no such link", http.StatusNotFound)
			return
		}
		s.shares.forget(id)
		s.log.Info("dashboard share link removed", "id", id, "by", caller(r).User)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /share/{token}", s.handleShare)
}

// checkShare makes a link from what an admin asked for.
func (s *Server) checkShare(dashboard, note string, last int64, from, to *time.Time, vars map[string]string, days int, now time.Time) (DashboardShare, error) {
	sh := DashboardShare{Dashboard: dashboard, Note: strings.TrimSpace(note), Created: now.UTC()}
	if len(sh.Note) > 200 || strings.ContainsAny(sh.Note, "\r\n") {
		return sh, errors.New("the note is one line of up to 200 characters")
	}
	d, err := s.dashboardByID(dashboard)
	if err != nil {
		return sh, err
	}
	if err := checkVariables(d, vars); err != nil {
		return sh, err
	}
	for k, v := range vars {
		if v == "" {
			delete(vars, k)
		}
	}
	sh.Variables = vars
	switch {
	case from != nil || to != nil:
		if from == nil || to == nil || !from.Before(*to) {
			return sh, errors.New("a fixed range needs from before to")
		}
		if to.Sub(*from) > 90*24*time.Hour {
			return sh, errors.New("a fixed range is at most 90 days")
		}
		f, t := from.UTC().Truncate(time.Second), to.UTC().Truncate(time.Second)
		sh.From, sh.To = &f, &t
	case last == 0:
		sh.Last = 86400
	case !reportRanges[last]:
		return sh, errors.New("last is the range in seconds: 1, 3, 6, 12, 24 or 48 hours, 7 or 30 days")
	default:
		sh.Last = last
	}
	if days == 0 {
		days = 7
	}
	if !shareExpiries[days] {
		return sh, errors.New("expires_days is 1, 7, 30 or 90")
	}
	sh.Expires = sh.Created.Add(time.Duration(days) * 24 * time.Hour)
	return sh, nil
}

func shareGone(w http.ResponseWriter) {
	pageHeaders(w)
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="robots" content="noindex"><title>Not found</title></head>` +
		`<body style="font:15px/1.5 sans-serif;margin:40px">This link does not work: it may have expired or been withdrawn.</body></html>`))
}

// handleShare draws the shared dashboard. No session or token is looked
// at: the link is the only credential, and it opens this one page.
func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if !strings.HasPrefix(token, sharePrefix) || len(token) != len(sharePrefix)+43 {
		shareGone(w)
		return
	}
	now := time.Now()
	sh, err := s.store.ShareByToken(hashToken(token), now)
	if err != nil {
		http.Error(w, "not available right now", http.StatusInternalServerError)
		return
	}
	if sh == nil {
		shareGone(w)
		return
	}
	if !s.shares.allow(sh.ID, now) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many views of this link; try again in a minute", http.StatusTooManyRequests)
		return
	}
	body := s.shares.cached(sh.ID, now)
	if body == nil {
		d, err := s.dashboardByID(sh.Dashboard)
		if err != nil {
			shareGone(w) // the dashboard was deleted
			return
		}
		from, to := now.Add(-time.Duration(sh.Last)*time.Second), now
		if sh.From != nil {
			from, to = *sh.From, *sh.To
		}
		v := reportView{Web: true, Title: d.Title, Subtitle: rangeText(from, to, time.UTC) + variablesText(d, sh.Variables),
			Panels: panelViews(s.runPanels(r.Context(), d, sh.Variables, from, to), time.UTC, true),
			Footer: []string{"A read-only view shared from vigil. The link works until " + sh.Expires.Format("2 Jan 2006 15:04 UTC") + "."}}
		if sh.From == nil {
			v.Refresh = 60
			v.Footer = append(v.Footer, "The page shows the time up to now and loads again every minute.")
		}
		var buf bytes.Buffer
		if err := reportTmpl.Execute(&buf, v); err != nil {
			http.Error(w, "the page could not be drawn", http.StatusInternalServerError)
			return
		}
		body = buf.Bytes()
		s.shares.keep(sh.ID, now, body)
	}
	if err := s.store.shareUsed(sh.ID, now, 1); err != nil {
		s.log.Warn("share link use not recorded", "err", err)
	}
	pageHeaders(w)
	w.Write(body)
}
