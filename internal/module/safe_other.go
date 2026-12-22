//go:build !unix

package module

import "errors"

func safe(string, bool) error { return errors.New("modules run on Linux and macOS only") }
