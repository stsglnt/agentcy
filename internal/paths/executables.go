package paths

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// defaultSearchPath is the search path that Python's os.get_exec_path uses when PATH is
// unset (os.defpath on POSIX).
const defaultSearchPath = "/bin:/usr/bin"

// AbsoluteSearchPath keeps the configured search order of PATH while dropping relative
// directories. pathValue and pathSet are the value of PATH and whether it is set.
//
// Port of absolute_search_path in the former Python core's executables.py.
func AbsoluteSearchPath(pathValue string, pathSet bool) []string {
	if !pathSet {
		pathValue = defaultSearchPath
	}
	var directories []string
	for _, directory := range strings.Split(pathValue, string(os.PathListSeparator)) {
		if filepath.IsAbs(directory) {
			directories = append(directories, directory)
		}
	}
	return directories
}

// FindOnPath finds a bare program name in the absolute entries of PATH and returns its
// path, or "" when there is none. A name with a directory part is never looked up, so a
// relative name cannot resolve against the working directory.
//
// Port of find_on_path in the former Python core's executables.py, which uses shutil.which: the first
// entry whose file exists, is executable by the user, and is not a directory wins.
// exec.LookPath is not used because it also accepts relative PATH entries.
func FindOnPath(name, pathValue string, pathSet bool) string {
	if name == "" || strings.Contains(name, "/") {
		return ""
	}
	seen := map[string]bool{}
	for _, directory := range AbsoluteSearchPath(pathValue, pathSet) {
		if seen[directory] {
			continue
		}
		seen[directory] = true
		candidate := directory + "/" + name
		if strings.HasSuffix(directory, "/") {
			candidate = directory + name
		}
		if IsExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

// ShellQuotedExecutable returns executable as the first word of a command line that a
// shell reads: in single quotes when it holds a space or a shell character, as it is
// otherwise. It reports false when executable is relative or holds a quote or a line
// break, which single quotes cannot carry safely.
func ShellQuotedExecutable(executable string) (string, bool) {
	if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\n\r'\"") {
		return "", false
	}
	if strings.ContainsAny(executable, " \t$`;|&<>*?[]{}()\\") {
		return "'" + executable + "'", true
	}
	return executable, true
}

// RunCommand returns the wrapper prefix for heavy commands: executable quoted for a shell
// followed by " run --", or "" when ShellQuotedExecutable refuses executable.
func RunCommand(executable string) string {
	quoted, ok := ShellQuotedExecutable(executable)
	if !ok {
		return ""
	}
	return quoted + " run --"
}

// IsExecutableFile reports whether path, after following symbolic links, is a regular
// file that the current user may execute.
func IsExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	const executeAccess = 1 // X_OK from unistd.h
	return syscall.Access(path, executeAccess) == nil
}
