package wire

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Limits for cross-repo knowledge base and isolated task wire fields.
const (
	MaxScopeLength     = 200
	MaxClaimLength     = 1000
	MaxKBQueryLength   = 500
	MaxQuestionLength  = 1000
	MaxEvidencePathLen = 500
	MaxEvidenceExcerpt = 4096
	MaxEvidenceCommit  = 64
	MaxEvidenceItems   = 8
	MaxKBIDLength      = 64
	MaxRepoGroupLength = 80
)

// Allowed literal values for knowledge-base requests.
var (
	FindingKinds = []string{"fact", "contract", "decision"}
	KBTiers      = []string{"live_verified", "pending_publish", "published", "rejected"}
)

const commitPatternText = `^[A-Za-z0-9._-]{1,64}$`

var commitPattern = regexp.MustCompile(commitPatternText)

// FindingEvidence cites a contiguous 1-based inclusive line range and exact excerpt from
// one file in the repository checkout.
type FindingEvidence struct {
	Path      string
	StartLine int64
	EndLine   int64
	Excerpt   string
	Commit    *string
}

// RecordFinding records a verified finding, contract, or decision in the knowledge base.
type RecordFinding struct {
	Workspace       string
	Directory       string
	Token           *string
	SubmissionID    string
	Repo            *string
	Group           *string
	Scope           string
	Kind            string
	Claim           string
	Evidence        []FindingEvidence
	ProposeMarkdown bool
	Supersedes      *string
	Contradicts     *string
	ResolvesGap     *string
}

// SearchKB searches verified findings and enrolled Markdown notes across federated repos.
type SearchKB struct {
	Workspace string
	Directory *string
	Token     *string
	Query     string
	Repo      *string
	Group     *string
	Scope     *string
	Kind      *string
	AfterSeq  int64
}

// RequestKB searches a target repository's knowledge base and opens a knowledge gap.
type RequestKB struct {
	Workspace    string
	Directory    *string
	Token        *string
	SubmissionID string
	TargetRepo   string
	Scope        *string
	Question     string
}

// ClaimTask atomically claims an unassigned pool task in an isolated conversation.
type ClaimTask struct {
	Workspace string
	Token     string
	TaskID    int64
}

// Action returns "record_finding".
func (*RecordFinding) Action() string { return "record_finding" }

// Action returns "search_kb".
func (*SearchKB) Action() string { return "search_kb" }

// Action returns "request_kb".
func (*RequestKB) Action() string { return "request_kb" }

// Action returns "claim_task".
func (*ClaimTask) Action() string { return "claim_task" }

// fields describes the JSON fields of one FindingEvidence object.
func (evidence *FindingEvidence) fields() []fieldSpec {
	return []fieldSpec{
		&textField{key: "path", target: &evidence.Path, rule: checkEvidencePath},
		&intField{key: "start_line", target: &evidence.StartLine, limits: MessageRange, required: true},
		&intField{key: "end_line", target: &evidence.EndLine, limits: MessageRange, required: true},
		&textField{key: "excerpt", target: &evidence.Excerpt, rule: checkEvidenceExcerpt},
		&optionalTextField{key: "commit", target: &evidence.Commit, rule: checkEvidenceCommit},
	}
}

func (request *RecordFinding) schema() requestSchema {
	fields := append(workspaceFields(&request.Workspace, request.Action()),
		&textField{key: "directory", target: &request.Directory, rule: checkCheckout},
		&optionalTextField{key: "token", target: &request.Token, rule: checkKey},
		&textField{key: "submission_id", target: &request.SubmissionID, rule: checkKey},
		&optionalTextField{key: "repo", target: &request.Repo, rule: checkLabel},
		&optionalTextField{key: "group", target: &request.Group, rule: checkRepoGroup},
		&textField{key: "scope", target: &request.Scope, rule: checkScope},
		&literalField{key: "kind", target: &request.Kind, allowed: FindingKinds, fallback: "fact"},
		&textField{key: "claim", target: &request.Claim, rule: checkClaim},
		&evidenceField{key: "evidence", target: &request.Evidence},
		&boolField{key: "propose_markdown", target: &request.ProposeMarkdown},
		&optionalTextField{key: "supersedes", target: &request.Supersedes, rule: checkKBID},
		&optionalTextField{key: "contradicts", target: &request.Contradicts, rule: checkKBID},
		&optionalTextField{key: "resolves_gap", target: &request.ResolvesGap, rule: checkKBID},
	)
	return requestSchema{title: "RecordFinding", fields: fields}
}

func (request *SearchKB) schema() requestSchema {
	fields := append(workspaceFields(&request.Workspace, request.Action()),
		&optionalTextField{key: "directory", target: &request.Directory, rule: checkCheckout},
		&optionalTextField{key: "token", target: &request.Token, rule: checkKey},
		&textField{key: "query", target: &request.Query, rule: checkKBQuery},
		&optionalTextField{key: "repo", target: &request.Repo, rule: checkLabel},
		&optionalTextField{key: "group", target: &request.Group, rule: checkRepoGroup},
		&optionalTextField{key: "scope", target: &request.Scope, rule: checkScope},
		&optionalLiteralField{key: "kind", target: &request.Kind, allowed: FindingKinds},
		&nullableZeroIntField{key: "after_seq", target: &request.AfterSeq, limits: CursorRange},
	)
	return requestSchema{title: "SearchKB", fields: fields}
}

func (request *RequestKB) schema() requestSchema {
	fields := append(workspaceFields(&request.Workspace, request.Action()),
		&optionalTextField{key: "directory", target: &request.Directory, rule: checkCheckout},
		&optionalTextField{key: "token", target: &request.Token, rule: checkKey},
		&textField{key: "submission_id", target: &request.SubmissionID, rule: checkKey},
		&textField{key: "target_repo", target: &request.TargetRepo, rule: checkScope},
		&optionalTextField{key: "scope", target: &request.Scope, rule: checkScope},
		&textField{key: "question", target: &request.Question, rule: checkQuestion},
	)
	return requestSchema{title: "RequestKB", fields: fields}
}

func (request *ClaimTask) schema() requestSchema {
	fields := append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&omitZeroIntField{key: "task_id", target: &request.TaskID, limits: MessageRange},
	)
	return requestSchema{title: "ClaimTask", fields: fields}
}

// omitZeroIntField is an optional strict positive integer stored as int64 (0 when absent
// or null). Encoding omits the field when 0 so additive fields preserve v1 wire output.
type omitZeroIntField struct {
	key    string
	target *int64
	limits IntRange
}

func (field *omitZeroIntField) name() string { return field.key }

func (field *omitZeroIntField) read(errors *fieldErrors, location string, value Value, found bool) bool {
	if !found || value.Kind == Null {
		*field.target = 0
		return true
	}
	number, err := CoerceStrictInt(value, field.limits)
	*field.target = number
	errors.add(location, err)
	return err == nil
}

func (field *omitZeroIntField) check(errors *fieldErrors, location string) {
	if *field.target == 0 {
		return
	}
	errors.add(location, checkInt64Range(*field.target, field.limits))
}

func (field *omitZeroIntField) encode() Value { return IntValue(*field.target) }

func (field *omitZeroIntField) omit() bool { return *field.target == 0 }

// nullableZeroIntField is an optional strict integer with default 0 that accepts absent
// or null as 0 and always encodes its value.
type nullableZeroIntField struct {
	key    string
	target *int64
	limits IntRange
}

func (field *nullableZeroIntField) name() string { return field.key }

func (field *nullableZeroIntField) read(errors *fieldErrors, location string, value Value, found bool) bool {
	if !found || value.Kind == Null {
		*field.target = 0
		return true
	}
	number, err := CoerceStrictInt(value, field.limits)
	*field.target = number
	errors.add(location, err)
	return err == nil
}

func (field *nullableZeroIntField) check(errors *fieldErrors, location string) {
	errors.add(location, checkInt64Range(*field.target, field.limits))
}

func (field *nullableZeroIntField) encode() Value { return IntValue(*field.target) }

// evidenceField is the required 1..8 item evidence list of a RecordFinding request.
type evidenceField struct {
	key    string
	target *[]FindingEvidence
}

func (field *evidenceField) name() string { return field.key }

func (field *evidenceField) read(errors *fieldErrors, location string, value Value, found bool) bool {
	if !found {
		missingField(errors, location)
		return false
	}
	if value.Kind != Array {
		*field.target = nil
		errors.add(location, problem("Input should be a valid list", "list_type"))
		return false
	}
	before := len(errors.fields)
	items := make([]FindingEvidence, 0, len(value.Items))
	for index, raw := range value.Items {
		items = append(items, readEvidenceItem(errors, location+"."+strconv.Itoa(index), raw))
	}
	*field.target = items
	return len(errors.fields) == before
}

// readEvidenceItem reads one evidence JSON object and rejects unknown fields.
func readEvidenceItem(errors *fieldErrors, location string, raw Value) FindingEvidence {
	if raw.Kind != Object {
		errors.add(location, problem("Input should be a valid dictionary", "dict_type"))
		return FindingEvidence{}
	}
	var item FindingEvidence
	readObject(errors, location, raw, item.fields())
	return item
}

func (field *evidenceField) check(errors *fieldErrors, location string) {
	items := *field.target
	if len(items) < 1 {
		errors.add(location, problem("List should have at least 1 item after validation, not 0", "too_short"))
		return
	}
	if len(items) > MaxEvidenceItems {
		errors.add(location, problem("List should have at most 8 items after validation, not more", "too_long"))
		return
	}
	for index := range items {
		itemLocation := location + "." + strconv.Itoa(index)
		checkFields(errors, itemLocation, items[index].fields())
		if items[index].StartLine >= 1 && items[index].EndLine >= 1 && items[index].EndLine < items[index].StartLine {
			errors.add(itemLocation+".end_line", problem("Value error, end_line must be greater than or equal to start_line", "value_error"))
		}
	}
}

func (field *evidenceField) encode() Value {
	encoded := make([]Value, 0, len(*field.target))
	for index := range *field.target {
		encoded = append(encoded, encodeFields((*field.target)[index].fields()))
	}
	return ListValue(encoded)
}

// NormalizeScope strips surrounding whitespace and validates a KB scope or target repo
// name: 1 to 200 code points without control or hidden characters.
func NormalizeScope(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, MaxScopeLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if isHiddenCharacter(character) {
			return "", problem("Value error, Scope must not contain control or format characters", "value_error")
		}
	}
	return stripped, nil
}

// NormalizeBoundedBody strips surrounding whitespace and validates text up to maximum
// code points using Body control-character rules (only \n, \t, \r allowed).
func NormalizeBoundedBody(text string, maximum int) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, maximum); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if unicode.Is(unicode.Cc, character) && character != '\n' && character != '\t' && character != '\r' {
			return "", problem("Value error, Body must not contain control characters", "value_error")
		}
	}
	return stripped, nil
}

// NormalizeKBQuery strips surrounding whitespace and validates a knowledge-base search
// query: 1 to 500 code points without control characters.
func NormalizeKBQuery(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, MaxKBQueryLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if unicode.Is(unicode.Cc, character) {
			return "", problem("Value error, Query must not contain control characters", "value_error")
		}
	}
	return stripped, nil
}

// NormalizeRepoGroup strips surrounding whitespace and validates a repo federation group
// name using Label rules up to 80 code points. When allowEmpty is true, an empty string
// is accepted to clear the group assignment.
func NormalizeRepoGroup(text string, allowEmpty bool) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if stripped == "" && allowEmpty {
		return "", nil
	}
	if err := CheckLength(stripped, 1, MaxRepoGroupLength); err != nil {
		return "", err
	}
	for _, character := range stripped {
		if isHiddenCharacter(character) {
			return "", problem("Value error, Group must not contain control or format characters", "value_error")
		}
	}
	if norm.NFKC.String(stripped) != stripped {
		return "", problem("Value error, Group must be in Unicode NFKC normal form", "value_error")
	}
	return stripped, nil
}

// CheckKBID validates a knowledge-base claim or gap identifier (1 to 64 code points,
// without whitespace or control/hidden characters).
func CheckKBID(text string) *FieldError {
	if err := CheckLength(text, 1, MaxKBIDLength); err != nil {
		return err
	}
	for _, character := range text {
		if isHiddenCharacter(character) || unicode.IsSpace(character) {
			return problem("Value error, Identifier must not contain whitespace or control characters", "value_error")
		}
	}
	return nil
}

// CheckEvidencePath validates an evidence or publication path (1 to 500 code points,
// without NUL or control characters).
func CheckEvidencePath(text string) *FieldError {
	if err := CheckLength(text, 1, MaxEvidencePathLen); err != nil {
		return err
	}
	for _, character := range text {
		if character == 0 || unicode.Is(unicode.Cc, character) {
			return problem("Value error, Path must not contain control characters", "value_error")
		}
	}
	return nil
}

// CheckEvidenceExcerpt validates a cited code excerpt without stripping indentation.
func CheckEvidenceExcerpt(text string) *FieldError {
	if err := CheckLength(text, 1, MaxEvidenceExcerpt); err != nil {
		return err
	}
	if strings.ContainsRune(text, 0) {
		return problem("Value error, Excerpt must not contain NUL characters", "value_error")
	}
	return nil
}

func checkScope(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, NormalizeScope)
}

func checkClaim(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, func(value string) (string, *FieldError) {
		return NormalizeBoundedBody(value, MaxClaimLength)
	})
}

func checkQuestion(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, func(value string) (string, *FieldError) {
		return NormalizeBoundedBody(value, MaxQuestionLength)
	})
}

func checkKBQuery(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, NormalizeKBQuery)
}

func checkRepoGroup(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, func(value string) (string, *FieldError) {
		return NormalizeRepoGroup(value, false)
	})
}

func checkClearableRepoGroup(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, func(value string) (string, *FieldError) {
		return NormalizeRepoGroup(value, true)
	})
}

func checkKBID(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckKBID(*text))
}

func checkEvidencePath(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckEvidencePath(*text))
}

func checkEvidenceExcerpt(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckEvidenceExcerpt(*text))
}

func checkEvidenceCommit(errors *fieldErrors, location string, text *string) {
	errors.add(location, CheckPattern(*text, commitPattern, commitPatternText))
}
