package approval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConfigEnrollsResolvedProjectFolders(t *testing.T) {
	project, _ := filepath.EvalSymlinks(t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(project, "escape"))
	os.Mkdir(filepath.Join(project, "sub"), 0o700)
	data := `{"enabled":true,"slack":{"app_id":"A0TESTAPP1","team_id":"T0TESTTEAM","approver_user_id":"U0APPROVER"},
		"projects":["` + link + `"],"providers":{"codex":{"enabled":true}}}`
	config, err := parseConfig([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if config.ProjectFor(filepath.Join(project, "sub")) != project {
		t.Fatal("a subfolder of the enrolled project is not enrolled")
	}
	if config.ProjectFor(filepath.Join(project, "escape")) != "" {
		t.Fatal("a symbolic link out of the project is enrolled")
	}
	if config.Hold(ProviderCodex) != defaultHoldCodex || config.Hold(ProviderClaude) != 0 {
		t.Fatalf("holds codex=%s claude=%s", config.Hold(ProviderCodex), config.Hold(ProviderClaude))
	}
}

func TestConfigRejectsIncompleteSettings(t *testing.T) {
	project := t.TempDir()
	cases := map[string]string{
		"no approver": `{"enabled":true,"slack":{"app_id":"A0TESTAPP1","team_id":"T0TESTTEAM"},"projects":["` + project + `"]}`,
		"no project":  `{"enabled":true,"slack":{"app_id":"A0TESTAPP1","team_id":"T0TESTTEAM","approver_user_id":"U0APPROVER"},"projects":[]}`,
		"long hold": `{"enabled":true,"slack":{"app_id":"A0TESTAPP1","team_id":"T0TESTTEAM","approver_user_id":"U0APPROVER"},"projects":["` + project +
			`"],"providers":{"claude":{"enabled":true,"hold_seconds":3600}}}`,
		"unknown field": `{"enabled":true,"slack":{"app_id":"A0TESTAPP1","team_id":"T0TESTTEAM","approver_user_id":"U0APPROVER"},"projects":["` + project + `"],"extra":1}`,
	}
	for name, data := range cases {
		if _, err := parseConfig([]byte(data)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if MaxHold != 5*time.Minute {
		t.Fatal("cards must expire within five minutes")
	}
}

func TestTokenFileErrorsNeverShowTheTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), TokensFile)
	os.WriteFile(path, []byte(`{"app_token":"xoxb-wrong-secret","bot_token":"xapp-wrong-secret"}`), 0o600)
	_, err := LoadTokens(path)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("got %v", err)
	}
	os.Chmod(path, 0o644)
	if _, err := LoadTokens(path); err == nil {
		t.Fatal("a token file readable by others was accepted")
	}
}
