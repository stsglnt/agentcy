package main

import (
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// teamsFilename is the name of the saved teams file inside the data directory.
const teamsFilename = "teams.json"

// The limits of the saved teams file.
const (
	maxTeams      = 32
	maxTeamsBytes = 65_536
)

// The errors of the saved teams store. None of them repeats the file content.
var (
	errTeamsInvalid  = errors.New("the saved teams file is not valid")
	errTeamsUnsafe   = errors.New("the saved teams file must be a private file with mode 0600")
	errTeamsDisabled = errors.New("saved teams are not available")
)

// savedWorker is one worker of a saved team. An empty Plugin means the worker joins by
// pasted prompt.
type savedWorker struct {
	Name   string
	Plugin string
}

// savedTeam is a lead name and its workers, in form order.
type savedTeam struct {
	Lead    string
	Workers []savedWorker
}

// teamBook is the content of teams.json: the saved teams by name and the default team's
// name ("" for none).
type teamBook struct {
	Default string
	Teams   map[string]savedTeam
}

// newTeamBook returns an empty book.
func newTeamBook() *teamBook {
	return &teamBook{Teams: map[string]savedTeam{}}
}

// cloneBook returns an independent copy of book, so a caller cannot change the cached
// value of the loader.
func cloneBook(book *teamBook) *teamBook {
	copied := &teamBook{Default: book.Default, Teams: make(map[string]savedTeam, len(book.Teams))}
	for name, team := range book.Teams {
		copied.Teams[name] = savedTeam{Lead: team.Lead, Workers: slices.Clone(team.Workers)}
	}
	return copied
}

// teamNames returns the names of the saved teams in sorted order, for stable display.
func teamNames(book *teamBook) []string {
	names := make([]string, 0, len(book.Teams))
	for name := range book.Teams {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// teamStore reads and writes teams.json. A store with an empty path is disabled: load
// gives an empty book and save returns errTeamsDisabled.
type teamStore struct {
	path string
	file *paths.PrivateConfigFile[*teamBook]
}

// newTeamStore returns the store of teams.json inside dataDir. An empty dataDir gives a
// disabled store.
func newTeamStore(dataDir string) teamStore {
	if dataDir == "" {
		return teamStore{}
	}
	path := filepath.Join(dataDir, teamsFilename)
	return teamStore{
		path: path,
		file: paths.NewPrivateConfigFile(path, maxTeamsBytes, errTeamsUnsafe, errTeamsInvalid, parseTeams),
	}
}

// load returns a copy of the saved teams. A disabled store or a missing file gives an
// empty book.
func (store teamStore) load() (*teamBook, error) {
	if store.path == "" {
		return newTeamBook(), nil
	}
	book, err := store.file.Load()
	if err != nil {
		return nil, err
	}
	if book == nil {
		return newTeamBook(), nil
	}
	return cloneBook(book), nil
}

// save replaces teams.json with book, private to the user. It refuses a book that load
// would reject, so the file stays readable.
func (store teamStore) save(book *teamBook) error {
	if store.path == "" {
		return errTeamsDisabled
	}
	if book == nil {
		return errTeamsInvalid
	}
	data := []byte(encodeTeams(book).Indented() + "\n")
	if _, err := parseTeams(data); err != nil {
		return err
	}
	return paths.WritePrivateFile(store.path, data)
}

// encodeTeams returns book as JSON, with the teams in sorted order. A worker without a
// plugin has no "plugin" member.
func encodeTeams(book *teamBook) wire.Value {
	teams := wire.NewObject()
	for _, name := range teamNames(book) {
		team := book.Teams[name]
		workers := make([]wire.Value, 0, len(team.Workers))
		for _, worker := range team.Workers {
			entry := wire.NewObject()
			entry.Set("name", wire.TextValue(worker.Name))
			if worker.Plugin != "" {
				entry.Set("plugin", wire.TextValue(worker.Plugin))
			}
			workers = append(workers, entry)
		}
		entry := wire.NewObject()
		entry.Set("lead", wire.TextValue(team.Lead))
		entry.Set("workers", wire.ListValue(workers))
		teams.Set(name, entry)
	}
	document := wire.NewObject()
	document.Set("default", wire.TextValue(book.Default))
	document.Set("teams", teams)
	return document
}

// parseTeams validates the content of teams.json: an object with only "default" and
// "teams", at most maxTeams teams, and a default that names a saved team or is empty.
// Every problem returns errTeamsInvalid.
func parseTeams(data []byte) (*teamBook, error) {
	if len(data) > maxTeamsBytes {
		return nil, errTeamsInvalid
	}
	document, err := wire.Parse(data)
	if err != nil || !document.OnlyKnownFields("default", "teams") {
		return nil, errTeamsInvalid
	}
	book := newTeamBook()
	if entry, found := document.Get("default"); found {
		if entry.Kind != wire.String {
			return nil, errTeamsInvalid
		}
		book.Default = entry.Text
	}
	if table, found := document.Get("teams"); found {
		teams, valid := parseTeamTable(table)
		if !valid {
			return nil, errTeamsInvalid
		}
		book.Teams = teams
	}
	if _, found := book.Teams[book.Default]; book.Default != "" && !found {
		return nil, errTeamsInvalid
	}
	return book, nil
}

// parseTeamTable validates the "teams" object: at most maxTeams teams with valid names.
func parseTeamTable(table wire.Value) (map[string]savedTeam, bool) {
	if table.Kind != wire.Object || table.Len() > maxTeams {
		return nil, false
	}
	teams := make(map[string]savedTeam, table.Len())
	for _, name := range table.Keys() {
		entry, _ := table.Get(name)
		team, valid := parseTeam(entry)
		if !valid || !validName(name) {
			return nil, false
		}
		teams[name] = team
	}
	return teams, true
}

// parseTeam validates one team: a required lead name and at most maxWorkers workers,
// with names that checkNames accepts.
func parseTeam(value wire.Value) (savedTeam, bool) {
	team := savedTeam{Workers: []savedWorker{}}
	if !value.OnlyKnownFields("lead", "workers") {
		return team, false
	}
	lead, found := value.Get("lead")
	if !found || lead.Kind != wire.String || !validName(lead.Text) {
		return team, false
	}
	team.Lead = lead.Text
	names := []string{team.Lead}
	if workers, found := value.Get("workers"); found {
		if workers.Kind != wire.Array || len(workers.Items) > maxWorkers {
			return team, false
		}
		for _, item := range workers.Items {
			worker, valid := parseWorker(item)
			if !valid {
				return team, false
			}
			team.Workers = append(team.Workers, worker)
			names = append(names, worker.Name)
		}
	}
	return team, checkNames(names) == nil
}

// parseWorker validates one worker: a required name and an optional plugin name.
func parseWorker(value wire.Value) (savedWorker, bool) {
	var worker savedWorker
	if !value.OnlyKnownFields("name", "plugin") {
		return worker, false
	}
	name, found := value.Get("name")
	if !found || name.Kind != wire.String || !validName(name.Text) {
		return worker, false
	}
	worker.Name = name.Text
	if plugin, found := value.Get("plugin"); found {
		if plugin.Kind != wire.String || !validName(plugin.Text) {
			return worker, false
		}
		worker.Plugin = plugin.Text
	}
	return worker, true
}

// validName accepts 1 to maxNameLength code points without control characters, so a
// hand-edited file cannot put terminal escape sequences on the screen.
func validName(text string) bool {
	length := utf8.RuneCountInString(text)
	return length >= 1 && length <= maxNameLength && !strings.ContainsFunc(text, unicode.IsControl)
}
