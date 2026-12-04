package export

import (
	"strconv"
	"strings"
)

// frontmatter builds one YAML frontmatter block. Keys come from this package only. Every
// string value goes through yamlString, and the nested values are JSON flow collections,
// which YAML 1.2 reads as flow mappings, so agent text cannot add keys or end the block.
type frontmatter struct {
	builder strings.Builder
}

// source is one OKF sources entry that cites a message in the transcript.
type source struct {
	id           string
	resource     string
	author       string
	lastModified string
}

// text adds a string value.
func (block *frontmatter) text(key, value string) {
	block.builder.WriteString(key + ": " + yamlString(value) + "\n")
}

// number adds an integer value.
func (block *frontmatter) number(key string, value int64) {
	block.builder.WriteString(key + ": " + strconv.FormatInt(value, 10) + "\n")
}

// null adds a null value.
func (block *frontmatter) null(key string) {
	block.builder.WriteString(key + ": null\n")
}

// generated adds the OKF generated mapping.
func (block *frontmatter) generated(by, at string) {
	block.builder.WriteString("generated: {\"by\": " + yamlString(by) + ", \"at\": " + yamlString(at) + "}\n")
}

// sources adds the OKF sources list, one flow mapping per entry. An empty list adds
// nothing.
func (block *frontmatter) sources(entries []source) {
	if len(entries) == 0 {
		return
	}
	block.builder.WriteString("sources:\n")
	for _, entry := range entries {
		block.builder.WriteString("  - {\"id\": " + yamlString(entry.id) +
			", \"resource\": " + yamlString(entry.resource) +
			", \"author\": " + yamlString(entry.author) +
			", \"last_modified\": " + yamlString(entry.lastModified) + "}\n")
	}
}

// String returns the block between its two "---" lines and a blank line after it.
func (block *frontmatter) String() string {
	return "---\n" + block.builder.String() + "---\n\n"
}
