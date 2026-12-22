package otlp

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/ijcodelabs/vigil/internal/profiles"
)

func TestProfilesPath(t *testing.T) {
	var got []profiles.Sample
	r := &Receiver{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Profiles: func(s []profiles.Sample) error { got = s; return nil }}
	// One sample of a one-frame stack, counted by one timestamp.
	str := func(m []byte, s string) []byte {
		m = protowire.AppendTag(m, 5, protowire.BytesType)
		return protowire.AppendBytes(m, []byte(s))
	}
	bytesField := func(m []byte, n protowire.Number, b []byte) []byte {
		m = protowire.AppendTag(m, n, protowire.BytesType)
		return protowire.AppendBytes(m, b)
	}
	var dict []byte
	dict = str(str(dict, ""), "main")
	dict = bytesField(dict, 3, protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1))
	line := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 0)
	dict = bytesField(dict, 2, bytesField(nil, 3, line))
	dict = bytesField(dict, 7, bytesField(nil, 1, []byte{0}))
	sample := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 0)
	sample = bytesField(sample, 5, protowire.AppendFixed64(nil, 1))
	prof := bytesField(nil, 2, sample)
	attr := bytesField(bytesField(nil, 1, []byte("process.executable.name")), 2, bytesField(nil, 1, []byte("app")))
	rp := bytesField(bytesField(nil, 1, bytesField(nil, 1, attr)), 2, bytesField(nil, 2, prof))
	body := bytesField(bytesField(nil, 1, rp), 2, dict)

	req := httptest.NewRequest(http.MethodPost, "/v1development/profiles", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/x-protobuf")
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || len(got) != 1 || got[0].Service != "app" || got[0].Frames[0] != "main" || got[0].Value != 1 {
		t.Fatalf("status %d, got %+v", w.Code, got)
	}
	r.Profiles = nil
	w = httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1development/profiles", bytes.NewReader(body)))
	if w.Code != http.StatusNotFound {
		t.Errorf("without a profile sink: status %d", w.Code)
	}
}
