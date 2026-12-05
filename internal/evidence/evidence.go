// Package evidence checks file citations against the files on disk. A citation names a
// file relative to a repository root, a line range, and the quoted lines. Check compares
// the quote with the file and returns a fingerprint; Fresh later tells whether the cited
// lines still hash to that fingerprint.
package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/witseko/agentcy/internal/paths"
)

// MaxFileBytes caps the size of a cited file, so a check never reads a huge file.
const MaxFileBytes = 10 * 1024 * 1024

// lineRangePattern matches the fragment of a resource with a line range: L40 or L40-L52.
var lineRangePattern = regexp.MustCompile(`^L([1-9][0-9]{0,8})(?:-L([1-9][0-9]{0,8}))?$`)

// Citation is one quoted line range of a file.
type Citation struct {
	// Path is relative to the repository root and uses "/".
	Path      string
	StartLine int
	EndLine   int
	Excerpt   string
}

// Fingerprint identifies the cited lines as they were checked. FileSize and
// FileModified let Fresh skip the hash while the file is unchanged.
type Fingerprint struct {
	LinesSHA256  string
	FileSize     int64
	FileModified int64
}

// MismatchError reports a quote that differs from the cited lines. Actual is empty when
// the file is shorter than the range.
type MismatchError struct {
	Path      string
	StartLine int
	EndLine   int
	Actual    string
}

// Error names the citation and, when the file has the lines, quotes them.
func (mismatch *MismatchError) Error() string {
	if mismatch.Actual == "" {
		return fmt.Sprintf("%s has no lines %d-%d", mismatch.Path, mismatch.StartLine, mismatch.EndLine)
	}
	return fmt.Sprintf("The excerpt does not match %s lines %d-%d, which read:\n%s",
		mismatch.Path, mismatch.StartLine, mismatch.EndLine, mismatch.Actual)
}

// ParseResource splits a resource such as "internal/retry.go#L40-L52" into its file path
// and line range. found is false when the resource has no line range fragment.
func ParseResource(resource string) (path string, startLine, endLine int, found bool) {
	path, fragment, hasFragment := strings.Cut(resource, "#")
	if !hasFragment {
		return path, 0, 0, false
	}
	match := lineRangePattern.FindStringSubmatch(fragment)
	if match == nil {
		return path, 0, 0, false
	}
	startLine, _ = strconv.Atoi(match[1])
	endLine = startLine
	if match[2] != "" {
		endLine, _ = strconv.Atoi(match[2])
	}
	if endLine < startLine {
		return path, 0, 0, false
	}
	return path, startLine, endLine, true
}

// RepositoryRoot returns the nearest folder at or above folder that holds a .git entry,
// or folder itself when none does. folder must be absolute.
func RepositoryRoot(folder string) string {
	for current := filepath.Clean(folder); ; current = filepath.Dir(current) {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return current
		}
		if filepath.Dir(current) == current {
			return filepath.Clean(folder)
		}
	}
}

// Check reads the cited lines from the file under root and compares them with the quote
// after normalizing line endings. It returns a *MismatchError when they differ, and a
// plain error for a path that leaves root or a file it cannot read.
func Check(root string, citation Citation) (Fingerprint, error) {
	if citation.StartLine < 1 || citation.EndLine < citation.StartLine {
		return Fingerprint{}, fmt.Errorf("Line range %d-%d is invalid", citation.StartLine, citation.EndLine)
	}
	file, err := containedFile(root, citation.Path)
	if err != nil {
		return Fingerprint{}, err
	}
	lines, info, err := readLines(file, citation.Path, citation.StartLine, citation.EndLine)
	if err != nil {
		return Fingerprint{}, err
	}
	if lines != normalize(citation.Excerpt) {
		return Fingerprint{}, &MismatchError{Path: citation.Path, StartLine: citation.StartLine, EndLine: citation.EndLine, Actual: lines}
	}
	return Fingerprint{LinesSHA256: digest(lines), FileSize: info.Size(), FileModified: info.ModTime().UnixNano()}, nil
}

// Fresh reports whether the cited lines under root still hash to fingerprint. A file
// with the same size and modification time counts as fresh without a read. When the
// file changed but the lines did not, it returns the refreshed fingerprint and true.
func Fresh(root, path string, startLine, endLine int, fingerprint Fingerprint) (Fingerprint, bool) {
	file, err := containedFile(root, path)
	if err != nil {
		return fingerprint, false
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() {
		return fingerprint, false
	}
	if info.Size() == fingerprint.FileSize && info.ModTime().UnixNano() == fingerprint.FileModified {
		return fingerprint, true
	}
	lines, info, err := readLines(file, path, startLine, endLine)
	if err != nil || digest(lines) != fingerprint.LinesSHA256 {
		return fingerprint, false
	}
	return Fingerprint{LinesSHA256: fingerprint.LinesSHA256, FileSize: info.Size(), FileModified: info.ModTime().UnixNano()}, true
}

// containedFile resolves a relative path under root, following every symbolic link, and
// refuses a path that resolves outside root.
func containedFile(root, relative string) (string, error) {
	if relative == "" || strings.HasPrefix(relative, "/") || strings.ContainsRune(relative, '\x00') {
		return "", fmt.Errorf("Path %q must be relative to the repository root", relative)
	}
	realRoot, err := paths.RealPath(root, true)
	if err != nil {
		return "", fmt.Errorf("Repository root %s is not readable", root)
	}
	resolved, err := paths.RealPath(filepath.Join(realRoot, relative), true)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("File not found: %s", relative)
	}
	if err != nil {
		return "", fmt.Errorf("Path %q is not readable", relative)
	}
	if !strings.HasPrefix(resolved, strings.TrimSuffix(realRoot, "/")+"/") {
		return "", fmt.Errorf("Path %q resolves outside the repository root", relative)
	}
	return resolved, nil
}

// readLines returns 1-based lines startLine..endLine of a regular file joined with "\n".
func readLines(file, relative string, startLine, endLine int) (string, os.FileInfo, error) {
	handle, err := os.Open(file)
	if err != nil {
		return "", nil, fmt.Errorf("File not readable: %s", relative)
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("Path is not a regular file: %s", relative)
	}
	if info.Size() > MaxFileBytes {
		return "", nil, fmt.Errorf("File %s is larger than %d bytes", relative, MaxFileBytes)
	}
	data, err := io.ReadAll(io.LimitReader(handle, MaxFileBytes+1))
	if err != nil {
		return "", nil, err
	}
	text := normalize(string(data))
	var lines []string
	if text != "" {
		lines = strings.Split(text, "\n")
	}
	if endLine > len(lines) {
		return "", nil, &MismatchError{Path: relative, StartLine: startLine, EndLine: endLine}
	}
	return strings.Join(lines[startLine-1:endLine], "\n"), info, nil
}

// normalize converts CRLF to LF and drops one trailing newline.
func normalize(text string) string {
	return strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
}

// digest returns the lowercase hex SHA-256 of text.
func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
