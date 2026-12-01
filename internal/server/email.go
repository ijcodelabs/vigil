package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ijcodelabs/vigil/internal/mail"
	"github.com/ijcodelabs/vigil/internal/secrets"
)

// Email from vigil itself (Settings > Email): which SMTP relay to use and
// who the mail is from. The settings are kept in the settings table; the
// relay's password is never kept there. It lives in the secret store (use
// smtp_password): the page either writes a typed password into the store
// or points at a secret that is already there. Alerts keep going through
// Alertmanager's own email receivers; this is for vigil's own mail (a test
// now, status page subscriptions and on-call pages later).

const settingSMTP = "smtp"

// defaultSMTPRef is where a password typed on the page is written.
var defaultSMTPRef = secrets.Ref{Path: "smtp", Field: "password"}

func (s *Server) emailRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/email", s.admin(s.handleEmail))
	mux.HandleFunc("PUT /api/v1/email", s.admin(s.handleEmailSave))
	mux.HandleFunc("POST /api/v1/email/remove", s.admin(s.handleEmailRemove))
	mux.HandleFunc("POST /api/v1/email/test", s.admin(s.handleEmailTest))
}

func (s *Server) smtpSettings() (mail.Settings, bool) {
	var set mail.Settings
	raw, err := s.store.Setting(settingSMTP, "")
	if err != nil || raw == "" || json.Unmarshal([]byte(raw), &set) != nil {
		return set, false
	}
	return set, true
}

// SendMail sends one message with the saved settings, reading the password
// from the store when one is chosen.
func (s *Server) SendMail(ctx context.Context, m mail.Message) error {
	set, ok := s.smtpSettings()
	if !ok {
		return errors.New("email is not set up (Settings > Email)")
	}
	password := ""
	s.vault.mu.Lock()
	_, chosen := s.vault.refs["smtp_password"]
	s.vault.mu.Unlock()
	if chosen {
		var err error
		if password, err = s.secret(ctx, "smtp_password"); err != nil {
			return errors.New("the SMTP password cannot be read: " + err.Error())
		}
	}
	return mail.Send(ctx, set, password, m)
}

func (s *Server) handleEmail(w http.ResponseWriter, r *http.Request) {
	set, ok := s.smtpSettings()
	s.vault.mu.Lock()
	store := s.vault.store
	ref, chosen := s.vault.refs["smtp_password"]
	s.vault.mu.Unlock()
	out := map[string]any{"settings": nil, "store": store != nil, "default_ref": defaultSMTPRef}
	if ok {
		out["settings"] = set
	}
	if store != nil {
		out["mount"] = store.Settings().Mount
	}
	if chosen {
		pw := map[string]any{"ref": ref}
		if store != nil {
			pw["status"] = store.Describe(r.Context(), ref)
		}
		out["password"] = pw
	}
	writeJSON(w, out)
}

type emailRequest struct {
	Settings mail.Settings `json:"settings"`
	// What to do about the relay's password: "keep" the one chosen,
	// "write" Value into the store at Ref, "choose" an existing secret at
	// Ref, or "none" (a relay that needs no login).
	PasswordAction string      `json:"password_action"`
	Value          string      `json:"value,omitempty"`
	Ref            secrets.Ref `json:"ref"`
	Password       string      `json:"password"` // the signed-in person's, to confirm
}

func (s *Server) handleEmailSave(w http.ResponseWriter, r *http.Request) {
	var in emailRequest
	if !readJSON(w, r, &in) {
		return
	}
	if err := in.Settings.Check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The password is asked for every save: whoever can change the relay's
	// address could otherwise have vigil log in to a relay of theirs with
	// the stored password.
	if !s.confirmPassword(w, r, in.Password) {
		return
	}
	s.vault.mu.Lock()
	store := s.vault.store
	s.vault.mu.Unlock()
	switch in.PasswordAction {
	case "", "keep":
	case "none":
		if err := s.forgetSecret("smtp_password"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	case "write", "choose":
		if store == nil {
			http.Error(w, "set up a secret store first (Settings > Secrets): the SMTP password is kept there", http.StatusConflict)
			return
		}
		if in.Ref.Path == "" && in.Ref.Field == "" {
			in.Ref = defaultSMTPRef
		}
		if err := in.Ref.Check(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.PasswordAction == "write" {
			if in.Value == "" || len(in.Value) > 1024 || strings.ContainsAny(in.Value, "\r\n\x00") {
				http.Error(w, "the SMTP password is empty, too long or has line breaks", http.StatusBadRequest)
				return
			}
			if err := store.Put(r.Context(), in.Ref, in.Value); err != nil {
				http.Error(w, "not saved: the store did not take the password: "+err.Error(), http.StatusBadGateway)
				return
			}
			s.log.Info("SMTP password written to the secret store", "path", in.Ref.Path, "field", in.Ref.Field, "by", caller(r).User)
		}
		if err := s.chooseSecret("smtp_password", in.Ref); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	default:
		http.Error(w, "password_action is keep, write, choose or none", http.StatusBadRequest)
		return
	}
	raw, _ := json.Marshal(in.Settings)
	if err := s.store.SetSetting(settingSMTP, string(raw)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("email settings saved", "host", in.Settings.Host, "port", in.Settings.Port, "security", in.Settings.Security, "by", caller(r).User)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEmailRemove(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password string }
	if !readJSON(w, r, &in) || !s.confirmPassword(w, r, in.Password) {
		return
	}
	err := s.store.SetSetting(settingSMTP, "")
	if err == nil {
		err = s.forgetSecret("smtp_password")
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("email settings removed (the password stays in the store)", "by", caller(r).User)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEmailTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To string `json:"to"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	to, err := mail.Address(in.To)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err = s.SendMail(ctx, mail.Message{
		To:      []string{to},
		Subject: "Test message from vigil",
		Body: "This is a test message from vigil, sent by " + caller(r).User + " from Settings > Email.\n\n" +
			"If you can read it, vigil can send email.\n",
	})
	if err != nil {
		s.log.Info("test email failed", "to", to, "err", err)
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	s.log.Info("test email sent", "to", to, "by", caller(r).User)
	writeJSON(w, map[string]any{"ok": true})
}
