package main

import "syscall"

// childProcessAttributes asks Linux to send SIGTERM to the command when the thread that
// started it ends, so a killed wrapper does not leave the command running without a
// grant. The caller starts the command on a locked OS thread for this reason.
func childProcessAttributes() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
