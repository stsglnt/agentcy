package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// publishExport builds the entire replacement on the same filesystem and installs it
// without exposing mixed contents. The parent lock serializes concurrent exports.
func publishExport(folder, conversation string, files []exportFile) (bool, error) {
	parent := filepath.Dir(folder)
	if parent == folder {
		return false, errors.New("the export folder cannot be a filesystem root")
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return false, err
	}
	lock, err := os.Open(parent)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return false, err
	}

	original, err := os.Lstat(folder)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	var previous bool
	if original != nil {
		if !original.IsDir() {
			return false, errors.New("the destination is not a plain folder")
		}
		if previous, err = earlierExport(folder, conversation); err != nil {
			return false, err
		}
	}
	staging, err := os.MkdirTemp(parent, ".agentcy-export-*")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(staging)
	if original != nil {
		if err := stageExistingExport(folder, staging); err != nil {
			return false, err
		}
	}
	for _, file := range files {
		if err := writeExportFile(staging, file); err != nil {
			return false, fmt.Errorf("%s: %w", file.Path, err)
		}
	}
	if original != nil {
		if err := os.Chmod(staging, original.Mode().Perm()); err != nil {
			return false, err
		}
		current, err := os.Lstat(folder)
		if err != nil {
			return false, err
		}
		if !os.SameFile(original, current) {
			return false, errors.New("the destination changed during export")
		}
	}
	return previous, installExport(staging, folder, original != nil)
}

// stageExistingExport preserves stale paths without modifying the existing directory or
// following its symbolic links. Regular files keep their metadata through hard links.
func stageExistingExport(folder, staging string) error {
	return filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == folder {
			return err
		}
		relative, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		target := filepath.Join(staging, relative)
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return os.Mkdir(target, info.Mode().Perm())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		return os.Link(path, target)
	})
}
