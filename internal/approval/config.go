package approval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/witseko/agentcy/internal/paths"
)

// Files of the approval broker inside <data dir>/approvals.
const (
	Directory      = "approvals"
	ConfigFile     = "config.json"
	TokensFile     = "slack-tokens.json"
	SocketFile     = "approvals.sock"
	LockFile       = "broker.lock"
	DatabaseFile   = "approvals.sqlite3"
	maxConfigBytes = 64 << 10
)

// Hold bounds. A Claude Code hook waits beside the open desktop dialog, so it can hold
// for the whole card lifetime. A Codex hook holds back the desktop dialog until it
// returns, so its default is shorter.
const (
	MaxHold           = 5 * time.Minute
	defaultHoldClaude = 5 * time.Minute
	defaultHoldCodex  = 2 * time.Minute
	minHold           = 10 * time.Second
)

var (
	errConfigUnsafe  = errors.New("approval configuration must be a regular file owned by you with mode 0600")
	errConfigInvalid = errors.New("approval configuration is not valid")
	errTokensUnsafe  = errors.New("Slack token file must be a regular file owned by you with mode 0600")
	errTokensInvalid = errors.New("Slack token file is not valid")
	slackIDPattern   = regexp.MustCompile(`^[A-Z0-9]{5,20}$`)
)

// SlackIdentity names the one Slack installation and approver that may decide.
type SlackIdentity struct {
	AppID          string `json:"app_id"`
	TeamID         string `json:"team_id"`
	ApproverUserID string `json:"approver_user_id"`
}

// ProviderSettings enables one provider and sets how long its hook waits for Slack.
type ProviderSettings struct {
	Enabled     bool `json:"enabled"`
	HoldSeconds int  `json:"hold_seconds"`
}

// Config is the owner's approval configuration in <data dir>/approvals/config.json.
type Config struct {
	Enabled   bool                        `json:"enabled"`
	Machine   string                      `json:"machine"`
	Slack     SlackIdentity               `json:"slack"`
	Projects  []string                    `json:"projects"`
	Providers map[string]ProviderSettings `json:"providers"`
}

// Tokens are the Slack credentials in <data dir>/approvals/slack-tokens.json. Only the
// broker reads them; the hook process and provider environments never see them.
type Tokens struct {
	AppToken string `json:"app_token"`
	BotToken string `json:"bot_token"`
}

// Paths are the files of the broker in one data directory.
type Paths struct {
	Dir      string
	Config   string
	Tokens   string
	Socket   string
	Lock     string
	Database string
}

// PathsIn returns the broker files under dataDir, the directory paths.DataDir returns.
func PathsIn(dataDir string) Paths {
	dir := filepath.Join(dataDir, Directory)
	return Paths{
		Dir:      dir,
		Config:   filepath.Join(dir, ConfigFile),
		Tokens:   filepath.Join(dir, TokensFile),
		Socket:   filepath.Join(dir, SocketFile),
		Lock:     filepath.Join(dir, LockFile),
		Database: filepath.Join(dir, DatabaseFile),
	}
}

// LoadConfig reads and validates the configuration. A missing file is an error: the
// broker runs only after the owner enabled it.
func LoadConfig(path string) (Config, error) {
	file := paths.NewPrivateConfigFile(path, maxConfigBytes, errConfigUnsafe, errConfigInvalid, parseConfig)
	config, err := file.Load()
	if err != nil {
		return Config{}, err
	}
	if !config.Enabled {
		return Config{}, fmt.Errorf("approvals are not enabled in %s", path)
	}
	return config, nil
}

// parseConfig decodes and validates the configuration file.
func parseConfig(data []byte) (Config, error) {
	var config Config
	if err := decodeStrictJSON(data, &config); err != nil {
		return Config{}, fmt.Errorf("%w: %v", errConfigInvalid, err)
	}
	for _, id := range []string{config.Slack.AppID, config.Slack.TeamID, config.Slack.ApproverUserID} {
		if !slackIDPattern.MatchString(id) {
			return Config{}, fmt.Errorf("%w: slack app_id, team_id and approver_user_id are required", errConfigInvalid)
		}
	}
	if len(config.Projects) == 0 {
		return Config{}, fmt.Errorf("%w: enroll at least one project folder", errConfigInvalid)
	}
	for index, project := range config.Projects {
		resolved, err := paths.RealPath(project, true)
		if err != nil || !filepath.IsAbs(project) {
			return Config{}, fmt.Errorf("%w: project %q must be an existing absolute folder", errConfigInvalid, project)
		}
		config.Projects[index] = resolved
	}
	for name, settings := range config.Providers {
		if name != ProviderClaude && name != ProviderCodex {
			return Config{}, fmt.Errorf("%w: unknown provider %q", errConfigInvalid, name)
		}
		if settings.HoldSeconds != 0 && (settings.HoldSeconds < int(minHold/time.Second) || settings.HoldSeconds > int(MaxHold/time.Second)) {
			return Config{}, fmt.Errorf("%w: hold_seconds must be 10 to 300", errConfigInvalid)
		}
	}
	return config, nil
}

// LoadTokens reads the Slack tokens and checks their prefixes.
func LoadTokens(path string) (Tokens, error) {
	file := paths.NewPrivateConfigFile(path, maxConfigBytes, errTokensUnsafe, errTokensInvalid, parseTokens)
	tokens, err := file.Load()
	if err != nil {
		return Tokens{}, err
	}
	if tokens.AppToken == "" {
		return Tokens{}, fmt.Errorf("%w: %s is missing", errTokensInvalid, path)
	}
	return tokens, nil
}

// parseTokens decodes the token file. The error never includes the file content.
func parseTokens(data []byte) (Tokens, error) {
	var tokens Tokens
	if err := json.Unmarshal(data, &tokens); err != nil {
		return Tokens{}, errTokensInvalid
	}
	if !strings.HasPrefix(tokens.AppToken, "xapp-") || !strings.HasPrefix(tokens.BotToken, "xoxb-") {
		return Tokens{}, fmt.Errorf("%w: app_token must start with xapp- and bot_token with xoxb-", errTokensInvalid)
	}
	return tokens, nil
}

// Hold returns how long a hook of provider waits for a Slack decision, or zero when the
// provider is not enabled.
func (config Config) Hold(provider string) time.Duration {
	settings, found := config.Providers[provider]
	if !found || !settings.Enabled {
		return 0
	}
	if settings.HoldSeconds != 0 {
		return time.Duration(settings.HoldSeconds) * time.Second
	}
	if provider == ProviderCodex {
		return defaultHoldCodex
	}
	return defaultHoldClaude
}

// ProjectFor returns the enrolled project folder that holds cwd, or "" when none does.
// cwd is resolved first, so a symbolic link cannot point an enrolled path elsewhere.
func (config Config) ProjectFor(cwd string) string {
	resolved, err := paths.RealPath(cwd, true)
	if err != nil {
		return ""
	}
	for _, project := range config.Projects {
		if resolved == project || strings.HasPrefix(resolved, project+string(filepath.Separator)) {
			return project
		}
	}
	return ""
}

// decodeStrictJSON accepts a single value and rejects fields outside its schema.
func decodeStrictJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}
