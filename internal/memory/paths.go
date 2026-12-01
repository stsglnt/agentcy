package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/paths"
)

// enrollmentConfigFile is the optional repo-root configuration file.
const enrollmentConfigFile = ".agentcy.json"

// enrollmentConfig mirrors the committed <repo_root>/.agentcy.json schema.
type enrollmentConfig struct {
	Entry          string   `json:"entry"`
	KnowledgePaths []string `json:"knowledge_paths"`
	Group          string   `json:"group"`
}

// canonicalRoot resolves rootPath strictly and verifies it is an existing directory.
func canonicalRoot(rootPath string) (string, error) {
	if strings.TrimSpace(rootPath) == "" || strings.ContainsRune(rootPath, '\x00') {
		return "", validationErrorf(ErrInvalidInput, "Repository root path must be a non-empty directory")
	}
	resolved, err := paths.RealPath(rootPath, true)
	if err != nil {
		return "", validationErrorf(ErrInvalidInput, "Repository root does not exist: %s", rootPath)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", validationErrorf(ErrInvalidInput, "Repository root must be a directory: %s", rootPath)
	}
	return resolved, nil
}

// ResolveContainedPath validates a repository-relative path and resolves all symbolic
// links using paths.RealPath, rejecting any path that escapes rootReal. When mustExist
// is true, every component must exist on disk; when false, missing trailing components
// are allowed while all existing prefixes and symlinks are strictly checked.
func ResolveContainedPath(rootReal, relPath string, mustExist bool) (string, string, error) {
	if err := validateRelativePathSyntax(relPath); err != nil {
		return "", "", err
	}
	// Concatenate raw components before RealPath so symlinks followed by ".." are
	// resolved component-by-component rather than lexically collapsed first.
	rawPath := rootReal + "/" + relPath
	if rootReal == "/" {
		rawPath = "/" + relPath
	}
	if err := checkExistingPrefixStrict(rootReal, rawPath); err != nil {
		return "", "", err
	}
	resolved, err := paths.RealPath(rawPath, mustExist)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", validationErrorf(ErrNotFound, "Path does not exist: %s", relPath)
		}
		return "", "", validationErrorf(ErrPathEscape, "Invalid path %q: %v", relPath, err)
	}
	if !isWithinRoot(rootReal, resolved) {
		return "", "", validationErrorf(ErrPathEscape, "Path %q resolves outside repository root", relPath)
	}
	cleanRel, err := relativeInsideRoot(rootReal, resolved, relPath)
	if err != nil {
		return "", "", err
	}
	return resolved, cleanRel, nil
}

// relativeInsideRoot computes the forward-slash relative path from rootReal to resolved
// and rejects root-self or parent-escape results.
func relativeInsideRoot(rootReal, resolved, rawRel string) (string, error) {
	cleanRel, err := filepath.Rel(rootReal, resolved)
	if err != nil || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return "", validationErrorf(ErrPathEscape, "Path %q resolves outside repository root", rawRel)
	}
	return filepath.ToSlash(cleanRel), nil
}

// validateRelativePathSyntax rejects empty, absolute, overly long, or control-character paths.
func validateRelativePathSyntax(relPath string) error {
	if relPath == "" {
		return validationErrorf(ErrInvalidInput, "Path must not be empty")
	}
	if utf8.RuneCountInString(relPath) > maxPathRunes {
		return validationErrorf(ErrInvalidInput, "Path exceeds %d characters", maxPathRunes)
	}
	if hasControlChar(relPath) {
		return validationErrorf(ErrInvalidInput, "Path must not contain control characters")
	}
	if strings.HasPrefix(relPath, "/") || filepath.IsAbs(relPath) {
		return validationErrorf(ErrPathEscape, "Path %q must be relative to repository root", relPath)
	}
	return nil
}

// checkExistingPrefixStrict walks from rawPath up toward rootReal until an existing
// filesystem entry is found, verifying that strict RealPath succeeds (catching symlink
// loops and non-directory intermediates even when the leaf does not exist yet).
func checkExistingPrefixStrict(rootReal, rawPath string) error {
	candidate := rawPath
	for len(candidate) > len(rootReal) {
		if _, err := os.Lstat(candidate); err == nil {
			resolved, realErr := paths.RealPath(candidate, true)
			if realErr != nil {
				return checkDanglingLink(rootReal, candidate, realErr)
			}
			if !isWithinRoot(rootReal, resolved) {
				return validationErrorf(ErrPathEscape, "Path resolves outside repository root")
			}
			return nil
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			break
		}
		candidate = parent
	}
	return nil
}

// checkDanglingLink distinguishes a dangling symlink whose target escapes root from a
// symlink loop or non-directory error.
func checkDanglingLink(rootReal, candidate string, realErr error) error {
	if !errors.Is(realErr, os.ErrNotExist) {
		return validationErrorf(ErrPathEscape, "Path contains an invalid symlink or non-directory component")
	}
	resolved, err := paths.RealPath(candidate, false)
	if err != nil || !isWithinRoot(rootReal, resolved) {
		return validationErrorf(ErrPathEscape, "Path resolves outside repository root")
	}
	return nil
}

// isWithinRoot reports whether resolved is equal to or nested inside rootReal.
func isWithinRoot(rootReal, resolved string) bool {
	if resolved == rootReal {
		return true
	}
	if rootReal == "/" {
		return strings.HasPrefix(resolved, "/")
	}
	return strings.HasPrefix(resolved, rootReal+"/")
}

// IsEnrolledPath reports whether targetRel resolves inside rootReal and is covered by
// one of enrolledPaths (either exact match or inside an enrolled directory).
func IsEnrolledPath(rootReal string, enrolledPaths []string, targetRel string) (string, string, error) {
	targetAbs, cleanRel, err := ResolveContainedPath(rootReal, targetRel, false)
	if err != nil {
		return "", "", err
	}
	for _, enrolled := range enrolledPaths {
		enrolledAbs, _, err := ResolveContainedPath(rootReal, enrolled, false)
		if err != nil {
			continue
		}
		if targetAbs == enrolledAbs || strings.HasPrefix(targetAbs, enrolledAbs+"/") {
			return targetAbs, cleanRel, nil
		}
	}
	return "", "", validationErrorf(ErrNotEnrolled, "Target path %q is outside enrolled knowledge locations", targetRel)
}

// loadEnrollmentConfig reads optional <rootReal>/.agentcy.json and validates all paths
// against rootReal. When absent, it returns the default entry doc and knowledge paths.
func loadEnrollmentConfig(rootReal string) (enrollmentConfig, error) {
	defaults := enrollmentConfig{
		Entry:          DefaultEntryDoc,
		KnowledgePaths: []string{DefaultEntryDoc, DefaultDocsDir},
	}
	configPath := filepath.Join(rootReal, enrollmentConfigFile)
	if _, err := os.Lstat(configPath); errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	resolvedCfg, _, err := ResolveContainedPath(rootReal, enrollmentConfigFile, true)
	if err != nil {
		return enrollmentConfig{}, err
	}
	data, err := readBoundedFile(resolvedCfg, maxConfigBytes)
	if err != nil {
		return enrollmentConfig{}, validationErrorf(ErrInvalidInput, "Unable to read %s: %v", enrollmentConfigFile, err)
	}
	cfg, err := decodeEnrollmentJSON(data, defaults)
	if err != nil {
		return enrollmentConfig{}, err
	}
	return validateEnrollmentConfig(rootReal, cfg)
}

// decodeEnrollmentJSON parses .agentcy.json strictly and fills omitted fields with defaults.
func decodeEnrollmentJSON(data []byte, defaults enrollmentConfig) (enrollmentConfig, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var parsed enrollmentConfig
	if err := decoder.Decode(&parsed); err != nil {
		return enrollmentConfig{}, validationErrorf(ErrInvalidInput, "Invalid %s: %v", enrollmentConfigFile, err)
	}
	if parsed.Entry == "" {
		parsed.Entry = defaults.Entry
	}
	if len(parsed.KnowledgePaths) == 0 {
		parsed.KnowledgePaths = defaults.KnowledgePaths
	}
	parsed.Group = strings.TrimSpace(parsed.Group)
	return parsed, nil
}

// validateEnrollmentConfig verifies that entry, knowledge_paths, and group are safe and
// stay strictly inside rootReal.
func validateEnrollmentConfig(rootReal string, cfg enrollmentConfig) (enrollmentConfig, error) {
	if err := validateGroupName(cfg.Group); err != nil {
		return enrollmentConfig{}, err
	}
	_, cleanEntry, err := ResolveContainedPath(rootReal, cfg.Entry, false)
	if err != nil {
		return enrollmentConfig{}, err
	}
	seen := make(map[string]bool, len(cfg.KnowledgePaths))
	cleaned := make([]string, 0, len(cfg.KnowledgePaths))
	for _, raw := range cfg.KnowledgePaths {
		_, cleanPath, err := ResolveContainedPath(rootReal, raw, false)
		if err != nil {
			return enrollmentConfig{}, err
		}
		if !seen[cleanPath] {
			seen[cleanPath] = true
			cleaned = append(cleaned, cleanPath)
		}
	}
	cfg.Entry = cleanEntry
	cfg.KnowledgePaths = cleaned
	return cfg, nil
}

// readBoundedFile reads a regular file up to maxBytes, refusing larger files or
// non-regular files.
func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, validationErrorf(ErrInvalidInput, "Path is not a regular file")
	}
	if info.Size() > maxBytes {
		return nil, validationErrorf(ErrInvalidInput, "File exceeds maximum size of %d bytes", maxBytes)
	}
	limited := io.LimitReader(file, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, validationErrorf(ErrInvalidInput, "File exceeds maximum size of %d bytes", maxBytes)
	}
	return data, nil
}

// validateGroupName checks group length and rejects control characters.
func validateGroupName(group string) error {
	if group == "" {
		return nil
	}
	if utf8.RuneCountInString(group) > maxGroupRunes {
		return validationErrorf(ErrInvalidInput, "Group name exceeds %d characters", maxGroupRunes)
	}
	if hasControlChar(group) {
		return validationErrorf(ErrInvalidInput, "Group name must not contain control characters")
	}
	return nil
}

// hasControlChar reports whether text contains ASCII control characters or Unicode
// control/format characters.
func hasControlChar(text string) bool {
	for _, r := range text {
		if r < 0x20 || r == 0x7f || unicode.Is(unicode.Cc, r) {
			return true
		}
	}
	return false
}
