package wire

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The limits of a curated concept.
const (
	MaxConceptPathLength        = 200
	MaxConceptPathSegments      = 4
	MaxConceptTypeLength        = 80
	MaxConceptTitleLength       = 200
	MaxConceptDescriptionLength = 300
	// MaxConceptBodyBytes caps the body in bytes, not code points.
	MaxConceptBodyBytes      = 64 * 1024
	MaxConceptTags           = 20
	MaxConceptTagLength      = 40
	MaxConceptSources        = 50
	MaxConceptResourceLength = 500
	MaxConceptExcerptLength  = 2000
)

// ConceptStatuses are the lifecycle states of a concept. A write without a status makes a
// draft.
var ConceptStatuses = []string{"draft", "stable", "deprecated"}

// The patterns of the concept fields.
var (
	conceptSegmentPattern    = regexp.MustCompile(`^[a-z0-9-]+$`)
	conceptSourcePattern     = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	conceptCommitPattern     = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	conceptSourcePatternText = `^[a-z0-9-]{1,40}$`
	conceptCommitPatternText = `^[0-9a-f]{7,40}$`
)

// The path segments that the exporter owns: a concept path may not start or end with one,
// so a concept never replaces a file that the exporter writes.
var (
	reservedFirstSegments = []string{"tasks", "findings", "references"}
	reservedLastSegments  = []string{"index", "log", "conversation"}
)

// ConceptSource is one piece of evidence behind a concept: a message of the conversation,
// or a file resource with an optional excerpt and commit.
type ConceptSource struct {
	ID       string
	Message  *int64
	Resource *string
	Excerpt  *string
	Commit   *string
}

// WriteConcept creates or replaces the curated concept at Path in the caller's
// conversation. Leads and co-leads only.
type WriteConcept struct {
	Workspace    string
	Token        string
	Path         string
	Type         string
	Title        string
	Description  *string
	Body         string
	Tags         []string
	Status       string
	SupersededBy *string
	Sources      []ConceptSource
}

// ListConcepts lists the curated concepts of the caller's conversation.
type ListConcepts struct {
	Workspace string
	Token     string
}

// SearchConcepts searches the curated concepts of closed conversations without a
// participant token: those of the caller's store, or of every store when All is set.
type SearchConcepts struct {
	Workspace string
	Query     string
	All       bool
}

// OperatorConcepts lists summaries or loads one concept by path.
type OperatorConcepts struct {
	ConversationHeader
	Path *string
}

// OperatorVerifyConcept records the human's review of one concept.
type OperatorVerifyConcept struct {
	ConversationHeader
	Path     string
	Revision int64
}

// Action returns "write_concept".
func (*WriteConcept) Action() string { return "write_concept" }

// Action returns "list_concepts".
func (*ListConcepts) Action() string { return "list_concepts" }

// Action returns "search_concepts".
func (*SearchConcepts) Action() string { return "search_concepts" }

// Action returns "operator_concepts".
func (*OperatorConcepts) Action() string { return "operator_concepts" }

// Action returns "operator_verify_concept".
func (*OperatorVerifyConcept) Action() string { return "operator_verify_concept" }

func (request *WriteConcept) schema() requestSchema {
	fields := append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"path", &request.Path, checkConceptPath},
		&textField{"type", &request.Type, lineRule(MaxConceptTypeLength)},
		&textField{"title", &request.Title, lineRule(MaxConceptTitleLength)},
		&optionalTextField{key: "description", target: &request.Description, rule: lineRule(MaxConceptDescriptionLength)},
		&textField{"body", &request.Body, checkConceptBody},
		&textListField{key: "tags", target: &request.Tags, maximum: MaxConceptTags, rule: lineRule(MaxConceptTagLength)},
		&literalField{key: "status", target: &request.Status, allowed: ConceptStatuses, fallback: "draft"},
		&optionalTextField{key: "superseded_by", target: &request.SupersededBy, rule: checkConceptPath},
		&objectListField[ConceptSource]{
			key: "sources", target: &request.Sources, minimum: 1, maximum: MaxConceptSources,
			fields: conceptSourceFields, rule: conceptSourceRule,
		},
	)
	return requestSchema{title: "WriteConcept", fields: fields, rule: request.rule}
}

// rule checks the rules of a concept write that span several fields.
func (request *WriteConcept) rule() string {
	if request.SupersededBy != nil && request.Status != "deprecated" {
		return "superseded_by requires status 'deprecated'"
	}
	seen := map[string]bool{}
	for _, source := range request.Sources {
		if seen[source.ID] {
			return fmt.Sprintf("sources: source id %q is used twice", source.ID)
		}
		seen[source.ID] = true
	}
	return ""
}

func (request *ListConcepts) schema() requestSchema {
	return requestSchema{title: "ListConcepts", fields: memberFields(&request.Workspace, &request.Token, request.Action())}
}

func (request *SearchConcepts) schema() requestSchema {
	return requestSchema{title: "SearchConcepts", fields: append(workspaceFields(&request.Workspace, request.Action()),
		&textField{"query", &request.Query, checkSearchQuery},
		&boolField{key: "all", target: &request.All, omitFalse: true},
	)}
}

func (request *OperatorConcepts) schema() requestSchema {
	return requestSchema{title: "ListConcepts", fields: withAction(conversationFields(&request.ConversationHeader), request.Action(),
		&omittedNullTextField{optionalTextField{key: "path", target: &request.Path, rule: checkConceptPath}},
	)}
}

func (request *OperatorVerifyConcept) schema() requestSchema {
	return requestSchema{title: "VerifyConcept", fields: withAction(conversationFields(&request.ConversationHeader), request.Action(),
		&textField{"path", &request.Path, checkConceptPath},
		&intField{key: "revision", target: &request.Revision, limits: MessageRange, required: true},
	)}
}

// conceptSourceFields describes one object of a concept's sources list.
func conceptSourceFields(source *ConceptSource) []fieldSpec {
	return []fieldSpec{
		&textField{"id", &source.ID, checkConceptSourceID},
		&optionalIntField{"message", &source.Message, MessageRange},
		&optionalTextField{key: "resource", target: &source.Resource, rule: checkConceptResource},
		&optionalTextField{key: "excerpt", target: &source.Excerpt, rule: checkConceptExcerpt},
		&optionalTextField{key: "commit", target: &source.Commit, rule: checkConceptCommit},
	}
}

// conceptSourceRule checks that a source cites exactly one message or one resource, and
// that only a resource has an excerpt or a commit.
func conceptSourceRule(source *ConceptSource) string {
	if (source.Message == nil) == (source.Resource == nil) {
		return "A source needs exactly one of message or resource"
	}
	if source.Message != nil && (source.Excerpt != nil || source.Commit != nil) {
		return "Only a resource source can have an excerpt or a commit"
	}
	return ""
}

// valueError builds the error of a custom value rule.
func valueError(message string) *FieldError {
	return problem("Value error, "+message, "value_error")
}

// ConceptPathProblem returns why path is not a valid concept path, or "".
func ConceptPathProblem(path string) string {
	if len(path) > MaxConceptPathLength {
		return fmt.Sprintf("Path must have at most %d characters", MaxConceptPathLength)
	}
	segments := strings.Split(path, "/")
	if len(segments) > MaxConceptPathSegments {
		return fmt.Sprintf("Path must have at most %d segments", MaxConceptPathSegments)
	}
	for _, segment := range segments {
		if !conceptSegmentPattern.MatchString(segment) {
			return "Path must be lowercase segments of a-z, 0-9 and '-' joined by '/'"
		}
	}
	if slices.Contains(reservedFirstSegments, segments[0]) {
		return fmt.Sprintf("Path must not start with %q, which the export owns", segments[0])
	}
	if last := segments[len(segments)-1]; slices.Contains(reservedLastSegments, last) {
		return fmt.Sprintf("Path must not end with %q, which the export owns", last)
	}
	return ""
}

// checkConceptPath checks a concept path such as "decisions/retry-only-idempotent".
func checkConceptPath(errors *fieldErrors, location string, text *string) {
	if message := ConceptPathProblem(*text); message != "" {
		errors.add(location, valueError(message))
	}
}

// lineRule returns a rule that strips a one-line text and checks that it has 1 to maximum
// code points and no control characters.
func lineRule(maximum int) textRule {
	return func(errors *fieldErrors, location string, text *string) {
		stripped := strings.TrimSpace(*text)
		if err := CheckLength(stripped, 1, maximum); err != nil {
			errors.add(location, err)
			return
		}
		if strings.ContainsFunc(stripped, unicode.IsControl) {
			errors.add(location, valueError("Text must be one line without control characters"))
			return
		}
		*text = stripped
	}
}

// checkConceptBody strips a concept body and checks that it is not empty, fits
// MaxConceptBodyBytes, and holds no control characters other than newline, tab and
// carriage return.
func checkConceptBody(errors *fieldErrors, location string, text *string) {
	stripped := strings.TrimSpace(*text)
	switch {
	case stripped == "":
		errors.add(location, problem("String should have at least 1 character", "string_too_short"))
	case len(stripped) > MaxConceptBodyBytes:
		errors.add(location, valueError(fmt.Sprintf("Body must have at most %d bytes", MaxConceptBodyBytes)))
	case hasControlBesidesWhiteSpace(stripped):
		errors.add(location, valueError("Body must not contain control characters"))
	default:
		*text = stripped
	}
}

// hasControlBesidesWhiteSpace reports a control character other than newline, tab and
// carriage return.
func hasControlBesidesWhiteSpace(text string) bool {
	return strings.ContainsFunc(text, func(character rune) bool {
		return unicode.IsControl(character) && character != '\n' && character != '\t' && character != '\r'
	})
}

// checkConceptSourceID checks the ID of a source, which is also its footnote label.
func checkConceptSourceID(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckPattern(*text, conceptSourcePattern, conceptSourcePatternText))
}

// checkConceptCommit checks a commit hash of 7 to 40 lowercase hex digits.
func checkConceptCommit(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckPattern(*text, conceptCommitPattern, conceptCommitPatternText))
}

// checkConceptExcerpt checks the quoted text of a file source.
func checkConceptExcerpt(errors *fieldErrors, location string, text *string) {
	if err := CheckLength(*text, 1, MaxConceptExcerptLength); err != nil {
		errors.add(location, err)
		return
	}
	if hasControlBesidesWhiteSpace(*text) {
		errors.add(location, valueError("Excerpt must not contain control characters"))
	}
}

// ConceptResourceProblem returns why resource is not a relative file path without ".."
// or an https URL, or "".
func ConceptResourceProblem(resource string) string {
	if strings.ContainsFunc(resource, func(character rune) bool { return unicode.IsControl(character) || unicode.IsSpace(character) }) {
		return "Resource must not contain white space or control characters"
	}
	if strings.HasPrefix(resource, "https://") {
		if len(resource) == len("https://") {
			return "Resource URL needs a host"
		}
		return ""
	}
	if strings.HasPrefix(resource, "/") || strings.Contains(resource, "\\") || strings.Contains(resource, ":") {
		return "Resource must be a relative file path or an https URL"
	}
	file, _, _ := strings.Cut(resource, "#")
	for segment := range strings.SplitSeq(file, "/") {
		if segment == ".." {
			return "Resource path must not contain '..'"
		}
	}
	return ""
}

// checkConceptResource checks the resource of a file source.
func checkConceptResource(errors *fieldErrors, location string, text *string) {
	if err := CheckLength(*text, 1, MaxConceptResourceLength); err != nil {
		errors.add(location, err)
		return
	}
	if message := ConceptResourceProblem(*text); message != "" {
		errors.add(location, valueError(message))
	}
}
