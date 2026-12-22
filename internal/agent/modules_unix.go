//go:build unix

package agent

import (
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
)

// moduleUserInfo is who a module runs as: the vigil-module user when the
// host has one, else nobody. When the agent is not root (tests, a user's
// own Mac) modules run as the agent's user.
type moduleUserInfo struct {
	uid, gid int
	switchTo bool
}

func moduleUser(root bool) (moduleUserInfo, error) {
	if !root {
		return moduleUserInfo{uid: os.Getuid(), gid: os.Getgid()}, nil
	}
	for _, name := range []string{"vigil-module", "nobody"} {
		u, err := user.Lookup(name)
		if err != nil {
			continue
		}
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		return moduleUserInfo{uid: uid, gid: gid, switchTo: true}, nil
	}
	return moduleUserInfo{}, errNoModuleUser
}

func (u moduleUserInfo) own(path string) error {
	if !u.switchTo {
		return nil
	}
	return os.Chown(path, u.uid, u.gid)
}

// apply sets who the process runs as and its own process group, so that
// stopping it stops what it started. capsFor adds the module's capabilities.
func (u moduleUserInfo) apply(cmd *exec.Cmd, caps []string) error {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if u.switchTo {
		attr.Credential = &syscall.Credential{Uid: uint32(u.uid), Gid: uint32(u.gid), NoSetGroups: true}
	}
	if err := capsFor(attr, caps, u.switchTo); err != nil {
		return err
	}
	cmd.SysProcAttr = attr
	return nil
}

// stopProcess asks the module's process group to stop.
func stopProcess(cmd *exec.Cmd) {
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}
