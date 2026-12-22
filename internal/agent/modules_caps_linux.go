package agent

import (
	"fmt"
	"syscall"
)

var capNumbers = map[string]uintptr{
	"CAP_DAC_READ_SEARCH": 2, "CAP_NET_ADMIN": 12, "CAP_NET_RAW": 13, "CAP_SYS_PTRACE": 19,
	"CAP_SYS_ADMIN": 21, "CAP_SYSLOG": 34, "CAP_SYS_RESOURCE": 24, "CAP_PERFMON": 38, "CAP_BPF": 39, "CAP_CHECKPOINT_RESTORE": 40,
}

// capsFor gives the module exactly its catalog's capabilities, as ambient
// capabilities of an unprivileged user: they survive the exec, and the
// module gets nothing else of root's. An agent that is not root has none
// to give.
func capsFor(attr *syscall.SysProcAttr, caps []string, switched bool) error {
	if len(caps) == 0 {
		return nil
	}
	if !switched {
		return errNotRoot
	}
	for _, c := range caps {
		n, ok := capNumbers[c]
		if !ok {
			return fmt.Errorf("unknown capability %s", c)
		}
		attr.AmbientCaps = append(attr.AmbientCaps, n)
	}
	// A dying agent takes its modules with it.
	attr.Pdeathsig = syscall.SIGTERM
	return nil
}
