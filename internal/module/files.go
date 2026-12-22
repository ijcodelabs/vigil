package module

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// DefaultDir is where module programs live, one directory per module.
const DefaultDir = "/usr/lib/vigil/modules"

// Path is where a module's executable is.
func Path(dir string, e Entry) string {
	return filepath.Join(dir, e.Name, e.Binary)
}

// Check says whether a module's executable may be started: it exists, is a
// regular file, and neither it nor the directories above it can be changed
// by anyone but root (the agent runs as root and would otherwise start what
// another user put there). A program from elsewhere must also have the
// exact hash the catalog names. requireRoot is false only in tests.
func Check(dir string, e Entry, requireRoot bool) error {
	p := Path(dir, e)
	st, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", p)
	}
	for _, q := range []string{p, filepath.Dir(p), dir} {
		if err := safe(q, requireRoot); err != nil {
			return err
		}
	}
	if d, ok := e.ForArch(); ok {
		sum, err := fileSHA256(p)
		if err != nil {
			return err
		}
		if sum != d.BinarySHA256 {
			return fmt.Errorf("%s has SHA-256 %s, the catalog names %s: not started", p, sum, d.BinarySHA256)
		}
	} else if len(e.Downloads) > 0 {
		return fmt.Errorf("module %s has no build for this architecture", e.Name)
	}
	return nil
}

// ErrMissing: the module is not installed on this host.
var ErrMissing = errors.New("not installed")

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Install fetches a module from elsewhere into dir: the archive the catalog
// names, checked against its SHA-256, then the binary in it, checked against
// its own. Nothing is written unless both match.
func Install(ctx context.Context, dir string, e Entry, client *http.Client) (string, error) {
	d, ok := e.ForArch()
	if !ok {
		if len(e.Downloads) == 0 {
			return "", fmt.Errorf("module %s ships with vigil-agent: copy %s from the release archive into %s", e.Name, e.Binary, filepath.Join(dir, e.Name))
		}
		return "", fmt.Errorf("module %s has no build for this architecture", e.Name)
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: %s", d.URL, resp.Status)
	}
	if err := os.MkdirAll(filepath.Join(dir, e.Name), 0o755); err != nil {
		return "", err
	}
	// The archive goes to a temporary file first: its hash is only known
	// once all of it has been read.
	tmp, err := os.CreateTemp(filepath.Join(dir, e.Name), ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, 1<<30)); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != d.ArchiveSHA256 {
		return "", fmt.Errorf("%s has SHA-256 %s, the catalog names %s: not installed", d.URL, got, d.ArchiveSHA256)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	return extract(tmp, dir, e, d)
}

func extract(archive io.Reader, dir string, e Entry, d Download) (string, error) {
	zr, err := gzip.NewReader(archive)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return "", fmt.Errorf("%s is not in the archive", d.Member)
		}
		if err != nil {
			return "", err
		}
		if hdr.Name != d.Member || hdr.Typeflag != tar.TypeReg {
			continue
		}
		out, err := os.CreateTemp(filepath.Join(dir, e.Name), ".binary-*")
		if err != nil {
			return "", err
		}
		defer os.Remove(out.Name())
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(tr, 1<<30))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != d.BinarySHA256 {
			return "", fmt.Errorf("%s in the archive has SHA-256 %s, the catalog names %s: not installed", d.Member, got, d.BinarySHA256)
		}
		if err := os.Chmod(out.Name(), 0o755); err != nil {
			return "", err
		}
		p := Path(dir, e)
		if err := os.Rename(out.Name(), p); err != nil {
			return "", err
		}
		return p, nil
	}
}
