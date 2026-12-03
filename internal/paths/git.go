package paths

import (
	"context"
	"os/exec"
	"slices"
	"strings"
)

// gitVariables are removed from Git's environment so that the caller's checkout settings
// cannot redirect a lookup to another repository.
var gitVariables = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"}

// FindGit returns the absolute path of the git executable on the PATH of environment, an
// os.Environ style list, or "" when Git is not found.
func FindGit(environment []string) string {
	pathValue, pathSet := lookupVariable(environment, "PATH")
	return FindOnPath("git", pathValue, pathSet)
}

// GitCommand returns a command that runs `git -C directory args...` without a shell. Its
// environment is environment without the variables that can point Git at another
// repository.
func GitCommand(ctx context.Context, git, directory string, environment []string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, git, append([]string{"-C", directory}, args...)...)
	command.Env = withoutVariables(environment, gitVariables)
	return command
}

// lookupVariable returns the value of one variable of an os.Environ style list and
// whether it is set. The last assignment wins, as in a process environment.
func lookupVariable(environment []string, name string) (string, bool) {
	value, found := "", false
	for _, entry := range environment {
		key, entryValue, ok := strings.Cut(entry, "=")
		if ok && key == name {
			value, found = entryValue, true
		}
	}
	return value, found
}

// withoutVariables returns a copy of environment without the named variables.
func withoutVariables(environment []string, names []string) []string {
	kept := make([]string, 0, len(environment))
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(names, key) {
			kept = append(kept, entry)
		}
	}
	return kept
}
