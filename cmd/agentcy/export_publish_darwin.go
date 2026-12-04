package main

import "golang.org/x/sys/unix"

// installExport atomically swaps an existing bundle or installs a new one exclusively.
func installExport(staging, destination string, exists bool) error {
	flag := uint32(unix.RENAME_EXCL)
	if exists {
		flag = unix.RENAME_SWAP
	}
	return unix.RenameatxNp(unix.AT_FDCWD, staging, unix.AT_FDCWD, destination, flag)
}
