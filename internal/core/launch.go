package core

import (
	"errors"
	"path/filepath"

	"github.com/witseko/agentcy/internal/paths"
)

// CreateOutsideWorkspace answers the directory of a member "create" request that belongs
// to another workspace or is not an absolute path.
const CreateOutsideWorkspace = "Project folder is outside the requested workspace"

// CheckCheckout checks the directory of a member request and returns it with every
// symbolic link resolved. The Handler calls it for "create" before the request's
// transaction stores the folder on the conversation. outside is the rejection text for a relative path or a path of another
// workspace.
//
// Port of the checks in Core.launch in core.py: the directory must be absolute and its
// workspace key, from keyOf (usually paths.WorkspaceKeyCache.Key), must equal the
// request's workspace. A path that is not a directory gets the key's own message, as the
// Python ValueError does. A missing path is an internal error, as the Python OSError is.
func CheckCheckout(directory, workspace, outside string, keyOf func(directory string) (string, error)) (string, error) {
	if !filepath.IsAbs(directory) {
		return "", Reject(outside)
	}
	key, err := keyOf(directory)
	if errors.Is(err, paths.ErrNotDirectory) {
		return "", Reject(paths.ErrNotDirectory.Error())
	}
	if err != nil {
		return "", err
	}
	if key != workspace {
		return "", Reject(outside)
	}
	return paths.RealPath(directory, true)
}
