package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFile writes content to root/relative, creating parent folders.
func writeFile(t *testing.T, root, relative, content string) string {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseResourceReadsLineRanges(t *testing.T) {
	cases := []struct {
		resource   string
		path       string
		start, end int
		found      bool
	}{
		{"internal/retry.go#L40", "internal/retry.go", 40, 40, true},
		{"internal/retry.go#L40-L52", "internal/retry.go", 40, 52, true},
		{"internal/retry.go", "internal/retry.go", 0, 0, false},
		{"internal/retry.go#L52-L40", "internal/retry.go", 0, 0, false},
		{"internal/retry.go#L0", "internal/retry.go", 0, 0, false},
		{"internal/retry.go#section", "internal/retry.go", 0, 0, false},
	}
	for _, test := range cases {
		path, start, end, found := ParseResource(test.resource)
		if path != test.path || start != test.start || end != test.end || found != test.found {
			t.Errorf("ParseResource(%q) = %q %d %d %v", test.resource, path, start, end, found)
		}
	}
}

func TestCheckAcceptsAMatchingQuoteAndRefusesAnother(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "retry.go", "package retry\r\n\nif !job.Idempotent {\n\treturn\n}\n")

	fingerprint, err := Check(root, Citation{Path: "retry.go", StartLine: 3, EndLine: 4, Excerpt: "if !job.Idempotent {\n\treturn\n"})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if fingerprint.LinesSHA256 == "" || fingerprint.FileSize == 0 {
		t.Fatalf("fingerprint = %+v", fingerprint)
	}

	_, err = Check(root, Citation{Path: "retry.go", StartLine: 3, EndLine: 3, Excerpt: "if job.Idempotent {"})
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) || mismatch.Actual != "if !job.Idempotent {" {
		t.Fatalf("mismatch = %v", err)
	}
	_, err = Check(root, Citation{Path: "retry.go", StartLine: 9, EndLine: 9, Excerpt: "x"})
	if !errors.As(err, &mismatch) || !strings.Contains(err.Error(), "has no lines 9-9") {
		t.Fatalf("short file = %v", err)
	}
}

func TestCheckRefusesPathsOutsideTheRoot(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	writeFile(t, parent, "secret.txt", "secret\n")
	writeFile(t, root, "inside.txt", "inside\n")
	if err := os.Symlink(filepath.Join(parent, "secret.txt"), filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../secret.txt", "link.txt", "/etc/hosts", "missing.txt"} {
		if _, err := Check(root, Citation{Path: path, StartLine: 1, EndLine: 1, Excerpt: "secret"}); err == nil {
			t.Errorf("Check(%q) passed", path)
		}
	}
}

func TestFreshNoticesChangedLinesOnly(t *testing.T) {
	root := t.TempDir()
	path := writeFile(t, root, "a.go", "one\ntwo\nthree\n")
	fingerprint, err := Check(root, Citation{Path: "a.go", StartLine: 2, EndLine: 2, Excerpt: "two"})
	if err != nil {
		t.Fatal(err)
	}
	if _, fresh := Fresh(root, "a.go", 2, 2, fingerprint); !fresh {
		t.Fatal("unchanged file is not fresh")
	}

	writeFile(t, root, "a.go", "one\ntwo\nthree\nfour\n")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	refreshed, fresh := Fresh(root, "a.go", 2, 2, fingerprint)
	if !fresh || refreshed.FileSize == fingerprint.FileSize {
		t.Fatalf("an edit outside the range: fresh %v refreshed %+v", fresh, refreshed)
	}

	writeFile(t, root, "a.go", "one\n2\nthree\nfour\n")
	if _, fresh := Fresh(root, "a.go", 2, 2, refreshed); fresh {
		t.Fatal("changed cited line is still fresh")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, fresh := Fresh(root, "a.go", 2, 2, refreshed); fresh {
		t.Fatal("deleted file is still fresh")
	}
}

func TestRepositoryRootFindsTheGitFolder(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := RepositoryRoot(nested); got != root {
		t.Fatalf("RepositoryRoot = %q, want %q", got, root)
	}
	plain := t.TempDir()
	if got := RepositoryRoot(plain); got != plain {
		t.Fatalf("RepositoryRoot without .git = %q, want %q", got, plain)
	}
}
