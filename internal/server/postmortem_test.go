package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

func TestPostmortem(t *testing.T) {
	var sent string
	draft := `{"markdown":"# Postmortem: Customers cannot log in\n\n## Summary\nThe login service restarted in a loop.\n\n## Timeline\n(table)\n"}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
			"stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": draft}},
			"usage": map[string]any{"input_tokens": 1000, "output_tokens": 500}})
	}))
	defer api.Close()
	key := filepath.Join(t.TempDir(), "key")
	os.WriteFile(key, []byte("test-key-not-real"), 0o600)
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	cfg.AI = config.AI{Provider: "anthropic", Model: "claude-opus-5-5", Effort: "low", APIKeyFile: key, BaseURL: api.URL, MonthlyBudget: 5}
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	central := httptest.NewServer(srv.Handler())
	defer func() { central.Close(); srv.Close() }()
	c := newClient(t, central.URL)
	admin := func(method, path, body string) (int, string) {
		code, out, _ := c.do(method, path, body, "Authorization", "Bearer admin-token-secret")
		return code, out
	}

	_, body := admin("POST", "/api/v1/incidents", `{"title":"Customers cannot log in","severity":"critical"}`)
	var made struct{ ID int64 }
	json.Unmarshal([]byte(body), &made)
	pm := fmt.Sprintf("/api/v1/incidents/%d/postmortem", made.ID)
	admin("POST", fmt.Sprintf("/api/v1/incidents/%d/notes", made.ID), `{"text":"the login service restarts in a loop"}`)
	if code, _ := admin("GET", pm, ""); code != 404 {
		t.Errorf("before any draft: %d", code)
	}

	// From the timeline, without AI.
	code, body := admin("POST", pm, `{"ai":false}`)
	var p struct{ Markdown, Model string }
	json.Unmarshal([]byte(body), &p)
	for _, want := range []string{"# Postmortem: Customers cannot log in", "## Cause", "| Time (UTC) | What | Detail |",
		"restarts in a loop", "- Severity: critical"} {
		if !strings.Contains(p.Markdown, want) {
			t.Errorf("plain draft lacks %q: %s", want, p.Markdown)
		}
	}
	if code != 200 || p.Model != "" || sent != "" {
		t.Errorf("plain draft: %d model %q, AI called: %v", code, p.Model, sent != "")
	}

	// Edited and taken away as Markdown.
	if code, _ := admin("PUT", pm, `{"markdown":"# Edited\n\nBy hand."}`); code != 200 {
		t.Errorf("edit: %d", code)
	}
	code, md, h := c.do("GET", pm+"?format=md", "", "Authorization", "Bearer admin-token-secret")
	if code != 200 || md != "# Edited\n\nBy hand." || !strings.Contains(h.Get("Content-Disposition"), ".md") {
		t.Errorf("download: %d %q %v", code, md, h)
	}

	// With AI: the model gets the template, the facts and the timeline.
	code, body = admin("POST", pm, `{"ai":true}`)
	json.Unmarshal([]byte(body), &p)
	if code != 200 || !strings.Contains(p.Markdown, "restarted in a loop") || p.Model != "claude-opus-5-5" ||
		!strings.Contains(p.Markdown, "Facts recorded by vigil") {
		t.Errorf("AI draft: %d %s", code, body)
	}
	for _, want := range []string{"## Actions", "restarts in a loop", "Severity: critical", "blameless"} {
		if !strings.Contains(sent, want) {
			t.Errorf("the model was not given %q", want)
		}
	}

	if code, _ := admin("PUT", "/api/v1/postmortem/template", "# {{title}}\nno timeline"); code != 400 {
		t.Errorf("template without timeline: %d", code)
	}
	if code, _ := admin("PUT", "/api/v1/postmortem/template", "# PM {{title}}\n{{timeline}}\n## Lessons\n"); code != 204 {
		t.Errorf("template: %d", code)
	}
	_, body = admin("POST", pm, "")
	if !strings.Contains(body, "# PM Customers cannot log in") || !strings.Contains(body, "## Lessons") {
		t.Errorf("own template: %s", body)
	}
}
