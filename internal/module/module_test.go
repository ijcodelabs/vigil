package module

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, FrameHealth, []byte(`{"state":"healthy"}`)); err != nil {
		t.Fatal(err)
	}
	WriteFrame(&buf, FrameSamples, nil)
	typ, body, err := ReadFrame(&buf)
	if err != nil || typ != FrameHealth || string(body) != `{"state":"healthy"}` {
		t.Fatalf("got %d %q %v", typ, body, err)
	}
	typ, body, err = ReadFrame(&buf)
	if err != nil || typ != FrameSamples || len(body) != 0 {
		t.Fatalf("got %d %q %v", typ, body, err)
	}
}

func TestFrameTooLarge(t *testing.T) {
	// A length past the bound is refused before anything is allocated.
	r := bytes.NewReader([]byte{0x7f, 0xff, 0xff, 0xff, FrameSamples})
	if _, _, err := ReadFrame(r); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	e := Entry{Name: "demo", Binary: "demo"}
	if err := Check(dir, e, false); !errors.Is(err, ErrMissing) {
		t.Fatalf("missing: %v", err)
	}
	os.MkdirAll(filepath.Join(dir, "demo"), 0o755)
	p := Path(dir, e)
	os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
	if err := Check(dir, e, false); err != nil {
		t.Fatalf("installed: %v", err)
	}
	// Writable by others: another user could swap what root starts.
	os.Chmod(p, 0o777)
	if err := Check(dir, e, false); err == nil || !strings.Contains(err.Error(), "changed by others") {
		t.Fatalf("world-writable: %v", err)
	}
	os.Chmod(p, 0o755)
	// A program from elsewhere must have the catalog's hash.
	e.Downloads = map[string]Download{runtime.GOARCH: {BinarySHA256: sum([]byte("other"))}}
	if err := Check(dir, e, false); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("wrong hash: %v", err)
	}
	e.Downloads[runtime.GOARCH] = Download{BinarySHA256: sum([]byte("#!/bin/sh\n"))}
	if err := Check(dir, e, false); err != nil {
		t.Fatalf("right hash: %v", err)
	}
}

func archive(t *testing.T, name string, body []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: "LICENSE", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("ok"))
	tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write(body)
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func TestExtract(t *testing.T) {
	dir := t.TempDir()
	e := Entry{Name: "demo", Binary: "demo"}
	os.MkdirAll(filepath.Join(dir, "demo"), 0o755)
	bin := []byte("the binary")
	a := archive(t, "demo", bin)
	if _, err := extract(bytes.NewReader(a), dir, e, Download{Member: "demo", BinarySHA256: sum([]byte("not it"))}); err == nil {
		t.Fatal("a binary with the wrong hash was installed")
	}
	if _, err := os.Stat(Path(dir, e)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused binary was left in place")
	}
	p, err := extract(bytes.NewReader(a), dir, e, Download{Member: "demo", BinarySHA256: sum(bin)})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, bin) {
		t.Fatalf("installed %q", got)
	}
}

func TestCatalog(t *testing.T) {
	for _, n := range Names() {
		e, _ := Lookup(n)
		if e.Kind != Native && e.Kind != OTLP {
			t.Errorf("%s: kind %q", n, e.Kind)
		}
		for arch, d := range e.Downloads {
			if len(d.ArchiveSHA256) != 64 || len(d.BinarySHA256) != 64 || !strings.HasPrefix(d.URL, "https://") {
				t.Errorf("%s/%s: incomplete download %+v", n, arch, d)
			}
		}
	}
}
