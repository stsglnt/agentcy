package main

import "syscall"

// childProcessAttributes returns no special attributes. macOS has no parent death signal,
// so a command keeps running when its wrapper is killed with SIGKILL, while the core
// frees the grant.
func childProcessAttributes() *syscall.SysProcAttr {
	return nil
}
