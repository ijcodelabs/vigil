package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
	"github.com/ijcodelabs/vigil/internal/config"
	"github.com/ijcodelabs/vigil/internal/incidents"
)

func TestAckToken(t *testing.T) {
	key, now := []byte("k"), time.Now()
	tok := signAck(key, ackClaim{Key: "alert|host:a|X|1", Expires: now.Add(time.Hour).Unix()})
	if c, ok := verifyAck(key, tok, now); !ok || c.Key != "alert|host:a|X|1" {
		t.Errorf("good token: %v %v", c, ok)
	}
	if _, ok := verifyAck(key, tok, now.Add(2*time.Hour)); ok {
		t.Error("expired token accepted")
	}
	if _, ok := verifyAck([]byte("other"), tok, now); ok {
		t.Error("token of another key accepted")
	}
	body, sig, _ := strings.Cut(tok, ".")
	if _, ok := verifyAck(key, body+"x."+sig, now); ok {
		t.Error("changed token accepted")
	}
}

func TestAckLink(t *testing.T) {
	cfg := &config.Server{DataDir: t.TempDir(), IngestToken: "ingest", AdminToken: "admin-token-secret",
		HeartbeatTimeout: config.Duration(time.Minute), ExternalURL: "https://vigil.example.com"}
	cfg.Storage.MetricsURL, cfg.Storage.LogsURL = "http://127.0.0.1:1", "http://127.0.0.1:1"
	s, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	labels := map[string]string{"alertname": "DiskFull", "agent": "db-1", "severity": "critical"}
	ack := s.ackAnnotations(labels)["ack_url"]
	if !strings.HasPrefix(ack, "https://vigil.example.com/ack/") {
		t.Fatalf("ack_url: %q", ack)
	}
	path := strings.TrimPrefix(ack, "https://vigil.example.com")
	get := func() (int, string) {
		resp, err := http.Get(web.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get(); code != 404 || !strings.Contains(body, "no open incident") {
		t.Errorf("before the incident exists: %d", code)
	}
	sig := incidents.FromAlert(alerting.ActiveAlert{Alert: alerting.Alert{Labels: labels, Annotations: map[string]string{"summary": "Disk full on db-1"}}})
	if err := s.incidents.Sync(t.Context(), []incidents.Signal{sig}, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	// Looking at the page changes nothing (chat apps fetch links).
	if code, body := get(); code != 200 || !strings.Contains(body, "Disk full on db-1") {
		t.Fatalf("page: %d %s", code, body)
	}
	if in, _ := s.incidents.ByKey(t.Context(), sig.Key); in.State != incidents.StateOpen {
		t.Errorf("a GET acknowledged it: %s", in.State)
	}
	post := func(form url.Values) int {
		resp, err := http.PostForm(web.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post(url.Values{"name": {""}}); code != 400 {
		t.Errorf("no name: %d", code)
	}
	if code := post(url.Values{"name": {"Vera"}, "comment": {"looking at the disk"}}); code != 200 {
		t.Errorf("acknowledge: %d", code)
	}
	if in, _ := s.incidents.ByKey(t.Context(), sig.Key); in.State != incidents.StateAcknowledged ||
		!strings.HasPrefix(in.AckBy, "Vera (via link") || in.AckComment != "looking at the disk" {
		t.Errorf("after the link: %+v", in)
	}
	if code := post(url.Values{"name": {"Vera"}}); code != 200 {
		t.Errorf("again: %d", code)
	}
	bad := web.URL + "/ack/" + strings.Replace(strings.TrimPrefix(path, "/ack/"), ".", "x.", 1)
	resp, _ := http.Get(bad)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("tampered link: %d", resp.StatusCode)
	}
}
