package server_test

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/server"
)

func TestLogsTail(t *testing.T) {
	server.SetTailTiming(50*time.Millisecond, 600*time.Millisecond)
	defer server.SetTailTiming(15*time.Second, time.Hour)
	var asked string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/select/logsql/tail" {
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
			return
		}
		r.ParseForm()
		asked = r.Form.Encode()
		if r.Header.Get("Accept-Encoding") != "identity" {
			// As the store does: compressed, nothing comes before the first line.
			http.Error(w, "the test store wants Accept-Encoding: identity", http.StatusTeapot)
			return
		}
		if r.Form.Get("query") == "bad(" {
			http.Error(w, "cannot parse query", http.StatusBadRequest)
			return
		}
		// One line, then nothing until the client goes.
		fmt.Fprintln(w, `{"_msg":"first","_time":"2026-12-11T08:00:00Z"}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer store.Close()
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin",
		HeartbeatTimeout: config.Duration(time.Minute)}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = store.URL, store.URL
	srv, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	central := httptest.NewServer(srv.Handler())
	defer central.Close()

	tail := func(path, query string) (*http.Response, error) {
		req, _ := http.NewRequest("POST", central.URL+path, strings.NewReader("query="+query+"&start_offset=30s"))
		req.Header.Set("Authorization", "Bearer admin")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return http.DefaultClient.Do(req)
	}

	// The interface's path: the line, then empty lines while it is quiet,
	// and the stream ends when its lifetime is up.
	start := time.Now()
	resp, err := tail("/api/v1/logs/tail", "error")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	resp.Body.Close()
	took := time.Since(start)
	if len(lines) < 4 || !strings.Contains(lines[0], "first") || lines[1] != "" {
		t.Errorf("lines %q", lines)
	}
	if took < 500*time.Millisecond || took > 3*time.Second {
		t.Errorf("the tail lasted %v", took)
	}
	if !strings.Contains(asked, "start_offset=30s") || !strings.Contains(asked, "query=error") {
		t.Errorf("the store was asked %q", asked)
	}

	// The store's own path: no empty lines.
	resp, err = tail("/select/logsql/tail", "error")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), "\n\n") || !strings.Contains(string(b), "first") {
		t.Errorf("store path: %q", b)
	}

	// The store's refusal is passed on.
	resp, err = tail("/api/v1/logs/tail", "bad(")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(b), "cannot parse") {
		t.Errorf("bad query: %d %s", resp.StatusCode, b)
	}
}
