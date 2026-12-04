package main

import "golang.org/x/sys/unix"

// installExport atomically swaps an existing bundle or installs a new one exclusively.
func installExport(staging, destination string, exists bool) error {
	flag := uint(unix.RENAME_NOREPLACE)
	if exists {
		flag = unix.RENAME_EXCHANGE
	}
	return unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, destination, flag)
}
