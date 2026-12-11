package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/promwire"
	"github.com/ijcodelabs/vigil/internal/secrets"
)

// The contacts' secrets (bot tokens, webhook URLs, passwords) can live in
// the secret store instead of the alerting configuration: a field written
// as `bot_token_secret: alerts/telegram#bot_token` names the secret, and
// only that name is saved (settings, history). The server reads the value,
// keeps it in memory and puts it into a copy of the text it hands to the
// embedded Alertmanager; no file is written. Each minute the values are
// read again past the store client's cache, and the configuration is
// applied again only when one really changed. When the store cannot be
// read, the last value read is kept (SecretStoreDown says why); after a
// restart with the store down there is none, so the integrations that need
// one are left out until it can be read, and the other contacts work.

type contactSecrets struct {
	applyMu sync.Mutex // one change of the running configuration at a time

	mu      sync.Mutex
	values  map[secrets.Ref]string // the last value read of each; memory only
	errs    map[secrets.Ref]readErr
	leftOut []alerting.SecretField // integrations not in the running configuration, for want of a value
	named   int                    // secrets the running configuration names
}

type readErr struct {
	msg       string
	storeDown bool // the store did not answer, which SecretStoreDown reports
}

// errNoStore is a configuration naming secrets with no store to read them.
var errNoStore = errors.New("the configuration names secrets in the secret store, and none is set up (Settings > Secrets)")

func (s *Server) contactStore() *secrets.OpenBao {
	s.vault.mu.Lock()
	defer s.vault.mu.Unlock()
	return s.vault.store
}

// readContactSecrets reads the values of refs: all of them with fresh, else
// only those not read yet. It says whether a value changed or appeared.
func (s *Server) readContactSecrets(ctx context.Context, refs []secrets.Ref, fresh bool) bool {
	store := s.contactStore()
	changed := false
	for _, ref := range refs {
		s.cs.mu.Lock()
		_, have := s.cs.values[ref]
		s.cs.mu.Unlock()
		if have && !fresh {
			continue
		}
		var v string
		err := errNoStore
		if store != nil {
			v, err = store.Read(ctx, ref)
		}
		s.cs.mu.Lock()
		if s.cs.values == nil {
			s.cs.values, s.cs.errs = map[secrets.Ref]string{}, map[secrets.Ref]readErr{}
		}
		if err != nil {
			s.cs.errs[ref] = readErr{msg: err.Error(), storeDown: store == nil || !store.Health().Up}
		} else {
			delete(s.cs.errs, ref)
			if old, ok := s.cs.values[ref]; !ok || old != v {
				changed = true
			}
			s.cs.values[ref] = v
		}
		s.cs.mu.Unlock()
	}
	return changed
}

// resolveContacts gives the text with the named secrets' values put in, the
// fields left out for want of a value, and the values put in (to keep them
// out of error messages).
func (s *Server) resolveContacts(ctx context.Context, text string, fresh bool) (string, []alerting.SecretField, []string, error) {
	refs, err := alerting.SecretRefs(text)
	if err != nil || len(refs) == 0 {
		return text, nil, nil, err
	}
	s.readContactSecrets(ctx, refs, fresh)
	var used []string
	s.cs.mu.Lock()
	defer s.cs.mu.Unlock()
	out, missing, err := alerting.Resolve(text, func(r secrets.Ref) (string, bool) {
		v, ok := s.cs.values[r]
		if ok {
			used = append(used, v)
		}
		return v, ok
	})
	return out, missing, used, err
}

// unreadable says why the secrets of fields could not be read.
func (s *Server) unreadable(fields []alerting.SecretField) error {
	s.cs.mu.Lock()
	defer s.cs.mu.Unlock()
	var msgs []string
	seen := map[secrets.Ref]bool{}
	for _, f := range fields {
		if seen[*f.Ref] {
			continue
		}
		seen[*f.Ref] = true
		msg := "not read"
		if e, ok := s.cs.errs[*f.Ref]; ok {
			msg = e.msg
		}
		msgs = append(msgs, fmt.Sprintf("%s (line %d): %s", alerting.RefString(*f.Ref), f.Line, msg))
	}
	return errors.New("a secret the configuration names cannot be read: " + strings.Join(msgs, "; "))
}

// hideValues keeps the values of secrets out of an error, which may quote
// a URL it could not parse.
func hideValues(err error, values []string) error {
	if err == nil || len(values) == 0 {
		return err
	}
	msg := err.Error()
	for _, v := range values {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "<secret>")
		}
	}
	return errors.New(msg)
}

// applyAlerting runs a configuration. Strict (a save) refuses one whose
// secrets cannot all be read, reading them fresh; otherwise (start, the
// periodic reload) the integrations without a value are left out.
func (s *Server) applyAlerting(ctx context.Context, text string, strict bool) error {
	resolved, missing, used, err := s.resolveContacts(ctx, text, strict)
	if err != nil {
		return err
	}
	if strict && len(missing) > 0 {
		if s.contactStore() == nil {
			return errNoStore
		}
		return s.unreadable(missing)
	}
	if err := s.am.Apply(resolved); err != nil {
		return hideValues(err, used)
	}
	refs, _ := alerting.SecretRefs(text)
	s.cs.mu.Lock()
	s.cs.leftOut, s.cs.named = missing, len(refs)
	s.cs.mu.Unlock()
	if len(missing) > 0 {
		for _, f := range missing {
			s.log.Warn("a contact's integration is left out: its secret cannot be read yet", "receiver", f.Receiver,
				"integration", f.Integration, "field", f.Field, "secret", alerting.RefString(*f.Ref))
		}
	}
	return nil
}

// startContacts applies the saved configuration at start. One that names
// secrets is not allowed to keep the server from starting: if it does not
// build with the values read, it runs without the integrations that need
// them, and the periodic reload puts them back.
func (s *Server) startContacts(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := s.applyAlerting(ctx, text, false)
	refs, _ := alerting.SecretRefs(text)
	if err == nil || len(refs) == 0 {
		return err
	}
	s.log.Error("the alerting configuration does not build with the secrets read; running it without the integrations that need them", "err", err)
	resolved, missing, err := alerting.Resolve(text, func(secrets.Ref) (string, bool) { return "", false })
	if err == nil {
		err = s.am.Apply(resolved)
	}
	if err != nil {
		return err
	}
	s.cs.mu.Lock()
	s.cs.leftOut, s.cs.named = missing, len(refs)
	s.cs.values = nil // read again, and applied, at the next reload
	s.cs.mu.Unlock()
	return nil
}

// refreshContacts is the periodic reload: the named secrets are read fresh,
// and the configuration is applied again when a value changed or one that
// was missing appeared. A configuration that does not build with the new
// values is not applied; the running one stays.
func (s *Server) refreshContacts(ctx context.Context) {
	s.cs.applyMu.Lock()
	defer s.cs.applyMu.Unlock()
	text, err := s.store.Setting(settingAlerting, alerting.DefaultConfig)
	if err != nil {
		return
	}
	refs, err := alerting.SecretRefs(text)
	if err != nil || len(refs) == 0 {
		return
	}
	if s.readContactSecrets(ctx, refs, true) {
		if err := s.applyAlerting(ctx, text, false); err != nil {
			s.log.Error("a contact's secret changed, but the configuration does not build with it; the running one stays", "err", err)
		} else {
			s.log.Info("alerting configuration applied again with the secrets read from the store")
		}
	}
	s.writeContactHealth(ctx, refs)
}

// writeContactHealth records how many named secrets cannot be read while
// the store answers (deleted, moved, not allowed; a store that does not
// answer is SecretStoreDown's), and how many integrations are left out.
func (s *Server) writeContactHealth(ctx context.Context, refs []secrets.Ref) {
	s.cs.mu.Lock()
	unreadable := 0
	for _, r := range refs {
		if e, ok := s.cs.errs[r]; ok && !e.storeDown {
			unreadable++
		}
	}
	left := len(s.cs.leftOut)
	s.cs.mu.Unlock()
	now := time.Now().UnixMilli()
	samples := []model.Sample{
		{Name: "vigil_contact_secrets_unreadable", Labels: map[string]string{}, Value: float64(unreadable), TS: now},
		{Name: "vigil_contact_integrations_left_out", Labels: map[string]string{}, Value: float64(left), TS: now},
	}
	if err := s.forward(ctx, "", promwire.Encode(samples)); err != nil && ctx.Err() == nil {
		s.log.Warn("writing the contacts' secret health failed", "err", err)
	}
}

func digest(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:8])
}

func (s *Server) contactSecretRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/alerting/secrets", s.admin(s.handleContactSecrets))
	mux.HandleFunc("PUT /api/v1/alerting/secrets", s.admin(s.handleContactSecretSave))
}

type contactSecretView struct {
	alerting.SecretField
	Status    *secrets.Status `json:"status,omitempty"`     // read fresh now
	LeftOut   bool            `json:"left_out,omitempty"`   // not in the running configuration
	ReadError string          `json:"read_error,omitempty"` // the last periodic read failed; the last value is in use
	Suggested secrets.Ref     `json:"suggested"`            // where a value written in would be moved to
}

// handleContactSecrets lists the secret fields of the saved configuration,
// written in or in the store: never a value.
func (s *Server) handleContactSecrets(w http.ResponseWriter, r *http.Request) {
	text, err := s.store.Setting(settingAlerting, alerting.DefaultConfig)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := map[string]any{"store": false, "digest": digest(text), "fields": []contactSecretView{}}
	fields, err := alerting.SecretFields(text)
	if err != nil {
		out["error"] = err.Error()
		writeJSON(w, out)
		return
	}
	store := s.contactStore()
	if store != nil {
		out["store"], out["mount"] = true, store.Settings().Mount
	}
	s.cs.mu.Lock()
	left := map[string]bool{}
	for _, f := range s.cs.leftOut {
		left[f.Location] = true
	}
	s.cs.mu.Unlock()
	statuses := map[secrets.Ref]secrets.Status{}
	views := make([]contactSecretView, 0, len(fields))
	for _, f := range fields {
		v := contactSecretView{SecretField: f, LeftOut: left[f.Location], Suggested: suggestedRef(f)}
		if f.Ref != nil {
			if store != nil {
				st, ok := statuses[*f.Ref]
				if !ok {
					st = store.Describe(r.Context(), *f.Ref)
					statuses[*f.Ref] = st
				}
				v.Status = &st
			}
			s.cs.mu.Lock()
			if e, ok := s.cs.errs[*f.Ref]; ok {
				v.ReadError = e.msg
			}
			s.cs.mu.Unlock()
		}
		views = append(views, v)
	}
	out["fields"] = views
	writeJSON(w, out)
}

var unsafePath = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// suggestedRef is where a value written in goes by default:
// alerts/<receiver>, field <integration>_<field>.
func suggestedRef(f alerting.SecretField) secrets.Ref {
	if f.Ref != nil {
		return *f.Ref
	}
	name := strings.Trim(unsafePath.ReplaceAllString(f.Receiver, "-"), "-._")
	if f.Integration == "global" || name == "" {
		name = "global"
	}
	field := strings.ReplaceAll(f.Field, "/", "_")
	if f.Integration != "global" {
		field = f.Integration + "_" + field
		if f.Index > 0 {
			field += fmt.Sprintf("_%d", f.Index+1)
		}
	}
	return secrets.Ref{Path: "alerts/" + name, Field: field}
}

type contactSecretRequest struct {
	Location string `json:"location"`
	// "move" the value written in into the store at Ref, "write" Value
	// into the store at Ref, or "choose" a secret already at Ref.
	Action   string      `json:"action"`
	Value    string      `json:"value,omitempty"`
	Ref      secrets.Ref `json:"ref"`
	Digest   string      `json:"digest"`   // of the configuration the change was made on
	Password string      `json:"password"` // the signed-in person's, to confirm
}

// handleContactSecretSave puts one secret field of the configuration into
// the store, or points it at another secret, and saves and applies the
// configuration with only that line changed.
func (s *Server) handleContactSecretSave(w http.ResponseWriter, r *http.Request) {
	var in contactSecretRequest
	if !readJSON(w, r, &in) {
		return
	}
	// Asked every time: whoever can change where a contact's token comes
	// from could otherwise send alerts, or the token, somewhere of theirs.
	if !s.confirmPassword(w, r, in.Password) {
		return
	}
	store := s.contactStore()
	if store == nil {
		http.Error(w, "set up a secret store first (Settings > Secrets)", http.StatusConflict)
		return
	}
	s.cs.applyMu.Lock()
	defer s.cs.applyMu.Unlock()
	text, err := s.store.Setting(settingAlerting, alerting.DefaultConfig)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if in.Digest != digest(text) {
		http.Error(w, "the configuration changed since this page read it: reload and try again", http.StatusConflict)
		return
	}
	f, err := alerting.FindSecretField(text, in.Location)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if in.Ref.Path == "" && in.Ref.Field == "" {
		in.Ref = suggestedRef(f)
	}
	if err := in.Ref.Check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	old := "" // the value written in, which leaves the text and its history
	if f.Ref == nil {
		old = f.Written()
	}
	switch in.Action {
	case "move":
		if f.Ref != nil {
			http.Error(w, "this field already names a secret in the store", http.StatusBadRequest)
			return
		}
		in.Value = old
	case "write":
		if in.Value == "" || len(in.Value) > 64<<10 || strings.ContainsRune(in.Value, 0) {
			http.Error(w, "the value is empty or too long", http.StatusBadRequest)
			return
		}
	case "choose":
	default:
		http.Error(w, "action is move, write or choose", http.StatusBadRequest)
		return
	}
	next := text
	if f.Ref == nil || *f.Ref != in.Ref {
		if next, err = alerting.SetSecretRef(text, in.Location, in.Ref); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if in.Action != "choose" {
		// A value the configuration would not take (a URL that does not
		// parse) is refused before it reaches the store.
		used := []string{in.Value}
		s.cs.mu.Lock()
		resolved, _, err := alerting.Resolve(next, func(ref secrets.Ref) (string, bool) {
			if ref == in.Ref {
				return in.Value, true
			}
			v, ok := s.cs.values[ref]
			used = append(used, v)
			return v, ok
		})
		s.cs.mu.Unlock()
		if err == nil {
			err = alerting.Validate(resolved)
		}
		if err != nil {
			http.Error(w, "not saved: "+hideValues(err, used).Error(), http.StatusBadRequest)
			return
		}
		if err := store.Put(r.Context(), in.Ref, in.Value); err != nil {
			http.Error(w, "not saved: the store did not take the value: "+err.Error(), http.StatusBadGateway)
			return
		}
		s.log.Info("contact secret written to the secret store", "receiver", f.Receiver, "integration", f.Integration,
			"field", f.Field, "path", in.Ref.Path, "secret_field", in.Ref.Field, "by", caller(r).User)
	}
	if err := s.applyAlerting(r.Context(), next, true); err != nil {
		http.Error(w, "not saved: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Short values are not scrubbed from the history: they could stand
	// for something else in the text.
	scrub := old
	if len(scrub) < 8 || strings.Contains(next, scrub) {
		scrub = ""
	}
	n, err := s.store.SaveDocumentScrubbed(settingAlerting, next, origin(r), author(r), scrub, "<moved to the secret store: "+alerting.RefString(in.Ref)+">")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.log.Info("contact secret now read from the secret store", "receiver", f.Receiver, "integration", f.Integration,
		"field", f.Field, "secret", alerting.RefString(in.Ref), "action", in.Action, "versions_scrubbed", n, "by", caller(r).User)
	writeJSON(w, map[string]any{"ref": in.Ref, "versions_scrubbed": n})
}
