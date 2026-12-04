package export

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"testing"
)

// This file checks a rendered bundle against OKF v0.3 sections 3, 4, 5, 8, 9 and 11.
//
// The renderer writes frontmatter in a fixed YAML 1.2 subset: a block mapping whose keys
// are plain identifiers and whose values are JSON (a JSON value is a YAML 1.2 flow node),
// or a key with a block sequence of JSON values. parseFrontmatter accepts exactly that
// subset and rejects anything else, so a file that passes is a valid YAML mapping.

var (
	frontmatterKeyPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	indexEntryPattern     = regexp.MustCompile(`^\* \[.+\]\(([^()\s]+)\) - .+$`)
	logDatePattern        = regexp.MustCompile(`^## (\d{4}-\d{2}-\d{2})$`)
	footnoteRefPattern    = regexp.MustCompile(`\[\^([a-z0-9-]+)\](:?)`)
	linkTargetPattern     = regexp.MustCompile(`\]\(([^()\s]+)\)`)
)

func TestFixtureBundleConformsToOKF(t *testing.T) {
	checkBundle(t, Render(fixtureConversation(), fixtureExportedAt))
}

func TestInjectedBodyStaysInsideItsFence(t *testing.T) {
	for _, file := range Render(fixtureConversation(), fixtureExportedAt) {
		if file.Path != "findings/m-8.md" {
			continue
		}
		fields, body, err := parseFrontmatter(file.Content)
		if err != nil {
			t.Fatal(err)
		}
		if fields["type"] != "Finding" || fields["title"] != "type: Injected" {
			t.Errorf("injected finding frontmatter = %v", fields)
		}
		for line := range strings.SplitSeq(body, "\n") {
			if line == "# Injected heading" && !strings.Contains(body, "````text\n---\ntype: Injected") {
				t.Errorf("the injected heading is outside a code block:\n%s", body)
			}
		}
	}
}

// checkBundle checks every file of a bundle.
func checkBundle(t *testing.T, files []File) {
	t.Helper()
	contents := map[string]string{}
	for _, file := range files {
		if strings.HasPrefix(file.Path, "/") || strings.Contains(file.Path, "..") || !strings.HasSuffix(file.Path, ".md") {
			t.Errorf("unsafe or non-Markdown path %q", file.Path)
		}
		contents[file.Path] = file.Content
	}
	anchors := transcriptAnchors(contents[transcriptPath])
	for _, file := range files {
		name := path.Base(file.Path)
		switch {
		case file.Path == "index.md":
			checkRootIndex(t, file.Content)
		case name == "index.md":
			checkNoFrontmatter(t, file)
			checkIndexBody(t, file.Path, file.Content)
		case name == "log.md":
			checkNoFrontmatter(t, file)
			checkLog(t, file.Content)
		case file.Path == transcriptPath:
			checkNoFrontmatter(t, file)
		default:
			checkConcept(t, file, anchors)
		}
		checkLinks(t, file, contents)
	}
}

// parseFrontmatter reads the frontmatter subset described at the top of this file and
// returns its values and the body after it.
func parseFrontmatter(content string) (map[string]any, string, error) {
	rest, found := strings.CutPrefix(content, "---\n")
	if !found {
		return nil, "", fmt.Errorf("no frontmatter")
	}
	block, body, found := strings.Cut(rest, "\n---\n")
	if !found {
		return nil, "", fmt.Errorf("unterminated frontmatter")
	}
	fields := map[string]any{}
	lines := strings.Split(block, "\n")
	for index := 0; index < len(lines); index++ {
		key, value, found := strings.Cut(lines[index], ":")
		if !found || !frontmatterKeyPattern.MatchString(key) {
			return nil, "", fmt.Errorf("line %q is not a plain key", lines[index])
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, "", fmt.Errorf("duplicate key %q", key)
		}
		if value != "" {
			decoded, err := decodeJSON(strings.TrimPrefix(value, " "))
			if err != nil {
				return nil, "", fmt.Errorf("key %q: %v", key, err)
			}
			fields[key] = decoded
			continue
		}
		var items []any
		for index+1 < len(lines) && strings.HasPrefix(lines[index+1], "  - ") {
			index++
			decoded, err := decodeJSON(strings.TrimPrefix(lines[index], "  - "))
			if err != nil {
				return nil, "", fmt.Errorf("item of %q: %v", key, err)
			}
			items = append(items, decoded)
		}
		if len(items) == 0 {
			return nil, "", fmt.Errorf("key %q has no value", key)
		}
		fields[key] = items
	}
	return fields, body, nil
}

// decodeJSON decodes one JSON value that must fill the whole text.
func decodeJSON(text string) (any, error) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("trailing text after JSON in %q", text)
	}
	return value, nil
}

// checkRootIndex checks the bundle metadata (section 8.1) and the listing.
func checkRootIndex(t *testing.T, content string) {
	t.Helper()
	fields, body, err := parseFrontmatter(content)
	if err != nil {
		t.Errorf("index.md: %v", err)
		return
	}
	if fields["okf_version"] != "0.3" {
		t.Errorf("index.md okf_version = %v", fields["okf_version"])
	}
	for _, key := range []string{"title", "description", "x-agentcy-conversation", "x-agentcy-exported-at"} {
		if _, isText := fields[key].(string); !isText {
			t.Errorf("index.md %s = %v, want a string", key, fields[key])
		}
	}
	if _, found := fields["type"]; found {
		t.Errorf("index.md has a type")
	}
	checkIndexBody(t, "index.md", strings.TrimPrefix(body, "\n"))
}

// checkNoFrontmatter checks that a reserved or reference file has no frontmatter.
func checkNoFrontmatter(t *testing.T, file File) {
	t.Helper()
	if strings.HasPrefix(file.Content, "---") {
		t.Errorf("%s starts with a frontmatter fence", file.Path)
	}
}

// checkIndexBody checks section 8: headed sections of "* [title](target) - description".
func checkIndexBody(t *testing.T, name, body string) {
	t.Helper()
	sections := 0
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		switch {
		case line == "":
		case strings.HasPrefix(line, "# "):
			sections++
		case sections > 0 && indexEntryPattern.MatchString(line):
		default:
			t.Errorf("%s: line %q is not a section heading or an entry", name, line)
		}
	}
	if sections == 0 {
		t.Errorf("%s has no section", name)
	}
}

// checkLog checks section 9: one title, then YYYY-MM-DD headings, newest first, each
// followed by list entries.
func checkLog(t *testing.T, content string) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "# ") {
		t.Errorf("log.md starts with %q", lines[0])
	}
	previous := ""
	for _, line := range lines[1:] {
		match := logDatePattern.FindStringSubmatch(line)
		switch {
		case line == "":
		case match != nil:
			if previous != "" && match[1] >= previous {
				t.Errorf("log.md date %s is not older than %s", match[1], previous)
			}
			previous = match[1]
		case previous != "" && strings.HasPrefix(line, "* "):
		default:
			t.Errorf("log.md line %q is not a date heading or an entry", line)
		}
	}
}

// uriSchemePattern matches a resource that starts with a URI scheme.
var uriSchemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]*:`)

// checkConcept checks a concept: a type, a generated actor, a footnote definition for
// every source, and a source and a definition for every footnote reference. A source that
// cites the transcript needs an author, a time and an anchor; any other source needs a
// URI with a scheme, such as repo: for a repository file, because OKF resolves a relative
// path from the concept's folder inside the bundle.
func checkConcept(t *testing.T, file File, anchors map[string]bool) {
	t.Helper()
	fields, body, err := parseFrontmatter(file.Content)
	if err != nil {
		t.Errorf("%s: %v", file.Path, err)
		return
	}
	if kind, _ := fields["type"].(string); kind == "" {
		t.Errorf("%s has no type", file.Path)
	}
	generated, _ := fields["generated"].(map[string]any)
	if by, _ := generated["by"].(string); by == "" {
		t.Errorf("%s has no generated.by", file.Path)
	}
	sources := map[string]bool{}
	items, _ := fields["sources"].([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		id, _ := entry["id"].(string)
		resource, _ := entry["resource"].(string)
		if anchor, cited := strings.CutPrefix(resource, "/"+transcriptPath+"#"); cited {
			if entry["author"] == "" || entry["last_modified"] == "" || !anchors[anchor] {
				t.Errorf("%s: malformed transcript source %v", file.Path, entry)
			}
		} else if !uriSchemePattern.MatchString(resource) {
			t.Errorf("%s: source %v is not a URI: OKF resolves a relative path inside the bundle", file.Path, entry)
		}
		sources[id] = true
	}
	references, definitions := map[string]bool{}, map[string]bool{}
	for _, match := range footnoteRefPattern.FindAllStringSubmatch(body, -1) {
		if match[2] == ":" {
			definitions[match[1]] = true
		} else {
			references[match[1]] = true
		}
	}
	for id := range references {
		if !sources[id] || !definitions[id] {
			t.Errorf("%s cites %s without a source (%v) or a definition (%v)", file.Path, id, sources[id], definitions[id])
		}
	}
	for id := range sources {
		if !definitions[id] {
			t.Errorf("%s has source %s without a footnote definition", file.Path, id)
		}
	}
}

// transcriptAnchors returns the message anchors of the transcript.
func transcriptAnchors(content string) map[string]bool {
	anchors := map[string]bool{}
	for line := range strings.SplitSeq(content, "\n") {
		if id, found := strings.CutPrefix(line, `<a id="`); found {
			anchors[strings.TrimSuffix(id, `"></a>`)] = true
		}
	}
	return anchors
}

// checkLinks checks that every relative link outside code blocks resolves to a file of the
// bundle or to a directory with an index.md.
func checkLinks(t *testing.T, file File, contents map[string]string) {
	t.Helper()
	inCode := false
	for line := range strings.SplitSeq(file.Content, "\n") {
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			continue
		}
		for _, match := range linkTargetPattern.FindAllStringSubmatch(line, -1) {
			target, _, _ := strings.Cut(match[1], "#")
			if target == "" {
				continue
			}
			resolved := path.Join(path.Dir(file.Path), target)
			if strings.HasSuffix(target, "/") {
				resolved += "/index.md"
			}
			if _, found := contents[resolved]; !found {
				t.Errorf("%s links to %s, which the bundle does not hold", file.Path, match[1])
			}
		}
	}
}
