package main

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestUmaskIsSetAtStart(t *testing.T) {
	previous := syscall.Umask(0o022)
	defer syscall.Umask(previous)
	run([]string{"--version"})
	if current := syscall.Umask(0o022); current != 0o077 {
		t.Errorf("umask = %o, want 077", current)
	}
}

func TestHTTPTokenLeavesTheEnvironmentBeforeAnythingStarts(t *testing.T) {
	t.Setenv("AGENTCY_HTTP_TOKEN", "e2e-access-token-00000000000000000000000000000000")
	if status := run([]string{"--http", "0"}); status != exitUsage {
		t.Errorf("status = %d, want %d", status, exitUsage)
	}
	if _, found := os.LookupEnv("AGENTCY_HTTP_TOKEN"); found {
		t.Error("the access token is still in the environment")
	}
}

func TestFreshWorkerRemovesTheJoinCodeFromTheEnvironment(t *testing.T) {
	t.Setenv("AGENTCY_FRESH_JOIN_CODE", "secret-code")
	if status := run([]string{"fresh-worker", filepath.Join(t.TempDir(), "missing")}); status != 1 {
		t.Errorf("status = %d, want 1", status)
	}
	if _, found := os.LookupEnv("AGENTCY_FRESH_JOIN_CODE"); found {
		t.Error("the join code is still in the environment")
	}
}

func TestPublicHostNeedsHTTP(t *testing.T) {
	if status := run([]string{"--http-public-host", "bridge.example.com"}); status != exitUsage {
		t.Errorf("status = %d, want %d", status, exitUsage)
	}
}

func TestShimOptionsNeedNoWorkspace(t *testing.T) {
	options, err := parseShimOptions([]string{"--http", "8765"}, io.Discard)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !options.httpSet {
		t.Errorf("options = %+v", options)
	}
}

func TestShimRejectsTheRemovedWorkspaceFlag(t *testing.T) {
	for _, arguments := range [][]string{
		{"--workspace", "/project"}, {"--workspace=/project"}, {"-workspace", "/project"}, {"--http", "0", "--workspace", ""},
	} {
		if _, err := parseShimOptions(arguments, io.Discard); err == nil || err.Error() != workspaceFlagRemoved {
			t.Errorf("%v: error %v", arguments, err)
		}
	}
	if status := run([]string{"--workspace", t.TempDir()}); status != exitUsage {
		t.Errorf("status = %d, want %d", status, exitUsage)
	}
}

func TestRecordedDirectoryDropsTheRoot(t *testing.T) {
	cases := []struct {
		directory string
		want      string
	}{
		{"/", ""},
		{"/work/project", "/work/project"},
	}
	for _, c := range cases {
		if got := recordedDirectory(c.directory); got != c.want {
			t.Errorf("recordedDirectory(%q) = %q, want %q", c.directory, got, c.want)
		}
	}
}

func TestParsePortAcceptsOnlyDecimalIntegers(t *testing.T) {
	for _, value := range []string{"8765", "1", "70000"} {
		if _, err := parsePort(value); err != nil {
			t.Errorf("%q: %v", value, err)
		}
	}
	for _, value := range []string{"", "x", "80x", "0x10"} {
		if _, err := parsePort(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}
