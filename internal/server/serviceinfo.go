package server

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Service owner fields: who owns a service, its runbook and the chat where
// its people are. Shown on the service's page, and added to every alert
// whose `service` label names it (annotations service_owner, runbook_url,
// chat_channel), so the message says who to call and what to read first.

var serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)

// ServiceInfo is one service's owner fields.
type ServiceInfo struct {
	Owner   string `json:"owner,omitempty"`
	Runbook string `json:"runbook,omitempty"` // an http(s) URL
	Channel string `json:"channel,omitempty"` // a chat channel, as people write it
	// ApdexMs is the service's Apdex threshold T in milliseconds; 0 means
	// the default (apdexDefaultMs). See apdex.go.
	ApdexMs int       `json:"apdex_ms,omitempty"`
	Author  string    `json:"author,omitempty"`
	Updated time.Time `json:"updated"`
}

func initServiceInfo(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS service_info (name TEXT PRIMARY KEY, owner TEXT NOT NULL, runbook TEXT NOT NULL,
		channel TEXT NOT NULL, author TEXT NOT NULL, updated INTEGER NOT NULL)`)
	if err == nil {
		if _, aerr := db.Exec(`ALTER TABLE service_info ADD COLUMN apdex_ms INTEGER NOT NULL DEFAULT 0`); aerr != nil && !strings.Contains(aerr.Error(), "duplicate column") {
			err = aerr
		}
	}
	return err
}

func (s *Store) ServiceInfos() (map[string]ServiceInfo, error) {
	rows, err := s.db.Query(`SELECT name, owner, runbook, channel, apdex_ms, author, updated FROM service_info`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ServiceInfo{}
	for rows.Next() {
		var name string
		var i ServiceInfo
		var u int64
		if err := rows.Scan(&name, &i.Owner, &i.Runbook, &i.Channel, &i.ApdexMs, &i.Author, &u); err != nil {
			return nil, err
		}
		i.Updated = time.Unix(u, 0)
		out[name] = i
	}
	return out, rows.Err()
}

func (s *Store) PutServiceInfo(name string, i ServiceInfo) error {
	if i.Owner == "" && i.Runbook == "" && i.Channel == "" && i.ApdexMs == 0 {
		_, err := s.db.Exec(`DELETE FROM service_info WHERE name = ?`, name)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO service_info (name, owner, runbook, channel, apdex_ms, author, updated) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET owner = excluded.owner, runbook = excluded.runbook, channel = excluded.channel,
		apdex_ms = excluded.apdex_ms, author = excluded.author, updated = excluded.updated`, name, i.Owner, i.Runbook, i.Channel, i.ApdexMs, i.Author, i.Updated.Unix())
	return err
}

// loadServiceInfo refreshes the copy the alert path reads.
func (s *Server) loadServiceInfo() {
	m, err := s.store.ServiceInfos()
	if err != nil {
		s.log.Warn("reading service owners failed", "err", err)
		return
	}
	s.serviceInfo.Store(&m)
}

// serviceAnnotations are the owner fields of the alert's service, if any.
func (s *Server) serviceAnnotations(labels map[string]string) map[string]string {
	m := s.serviceInfo.Load()
	if m == nil || labels["service"] == "" {
		return nil
	}
	i, ok := (*m)[labels["service"]]
	if !ok {
		return nil
	}
	out := map[string]string{}
	for k, v := range map[string]string{"service_owner": i.Owner, "runbook_url": i.Runbook, "chat_channel": i.Channel} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

// alertAnnotations is what the server adds to every alert it sends.
func (s *Server) alertAnnotations(labels map[string]string) map[string]string {
	out := s.serviceAnnotations(labels)
	for _, more := range []map[string]string{s.ackAnnotations(labels), s.oncallAnnotations(labels), s.investigationAnnotations(labels)} {
		for k, v := range more {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

func (s *Server) serviceInfoRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/service-info", s.viewer(func(w http.ResponseWriter, r *http.Request) {
		m, err := s.store.ServiceInfos()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, m)
	}))
	mux.HandleFunc("PUT /api/v1/service-info/{name}", s.admin(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !serviceNameRe.MatchString(name) {
			http.Error(w, "not a service name", http.StatusBadRequest)
			return
		}
		var in ServiceInfo
		if !readJSON(w, r, &in) {
			return
		}
		in.Owner, in.Runbook, in.Channel = strings.TrimSpace(in.Owner), strings.TrimSpace(in.Runbook), strings.TrimSpace(in.Channel)
		if len(in.Owner) > 100 || len(in.Channel) > 100 || len(in.Runbook) > 500 {
			http.Error(w, "owner and channel up to 100 characters, runbook up to 500", http.StatusBadRequest)
			return
		}
		if in.Runbook != "" {
			if u, err := url.Parse(in.Runbook); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				http.Error(w, "the runbook is a link (https://…)", http.StatusBadRequest)
				return
			}
		}
		if in.ApdexMs < 0 || in.ApdexMs > apdexMaxMs {
			http.Error(w, fmt.Sprintf("apdex_ms is 1 to %d (0 for the default, %d)", apdexMaxMs, apdexDefaultMs), http.StatusBadRequest)
			return
		}
		in.Author, in.Updated = author(r), time.Now()
		if err := s.store.PutServiceInfo(name, in); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.loadServiceInfo()
		writeJSON(w, in)
	}))
}
