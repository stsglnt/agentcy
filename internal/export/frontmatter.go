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

// source is one OKF sources entry: a message in the transcript with its author and time,
// or a file resource with an optional excerpt and commit. Empty values are left out.
type source struct {
	id           string
	resource     string
	author       string
	lastModified string
	excerpt      string
	commit       string
}

// text adds a string value.
func (block *frontmatter) text(key, value string) {
	block.builder.WriteString(key + ": " + yamlString(value) + "\n")
}

// number adds an integer value.
func (block *frontmatter) number(key string, value int64) {
	block.builder.WriteString(key + ": " + strconv.FormatInt(value, 10) + "\n")
}

// flag adds a true value.
func (block *frontmatter) flag(key string) {
	block.builder.WriteString(key + ": true\n")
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
		block.builder.WriteString("  - {\"id\": " + yamlString(entry.id) + ", \"resource\": " + yamlString(entry.resource))
		optionalMember(&block.builder, "author", entry.author)
		optionalMember(&block.builder, "last_modified", entry.lastModified)
		optionalMember(&block.builder, "x-agentcy-excerpt", entry.excerpt)
		optionalMember(&block.builder, "x-agentcy-commit", entry.commit)
		block.builder.WriteString("}\n")
	}
}

// optionalMember writes `, "key": "value"` into a flow mapping, or nothing when value is
// empty.
func optionalMember(builder *strings.Builder, key, value string) {
	if value != "" {
		builder.WriteString(", " + yamlString(key) + ": " + yamlString(value))
	}
}

// textList adds a list of strings as a JSON flow sequence. An empty list adds nothing.
func (block *frontmatter) textList(key string, values []string) {
	if len(values) == 0 {
		return
	}
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = yamlString(value)
	}
	block.builder.WriteString(key + ": [" + strings.Join(quoted, ", ") + "]\n")
}

// verified adds the OKF verified list, one flow mapping per event. An empty list adds
// nothing.
func (block *frontmatter) verified(by string, times []string) {
	if len(times) == 0 {
		return
	}
	block.builder.WriteString("verified:\n")
	for _, at := range times {
		block.builder.WriteString("  - {\"by\": " + yamlString(by) + ", \"at\": " + yamlString(at) + "}\n")
	}
}

// String returns the block between its two "---" lines and a blank line after it.
func (block *frontmatter) String() string {
	return "---\n" + block.builder.String() + "---\n\n"
}
