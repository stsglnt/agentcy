package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const validTeams = `{
  "default": "Review trio",
  "teams": {
    "Review trio": {
      "lead": "Lead",
      "workers": [
        {"name": "Reviewer", "plugin": "codex"},
        {"name": "Tester"}
      ]
    }
  }
}`

// writeTeams writes content to teams.json in a new data directory with mode and
// returns the directory.
func writeTeams(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, teamsFilename)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestParseTeamsReadsValidBook(t *testing.T) {
	book, err := parseTeams([]byte(validTeams))
	if err != nil {
		t.Fatal(err)
	}
	want := &teamBook{
		Default: "Review trio",
		Teams: map[string]savedTeam{
			"Review trio": {
				Lead:    "Lead",
				Workers: []savedWorker{{Name: "Reviewer", Plugin: "codex"}, {Name: "Tester"}},
			},
		},
	}
	if !reflect.DeepEqual(book, want) {
		t.Errorf("book = %+v, want %+v", book, want)
	}
}

func TestParseTeamsRejectsBadContent(t *testing.T) {
	tooManyWorkers := make([]string, maxWorkers+1)
	for index := range tooManyWorkers {
		tooManyWorkers[index] = fmt.Sprintf(`{"name": "W%d"}`, index)
	}
	tooManyTeams := make([]string, maxTeams+1)
	for index := range tooManyTeams {
		tooManyTeams[index] = fmt.Sprintf(`"T%d": {"lead": "Lead"}`, index)
	}
	cases := []struct {
		name    string
		content string
	}{
		{"not JSON", `{not json`},
		{"unknown top field", `{"teams": {}, "extra": 1}`},
		{"unknown team field", `{"teams": {"A": {"lead": "Lead", "open": true}}}`},
		{"unknown worker field", `{"teams": {"A": {"lead": "Lead", "workers": [{"name": "W", "isolated": true}]}}}`},
		{"default names no team", `{"default": "B", "teams": {"A": {"lead": "Lead"}}}`},
		{"missing lead", `{"teams": {"A": {"workers": []}}}`},
		{"too many workers", `{"teams": {"A": {"lead": "Lead", "workers": [` + strings.Join(tooManyWorkers, ",") + `]}}}`},
		{"too many teams", `{"teams": {` + strings.Join(tooManyTeams, ",") + `}}`},
		{"duplicate names", `{"teams": {"A": {"lead": "Lead", "workers": [{"name": "Tester"}, {"name": "tester"}]}}}`},
		{"worker named like lead", `{"teams": {"A": {"lead": "Lead", "workers": [{"name": "Lead"}]}}}`},
		{"human name", `{"teams": {"A": {"lead": "Human"}}}`},
		{"empty worker name", `{"teams": {"A": {"lead": "Lead", "workers": [{"name": ""}]}}}`},
		{"long team name", `{"teams": {"` + strings.Repeat("a", maxNameLength+1) + `": {"lead": "Lead"}}}`},
		{"control character", `{"teams": {"A": {"lead": "Le\u001bad"}}}`},
		{"plugin index", `{"teams": {"A": {"lead": "Lead", "workers": [{"name": "W", "plugin": 1}]}}}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := parseTeams([]byte(testCase.content))
			if !errors.Is(err, errTeamsInvalid) {
				t.Errorf("err = %v, want errTeamsInvalid", err)
			}
		})
	}
}

func TestParseTeamsErrorEchoesNoInput(t *testing.T) {
	_, err := parseTeams([]byte(`{"teams": {"SecretTeam": {"lead": "Human"}}}`))
	if err == nil || strings.Contains(err.Error(), "SecretTeam") {
		t.Errorf("err = %v, want a fixed error without input", err)
	}
}

func TestTeamStoreRejectsGroupReadableFile(t *testing.T) {
	dataDir := writeTeams(t, validTeams, 0o640)
	_, err := newTeamStore(dataDir).load()
	if !errors.Is(err, errTeamsUnsafe) {
		t.Errorf("err = %v, want errTeamsUnsafe", err)
	}
}

func TestTeamStoreMissingFileGivesEmptyBook(t *testing.T) {
	book, err := newTeamStore(t.TempDir()).load()
	if err != nil {
		t.Fatal(err)
	}
	if book.Default != "" || len(book.Teams) != 0 {
		t.Errorf("book = %+v, want empty", book)
	}
}

func TestTeamStoreSaveThenLoadRoundTrips(t *testing.T) {
	dataDir := t.TempDir()
	store := newTeamStore(dataDir)
	book := &teamBook{
		Default: "Pair",
		Teams: map[string]savedTeam{
			"Pair":  {Lead: "Lead", Workers: []savedWorker{{Name: "Coder", Plugin: "claude"}}},
			"Solo":  {Lead: "Boss", Workers: []savedWorker{}},
			"Mixed": {Lead: "Lead", Workers: []savedWorker{{Name: "A", Plugin: "codex"}, {Name: "B"}}},
		},
	}
	if err := store.save(book); err != nil {
		t.Fatal(err)
	}
	loaded, err := newTeamStore(dataDir).load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, book) {
		t.Errorf("loaded = %+v, want %+v", loaded, book)
	}
	if names := teamNames(loaded); !reflect.DeepEqual(names, []string{"Mixed", "Pair", "Solo"}) {
		t.Errorf("teamNames = %v", names)
	}
}

func TestTeamStoreSavedFileHasMode0600(t *testing.T) {
	dataDir := t.TempDir()
	book := &teamBook{Teams: map[string]savedTeam{"A": {Lead: "Lead"}}}
	if err := newTeamStore(dataDir).save(book); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dataDir, teamsFilename))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestTeamStoreSaveRefusesInvalidBook(t *testing.T) {
	dataDir := t.TempDir()
	book := &teamBook{Default: "Missing", Teams: map[string]savedTeam{"A": {Lead: "Lead"}}}
	if err := newTeamStore(dataDir).save(book); !errors.Is(err, errTeamsInvalid) {
		t.Errorf("err = %v, want errTeamsInvalid", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, teamsFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an invalid book was written: %v", err)
	}
}

func TestTeamStoreLoadReturnsCopy(t *testing.T) {
	dataDir := writeTeams(t, validTeams, 0o600)
	store := newTeamStore(dataDir)
	first, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	first.Teams["Review trio"].Workers[0].Name = "Changed"
	delete(first.Teams, "Review trio")
	second, err := store.load()
	if err != nil {
		t.Fatal(err)
	}
	if second.Teams["Review trio"].Workers[0].Name != "Reviewer" {
		t.Errorf("a change to a loaded book reached the cache: %+v", second)
	}
}

func TestDisabledTeamStore(t *testing.T) {
	store := newTeamStore("")
	book, err := store.load()
	if err != nil || len(book.Teams) != 0 {
		t.Errorf("load = %+v, %v, want an empty book", book, err)
	}
	if err := store.save(book); !errors.Is(err, errTeamsDisabled) {
		t.Errorf("save err = %v, want errTeamsDisabled", err)
	}
}
