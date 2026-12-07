package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/core"
	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/tokens"
	"github.com/witseko/agentcy/internal/wire"
)

// A participant shares a file in chunks with share_file, attaches it to one message with
// post's files, and any participant who can see that message reads it with read_file. The
// bytes live in internal/files; the shared_file table records who shared each file, in
// which room, and which message carries it. A file is expired when it was removed at
// close or is older than wire.MaxFileAge; expiry is derived from the time of the request
// and never written by the sweep. No file I/O runs inside a write transaction.

// The refusals of the file requests. A missing file and a file the caller may not see
// give the same text, because file IDs are guessable integers.
const (
	unknownFileFormat      = "Unknown file #%d"
	expiredFileFormat      = "File #%d expired"
	fileSharingUnavailable = "File sharing is not available"
	fileStorageFailed      = "Could not store the shared file; retry later"
	fileReadFailed         = "Could not read the shared file; retry later"
	fileOffsetPastEnd      = "Offset is past the end of the file"
	fileOffsetInsideChar   = "Offset must be a next_offset of an earlier read"
	proposalFilesError     = "Proposals cannot carry files"
	humanFilesError        = "The human cannot attach files to a message"
	tooManyFilesFormat     = "A message carries at most %d files"
	fileListedTwiceFormat  = "File #%d is listed twice"
	fileAttachedFormat     = "File #%d is already attached to a message"
	liveFilesFormat        = "This conversation already has %d live shared files; wait until older ones expire"
	liveFileBytesFormat    = "The live shared files of this conversation would exceed %d MiB; wait until older ones expire"
	closedFilesCleanup     = "Could not delete the shared files of a closed conversation"
)

// imageReadTokens is the flat input-token estimate of reading one image. Hosts scale an
// image down before the model sees it, so its cost does not follow its byte size.
const imageReadTokens = 1600

// fileAgeSeconds is wire.MaxFileAge in the store's Unix seconds.
const fileAgeSeconds = int64(wire.MaxFileAge / time.Second)

// clientFileErrors are the errors of internal/files whose texts a client may see. Any
// other error of the file store can hold a path, so the client gets a fixed text instead.
var clientFileErrors = []error{
	files.ErrInvalidName, files.ErrUploadOffset, files.ErrUploadTooLarge, files.ErrTooManyUploads,
	files.ErrFilesDirectory, files.ErrUploadNotFound, files.ErrSharedFileMissing,
	files.ErrEmptyFile, files.ErrUnsupportedFile, files.ErrDamagedImage, files.ErrImageTooLarge,
	files.ErrImageTooWide, files.ErrTextTooLarge,
}

// messageFile is a shared file as a message shows it.
type messageFile struct {
	id        int64
	name      string
	mediaType string
	size      int64
	expired   bool
	expiresAt int64
}

// sharedFile is one row of shared_file with its derived expiry.
type sharedFile struct {
	messageFile
	uploader int64
	message  sql.NullInt64
	blob     string
}

const selectSharedFile = `SELECT id, name, media_type, size, removed IS NOT NULL OR created <= ?, uploader, message, blob
FROM shared_file
WHERE id = ? AND room = ?`

const selectMessageFilesPrefix = `SELECT message, id, name, media_type, size, removed IS NOT NULL OR created <= ?, created
FROM shared_file
WHERE message IN (`

const selectLiveFileUsage = `SELECT count(*), coalesce(sum(size), 0)
FROM shared_file
WHERE room = ? AND removed IS NULL AND created > ?`

const insertSharedFile = `INSERT INTO shared_file (room, uploader, name, media_type, size, blob, created) VALUES (?, ?, ?, ?, ?, ?, ?)`

const attachSharedFile = `UPDATE shared_file SET message = ? WHERE id = ? AND message IS NULL`

const selectAttachedFiles = `SELECT id FROM shared_file WHERE message = ? ORDER BY id`

const removeRoomFiles = `UPDATE shared_file SET removed = ? WHERE room = ? AND removed IS NULL`

const selectRemovedBlobs = `SELECT blob FROM shared_file WHERE room = ? AND removed IS NOT NULL`

// expiryCutoff returns the newest creation time at which a file has expired by age at now.
func expiryCutoff(now int64) int64 {
	return now - fileAgeSeconds
}

// unknownFile refuses a file that does not exist or that the caller may not see.
func unknownFile(id int64) error {
	return rejectf(unknownFileFormat, id)
}

// expiredFile refuses a file that the caller may see but that has expired.
func expiredFile(id int64) error {
	return rejectf(expiredFileFormat, id)
}

// loadSharedFile loads one file of a room. found is false when the room has no file with
// that ID.
func loadSharedFile(ctx context.Context, tx *sql.Tx, room string, id, now int64) (sharedFile, bool, error) {
	var file sharedFile
	err := tx.QueryRowContext(ctx, selectSharedFile, expiryCutoff(now), id, room).Scan(
		&file.id, &file.name, &file.mediaType, &file.size, &file.expired, &file.uploader, &file.message, &file.blob)
	if errors.Is(err, sql.ErrNoRows) {
		return sharedFile{}, false, nil
	}
	return file, err == nil, err
}

// loadMessageFiles returns the files that each of the given messages carries, in file ID
// order.
func loadMessageFiles(ctx context.Context, tx *sql.Tx, messageIDs []int64, now int64) (map[int64][]messageFile, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	arguments := []any{expiryCutoff(now)}
	for _, id := range messageIDs {
		arguments = append(arguments, id)
	}
	rows, err := tx.QueryContext(ctx, selectMessageFilesPrefix+placeholders(len(messageIDs))+") ORDER BY id", arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byMessage := map[int64][]messageFile{}
	for rows.Next() {
		var message int64
		var created int64
		var file messageFile
		if err := rows.Scan(&message, &file.id, &file.name, &file.mediaType, &file.size, &file.expired, &created); err != nil {
			return nil, err
		}
		file.expiresAt = created + fileAgeSeconds
		byMessage[message] = append(byMessage[message], file)
	}
	return byMessage, rows.Err()
}

// attachFiles sets Files on each message row that carries shared files.
func attachFiles(ctx context.Context, tx *sql.Tx, rows []messageRow, now int64) error {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	byMessage, err := loadMessageFiles(ctx, tx, ids, now)
	if err != nil {
		return err
	}
	for index := range rows {
		rows[index].Files = byMessage[rows[index].ID]
	}
	return nil
}

// filesValue returns the files field of a message: id, name, media_type and size of each
// file, and expired only when it is true. Operator pages also include the live expiry time.
func filesValue(attached []messageFile, includeExpiry bool) wire.Value {
	values := make([]wire.Value, 0, len(attached))
	for _, file := range attached {
		value := wire.NewObject()
		value.Set("id", wire.IntValue(file.id))
		value.Set("name", wire.TextValue(file.name))
		value.Set("media_type", wire.TextValue(file.mediaType))
		value.Set("size", wire.IntValue(file.size))
		if file.expired {
			value.Set("expired", wire.BoolValue(true))
		} else if includeExpiry {
			value.Set("expires_at", wire.IntValue(file.expiresAt))
		}
		values = append(values, value)
	}
	return wire.ListValue(values)
}

// fileStore returns the store of shared files, or a refusal when the process has none.
func (handler *Handler) fileStore() (*files.Store, error) {
	if handler.files == nil {
		return nil, reject(fileSharingUnavailable)
	}
	return handler.files, nil
}

// fileError turns an error of internal/files into a refusal. A known error keeps its
// text; any other error can hold a path, so it becomes fallback and only that fixed text
// is logged.
func (handler *Handler) fileError(err error, fallback string) error {
	for _, known := range clientFileErrors {
		if errors.Is(err, known) {
			return reject(known.Error())
		}
	}
	handler.logger.Print(fallback)
	return reject(fallback)
}

// checkCanShare refuses a member who may not add files: a retired member, or any member
// of a closed or paused conversation.
func checkCanShare(member *participant) error {
	if member.Retired {
		return reject(retiredError)
	}
	if !member.Open {
		return reject(conversationClosed)
	}
	return checkNotPaused(member)
}

// shareFile stores one chunk of an upload (share_file). The upload is keyed by a digest of
// the token and the client's upload ID, so no client text names a file. A chunk that is not
// final returns next_offset. The final chunk moves the upload into the store, and a write
// transaction checks the conversation's quotas and records the file; when that fails the
// stored file is deleted again.
func (handler *Handler) shareFile(ctx context.Context, workspace string, request *wire.ShareFile, now int64) (core.Outcome, error) {
	store, err := handler.fileStore()
	if err != nil {
		return core.Outcome{}, err
	}
	chunk, err := wire.DecodeFileData(request.Data)
	if err != nil {
		return core.Outcome{}, reject(err.Error())
	}
	_, err = handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		member, err := authenticate(ctx, tx, request.Token)
		if err != nil {
			return wire.Value{}, err
		}
		return wire.Value{}, checkCanShare(member)
	})
	if err != nil {
		return core.Outcome{}, err
	}
	stagingKey := digest(request.Token + "\n" + request.Upload)
	if err := store.Append(stagingKey, request.Offset, chunk, time.Unix(now, 0)); err != nil {
		return core.Outcome{}, handler.fileError(err, fileStorageFailed)
	}
	if !request.Final {
		return core.Outcome{Result: singleField("next_offset", wire.IntValue(request.Offset+int64(len(chunk))))}, nil
	}
	blob, metadata, err := store.Adopt(stagingKey)
	if err != nil {
		return core.Outcome{}, handler.fileError(err, fileStorageFailed)
	}
	file := sharedFile{messageFile: messageFile{name: displayName(request.Name, metadata.Extension), mediaType: metadata.MediaType, size: metadata.Size}, blob: blob}
	result, err := handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		return recordSharedFile(ctx, tx, request.Token, file, now)
	})
	if err != nil {
		if removeErr := store.Remove([]string{blob}); removeErr != nil {
			handler.logger.Print("Could not delete a shared file after a failed share")
		}
		return core.Outcome{}, err
	}
	return core.Outcome{Result: result}, nil
}

// displayName returns the name a participant gave, or file.<extension> without one.
func displayName(name *string, extension string) string {
	if name != nil {
		return *name
	}
	return "file." + extension
}

// recordSharedFile checks the member again and the live-file quotas of its conversation,
// records a stored file, and returns file_id, name, media_type and size.
func recordSharedFile(ctx context.Context, tx *sql.Tx, token string, file sharedFile, now int64) (wire.Value, error) {
	member, err := refreshParticipant(ctx, tx, token, false, now)
	if err != nil {
		return wire.Value{}, err
	}
	if err := checkCanShare(member); err != nil {
		return wire.Value{}, err
	}
	var liveFiles, liveBytes int64
	if err := tx.QueryRowContext(ctx, selectLiveFileUsage, member.Room, expiryCutoff(now)).Scan(&liveFiles, &liveBytes); err != nil {
		return wire.Value{}, err
	}
	if liveFiles >= wire.MaxLiveFiles {
		return wire.Value{}, rejectf(liveFilesFormat, wire.MaxLiveFiles)
	}
	if liveBytes+file.size > wire.MaxLiveFileBytes {
		return wire.Value{}, rejectf(liveFileBytesFormat, wire.MaxLiveFileBytes/(1024*1024))
	}
	inserted, err := tx.ExecContext(ctx, insertSharedFile, member.Room, member.ID, file.name, file.mediaType, file.size, file.blob, now)
	if err != nil {
		return wire.Value{}, err
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		return wire.Value{}, err
	}
	result := wire.NewObject()
	result.Set("file_id", wire.IntValue(id))
	result.Set("name", wire.TextValue(file.name))
	result.Set("media_type", wire.TextValue(file.mediaType))
	result.Set("size", wire.IntValue(file.size))
	return result, nil
}

// readFile returns one part of a shared file that the caller can see (read_file): a page
// of text or a base64 chunk of an image, with next_offset while more remains. It records
// the estimated input tokens after the read.
func (handler *Handler) readFile(ctx context.Context, workspace string, request *wire.ReadFile, now int64) (core.Outcome, error) {
	store, err := handler.fileStore()
	if err != nil {
		return core.Outcome{}, err
	}
	var member *participant
	var file sharedFile
	_, err = handler.readResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		var authErr error
		if member, authErr = authenticate(ctx, tx, request.Token); authErr != nil {
			return wire.Value{}, authErr
		}
		var visibleErr error
		file, visibleErr = visibleFile(ctx, tx, member, request.FileID, now)
		return wire.Value{}, visibleErr
	})
	if err != nil {
		return core.Outcome{}, err
	}
	part, readTokens, err := handler.readFilePart(store, file, request.Offset)
	if err != nil {
		return core.Outcome{}, err
	}
	if readTokens > 0 && member.Role != roleHuman {
		_, err = handler.writeResult(ctx, workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			snapshot, err := tokens.AddEstimated(ctx, tx, member.Room, member.ID, readTokens, 0, now)
			if err != nil {
				return wire.Value{}, err
			}
			return wire.Value{}, handler.book.sync(ctx, workspace, snapshot)
		})
	}
	return core.Outcome{Result: part}, err
}

// visibleFile returns a file of the member's conversation that the member uploaded or
// whose message the member can see, as read_messages decides. Other files are unknown.
// A visible file that has expired is refused as expired.
func visibleFile(ctx context.Context, tx *sql.Tx, member *participant, id, now int64) (sharedFile, error) {
	file, found, err := loadSharedFile(ctx, tx, member.Room, id, now)
	if err != nil {
		return sharedFile{}, err
	}
	if !found {
		return sharedFile{}, unknownFile(id)
	}
	visible, err := canSeeFile(ctx, tx, member, file)
	if err != nil {
		return sharedFile{}, err
	}
	if !visible {
		return sharedFile{}, unknownFile(id)
	}
	if file.expired {
		return sharedFile{}, expiredFile(id)
	}
	return file, nil
}

// canSeeFile allows the uploader, transcript readers, and the current owner of an open task
// that carries the file.
func canSeeFile(ctx context.Context, tx *sql.Tx, member *participant, file sharedFile) (bool, error) {
	if file.uploader == member.ID {
		return true, nil
	}
	if !file.message.Valid {
		return false, nil
	}
	messageID := file.message.Int64
	visible, err := messageVisible(ctx, tx, member, messageID)
	if err != nil || visible {
		return visible, err
	}
	return ownsOpenTask(ctx, tx, member, messageID)
}

// messageVisible reports whether the member's catch-up read would show a message. It uses
// the read_messages filter, so an isolated worker sees only its own lane, but it also
// counts a superseded message, which a read only hides to keep pages short.
func messageVisible(ctx context.Context, tx *sql.Tx, member *participant, messageID int64) (bool, error) {
	scope, err := loadReadScope(ctx, tx, member.Room, 0)
	if err != nil {
		return false, err
	}
	scope.omitSuperseded = false
	condition, arguments := messageFilter(member, 0, true, scope)
	return firstValueSet(ctx, tx, "SELECT 1 FROM message WHERE "+condition+" AND message.id = ?", append(arguments, messageID)...)
}

// readFilePart reads the part of a stored file at offset and returns it with its
// estimated input tokens. A stored file that is gone is refused as expired.
func (handler *Handler) readFilePart(store *files.Store, file sharedFile, offset int64) (wire.Value, int64, error) {
	if offset >= file.size {
		return wire.Value{}, 0, reject(fileOffsetPastEnd)
	}
	handle, err := store.OpenBlob(file.blob)
	if errors.Is(err, files.ErrSharedFileMissing) {
		return wire.Value{}, 0, expiredFile(file.id)
	}
	if err != nil {
		return wire.Value{}, 0, handler.fileError(err, fileReadFailed)
	}
	defer handle.Close()
	result := wire.NewObject()
	result.Set("file_id", wire.IntValue(file.id))
	result.Set("name", wire.TextValue(file.name))
	result.Set("media_type", wire.TextValue(file.mediaType))
	result.Set("size", wire.IntValue(file.size))
	result.Set("offset", wire.IntValue(offset))
	if file.mediaType == files.MediaText {
		readTokens, err := handler.textPage(handle, offset, result)
		return result, readTokens, err
	}
	readTokens, err := handler.imageChunk(handle, file.size, offset, result)
	return result, readTokens, err
}

// textPage sets text, and next_offset while more remains, to the page of a text file that
// starts at offset, and returns its estimated input tokens.
func (handler *Handler) textPage(handle io.Reader, offset int64, result wire.Value) (int64, error) {
	data, err := io.ReadAll(io.LimitReader(handle, wire.MaxTextFileBytes+1))
	if err != nil || len(data) > wire.MaxTextFileBytes {
		return 0, handler.fileError(err, fileReadFailed)
	}
	if offset >= int64(len(data)) {
		return 0, reject(fileOffsetPastEnd)
	}
	if !utf8.RuneStart(data[offset]) {
		return 0, reject(fileOffsetInsideChar)
	}
	end := textPageEnd(data, int(offset))
	page := string(data[offset:end])
	result.Set("text", wire.TextValue(page))
	if end < len(data) {
		result.Set("next_offset", wire.IntValue(int64(end)))
	}
	return tokens.EstimateText(page), nil
}

// textPageEnd returns the end of the page that starts at start: at most
// wire.TextPageBytes later, after the last line break in that range, or else on a
// character boundary.
func textPageEnd(data []byte, start int) int {
	end := start + wire.TextPageBytes
	if end >= len(data) {
		return len(data)
	}
	if newline := bytes.LastIndexByte(data[start:end], '\n'); newline >= 0 {
		return start + newline + 1
	}
	for end > start+1 && !utf8.RuneStart(data[end]) {
		end--
	}
	return end
}

// imageChunk sets data, the standard base64 of at most wire.ImageReadChunkBytes of an
// image from offset, and next_offset while more remains. The first chunk carries the
// flat token estimate of the image.
func (handler *Handler) imageChunk(handle io.ReadSeeker, size, offset int64, result wire.Value) (int64, error) {
	if _, err := handle.Seek(offset, io.SeekStart); err != nil {
		return 0, handler.fileError(err, fileReadFailed)
	}
	chunk := make([]byte, min(size-offset, wire.ImageReadChunkBytes))
	if _, err := io.ReadFull(handle, chunk); err != nil {
		return 0, handler.fileError(err, fileReadFailed)
	}
	result.Set("data", wire.TextValue(base64.StdEncoding.EncodeToString(chunk)))
	if end := offset + int64(len(chunk)); end < size {
		result.Set("next_offset", wire.IntValue(end))
	}
	if offset != 0 {
		return 0, nil
	}
	return imageReadTokens, nil
}

// validateFilesCarrier refuses files on a sealed proposal and on a post of the human.
func validateFilesCarrier(member *participant, submission submissionRequest) error {
	if len(submission.files) == 0 {
		return nil
	}
	if submission.kind == kindProposal {
		return reject(proposalFilesError)
	}
	if member.Role == roleHuman {
		return reject(humanFilesError)
	}
	return nil
}

// checkPostFiles checks the files of a new message: at most wire.MaxFilesPerMessage, each
// once, each uploaded by the author in this conversation, not expired and not attached
// to another message.
func checkPostFiles(ctx context.Context, tx *sql.Tx, member *participant, ids []int64, now int64) error {
	if len(ids) > wire.MaxFilesPerMessage {
		return rejectf(tooManyFilesFormat, wire.MaxFilesPerMessage)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			return rejectf(fileListedTwiceFormat, id)
		}
		seen[id] = true
	}
	for _, id := range ids {
		file, found, err := loadSharedFile(ctx, tx, member.Room, id, now)
		if err != nil {
			return err
		}
		if !found || file.uploader != member.ID {
			return unknownFile(id)
		}
		if file.expired {
			return expiredFile(id)
		}
		if file.message.Valid {
			return rejectf(fileAttachedFormat, id)
		}
	}
	return nil
}

// attachPostFiles attaches checked files to a new message.
func attachPostFiles(ctx context.Context, tx *sql.Tx, message int64, ids []int64) error {
	for _, id := range ids {
		updated, err := tx.ExecContext(ctx, attachSharedFile, message, id)
		if err != nil {
			return err
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return rejectf(fileAttachedFormat, id)
		}
	}
	return nil
}

// sameAttachedFiles reports whether a message carries exactly the given files.
func sameAttachedFiles(ctx context.Context, tx *sql.Tx, message int64, ids []int64) (bool, error) {
	rows, err := tx.QueryContext(ctx, selectAttachedFiles, message)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var attached []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		attached = append(attached, id)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return slices.Equal(attached, slices.Sorted(slices.Values(ids))), nil
}

// markRoomFilesRemoved marks every live file of a room removed at now. The caller deletes
// the stored files once the transaction commits.
func markRoomFilesRemoved(ctx context.Context, tx *sql.Tx, room string, now int64) error {
	_, err := tx.ExecContext(ctx, removeRoomFiles, now, room)
	return err
}

// filesRemovedThrough lets an operator invalidate cached files even after a room reopens.
// Closing removes every file in the room, and new files have higher IDs.
func filesRemovedThrough(ctx context.Context, tx *sql.Tx, room string) (int64, error) {
	const query = `SELECT max(id) FROM shared_file WHERE room = ? AND removed IS NOT NULL`
	id, err := firstInteger(ctx, tx, query, room)
	return id.Int64, err
}

// unlinkRemovedFiles deletes the stored files of the removed files of each room after a
// close committed. A file already gone is skipped. A failure is logged with a fixed text
// only; the sweep deletes what is left within wire.MaxFileAge.
func (handler *Handler) unlinkRemovedFiles(ctx context.Context, rooms []core.Room) {
	if handler.files == nil {
		return
	}
	for _, room := range rooms {
		var blobs []string
		_, err := handler.readResult(ctx, room.Workspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
			var queryErr error
			blobs, queryErr = removedBlobs(ctx, tx, room.Conversation)
			return wire.Value{}, queryErr
		})
		if err == nil {
			err = handler.files.Remove(blobs)
		}
		if err != nil {
			handler.logger.Print(closedFilesCleanup)
		}
	}
}

// removedBlobs lists the stored file names of the removed files of a room.
func removedBlobs(ctx context.Context, tx *sql.Tx, room string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, selectRemovedBlobs, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blobs []string
	for rows.Next() {
		var blob string
		if err := rows.Scan(&blob); err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	return blobs, rows.Err()
}

// operatorFile returns the absolute path, the display name and the media type of a live
// file of a conversation (operator_file), so the human can open it.
func (handler *Handler) operatorFile(ctx context.Context, tx *sql.Tx, request *wire.OperatorFile, now int64) (wire.Value, error) {
	store, err := handler.fileStore()
	if err != nil {
		return wire.Value{}, err
	}
	if _, err := humanActor(ctx, tx, request.Conversation); err != nil {
		return wire.Value{}, err
	}
	file, found, err := loadSharedFile(ctx, tx, request.Conversation, request.File, now)
	if err != nil {
		return wire.Value{}, err
	}
	if !found {
		return wire.Value{}, unknownFile(request.File)
	}
	if file.expired {
		return wire.Value{}, expiredFile(request.File)
	}
	path, err := store.Path(file.blob)
	if err != nil {
		return wire.Value{}, handler.fileError(err, fileReadFailed)
	}
	result := wire.NewObject()
	result.Set("path", wire.TextValue(path))
	result.Set("name", wire.TextValue(file.name))
	result.Set("media_type", wire.TextValue(file.mediaType))
	return result, nil
}
