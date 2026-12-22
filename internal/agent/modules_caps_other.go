//go:build unix && !linux

package agent

import "syscall"

// capsFor: capabilities are Linux's; a module that needs them is marked
// Linux-only in the catalog and never gets here.
func capsFor(_ *syscall.SysProcAttr, caps []string, _ bool) error {
	if len(caps) > 0 {
		return errNotRoot
	}
	return nil
}
