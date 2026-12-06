package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/witseko/agentcy/internal/evidence"
	"github.com/witseko/agentcy/internal/export"
	"github.com/witseko/agentcy/internal/wire"
)

// This file keeps the curated concepts of a conversation: documents that a lead distills
// from the chat for its Open Knowledge Format export, and that only the human verifies.

// The refusals of the concept rules.
const (
	conceptWriterOnly = "Only a lead or co-lead can write concepts"
	conceptListOnly   = "Only a lead or co-lead can list concepts in an isolated conversation"
	unknownConcept    = "Unknown concept"
	staleConcept      = "Concept cites lines that changed (sources: %s). Ask the lead to update it before verifying it."
)

// maxConceptsPerConversation caps the concepts of one conversation.
const maxConceptsPerConversation = 500

// The concept statuses that the rules change.
const (
	conceptDraft  = "draft"
	conceptStable = "stable"
)

// conceptVerification is one human review of a concept.
type conceptVerification struct {
	by       string
	at       int64
	revision int64
}

// storedConcept is one concept row with its author, sources and verifications.
type storedConcept struct {
	id           int64
	room         string
	path         string
	kind         string
	title        string
	description  sql.NullString
	body         string
	tags         []string
	status       string
	supersededBy sql.NullString
	author       int64
	authorLabel  string
	authorRole   int64
	authorModel  sql.NullString
	generated    int64
	updated      int64
	revision     int64
	sources      []wire.ConceptSource
	checks       map[string]sourceCheck
	verified     []conceptVerification
}

// verifiedTimes returns the review times for the current text revision, oldest first.
func (concept *storedConcept) verifiedTimes() []int64 {
	times := make([]int64, 0, len(concept.verified))
	for _, verification := range concept.verified {
		if verification.revision == concept.revision {
			times = append(times, verification.at)
		}
	}
	return times
}

// trust returns the OKF trust tier of the concept's current text.
func (concept *storedConcept) trust() string {
	return export.Trust(slices.ContainsFunc(concept.verified, func(review conceptVerification) bool {
		return review.revision == concept.revision
	}))
}

const selectConcepts = `SELECT concept.id, concept.path, concept.type, concept.title, concept.description, concept.body, concept.tags, concept.status, superseding.path, concept.author, participant.label, participant.role, concept.author_model, concept.generated, concept.updated, concept.revision
FROM concept JOIN participant ON participant.id = concept.author LEFT OUTER JOIN concept AS superseding ON superseding.id = concept.superseded_by
WHERE concept.room = ?`

// loadConcepts reads the concepts of a room sorted by path, with their sources and
// verifications. A non-empty path limits them to that one concept.
func loadConcepts(ctx context.Context, tx *sql.Tx, room, path string) ([]*storedConcept, error) {
	query, arguments := selectConcepts, []any{room}
	if path != "" {
		query, arguments = query+" AND concept.path = ?", append(arguments, path)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY concept.path", arguments...)
	if err != nil {
		return nil, err
	}
	concepts, err := scanConcepts(rows)
	if err != nil {
		return nil, err
	}
	for _, concept := range concepts {
		concept.room = room
		if concept.sources, concept.checks, err = loadConceptSources(ctx, tx, concept.id); err != nil {
			return nil, err
		}
		if concept.verified, err = loadConceptVerifications(ctx, tx, concept.id); err != nil {
			return nil, err
		}
	}
	return concepts, nil
}

// scanConcepts reads the rows of selectConcepts and closes them.
func scanConcepts(rows *sql.Rows) ([]*storedConcept, error) {
	defer rows.Close()
	var concepts []*storedConcept
	for rows.Next() {
		concept := &storedConcept{}
		var tags sql.NullString
		if err := rows.Scan(&concept.id, &concept.path, &concept.kind, &concept.title, &concept.description,
			&concept.body, &tags, &concept.status, &concept.supersededBy, &concept.author, &concept.authorLabel,
			&concept.authorRole, &concept.authorModel, &concept.generated, &concept.updated, &concept.revision); err != nil {
			return nil, err
		}
		concept.tags = []string{}
		if tags.Valid {
			if err := json.Unmarshal([]byte(tags.String), &concept.tags); err != nil {
				return nil, fmt.Errorf("read tags of concept %d: %w", concept.id, err)
			}
		}
		concepts = append(concepts, concept)
	}
	return concepts, rows.Err()
}

const selectConceptSources = `SELECT source_id, message, resource, excerpt, "commit", start_line, end_line, lines_sha256, file_size, file_modified
FROM concept_source WHERE concept = ? ORDER BY rowid`

// loadConceptSources reads the sources of a concept in the order they were written, and
// the checks of the file sources that were checked, by source ID.
func loadConceptSources(ctx context.Context, tx *sql.Tx, concept int64) ([]wire.ConceptSource, map[string]sourceCheck, error) {
	rows, err := tx.QueryContext(ctx, selectConceptSources, concept)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	sources := []wire.ConceptSource{}
	checks := map[string]sourceCheck{}
	for rows.Next() {
		var source wire.ConceptSource
		var message, startLine, endLine, fileSize, fileModified sql.NullInt64
		var resource, excerpt, commit, linesSHA256 sql.NullString
		if err := rows.Scan(&source.ID, &message, &resource, &excerpt, &commit, &startLine, &endLine, &linesSHA256, &fileSize, &fileModified); err != nil {
			return nil, nil, err
		}
		source.Message = optionalInt(message)
		source.Resource, source.Excerpt, source.Commit = optionalText(resource), optionalText(excerpt), optionalText(commit)
		sources = append(sources, source)
		if linesSHA256.Valid && resource.Valid {
			path, _, _, _ := evidence.ParseResource(resource.String)
			checks[source.ID] = sourceCheck{
				path: path, startLine: int(startLine.Int64), endLine: int(endLine.Int64),
				fingerprint: evidence.Fingerprint{LinesSHA256: linesSHA256.String, FileSize: fileSize.Int64, FileModified: fileModified.Int64},
			}
		}
	}
	return sources, checks, rows.Err()
}

const selectConceptVerifications = `SELECT participant.label, concept_review.at, concept_review.revision
FROM concept_review JOIN participant ON participant.id = concept_review.verifier
WHERE concept_review.concept = ? ORDER BY concept_review.at, concept_review.rowid`

// loadConceptVerifications reads the verifications of a concept, oldest first.
func loadConceptVerifications(ctx context.Context, tx *sql.Tx, concept int64) ([]conceptVerification, error) {
	rows, err := tx.QueryContext(ctx, selectConceptVerifications, concept)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	verifications := []conceptVerification{}
	for rows.Next() {
		var verification conceptVerification
		if err := rows.Scan(&verification.by, &verification.at, &verification.revision); err != nil {
			return nil, err
		}
		verifications = append(verifications, verification)
	}
	return verifications, rows.Err()
}

// optionalInt returns a pointer to a set number, or nil.
func optionalInt(number sql.NullInt64) *int64 {
	if !number.Valid {
		return nil
	}
	return &number.Int64
}

// optionalText returns a pointer to a set text, or nil.
func optionalText(text sql.NullString) *string {
	if !text.Valid {
		return nil
	}
	return &text.String
}

// writeConcept creates or replaces the concept at the request's path as member, after it
// checks the quoted file sources against the conversation's repository. A write that
// changes nothing stored records nothing, so a retry is safe without a submission ID.
func (handler *Handler) writeConcept(ctx context.Context, tx *sql.Tx, workspace string, member *participant, request *wire.WriteConcept, now int64) (wire.Value, error) {
	if err := checkConceptWriter(member); err != nil {
		return wire.Value{}, err
	}
	existing, err := loadConcepts(ctx, tx, member.Room, request.Path)
	if err != nil {
		return wire.Value{}, err
	}
	var previous *storedConcept
	if len(existing) > 0 {
		previous = existing[0]
	} else if err := checkConceptCap(ctx, tx, member.Room); err != nil {
		return wire.Value{}, err
	}
	supersededBy, err := checkConceptReferences(ctx, tx, member.Room, request)
	if err != nil {
		return wire.Value{}, err
	}
	checks, err := handler.checkConceptSources(ctx, tx, workspace, member.Room, request.Sources)
	if err != nil {
		return wire.Value{}, err
	}
	if previous != nil && sameConcept(previous, request) {
		return conceptWriteResult(previous.path, previous.status, previous.generated, previous.updated, false), nil
	}
	generated := now
	if previous != nil && sameText(previous, request) {
		generated = previous.generated
	}
	id, err := storeConcept(ctx, tx, member, request, previous, supersededBy, generated, now)
	if err != nil {
		return wire.Value{}, err
	}
	if err := storeConceptSources(ctx, tx, id, request.Sources, checks); err != nil {
		return wire.Value{}, err
	}
	verb := "drafted"
	if previous != nil {
		verb = "updated"
	}
	if err := recordEvent(ctx, tx, member.Room, member.ID, fmt.Sprintf("Concept %s %s by %s", request.Path, verb, member.Label), now); err != nil {
		return wire.Value{}, err
	}
	return conceptWriteResult(request.Path, request.Status, generated, now, true), nil
}

// checkConceptWriter refuses a retired member, a worker, and a closed conversation.
func checkConceptWriter(member *participant) error {
	switch {
	case member.Retired:
		return reject(retiredError)
	case !isLeader(member.Role):
		return reject(conceptWriterOnly)
	case !member.Open:
		return reject(conversationClosed)
	}
	return checkNotPaused(member)
}

const countConcepts = `SELECT count(*) FROM concept WHERE concept.room = ?`

// checkConceptCap refuses a new concept when the conversation has the most it may have.
func checkConceptCap(ctx context.Context, tx *sql.Tx, room string) error {
	var count int
	if err := tx.QueryRowContext(ctx, countConcepts, room).Scan(&count); err != nil {
		return err
	}
	if count >= maxConceptsPerConversation {
		return rejectf("A conversation can have at most %d concepts", maxConceptsPerConversation)
	}
	return nil
}

const (
	selectRoomMessage = `SELECT 1 FROM message WHERE message.id = ? AND message.room = ?`
	selectConceptID   = `SELECT concept.id FROM concept WHERE concept.room = ? AND concept.path = ?`
)

// checkConceptReferences checks that each message source is a published message of the
// room and that superseded_by names another concept of the room. It returns the ID of
// that concept, or a null ID without one.
func checkConceptReferences(ctx context.Context, tx *sql.Tx, room string, request *wire.WriteConcept) (sql.NullInt64, error) {
	for index, source := range request.Sources {
		if source.Message == nil {
			continue
		}
		found, err := firstValueSet(ctx, tx, selectRoomMessage, *source.Message, room)
		if err != nil {
			return sql.NullInt64{}, err
		}
		if !found {
			return sql.NullInt64{}, rejectf("sources.%d.message: message %d is not a published message of this conversation", index, *source.Message)
		}
	}
	if request.SupersededBy == nil {
		return sql.NullInt64{}, nil
	}
	if *request.SupersededBy == request.Path {
		return sql.NullInt64{}, reject("superseded_by: a concept cannot supersede itself")
	}
	var id int64
	err := tx.QueryRowContext(ctx, selectConceptID, room, *request.SupersededBy).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, rejectf("superseded_by: no concept at %s in this conversation", *request.SupersededBy)
	}
	if err != nil {
		return sql.NullInt64{}, err
	}
	return sql.NullInt64{Int64: id, Valid: true}, nil
}

// sameText reports whether a write keeps the type, title, description and body, the
// fields whose change makes a new generated time.
func sameText(concept *storedConcept, request *wire.WriteConcept) bool {
	return concept.kind == request.Type && concept.title == request.Title &&
		concept.description == nullText(request.Description) && concept.body == request.Body
}

// sameConcept reports whether a write would store exactly what is stored already.
func sameConcept(concept *storedConcept, request *wire.WriteConcept) bool {
	return sameText(concept, request) && slices.Equal(concept.tags, request.Tags) &&
		concept.status == request.Status && concept.supersededBy == nullText(request.SupersededBy) &&
		slices.EqualFunc(concept.sources, request.Sources, sameSource)
}

// sameSource reports whether two sources are equal field by field.
func sameSource(left, right wire.ConceptSource) bool {
	return left.ID == right.ID && sameOptional(left.Message, right.Message) && sameOptional(left.Resource, right.Resource) &&
		sameOptional(left.Excerpt, right.Excerpt) && sameOptional(left.Commit, right.Commit)
}

// sameOptional reports whether two optional values are both absent or equal.
func sameOptional[Value comparable](left, right *Value) bool {
	return (left == nil) == (right == nil) && (left == nil || *left == *right)
}

// nullText turns an optional text into a nullable column value.
func nullText(text *string) sql.NullString {
	if text == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *text, Valid: true}
}

const (
	insertConcept = `INSERT INTO concept (room, path, type, title, description, body, tags, status, superseded_by, author, author_model, generated, updated)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateConcept = `UPDATE concept SET type = ?, title = ?, description = ?, body = ?, tags = ?, status = ?, superseded_by = ?, author = ?, author_model = ?, generated = ?, updated = ?, revision = ?
WHERE concept.id = ?`
	deleteConceptSources = `DELETE FROM concept_source WHERE concept = ?`
	insertConceptSource  = `INSERT INTO concept_source (concept, source_id, message, resource, excerpt, "commit", start_line, end_line, lines_sha256, file_size, file_modified)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
)

// storeConcept inserts a new concept, or replaces every field of previous, and returns
// its ID.
func storeConcept(ctx context.Context, tx *sql.Tx, member *participant, request *wire.WriteConcept, previous *storedConcept, supersededBy sql.NullInt64, generated, now int64) (int64, error) {
	tags, err := json.Marshal(request.Tags)
	if err != nil {
		return 0, err
	}
	description := nullText(request.Description)
	if previous == nil {
		inserted, err := tx.ExecContext(ctx, insertConcept, member.Room, request.Path, request.Type, request.Title, description,
			request.Body, string(tags), request.Status, supersededBy, member.ID, member.Model, generated, now)
		if err != nil {
			return 0, err
		}
		return inserted.LastInsertId()
	}
	revision := previous.revision
	if !sameText(previous, request) {
		revision++
	}
	_, err = tx.ExecContext(ctx, updateConcept, request.Type, request.Title, description, request.Body, string(tags),
		request.Status, supersededBy, member.ID, member.Model, generated, now, revision, previous.id)
	return previous.id, err
}

// storeConceptSources replaces the sources of a concept, with the check of each file
// source that has one.
func storeConceptSources(ctx context.Context, tx *sql.Tx, concept int64, sources []wire.ConceptSource, checks map[string]sourceCheck) error {
	if _, err := tx.ExecContext(ctx, deleteConceptSources, concept); err != nil {
		return err
	}
	for _, source := range sources {
		var startLine, endLine, fileSize, fileModified sql.NullInt64
		var linesSHA256 sql.NullString
		if check, checked := checks[source.ID]; checked {
			startLine = sql.NullInt64{Int64: int64(check.startLine), Valid: true}
			endLine = sql.NullInt64{Int64: int64(check.endLine), Valid: true}
			linesSHA256 = sql.NullString{String: check.fingerprint.LinesSHA256, Valid: true}
			fileSize = sql.NullInt64{Int64: check.fingerprint.FileSize, Valid: true}
			fileModified = sql.NullInt64{Int64: check.fingerprint.FileModified, Valid: true}
		}
		if _, err := tx.ExecContext(ctx, insertConceptSource, concept, source.ID, source.Message, source.Resource, source.Excerpt, source.Commit,
			startLine, endLine, linesSHA256, fileSize, fileModified); err != nil {
			return err
		}
	}
	return nil
}

// conceptWriteResult is the reply of write_concept.
func conceptWriteResult(path, status string, generated, updated int64, changed bool) wire.Value {
	result := wire.NewObject()
	result.Set("path", wire.TextValue(path))
	result.Set("status", wire.TextValue(status))
	result.Set("generated", wire.IntValue(generated))
	result.Set("updated", wire.IntValue(updated))
	result.Set("changed", wire.BoolValue(changed))
	return result
}

// listConcepts serves list_concepts: a summary of each concept, sorted by path. In an
// isolated conversation only a lead or co-lead may list them, because a concept may cite
// any lane.
func (handler *Handler) listConcepts(ctx context.Context, tx *sql.Tx, workspace string, member *participant) (wire.Value, error) {
	if !isLeader(member.Role) {
		isolated, err := IsRoomIsolated(ctx, tx, member.Room)
		if err != nil {
			return wire.Value{}, err
		}
		if isolated {
			return wire.Value{}, reject(conceptListOnly)
		}
	}
	summaries, err := handler.conceptSummaries(ctx, tx, workspace, member.Room)
	if err != nil {
		return wire.Value{}, err
	}
	return singleField("concepts", wire.ListValue(summaries)), nil
}

const selectConceptSummaries = `SELECT path, type, title, status, updated,
	EXISTS (SELECT 1 FROM concept_review AS review WHERE review.concept = concept.id AND review.revision = concept.revision)
FROM concept WHERE room = ? ORDER BY path`

// conceptSummaries reads lightweight rows for a list, with the stale state of each
// concept. The room cap bounds the reply.
func (handler *Handler) conceptSummaries(ctx context.Context, tx *sql.Tx, workspace, room string) ([]wire.Value, error) {
	stale, err := handler.roomStaleSources(ctx, tx, workspace, room)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, selectConceptSummaries, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []wire.Value{}
	for rows.Next() {
		var path, kind, title, status string
		var updated int64
		var verified bool
		if err := rows.Scan(&path, &kind, &title, &status, &updated, &verified); err != nil {
			return nil, err
		}
		summary := wire.NewObject()
		summary.Set("path", wire.TextValue(path))
		summary.Set("type", wire.TextValue(kind))
		summary.Set("title", wire.TextValue(title))
		summary.Set("status", wire.TextValue(status))
		summary.Set("trust", wire.TextValue(export.Trust(verified)))
		setStale(summary, stale[path])
		summary.Set("updated", wire.IntValue(updated))
		summaries = append(summaries, summary)
	}
	return summaries, rows.Err()
}

// operatorConcepts lists summaries or fetches one concept with its text and sources.
func (handler *Handler) operatorConcepts(ctx context.Context, tx *sql.Tx, workspace string, request *wire.OperatorConcepts) (wire.Value, error) {
	human, err := humanActor(ctx, tx, request.Conversation)
	if err != nil {
		return wire.Value{}, err
	}
	var values []wire.Value
	if request.Path == nil {
		values, err = handler.conceptSummaries(ctx, tx, workspace, human.Room)
	} else {
		values, err = handler.conceptValues(ctx, tx, workspace, human.Room, *request.Path)
	}
	if err != nil {
		return wire.Value{}, err
	}
	result := singleField("conversation", wire.TextValue(human.Room))
	result.Set("concepts", wire.ListValue(values))
	return result, nil
}

const (
	insertConceptVerification = `INSERT OR IGNORE INTO concept_review (concept, verifier, at, revision) VALUES (?, ?, ?, ?)`
	stabilizeConcept          = `UPDATE concept SET status = ? WHERE concept.id = ? AND concept.status = ?`
)

// verifyConcept records the human's review of a concept at now in any state of the
// conversation. A draft becomes stable; a deprecated concept stays deprecated. A second
// review in the same second changes nothing. A stale concept cannot be verified, because
// its text describes lines that changed.
func (handler *Handler) verifyConcept(ctx context.Context, tx *sql.Tx, workspace string, human *participant, request *wire.OperatorVerifyConcept, now int64) (wire.Value, error) {
	path := request.Path
	concepts, err := loadConcepts(ctx, tx, human.Room, path)
	if err != nil {
		return wire.Value{}, err
	}
	if len(concepts) == 0 {
		return wire.Value{}, reject(unknownConcept)
	}
	concept := concepts[0]
	if request.Revision != concept.revision {
		return wire.Value{}, reject("Concept changed. Review the current revision before verifying it.")
	}
	stale, err := handler.staleSources(ctx, tx, workspace, concept)
	if err != nil {
		return wire.Value{}, err
	}
	if len(stale) > 0 {
		return wire.Value{}, rejectf(staleConcept, strings.Join(stale, ", "))
	}
	inserted, err := tx.ExecContext(ctx, insertConceptVerification, concept.id, human.ID, now, concept.revision)
	if err != nil {
		return wire.Value{}, err
	}
	if added, err := inserted.RowsAffected(); err != nil || added == 0 {
		return conceptValue(concepts[0], stale), err
	}
	if _, err := tx.ExecContext(ctx, stabilizeConcept, conceptStable, concepts[0].id, conceptDraft); err != nil {
		return wire.Value{}, err
	}
	if err := recordEvent(ctx, tx, human.Room, human.ID, fmt.Sprintf("Concept %s verified by %s", path, human.Label), now); err != nil {
		return wire.Value{}, err
	}
	concepts, err = loadConcepts(ctx, tx, human.Room, path)
	if err != nil {
		return wire.Value{}, err
	}
	return conceptValue(concepts[0], stale), nil
}

// conceptValues describes the concept at path, if any, with its stale sources.
func (handler *Handler) conceptValues(ctx context.Context, tx *sql.Tx, workspace, room, path string) ([]wire.Value, error) {
	concepts, err := loadConcepts(ctx, tx, room, path)
	if err != nil {
		return nil, err
	}
	values := make([]wire.Value, 0, len(concepts))
	for _, concept := range concepts {
		stale, err := handler.staleSources(ctx, tx, workspace, concept)
		if err != nil {
			return nil, err
		}
		values = append(values, conceptValue(concept, stale))
	}
	return values, nil
}

// setStale records whether a concept is stale and which sources changed.
func setStale(value wire.Value, staleSources []string) {
	value.Set("stale", wire.BoolValue(len(staleSources) > 0))
	value.Set("stale_sources", wire.TextList(staleSources))
}

// conceptValue describes one concept for the operator protocol.
func conceptValue(concept *storedConcept, staleSources []string) wire.Value {
	value := wire.NewObject()
	value.Set("path", wire.TextValue(concept.path))
	value.Set("type", wire.TextValue(concept.kind))
	value.Set("title", wire.TextValue(concept.title))
	value.Set("description", nullableText(concept.description))
	value.Set("body", wire.TextValue(concept.body))
	value.Set("tags", wire.TextList(concept.tags))
	value.Set("status", wire.TextValue(concept.status))
	value.Set("superseded_by", nullableText(concept.supersededBy))
	value.Set("author", wire.TextValue(concept.authorLabel))
	value.Set("author_model", nullableText(concept.authorModel))
	value.Set("generated", wire.IntValue(concept.generated))
	value.Set("updated", wire.IntValue(concept.updated))
	value.Set("revision", wire.IntValue(concept.revision))
	value.Set("trust", wire.TextValue(concept.trust()))
	setStale(value, staleSources)
	sources := make([]wire.Value, 0, len(concept.sources))
	for _, source := range concept.sources {
		entry := wire.NewObject()
		entry.Set("id", wire.TextValue(source.ID))
		entry.Set("message", optionalIntValue(source.Message))
		entry.Set("resource", optionalTextValue(source.Resource))
		entry.Set("excerpt", optionalTextValue(source.Excerpt))
		entry.Set("commit", optionalTextValue(source.Commit))
		_, checked := concept.checks[source.ID]
		entry.Set("checked", wire.BoolValue(checked))
		sources = append(sources, entry)
	}
	value.Set("sources", wire.ListValue(sources))
	verifications := make([]wire.Value, 0, len(concept.verified))
	for _, verification := range concept.verified {
		entry := wire.NewObject()
		entry.Set("by", wire.TextValue(verification.by))
		entry.Set("at", wire.IntValue(verification.at))
		entry.Set("revision", wire.IntValue(verification.revision))
		verifications = append(verifications, entry)
	}
	value.Set("verifications", wire.ListValue(verifications))
	return value
}

// optionalIntValue returns a number or null.
func optionalIntValue(number *int64) wire.Value {
	if number == nil {
		return wire.NullValue()
	}
	return wire.IntValue(*number)
}

// optionalTextValue returns a text or null.
func optionalTextValue(text *string) wire.Value {
	if text == nil {
		return wire.NullValue()
	}
	return wire.TextValue(*text)
}
