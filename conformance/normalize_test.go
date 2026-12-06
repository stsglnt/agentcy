//go:build conformance

package conformance

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// joinCodePattern matches a workspace-tagged join code: 22 URL-safe characters, a dot
	// and a 12-digit hex tag.
	joinCodePattern = regexp.MustCompile(`[A-Za-z0-9_-]{22}\.[0-9a-f]{12}`)
	// urlSafeRunPattern matches a maximal run of URL-safe characters. Its length and alphabet
	// tell a token, a conversation ID or a workspace key from ordinary words.
	urlSafeRunPattern = regexp.MustCompile(`[A-Za-z0-9_-]+`)
	hexPattern        = regexp.MustCompile(`^[0-9a-f]+$`)
	// dateTimePattern matches an RFC 3339 date-time in UTC, as exported bundles write it.
	dateTimePattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z\b`)
	// roomTagPattern matches the last four hex digits of a conversation ID in square
	// brackets, as session titles start.
	roomTagPattern = regexp.MustCompile(`\[[0-9a-f]{4}\]`)
	// datePattern matches a YYYY-MM-DD date, such as a log.md heading.
	datePattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	// exporterPattern matches the exporter's actor in a bundle, which holds the release
	// version of the daemon under test.
	exporterPattern = regexp.MustCompile(`\bagentcy/[0-9][0-9A-Za-z.+-]*`)
)

const (
	// An integer within two days of the daemon start is a timestamp. The longest offset the
	// protocol creates is a task due in 1440 minutes; token counts and IDs are far from now.
	timestampWindowSeconds = 2 * 24 * 60 * 60
	// A timestamp within this many seconds of the daemon start counts as "now".
	nowToleranceSeconds = 30
	// Requests show long strings by length only, so a golden stays readable.
	longRequestString = 120
)

// normalizer replaces values that differ between runs with stable placeholders. The first
// distinct value of a kind becomes <kind-1>, the next <kind-2>, and every later occurrence
// of the same value gets the same placeholder, in requests and responses alike.
type normalizer struct {
	// literals are exact strings such as temp paths and the operator key, replaced first.
	literals     []literal
	placeholders map[string]string
	counts       map[string]int
	// startUnix is the Unix time just before the daemon started.
	startUnix int64
	// replacedKeys maps an object key to the placeholder of its whole value. The value
	// under "station" holds live CPU, RAM and core numbers of the test machine.
	replacedKeys map[string]string
}

type literal struct {
	value       string
	placeholder string
}

func newNormalizer(startUnix int64) *normalizer {
	return &normalizer{
		placeholders: map[string]string{},
		counts:       map[string]int{},
		startUnix:    startUnix,
		replacedKeys: map[string]string{"station": "<station>"},
	}
}

// replaceKey makes the whole value under an object key the given placeholder, for a
// value that depends on the test machine.
func (n *normalizer) replaceKey(key, placeholder string) {
	n.replacedKeys[key] = placeholder
}

// addLiteral registers an exact string, such as a temp path, to replace with a fixed name.
// Longer strings are replaced first, so a path is replaced before its parent directory.
func (n *normalizer) addLiteral(value, placeholder string) {
	if value == "" {
		return
	}
	n.literals = append(n.literals, literal{value: value, placeholder: placeholder})
	sort.SliceStable(n.literals, func(i, j int) bool {
		return len(n.literals[i].value) > len(n.literals[j].value)
	})
}

// placeholder returns the stable placeholder of one raw value of the given kind.
func (n *normalizer) placeholder(kind, raw string) string {
	key := kind + "\x00" + raw
	if existing, found := n.placeholders[key]; found {
		return existing
	}
	n.counts[kind]++
	name := fmt.Sprintf("<%s-%d>", kind, n.counts[kind])
	n.placeholders[key] = name
	return name
}

// value normalises a decoded JSON value. The key is the object key that holds the value,
// or "" for array items and the top level.
func (n *normalizer) value(value any, key string) any {
	if placeholder, replaced := n.replacedKeys[key]; replaced {
		return placeholder
	}
	switch typed := value.(type) {
	case orderedObject:
		normalised := make(orderedObject, len(typed))
		for index, member := range typed {
			normalised[index] = objectMember{key: member.key, value: n.value(member.value, member.key)}
		}
		return normalised
	case []any:
		normalised := make([]any, len(typed))
		for index, item := range typed {
			normalised[index] = n.value(item, "")
		}
		return normalised
	case string:
		return n.text(typed)
	case json.Number:
		return n.number(typed, key)
	}
	return value
}

// number replaces idle seconds, ping round-trip times and timestamps, which depend on the clock.
func (n *normalizer) number(number json.Number, key string) any {
	if key == "idle_seconds" {
		return "<idle-seconds>"
	}
	if key == "ping_rtt_ms" {
		return "<ping-rtt-ms>"
	}
	whole, err := number.Int64()
	if err != nil || whole < n.startUnix-timestampWindowSeconds || whole > n.startUnix+timestampWindowSeconds {
		return number
	}
	return n.timestamp(whole)
}

// timestamp writes a Unix time relative to the daemon start: <now> within the tolerance,
// otherwise the offset rounded to whole minutes, such as <now+10m> for a deadline. Exact
// seconds would make the golden depend on when a second boundary falls during the run.
func (n *normalizer) timestamp(unix int64) string {
	offset := unix - n.startUnix
	if offset >= -nowToleranceSeconds && offset <= nowToleranceSeconds {
		return "<now>"
	}
	minutes := (offset + 30) / 60
	if offset < 0 {
		minutes = (offset - 30) / 60
	}
	return fmt.Sprintf("<now%+dm>", minutes)
}

// date writes the UTC date of the daemon start as <today> and keeps other dates. A test
// that runs over midnight UTC may see the next date; it stays as written.
func (n *normalizer) date(day string) string {
	if day == time.Unix(n.startUnix, 0).UTC().Format(time.DateOnly) {
		return "<today>"
	}
	return day
}

// text replaces literals, join codes, tokens, conversation IDs and their title tags,
// proposal IDs and workspace keys inside one string, wherever they appear in it.
func (n *normalizer) text(text string) string {
	for _, item := range n.literals {
		text = strings.ReplaceAll(text, item.value, item.placeholder)
	}
	text = dateTimePattern.ReplaceAllStringFunc(text, func(stamp string) string {
		parsed, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			return stamp
		}
		return n.timestamp(parsed.Unix())
	})
	text = datePattern.ReplaceAllStringFunc(text, n.date)
	text = exporterPattern.ReplaceAllString(text, "agentcy/<version>")
	text = joinCodePattern.ReplaceAllStringFunc(text, func(code string) string {
		return n.placeholder("code", code)
	})
	text = roomTagPattern.ReplaceAllStringFunc(text, func(tag string) string {
		return "[" + n.placeholder("room-tag", tag[1:len(tag)-1]) + "]"
	})
	return urlSafeRunPattern.ReplaceAllStringFunc(text, n.classifyRun)
}

// classifyRun names a run of URL-safe characters by its length and alphabet, or keeps it.
func (n *normalizer) classifyRun(run string) string {
	isHex := hexPattern.MatchString(run)
	switch {
	case len(run) == 64 && isHex:
		return n.placeholder("workspace", run)
	case len(run) == 43:
		// secrets.token_urlsafe(32): participant tokens and the operator key.
		return n.placeholder("token", run)
	case len(run) == 32 && isHex:
		return n.placeholder("proposal", run)
	case len(run) == 24 && isHex:
		return n.placeholder("room", run)
	}
	return run
}

// shortenLongStrings replaces long request strings with their length in characters.
// It runs on requests only; responses are always recorded in full.
func shortenLongStrings(value any) any {
	switch typed := value.(type) {
	case orderedObject:
		shortened := make(orderedObject, len(typed))
		for index, member := range typed {
			shortened[index] = objectMember{key: member.key, value: shortenLongStrings(member.value)}
		}
		return shortened
	case []any:
		shortened := make([]any, len(typed))
		for index, item := range typed {
			shortened[index] = shortenLongStrings(item)
		}
		return shortened
	case string:
		length := utf8.RuneCountInString(typed)
		if length > longRequestString {
			return fmt.Sprintf("<%d characters starting %q>", length, string([]rune(typed)[:12]))
		}
	}
	return value
}
