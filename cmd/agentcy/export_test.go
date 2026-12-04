package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exportConversationID = "0123456789abcdef01234567"

// exportIndex returns an index.md whose frontmatter names the conversation.
func exportIndex(conversation string) string {
	return "---\ntype: index\n" + exportConversationKey + ": " + conversation + "\n---\n# Index\n"
}

// exportOperator answers operator_export with a canned file list.
type exportOperator struct {
	files   []exportFile
	failure error
	bodies  []string
}

// Call records the request and fills the result.
func (fake *exportOperator) Call(_ context.Context, _ string, request any, result any) error {
	body, _ := json.Marshal(request)
	fake.bodies = append(fake.bodies, string(body))
	if fake.failure != nil {
		return fake.failure
	}
	encoded, _ := json.Marshal(exportResult{Conversation: exportConversationID, Files: fake.files})
	return json.Unmarshal(encoded, result)
}

func goodFiles() []exportFile {
	return []exportFile{
		{Path: "index.md", Content: exportIndex(exportConversationID)},
		{Path: "log.md", Content: "# Log\n"},
		{Path: "transcript/001.md", Content: "hello\n"},
	}
}

func runExportTest(t *testing.T, fake *exportOperator, out string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	options := exportOptions{directory: "/work", conversation: exportConversationID, out: out}
	status := exportConversation(context.Background(), fake, options, &stdout, &stderr)
	return status, stdout.String(), stderr.String()
}

func assertEmptyFolder(t *testing.T, folder string) {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) != 0 {
		t.Fatalf("folder %s has entries %v, error %v", folder, entries, err)
	}
}

func TestExportWritesEveryFile(t *testing.T) {
	out := filepath.Join(t.TempDir(), "new", "bundle")
	fake := &exportOperator{files: goodFiles()}
	status, stdout, stderr := runExportTest(t, fake, out)
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	for _, file := range goodFiles() {
		content, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(file.Path)))
		if err != nil || string(content) != file.Content {
			t.Errorf("%s: content %q, error %v", file.Path, content, err)
		}
	}
	if !strings.Contains(stdout, out) || !strings.Contains(stdout, "3 files") {
		t.Errorf("stdout = %q", stdout)
	}
	if strings.Contains(stdout, "earlier export") {
		t.Errorf("stdout mentions an earlier export: %q", stdout)
	}
	if want := `{"directory":"/work","conversation":"` + exportConversationID + `","stream":true}`; fake.bodies[0] != want {
		t.Errorf("request = %s", fake.bodies[0])
	}
	if entries, _ := os.ReadDir(out); len(entries) != 3 {
		t.Errorf("leftover entries in the folder: %v", entries)
	}
}

func TestExportRefusesBadPathsAndWritesNothing(t *testing.T) {
	for _, bad := range []string{"../x", "/abs", "a/../../b", `a\b`, "", "a//b", "./a", "a/\x00b", ".git/hooks/pre-commit", "a/.hidden"} {
		out := t.TempDir()
		files := append(goodFiles(), exportFile{Path: bad, Content: "x"})
		status, _, stderr := runExportTest(t, &exportOperator{files: files}, out)
		if status != 1 || !strings.Contains(stderr, "bad file path") {
			t.Errorf("%q: status %d, stderr %q", bad, status, stderr)
		}
		assertEmptyFolder(t, out)
	}
}

func TestExportRefusesAFileInsideAFilePath(t *testing.T) {
	out := t.TempDir()
	files := append(goodFiles(), exportFile{Path: "log.md/inner.md", Content: "x"})
	if status, _, _ := runExportTest(t, &exportOperator{files: files}, out); status != 1 {
		t.Fatalf("status = %d", status)
	}
	assertEmptyFolder(t, out)
}

func TestExportRefusesAForeignNonEmptyFolder(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, _, stderr := runExportTest(t, &exportOperator{files: goodFiles()}, out)
	if status != 1 || !strings.Contains(stderr, "not empty") {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "log.md")); err == nil {
		t.Error("export wrote into a foreign folder")
	}
}

func TestExportRefusesAnIndexOfAnotherConversation(t *testing.T) {
	out := t.TempDir()
	other := exportIndex("ffffffffffffffffffffffff")
	if err := os.WriteFile(filepath.Join(out, "index.md"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runExportTest(t, &exportOperator{files: goodFiles()}, out); status != 1 {
		t.Fatalf("status = %d", status)
	}
}

func TestExportOverwritesAPreviousExportAndKeepsStaleFiles(t *testing.T) {
	out := t.TempDir()
	quoted := "---\n" + exportConversationKey + ": \"" + exportConversationID + "\"\n---\nold\n"
	for name, content := range map[string]string{"index.md": quoted, "log.md": "old log", "stale.md": "stale"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	status, stdout, stderr := runExportTest(t, &exportOperator{files: goodFiles()}, out)
	if status != 0 {
		t.Fatalf("status %d, stderr %q", status, stderr)
	}
	if content, _ := os.ReadFile(filepath.Join(out, "log.md")); string(content) != "# Log\n" {
		t.Errorf("log.md = %q", content)
	}
	if _, err := os.Stat(filepath.Join(out, "stale.md")); err != nil {
		t.Error("stale file was deleted")
	}
	if !strings.Contains(stdout, "earlier export") {
		t.Errorf("stdout lacks the stale-file notice: %q", stdout)
	}
}

func TestExportRefusesASymlinkedTargetFolder(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runExportTest(t, &exportOperator{files: goodFiles()}, link); status != 1 {
		t.Fatalf("status = %d", status)
	}
	assertEmptyFolder(t, real)
}

func TestExportRefusesASymlinkedSubfolder(t *testing.T) {
	outside := t.TempDir()
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "index.md"), []byte(exportIndex(exportConversationID)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out, "transcript")); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runExportTest(t, &exportOperator{files: goodFiles()}, out); status != 1 {
		t.Fatalf("status = %d", status)
	}
	assertEmptyFolder(t, outside)
}

func TestExportRefusesASymlinkedTargetFile(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "index.md"), []byte(exportIndex(exportConversationID)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out, "log.md")); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runExportTest(t, &exportOperator{files: goodFiles()}, out); status != 1 {
		t.Fatalf("status = %d", status)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Error("export wrote through a symlink")
	}
}

func TestExportReportsACoreError(t *testing.T) {
	out := t.TempDir()
	status, stdout, stderr := runExportTest(t, &exportOperator{failure: errors.New("Conversation not found")}, out)
	if status != 1 || stdout != "" || !strings.Contains(stderr, "Conversation not found") {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	assertEmptyFolder(t, out)
}

func TestParseExportArguments(t *testing.T) {
	folder := t.TempDir()
	t.Chdir(folder)
	for _, arguments := range [][]string{
		{exportConversationID, "--out", "bundle"},
		{"--out", "bundle", exportConversationID},
		{"--out=bundle", exportConversationID},
	} {
		options, err := parseExportArguments(arguments)
		if err != nil || options.conversation != exportConversationID || filepath.Base(options.out) != "bundle" || !filepath.IsAbs(options.out) {
			t.Errorf("%v: options %+v, error %v", arguments, options, err)
		}
	}
}

func TestParseExportArgumentsRejectsBadInput(t *testing.T) {
	for _, arguments := range [][]string{
		{exportConversationID},
		{exportConversationID, "--out", ""},
		{"--out", "bundle"},
		{"short", "--out", "bundle"},
		{strings.ToUpper(exportConversationID), "--out", "bundle"},
		{exportConversationID, exportConversationID, "--out", "bundle"},
		{exportConversationID, "--out", "bundle", "--workspace", "/x"},
	} {
		if _, err := parseExportArguments(arguments); err == nil {
			t.Errorf("%v accepted", arguments)
		}
	}
}

// TestExportConflictKeepsTheOldBundle verifies that a late conflict leaves the index intact.
func TestExportConflictKeepsTheOldBundle(t *testing.T) {
	out := t.TempDir()
	oldIndex := exportIndex(exportConversationID) + "Old contents\n"
	if err := os.WriteFile(filepath.Join(out, "index.md"), []byte(oldIndex), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(out, "log.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := runExportTest(t, &exportOperator{files: goodFiles()}, out); status != 1 {
		t.Fatalf("status = %d, want failure", status)
	}
	index, err := os.ReadFile(filepath.Join(out, "index.md"))
	if err != nil || string(index) != oldIndex {
		t.Fatalf("index changed after the failed refresh: %q, %v", index, err)
	}
}
