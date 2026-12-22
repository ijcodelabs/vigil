//go:build unix

package module

import (
	"fmt"
	"os"
	"syscall"
)

// safe: owned by root, not writable by group or others.
func safe(p string, requireRoot bool) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be changed by others than its owner (mode %v): not started", p, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && requireRoot && sys.Uid != 0 {
		return fmt.Errorf("%s is not owned by root: not started", p)
	}
	return nil
}
