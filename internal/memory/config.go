package memory

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/wire"
)

// enrollmentConfigFile is the optional repo-root configuration file.
const enrollmentConfigFile = ".agentcy.json"

// enrollmentConfig mirrors the committed <repo_root>/.agentcy.json schema.
type enrollmentConfig struct {
	Entry          string   `json:"entry"`
	KnowledgePaths []string `json:"knowledge_paths"`
	Group          string   `json:"group"`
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

// validateGroupName checks the group of a .agentcy.json file, which does not pass
// through the wire decoder: at most wire.MaxRepoGroupLength characters and no control
// characters.
func validateGroupName(group string) error {
	if group == "" {
		return nil
	}
	if utf8.RuneCountInString(group) > wire.MaxRepoGroupLength {
		return validationErrorf(ErrInvalidInput, "Group name exceeds %d characters", wire.MaxRepoGroupLength)
	}
	if hasControlChar(group) {
		return validationErrorf(ErrInvalidInput, "Group name must not contain control characters")
	}
	return nil
}
