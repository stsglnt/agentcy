package paths

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

// gitTimeout bounds the one Git call that finds the common directory of a checkout.
const gitTimeout = 5 * time.Second

// ErrNotDirectory is returned for a workspace path that is not a directory.
var ErrNotDirectory = errors.New("Workspace must be a directory")

// WorkspaceKey returns the storage key of a workspace: the SHA-256 hex digest of the
// canonical path of its Git common directory, or of the directory itself outside Git.
// Linked worktrees of one repository therefore share a key. environment is the process
// environment in os.Environ form; it supplies PATH and Git's environment.
//
// Port of workspace_key in the former Python core's storage/database.py. Python spells the path in
// UTF-8 with surrogate escapes; Go hashes the same bytes.
func WorkspaceKey(workspace string, environment []string) (string, error) {
	root, err := RealPath(workspace, true)
	if err != nil {
		return "", err
	}
	return workspaceKeyResolved(root, environment)
}

// workspaceKeyResolved computes the storage key for a path already canonicalized by
// RealPath(workspace, true).
func workspaceKeyResolved(root string, environment []string) (string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", ErrNotDirectory
	}
	if git := FindGit(environment); git != "" {
		common, found, err := gitCommonDirectory(git, root, environment)
		if err != nil {
			return "", err
		}
		if found {
			root, err = RealPath(joinWorkspacePath(root, common), false)
			if err != nil {
				return "", err
			}
		}
	}
	digest := sha256.Sum256([]byte(root))
	return hex.EncodeToString(digest[:]), nil
}

// gitCommonDirectory runs `git -C root rev-parse --git-common-dir` and returns its output
// without trailing newlines. found is false when Git exits with an error, for example
// outside a repository.
func gitCommonDirectory(git, root string, environment []string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	output, err := GitCommand(ctx, git, root, environment, "rev-parse", "--git-common-dir").Output()
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimRight(string(output), "\n"), true, nil
}

// joinWorkspacePath joins Git's answer to the checkout like pathlib does: an absolute
// answer replaces the checkout path, and an empty answer leaves it unchanged.
func joinWorkspacePath(root, common string) string {
	if strings.HasPrefix(common, "/") {
		return common
	}
	if common == "" {
		return root
	}
	return root + "/" + common
}
