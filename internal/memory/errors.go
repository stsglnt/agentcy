package memory

import (
	"errors"
	"fmt"
)

// Domain sentinel errors returned by the knowledge base engine. Callers in the core
// daemon can check IsUserError to distinguish safe client rejections from internal
// failures.
var (
	// ErrInvalidInput reports a malformed or out-of-range request field.
	ErrInvalidInput = errors.New("invalid knowledge base input")
	// ErrPathEscape reports a relative or symbolic-link path that resolves outside the
	// repository root.
	ErrPathEscape = errors.New("path resolves outside repository root")
	// ErrNotEnrolled reports a publication target outside the repository's enrolled
	// knowledge paths.
	ErrNotEnrolled = errors.New("path is outside enrolled knowledge locations")
	// ErrExcerptMismatch reports cited evidence lines that do not match the file on disk.
	ErrExcerptMismatch = errors.New("evidence excerpt does not match file on disk")
	// ErrSubmissionConflict reports reuse of a submission key for a different payload.
	ErrSubmissionConflict = errors.New("submission ID already used for a different entry")
	// ErrNotFound reports a referenced claim, gap, or repository that does not exist.
	ErrNotFound = errors.New("knowledge entry not found")
	// ErrPublicationConflict reports that a Markdown file changed on disk between reading
	// its base hash and applying a journaled publication.
	ErrPublicationConflict = errors.New("publication conflict: target Markdown file diverged on disk")
	// ErrAlreadyPublished reports an attempt to reject or re-approve an already published
	// claim.
	ErrAlreadyPublished = errors.New("claim is already published")
)

// ValidationError wraps a domain sentinel with a clear user-facing rejection message.
type ValidationError struct {
	Cause   error
	Message string
}

// Error returns the user-facing validation message.
func (err *ValidationError) Error() string {
	return err.Message
}

// Unwrap returns the underlying sentinel error for errors.Is matching.
func (err *ValidationError) Unwrap() error {
	return err.Cause
}

// EvidenceMismatchError reports the exact cited versus actual lines when deterministic
// evidence verification fails.
type EvidenceMismatchError struct {
	Path      string
	StartLine int
	EndLine   int
	Cited     string
	Actual    string
}

// Error formats the mismatch clearly for the caller without exposing host secrets.
func (err *EvidenceMismatchError) Error() string {
	return fmt.Sprintf(
		"Evidence mismatch in %s:%d-%d: cited %q does not match actual %q",
		err.Path, err.StartLine, err.EndLine, truncateForError(err.Cited), truncateForError(err.Actual),
	)
}

// Unwrap allows callers to match EvidenceMismatchError with ErrExcerptMismatch.
func (err *EvidenceMismatchError) Unwrap() error {
	return ErrExcerptMismatch
}

// userSentinelErrors lists every sentinel error safe to surface directly to clients.
var userSentinelErrors = []error{
	ErrInvalidInput,
	ErrPathEscape,
	ErrNotEnrolled,
	ErrExcerptMismatch,
	ErrSubmissionConflict,
	ErrNotFound,
	ErrPublicationConflict,
	ErrAlreadyPublished,
}

// IsUserError reports whether err is a domain rejection whose text is safe to return
// directly to a member or operator client.
func IsUserError(err error) bool {
	if err == nil {
		return false
	}
	var validation *ValidationError
	var mismatch *EvidenceMismatchError
	if errors.As(err, &validation) || errors.As(err, &mismatch) {
		return true
	}
	for _, sentinel := range userSentinelErrors {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

// validationErrorf creates a ValidationError wrapping cause.
func validationErrorf(cause error, format string, args ...any) error {
	return &ValidationError{
		Cause:   cause,
		Message: fmt.Sprintf(format, args...),
	}
}

// truncateForError caps excerpt snippets inside error messages so mismatch messages
// stay readable and bounded.
func truncateForError(text string) string {
	const maxRunes = 240
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "..."
}
