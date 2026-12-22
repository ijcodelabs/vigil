package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ijcodelabs/vigil/internal/logwire"
	"github.com/ijcodelabs/vigil/internal/model"
)

// Profile rows are marked source=profile by their endpoint alone: what
// arrives there keeps only a profile row's fields, and a log line saying
// source=profile is renamed like one saying source=security.
func TestProfileRows(t *testing.T) {
	store := &fakeStore{}
	vm := httptest.NewServer(store)
	defer vm.Close()
	_, central := startServer(t, vm.URL)
	c := &client{t: t, base: central.URL, hc: http.DefaultClient}
	agent := []string{"Authorization", "Bearer ingest", "X-Vigil-Agent", "web-1"}

	batch := logwire.Encode([]model.LogEntry{
		{Time: 1, Msg: "main;handle;fib", Stream: map[string]string{"source": "nope", "service": "shop-api", "rule": "x"},
			Fields: map[string]string{"samples": "14", "kind": "samples", "process": "python3", "level": "error"}},
		{Time: 1, Msg: "no count", Stream: map[string]string{"service": "shop-api"}},
		{Time: 1, Msg: "main", Stream: map[string]string{}, Fields: map[string]string{"samples": "3"}}, // no service
	})
	if code, msg, _ := c.do("POST", "/api/v1/profiles", string(batch), agent...); code != http.StatusNoContent {
		t.Fatalf("profiles: %d %s", code, msg)
	}
	logs := logwire.Encode([]model.LogEntry{{Time: 2, Msg: "fake", Stream: map[string]string{"source": "profile", "service": "shop-api"}}})
	if code, msg, _ := c.do("POST", "/api/v1/logs", string(logs), agent...); code != http.StatusNoContent {
		t.Fatalf("logs: %d %s", code, msg)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.logs) != 2 {
		t.Fatalf("stored %d rows: %v", len(store.logs), store.logs)
	}
	row := store.logs[0]
	if row["source"] != "profile" || row["service"] != "shop-api" || row["samples"] != "14" || row["process"] != "python3" ||
		row["_msg"] != "main;handle;fib" || row["agent"] != "web-1" || row["rule"] != "" || row["level"] != "" {
		t.Errorf("profile row %v", row)
	}
	if fake := store.logs[1]; fake["source"] == "profile" || fake["exported_source"] != "profile" {
		t.Errorf("a log line kept source=profile: %v", fake)
	}
}
