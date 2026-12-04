package export

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// humanActor is the OKF actor of the human at the operator protocol. Only the human's
// content gets the human: scheme, which is what gives the human-reviewed trust tier.
const humanActor = "human:operator"

// Actor returns the OKF actor (section 7) of a participant: "human:operator" for the
// human, "<label>/<model>" for an agent with a known model, and "agentcy:<label>" for an
// agent without one. Labels and models are slugged (see slug), so a label that holds "/",
// ":" or spaces cannot change the form of the actor.
func Actor(participant Participant) string {
	if participant.Role == RoleHuman {
		return humanActor
	}
	label := slug(participant.Label)
	if label == "" {
		label = "member-" + strconv.FormatInt(participant.ID, 10)
	}
	if model := slug(participant.Model); model != "" {
		return label + "/" + model
	}
	return "agentcy:" + label
}

// slug lowercases text and keeps letters, digits, "." and "_"; every other run of
// characters becomes one "-". Leading and trailing "-" are dropped.
func slug(text string) string {
	var builder strings.Builder
	pendingDash := false
	for _, character := range strings.ToLower(text) {
		keep := unicode.IsLetter(character) || unicode.IsDigit(character) || character == '.' || character == '_'
		if !keep {
			pendingDash = builder.Len() > 0
			continue
		}
		if pendingDash {
			builder.WriteByte('-')
			pendingDash = false
		}
		builder.WriteRune(character)
	}
	return builder.String()
}

// timestamp formats Unix seconds as an RFC 3339 date-time in UTC.
func timestamp(unix int64) string {
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}

// date formats Unix seconds as a YYYY-MM-DD date in UTC.
func date(unix int64) string {
	return time.Unix(unix, 0).UTC().Format(time.DateOnly)
}

// yamlString writes text as a JSON string. A JSON string is also a YAML 1.2
// double-quoted scalar. Beyond what JSON needs, it escapes every character that YAML does
// not allow raw in a stream (C0 and C1 controls, DEL, U+FEFF, U+FFFE, U+FFFF) and the line
// and paragraph separators. Invalid UTF-8 becomes U+FFFD.
func yamlString(text string) string {
	var builder strings.Builder
	builder.WriteByte('"')
	for _, character := range strings.ToValidUTF8(text, string(utf8.RuneError)) {
		switch {
		case character == '"':
			builder.WriteString(`\"`)
		case character == '\\':
			builder.WriteString(`\\`)
		case character == '\n':
			builder.WriteString(`\n`)
		case character == '\t':
			builder.WriteString(`\t`)
		case character == '\r':
			builder.WriteString(`\r`)
		case needsUnicodeEscape(character):
			builder.WriteString(`\u`)
			hex := strconv.FormatInt(int64(character), 16)
			builder.WriteString(strings.Repeat("0", 4-len(hex)) + hex)
		default:
			builder.WriteRune(character)
		}
	}
	builder.WriteByte('"')
	return builder.String()
}

// needsUnicodeEscape reports a character that yamlString writes as \uXXXX.
func needsUnicodeEscape(character rune) bool {
	switch {
	case character < 0x20, character >= 0x7f && character <= 0x9f:
		return true
	case character == 0x2028, character == 0x2029, character == 0xfeff, character == 0xfffe, character == 0xffff:
		return true
	}
	return false
}

// markdownSpecial are the ASCII punctuation characters that inline escapes with a
// backslash, so agent text cannot open emphasis, links, footnotes, code, raw HTML,
// headings or table cells.
const markdownSpecial = "\\`*_[]<>|#!~&"

// inline turns agent text into one line of literal Markdown text: white space runs,
// newlines included, become one space, and Markdown punctuation is escaped.
func inline(text string) string {
	var builder strings.Builder
	for index, word := range strings.Fields(text) {
		if index > 0 {
			builder.WriteByte(' ')
		}
		for _, character := range word {
			if strings.ContainsRune(markdownSpecial, character) {
				builder.WriteByte('\\')
			}
			builder.WriteRune(character)
		}
	}
	return builder.String()
}

// summaryLength is the most characters of a one-line summary of a message body.
const summaryLength = 120

// firstLine returns the first line of text that holds a letter or digit, with its white
// space collapsed, cut to summaryLength characters with "..." when longer. Lines such as
// "---" or a code fence are skipped, so they never become a title.
func firstLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		collapsed := strings.Join(strings.Fields(line), " ")
		if !strings.ContainsFunc(collapsed, isWordCharacter) {
			continue
		}
		runes := []rune(collapsed)
		if len(runes) > summaryLength {
			return strings.TrimSpace(string(runes[:summaryLength-3])) + "..."
		}
		return collapsed
	}
	return ""
}

// isWordCharacter reports a letter or digit.
func isWordCharacter(character rune) bool {
	return unicode.IsLetter(character) || unicode.IsDigit(character)
}

// fenced writes agent text verbatim in a fenced code block. The fence is longer than any
// run of backticks in the text, so no line of the text can close it.
func fenced(text string) string {
	longest, run := 0, 0
	for _, character := range text {
		if character != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	fence := strings.Repeat("`", max(3, longest+1))
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return fence + "text\n" + text + fence + "\n"
}
