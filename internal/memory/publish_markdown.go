package memory

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
)

// formatClaimMarkdownEntry formats one claim bullet and its indented evidence bullets.
func formatClaimMarkdownEntry(claim Claim) string {
	cleanText := sanitizeMarkdownInline(claim.ClaimText)
	var sb strings.Builder
	fmt.Fprintf(&sb, "- %s <!-- agentcy-claim: %s -->", cleanText, claim.ID)
	for _, ev := range claim.Evidence {
		sb.WriteString("\n  - Evidence: `")
		sb.WriteString(ev.RelPath)
		fmt.Fprintf(&sb, ":%d-%d`", ev.StartLine, ev.EndLine)
		meta := formatEvidenceMeta(ev.CommitSHA, claim.RoomID)
		if meta != "" {
			sb.WriteString(" (")
			sb.WriteString(meta)
			sb.WriteByte(')')
		}
	}
	return sb.String()
}

// formatEvidenceMeta formats optional commit and room metadata for an evidence bullet.
func formatEvidenceMeta(commitSHA, roomID string) string {
	var parts []string
	if commitSHA != "" {
		short := commitSHA
		if len(short) > 12 {
			short = short[:12]
		}
		parts = append(parts, "commit `"+short+"`")
	}
	if roomID != "" {
		parts = append(parts, "room `"+sanitizeMarkdownInline(roomID)+"`")
	}
	return strings.Join(parts, ", ")
}

// sanitizeMarkdownInline collapses newlines and control characters to single spaces so
// claim text stays inside its Markdown list item without injecting headings.
func sanitizeMarkdownInline(text string) string {
	var sb strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(text) {
		if r == '\r' || r == '\n' || r == '\t' || r < 0x20 || r == 0x7f {
			if !prevSpace {
				sb.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		sb.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(sb.String())
}

// noteTitle produces a clean H1 title for a newly created topic note.
func noteTitle(relPath, scope string) string {
	if clean := sanitizeMarkdownInline(scope); clean != "" {
		return clean
	}
	stem := strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath))
	return strings.ReplaceAll(stem, "-", " ")
}

// insertClaimMarkdown splices entry under "## Verified claims" while preserving every
// human-written byte of existing untouched.
func insertClaimMarkdown(existing []byte, isNew bool, title, entry, claimID string) []byte {
	marker := "<!-- agentcy-claim: " + claimID + " -->"
	if bytes.Contains(existing, []byte(marker)) {
		return existing
	}
	if isNew {
		return []byte("# " + title + "\n\n" + ManagedSectionHeading + "\n\n" + entry + "\n")
	}
	return insertUnderHeading(existing, ManagedSectionHeading, entry)
}

// rawLine records exact byte boundaries of one line inside a byte slice.
type rawLine struct {
	start int
	end   int
	text  string
}

// scanRawLines splits data into lines preserving exact byte offsets without altering EOLs.
func scanRawLines(data []byte) []rawLine {
	var lines []rawLine
	pos := 0
	for pos < len(data) {
		idx := bytes.IndexByte(data[pos:], '\n')
		end := len(data)
		textEnd := end
		if idx >= 0 {
			end = pos + idx + 1
			textEnd = pos + idx
		}
		if textEnd > pos && data[textEnd-1] == '\r' {
			textEnd--
		}
		lines = append(lines, rawLine{start: pos, end: end, text: string(data[pos:textEnd])})
		pos = end
	}
	return lines
}

// insertUnderHeading inserts entry into the section headed by heading without altering
// any byte outside the insertion point.
func insertUnderHeading(existing []byte, heading, entry string) []byte {
	lines := scanRawLines(existing)
	headingIdx := findSectionHeading(lines, heading)
	if headingIdx < 0 {
		return appendNewSection(existing, heading, entry)
	}
	insertPos, hasBody := findSectionInsertOffset(lines, headingIdx)
	return spliceBytes(existing, insertPos, hasBody, entry)
}

// findSectionHeading returns the line index matching heading outside fenced code blocks.
func findSectionHeading(lines []rawLine, heading string) int {
	inFence := false
	for i, line := range lines {
		if isFenceToggle(line.text) {
			inFence = !inFence
			continue
		}
		if !inFence && strings.TrimSpace(line.text) == heading {
			return i
		}
	}
	return -1
}

// findSectionInsertOffset finds the exact byte offset after the last non-blank line in
// the managed section before the next level-1 or level-2 heading.
func findSectionInsertOffset(lines []rawLine, headingIdx int) (int, bool) {
	inFence := false
	lastContentEnd := lines[headingIdx].end
	hasBody := false
	for i := headingIdx + 1; i < len(lines); i++ {
		text := lines[i].text
		if isFenceToggle(text) {
			inFence = !inFence
			lastContentEnd = lines[i].end
			hasBody = true
			continue
		}
		if !inFence {
			if level, _, ok := parseATXHeading(text); ok && level <= 2 {
				break
			}
		}
		if strings.TrimSpace(text) != "" {
			lastContentEnd = lines[i].end
			hasBody = true
		}
	}
	return lastContentEnd, hasBody
}

// spliceBytes inserts entry at insertPos while preserving existing[:insertPos] and
// existing[insertPos:] byte-for-byte.
func spliceBytes(existing []byte, insertPos int, hasBody bool, entry string) []byte {
	var prefix string
	if insertPos > 0 && existing[insertPos-1] != '\n' {
		prefix = "\n"
	}
	if !hasBody {
		prefix += "\n"
	}
	insertion := []byte(prefix + entry + "\n")
	out := make([]byte, 0, len(existing)+len(insertion))
	out = append(out, existing[:insertPos]...)
	out = append(out, insertion...)
	out = append(out, existing[insertPos:]...)
	return out
}

// appendNewSection appends a brand-new managed heading and entry to the end of existing.
func appendNewSection(existing []byte, heading, entry string) []byte {
	if len(existing) == 0 {
		return []byte(heading + "\n\n" + entry + "\n")
	}
	sep := "\n\n"
	if bytes.HasSuffix(existing, []byte("\n\n")) {
		sep = ""
	} else if bytes.HasSuffix(existing, []byte("\n")) {
		sep = "\n"
	}
	suffix := []byte(sep + heading + "\n\n" + entry + "\n")
	out := make([]byte, 0, len(existing)+len(suffix))
	out = append(out, existing...)
	out = append(out, suffix...)
	return out
}
