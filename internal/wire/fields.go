package wire

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// The limits of the request fields, from the former Python core's conversations/models.py.
const (
	MaxLabelLength     = 64
	MaxBodyLength      = 8192
	MaxGoalLength      = 2000
	MaxKeyLength       = 128
	MaxDirectoryLength = 4096
	MaxWaitSeconds     = 45
	MaxDueMinutes      = 1440
	MaxDeadlineMinutes = 60
	MaxSlots           = 16
	MaxTokenCount      = 1_000_000_000
	// MaxUnixSeconds is the last second of the year 9999, the latest accepted reset time.
	MaxUnixSeconds = 253_402_300_799
	MaxCursor      = math.MaxInt64
	// MaxStationCores is the largest core count a station_run may ask for.
	MaxStationCores = 1024
)

// The limits of shared files. A file is an image (PNG, JPEG, GIF, WebP) or UTF-8 text.
const (
	MaxImageBytes = 2 * 1024 * 1024
	// MaxImageSide is the largest width or height of an image, in pixels.
	MaxImageSide     = 2000
	MaxTextFileBytes = 512 * 1024
	// TextPageBytes is the size of one page of a text file that read_file returns.
	TextPageBytes = 24 * 1024
	// MaxUploadChunkBytes is the largest decoded data of one share_file request.
	MaxUploadChunkBytes = 64 * 1024
	// ImageReadChunkBytes is the size of one part of an image that read_file returns.
	ImageReadChunkBytes = 1024 * 1024
	MaxFilesPerMessage  = 4
	// MaxLiveFiles and MaxLiveFileBytes cap the files of one conversation that have not
	// expired.
	MaxLiveFiles     = 64
	MaxLiveFileBytes = 64 * 1024 * 1024
	// MaxFilesDirectoryBytes caps every file in the files directory together.
	MaxFilesDirectoryBytes = 512 * 1024 * 1024
	// MaxFileAge is how long a shared file lives at most.
	MaxFileAge = 24 * time.Hour
	// MaxFileNameLength caps the display name of a shared file, in code points.
	MaxFileNameLength = 128
)

// The patterns of the request fields. Go's regexp anchors "$" at the end of the text, as
// pydantic's Rust regex does, so a trailing newline never matches.
var (
	workspacePattern    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	modelNamePattern    = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,128}$`)
	pluginPattern       = regexp.MustCompile(`^[a-zA-Z0-9-]{1,64}$`)
	conversationPattern = regexp.MustCompile(`^[a-f0-9]{24}$`)
	mcpTaskPattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	integerTextPattern  = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*(\.0+)?$`)
)

// Pattern texts as pydantic prints them in errors.
const (
	workspacePatternText    = `^[a-f0-9]{64}$`
	modelNamePatternText    = `^[a-zA-Z0-9._:/-]{1,128}$`
	pluginPatternText       = `^[a-zA-Z0-9-]{1,64}$`
	conversationPatternText = `^[a-f0-9]{24}$`
	mcpTaskPatternText      = `^[A-Za-z0-9_-]{1,128}$`
)

// The texts that pydantic's lax boolean accepts, compared in lower case.
var (
	trueWords  = map[string]bool{"1": true, "on": true, "t": true, "true": true, "y": true, "yes": true}
	falseWords = map[string]bool{"0": true, "off": true, "f": true, "false": true, "n": true, "no": true}
)

// maxIntegralFloat is 2^63, the first float that no longer fits int64.
const maxIntegralFloat = 9223372036854775808.0

// IntRange is an inclusive integer range with pydantic's wording for each end.
type IntRange struct {
	Minimum int64
	Maximum int64
	// Exclusive is set for a lower bound written as "gt" in the Python model.
	Exclusive bool
}

// The ranges of the integer fields.
var (
	CursorRange = IntRange{Minimum: 0, Maximum: MaxCursor}
	WaitRange   = IntRange{Minimum: 0, Maximum: MaxWaitSeconds}
	// ListenWaitRange is the wait of a listen, which is always a waiting read.
	ListenWaitRange = IntRange{Minimum: 1, Maximum: MaxWaitSeconds}
	MessageRange    = IntRange{Minimum: 1, Maximum: math.MaxInt64}
	DueRange        = IntRange{Minimum: 1, Maximum: MaxDueMinutes}
	DeadlineRange   = IntRange{Minimum: 1, Maximum: MaxDeadlineMinutes}
	CountRange      = IntRange{Minimum: 0, Maximum: MaxTokenCount}
	BudgetRange     = IntRange{Minimum: 0, Maximum: MaxTokenCount, Exclusive: true}
	PercentRange    = IntRange{Minimum: 0, Maximum: 100}
	UnixTimeRange   = IntRange{Minimum: 0, Maximum: MaxUnixSeconds}
	// StationCoresRange is the cores of a station_run.
	StationCoresRange = IntRange{Minimum: 1, Maximum: MaxStationCores}
)

// problem builds a FieldError without a location.
func problem(message, errorType string) *FieldError {
	return &FieldError{Message: message, Type: errorType}
}

// CoerceString accepts only a JSON string.
func CoerceString(value Value) (string, *FieldError) {
	if value.Kind != String {
		return "", problem("Input should be a valid string", "string_type")
	}
	return value.Text, nil
}

// CoerceStrictInt accepts only an integer literal, like a pydantic strict int: no
// strings, no floats such as 5.0, no booleans. The result is range-checked.
func CoerceStrictInt(value Value, limits IntRange) (int64, *FieldError) {
	if value.Kind != Number || strings.ContainsAny(value.Literal, ".eE") {
		return 0, problem("Input should be a valid integer", "int_type")
	}
	number, ok := new(big.Int).SetString(value.Literal, 10)
	if !ok {
		return 0, problem("Input should be a valid integer", "int_type")
	}
	return checkRange(number, limits)
}

// CoerceLaxInt accepts what a pydantic lax int accepts: integers, integral floats,
// booleans, and decimal strings with optional sign, underscores between digits and a zero
// fraction. Only the cursor field ("after") is lax.
func CoerceLaxInt(value Value, limits IntRange) (int64, *FieldError) {
	switch value.Kind {
	case Bool:
		if value.Boolean {
			return checkRange(big.NewInt(1), limits)
		}
		return checkRange(big.NewInt(0), limits)
	case Number:
		return laxIntFromNumber(value.Literal, limits)
	case String:
		return laxIntFromText(value.Text, limits)
	default:
		return 0, problem("Input should be a valid integer", "int_type")
	}
}

// laxIntFromNumber converts an integer literal exactly and a float literal when it is
// integral and below 2^63.
func laxIntFromNumber(literal string, limits IntRange) (int64, *FieldError) {
	if !strings.ContainsAny(literal, ".eE") {
		number, _ := new(big.Int).SetString(literal, 10)
		return checkRange(number, limits)
	}
	number, err := strconv.ParseFloat(literal, 64)
	if err != nil || math.IsInf(number, 0) || math.Abs(number) >= maxIntegralFloat {
		return 0, problem("Unable to parse input string as an integer, exceeded maximum size", "int_parsing_size")
	}
	if number != math.Trunc(number) {
		return 0, problem("Input should be a valid integer, got a number with a fractional part", "int_from_float")
	}
	return checkRange(big.NewInt(int64(number)), limits)
}

// laxIntFromText parses a decimal string after stripping surrounding whitespace.
func laxIntFromText(text string, limits IntRange) (int64, *FieldError) {
	trimmed := strings.TrimSpace(text)
	if !integerTextPattern.MatchString(trimmed) {
		return 0, problem("Input should be a valid integer, unable to parse string as an integer", "int_parsing")
	}
	whole, _, _ := strings.Cut(trimmed, ".")
	number, _ := new(big.Int).SetString(strings.ReplaceAll(whole, "_", ""), 10)
	return checkRange(number, limits)
}

// checkInt64Range applies the bounds of an integer field directly on an int64 without
// allocating big.Int values.
func checkInt64Range(value int64, limits IntRange) *FieldError {
	if limits.Exclusive && value <= limits.Minimum {
		return problem(fmt.Sprintf("Input should be greater than %d", limits.Minimum), "greater_than")
	}
	if value < limits.Minimum {
		return problem(fmt.Sprintf("Input should be greater than or equal to %d", limits.Minimum), "greater_than_equal")
	}
	if value > limits.Maximum {
		return problem(fmt.Sprintf("Input should be less than or equal to %d", limits.Maximum), "less_than_equal")
	}
	return nil
}

// checkRange applies the bounds of an integer field.
func checkRange(number *big.Int, limits IntRange) (int64, *FieldError) {
	minimum := big.NewInt(limits.Minimum)
	if limits.Exclusive && number.Cmp(minimum) <= 0 {
		return 0, problem(fmt.Sprintf("Input should be greater than %d", limits.Minimum), "greater_than")
	}
	if number.Cmp(minimum) < 0 {
		return 0, problem(fmt.Sprintf("Input should be greater than or equal to %d", limits.Minimum), "greater_than_equal")
	}
	if number.Cmp(big.NewInt(limits.Maximum)) > 0 {
		return 0, problem(fmt.Sprintf("Input should be less than or equal to %d", limits.Maximum), "less_than_equal")
	}
	return number.Int64(), nil
}

// CoerceLaxBool accepts what a pydantic lax bool accepts: booleans, the integers 0 and 1,
// the floats 0.0 and 1.0, and the words in trueWords and falseWords in any case.
func CoerceLaxBool(value Value) (bool, *FieldError) {
	unreadable := problem("Input should be a valid boolean, unable to interpret input", "bool_parsing")
	switch value.Kind {
	case Bool:
		return value.Boolean, nil
	case String:
		word := strings.ToLower(value.Text)
		if trueWords[word] || falseWords[word] {
			return trueWords[word], nil
		}
		return false, unreadable
	case Number:
		return boolFromNumber(value.Literal, unreadable)
	default:
		return false, problem("Input should be a valid boolean", "bool_type")
	}
}

// boolFromNumber maps 0 and 1 to booleans. Other integers cannot be read, and other
// floats are the wrong type, as in pydantic.
func boolFromNumber(literal string, unreadable *FieldError) (bool, *FieldError) {
	if !strings.ContainsAny(literal, ".eE") {
		switch literal {
		case "0", "-0":
			return false, nil
		case "1":
			return true, nil
		}
		return false, unreadable
	}
	number, err := strconv.ParseFloat(literal, 64)
	switch {
	case err == nil && number == 0:
		return false, nil
	case err == nil && number == 1:
		return true, nil
	}
	return false, problem("Input should be a valid boolean", "bool_type")
}

// CheckLength applies a length limit counted in code points, as Python counts.
func CheckLength(text string, minimum, maximum int) *FieldError {
	length := utf8.RuneCountInString(text)
	if length < minimum {
		return problem(fmt.Sprintf("String should have at least %d %s", minimum, characters(minimum)), "string_too_short")
	}
	if length > maximum {
		return problem(fmt.Sprintf("String should have at most %d %s", maximum, characters(maximum)), "string_too_long")
	}
	return nil
}

// characters picks the singular or plural noun for a length message.
func characters(count int) string {
	if count == 1 {
		return "character"
	}
	return "characters"
}

// IsModelName reports whether text is a model name that report_usage accepts.
func IsModelName(text string) bool {
	return modelNamePattern.MatchString(text)
}

// CheckPattern applies one of the anchored field patterns.
func CheckPattern(text string, pattern *regexp.Regexp, patternText string) *FieldError {
	if pattern.MatchString(text) {
		return nil
	}
	return problem(fmt.Sprintf("String should match pattern '%s'", patternText), "string_pattern_mismatch")
}

// CheckKey validates a credential or ID field: 1 to 128 code points, kept as written.
func CheckKey(text string) *FieldError {
	return CheckLength(text, 1, MaxKeyLength)
}

// NormalizeLabel strips a participant name and validates it like models.Label: 1 to 64
// code points, no hidden characters, and NFKC normal form.
func NormalizeLabel(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, MaxLabelLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if isHiddenCharacter(character) {
			return "", problem("Value error, Name must not contain control or format characters", "value_error")
		}
	}
	if norm.NFKC.String(stripped) != stripped {
		return "", problem("Value error, Name must be in Unicode NFKC normal form", "value_error")
	}
	return stripped, nil
}

// SanitizeLabel fits text to the NormalizeLabel wire rule: drops hidden characters,
// converts to NFKC normal form, trims whitespace, and truncates to MaxLabelLength code
// points. When nothing valid remains, it returns fallback.
func SanitizeLabel(text, fallback string) string {
	visible := strings.Map(func(character rune) rune {
		if isHiddenCharacter(character) {
			return -1
		}
		return character
	}, text)
	label := strings.TrimSpace(norm.NFKC.String(visible))
	if runes := []rune(label); len(runes) > MaxLabelLength {
		label = strings.TrimSpace(string(runes[:MaxLabelLength]))
	}
	if normalized, problem := NormalizeLabel(label); problem == nil {
		return normalized
	}
	return fallback
}

// NormalizeBody strips a message text and validates it like models.Body: 1 to 8192 code
// points and no control characters other than newline, tab, and carriage return.
func NormalizeBody(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, MaxBodyLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if unicode.Is(unicode.Cc, character) && character != '\n' && character != '\t' && character != '\r' {
			return "", problem("Value error, Body must not contain control characters", "value_error")
		}
	}
	return stripped, nil
}

// NormalizeGoalText strips a goal text and validates it: at most 2,000 code points and no
// control or format characters, newline included. The empty text is valid, because it
// clears a goal; the core rejects an empty text where a goal needs one.
func NormalizeGoalText(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 0, MaxGoalLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if isHiddenCharacter(character) {
			return "", problem("Value error, Goal must not contain control or format characters", "value_error")
		}
	}
	return stripped, nil
}

// isHiddenCharacter reports a character in the categories Cc, Cf, Cs, Co, Cn, Zl or Zp.
// Go strings hold no surrogates, so Cs cannot occur.
func isHiddenCharacter(character rune) bool {
	if unicode.In(character, unicode.Cc, unicode.Cf, unicode.Co, unicode.Zl, unicode.Zp) {
		return true
	}
	assigned := unicode.In(character, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Zs, unicode.Cs)
	return !assigned
}

// CheckLiteral accepts one of the allowed texts exactly. The message lists the allowed
// texts as pydantic does: 'a', 'a' or 'b', or 'a', 'b' or 'c'. With no allowed text,
// every value is rejected.
func CheckLiteral(value Value, allowed []string) (string, *FieldError) {
	if value.Kind == String && slices.Contains(allowed, value.Text) {
		return value.Text, nil
	}
	if len(allowed) == 0 {
		return "", problem("No input is allowed", "literal_error")
	}
	quoted := make([]string, len(allowed))
	for index, text := range allowed {
		quoted[index] = "'" + text + "'"
	}
	expected := quoted[0]
	if len(quoted) > 1 {
		last := len(quoted) - 1
		expected = strings.Join(quoted[:last], ", ") + " or " + quoted[last]
	}
	return "", problem("Input should be "+expected, "literal_error")
}
