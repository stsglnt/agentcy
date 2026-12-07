package conversation

// Tests of shared files: share_file, read_file, files on post and on message output,
// close, expiry, quotas and operator_file.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/wire"
)

// fileRoom is a conversation of Lead, Ann and Bob with a shared file store in its data
// directory.
type fileRoom struct {
	t            *testing.T
	handler      *Handler
	dataDir      string
	conversation string
	tokens       map[string]string
	now          int64
	uploads      int
	posts        int
}

// newFileRoom creates the conversation. isolated switches isolated task mode on.
func newFileRoom(t *testing.T, isolated bool) *fileRoom {
	t.Helper()
	dataDir := t.TempDir()
	handler := NewHandler(newTestShared(t, dataDir, log.New(io.Discard, "", 0)), nil, nil)
	created := mustMember(t, handler, &wire.Create{
		Workspace: testWorkspace, Brief: "Files", Initiator: "Lead", Isolated: isolated,
		Invitees: []wire.Slot{{Name: "Ann"}, {Name: "Bob"}},
	}, startUnix).Result
	room := &fileRoom{
		t: t, handler: handler, dataDir: dataDir, conversation: text(created, "conversation"),
		tokens: map[string]string{"Lead": text(created, "token")}, now: startUnix,
	}
	for _, name := range []string{"Ann", "Bob"} {
		joined := mustMember(t, handler, &wire.Join{Workspace: testWorkspace, Code: text(created, "invitations", name)}, startUnix)
		room.tokens[name] = text(joined.Result, "token")
	}
	return room
}

// request runs a member request and returns its result or its refusal. Any other error
// fails the test.
func (room *fileRoom) request(request wire.Request) (wire.Value, string) {
	room.t.Helper()
	outcome, err := room.handler.Member(context.Background(), request, time.Unix(room.now, 0))
	if err == nil {
		return outcome.Result, ""
	}
	if !isRejection(err) {
		room.t.Fatalf("%s: unexpected error: %v", request.Action(), err)
	}
	return wire.Value{}, err.Error()
}

// must runs a member request and fails the test on a refusal.
func (room *fileRoom) must(request wire.Request) wire.Value {
	room.t.Helper()
	result, refusal := room.request(request)
	if refusal != "" {
		room.t.Fatalf("%s refused: %s", request.Action(), refusal)
	}
	return result
}

// operator runs an operator request and returns its result or its refusal.
func (room *fileRoom) operator(request wire.OperatorRequest) (wire.Value, string) {
	room.t.Helper()
	outcome, err := room.handler.Operator(context.Background(), request, time.Unix(room.now, 0))
	if err == nil {
		return outcome.Result, ""
	}
	if !isRejection(err) {
		room.t.Fatalf("%s: unexpected error: %v", request.Action(), err)
	}
	return wire.Value{}, err.Error()
}

// header names the room for an operator request.
func (room *fileRoom) header() wire.ConversationHeader {
	return wire.ConversationHeader{CheckoutHeader: wire.CheckoutHeader{Directory: room.t.TempDir()}, Conversation: room.conversation}
}

// share uploads data in chunks of wire.MaxUploadChunkBytes as name and returns the
// refusal of the first refused chunk, or the result of the final chunk.
func (room *fileRoom) share(member string, data []byte, name *string) (wire.Value, string) {
	room.t.Helper()
	room.uploads++
	upload := fmt.Sprintf("upload-%d", room.uploads)
	offset := 0
	for {
		end := min(offset+wire.MaxUploadChunkBytes, len(data))
		final := end == len(data)
		result, refusal := room.request(&wire.ShareFile{
			Workspace: testWorkspace, Token: room.tokens[member], Upload: upload, Offset: int64(offset),
			Data: base64.StdEncoding.EncodeToString(data[offset:end]), Final: final, Name: name,
		})
		if refusal != "" || final {
			return result, refusal
		}
		if got := integer(result, "next_offset"); got != int64(end) {
			room.t.Fatalf("next_offset = %d, want %d", got, end)
		}
		offset = end
	}
}

// mustShare shares data and returns the new file ID.
func (room *fileRoom) mustShare(member string, data []byte, name string) int64 {
	room.t.Helper()
	result, refusal := room.share(member, data, &name)
	if refusal != "" {
		room.t.Fatalf("share refused: %s", refusal)
	}
	return integer(result, "file_id")
}

// post posts a note with files and returns its result or refusal.
func (room *fileRoom) post(member string, request wire.Post) (wire.Value, string) {
	room.t.Helper()
	room.posts++
	if request.SubmissionID == "" {
		request.SubmissionID = fmt.Sprintf("post-%d", room.posts)
	}
	if request.Kind == "" {
		request.Kind = "note"
	}
	request.Workspace, request.Token = testWorkspace, room.tokens[member]
	return room.request(&request)
}

// readFile reads one part of a file.
func (room *fileRoom) readFile(member string, file, offset int64) (wire.Value, string) {
	room.t.Helper()
	return room.request(&wire.ReadFile{Workspace: testWorkspace, Token: room.tokens[member], FileID: file, Offset: offset})
}

// readAll reads a file from offset zero to its end and returns the bytes of every part.
func (room *fileRoom) readAll(member string, file int64) ([]byte, []wire.Value) {
	room.t.Helper()
	var content []byte
	var parts []wire.Value
	offset := int64(0)
	for {
		part, refusal := room.readFile(member, file, offset)
		if refusal != "" {
			room.t.Fatalf("read_file refused: %s", refusal)
		}
		parts = append(parts, part)
		if data, found := part.Get("data"); found {
			decoded, err := base64.StdEncoding.DecodeString(data.StringOf())
			if err != nil {
				room.t.Fatal(err)
			}
			content = append(content, decoded...)
		} else {
			content = append(content, text(part, "text")...)
		}
		next, found := part.Get("next_offset")
		if !found {
			return content, parts
		}
		offset, _ = next.IntOf()
	}
}

// messageFiles returns the files field of the message with ID id in a read result.
func messageFiles(t *testing.T, result wire.Value, id int64) (wire.Value, bool) {
	t.Helper()
	messages, _ := result.Get("messages")
	for _, message := range messages.Items {
		if integer(message, "id") == id {
			return message.Get("files")
		}
	}
	t.Fatalf("message %d is not in the result", id)
	return wire.Value{}, false
}

// integer returns an integer field of a value.
func integer(value wire.Value, keys ...string) int64 {
	number, _ := field(value, keys...).IntOf()
	return number
}

// storeExec runs one statement on the room's store.
func (room *fileRoom) storeExec(query string, arguments ...any) {
	room.t.Helper()
	opened, err := room.handler.stores.Open(context.Background(), testWorkspace)
	if err != nil {
		room.t.Fatal(err)
	}
	err = opened.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, arguments...)
		return err
	})
	if err != nil {
		room.t.Fatal(err)
	}
}

// storedBlobs lists the names of the stored files.
func (room *fileRoom) storedBlobs() []string {
	room.t.Helper()
	entries, err := os.ReadDir(filepath.Join(room.dataDir, files.Directory))
	if err != nil {
		room.t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return names
}

// noisePNG returns a PNG of random pixels, which compresses poorly.
func noisePNG(t *testing.T, width, height int) []byte {
	t.Helper()
	random := rand.New(rand.NewSource(1))
	picture := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			picture.Set(x, y, color.NRGBA{uint8(random.Intn(256)), uint8(random.Intn(256)), uint8(random.Intn(256)), 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func TestShareThenPostThenReadShowsFiles(t *testing.T) {
	room := newFileRoom(t, false)
	picture := noisePNG(t, 600, 600)
	if len(picture) <= wire.ImageReadChunkBytes {
		t.Fatalf("test image has %d bytes, want more than one read chunk", len(picture))
	}
	name := "shot.png"
	shared, refusal := room.share("Ann", picture, &name)
	if refusal != "" {
		t.Fatalf("share refused: %s", refusal)
	}
	if got := strings.Join(shared.Keys(), ","); got != "file_id,name,media_type,size" {
		t.Errorf("share result keys = %s", got)
	}
	if text(shared, "name") != name || text(shared, "media_type") != "image/png" || integer(shared, "size") != int64(len(picture)) {
		t.Errorf("share result = %v", shared)
	}
	fileID := integer(shared, "file_id")
	plain := integer(room.must(&wire.Post{Workspace: testWorkspace, Token: room.tokens["Ann"], SubmissionID: "plain", Body: "No files", Kind: "note"}), "message_id")
	posted, refusal := room.post("Ann", wire.Post{Body: "The login page, see the red box", Files: []int64{fileID}})
	if refusal != "" {
		t.Fatalf("post refused: %s", refusal)
	}
	messageID := integer(posted, "message_id")

	read := room.must(&wire.Read{Workspace: testWorkspace, Token: room.tokens["Bob"]})
	attached, found := messageFiles(t, read, messageID)
	if !found || len(attached.Items) != 1 {
		t.Fatalf("files = %v, want one file", attached)
	}
	if got := strings.Join(attached.Items[0].Keys(), ","); got != "id,name,media_type,size" {
		t.Errorf("file keys = %s", got)
	}
	if integer(attached.Items[0], "id") != fileID || text(attached.Items[0], "name") != name {
		t.Errorf("file = %v", attached.Items[0])
	}
	if _, found := messageFiles(t, read, plain); found {
		t.Error("a message without files has a files field")
	}

	content, parts := room.readAll("Bob", fileID)
	if !bytes.Equal(content, picture) {
		t.Errorf("reassembled %d bytes, want the %d original bytes", len(content), len(picture))
	}
	if len(parts) != 2 || integer(parts[0], "next_offset") != wire.ImageReadChunkBytes {
		t.Errorf("parts = %d, want 2 with next_offset %d", len(parts), wire.ImageReadChunkBytes)
	}
	if got := strings.Join(parts[0].Keys(), ","); got != "file_id,name,media_type,size,offset,data,next_offset" {
		t.Errorf("read_file keys = %s", got)
	}

	show, refusal := room.operator(&wire.OperatorShow{ConversationHeader: room.header()})
	if refusal != "" {
		t.Fatal(refusal)
	}
	if attached, found := messageFiles(t, show, messageID); !found || len(attached.Items) != 1 {
		t.Errorf("operator transcript files = %v", attached)
	}
}

func TestShareWithoutNameUsesTheSniffedExtension(t *testing.T) {
	room := newFileRoom(t, false)
	shared, refusal := room.share("Ann", []byte("hello\n"), nil)
	if refusal != "" {
		t.Fatal(refusal)
	}
	if text(shared, "name") != "file.txt" || text(shared, "media_type") != "text/plain" {
		t.Errorf("share result = %v", shared)
	}
}

func TestShareRejectsUnsupportedContent(t *testing.T) {
	room := newFileRoom(t, false)
	if _, refusal := room.share("Ann", []byte("a\x00b"), nil); refusal != files.ErrUnsupportedFile.Error() {
		t.Errorf("refusal = %q", refusal)
	}
	if blobs := room.storedBlobs(); len(blobs) != 0 {
		t.Errorf("stored files = %v, want none", blobs)
	}
}

func TestUnattachedFileOfAnotherMemberIsUnknown(t *testing.T) {
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("secret plan\n"), "plan.txt")

	_, refusal := room.readFile("Bob", fileID, 0)
	if want := fmt.Sprintf("Unknown file #%d", fileID); refusal != want {
		t.Errorf("refusal = %q, want %q", refusal, want)
	}
	if _, missing := room.readFile("Bob", 999, 0); missing != "Unknown file #999" {
		t.Errorf("missing file refusal = %q", missing)
	}
	if _, refusal := room.post("Bob", wire.Post{Body: "Stolen", Files: []int64{fileID}}); refusal != fmt.Sprintf("Unknown file #%d", fileID) {
		t.Errorf("post with another member's file: refusal = %q", refusal)
	}
	if content, _ := room.readAll("Ann", fileID); string(content) != "secret plan\n" {
		t.Errorf("uploader read %q", content)
	}
}

func TestIsolatedWorkerCannotReadAPeerLaneFile(t *testing.T) {
	room := newFileRoom(t, true)
	fileID := room.mustShare("Ann", []byte("lane log\n"), "log.txt")
	lead := "Lead"
	if _, refusal := room.post("Ann", wire.Post{Body: "My log", To: &lead, Files: []int64{fileID}}); refusal != "" {
		t.Fatal(refusal)
	}
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != fmt.Sprintf("Unknown file #%d", fileID) {
		t.Errorf("peer refusal = %q", refusal)
	}
	if content, _ := room.readAll("Lead", fileID); string(content) != "lane log\n" {
		t.Errorf("lead read %q", content)
	}
}

func TestReassignedWorkerCanReadOpenTaskAttachment(t *testing.T) {
	room := newFileRoom(t, true)
	fileID := room.mustShare("Lead", []byte("task notes"), "notes.txt")
	ann := "Ann"
	task, refusal := room.post("Lead", wire.Post{
		Kind: kindTask, Body: "Read the notes", To: &ann, DueMinutes: int64Ptr(30), Files: []int64{fileID},
	})
	if refusal != "" {
		t.Fatal(refusal)
	}
	taskID := integer(task, "message_id")
	unknown := fmt.Sprintf("Unknown file #%d", fileID)
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != unknown {
		t.Fatalf("read before reassignment: %q, want %q", refusal, unknown)
	}
	room.must(&wire.Retire{Workspace: testWorkspace, Token: room.tokens["Lead"], Name: ann})
	assignedTask := room.must(&wire.Read{Workspace: testWorkspace, Token: room.tokens["Bob"], TaskID: &taskID})
	if attachments := field(assignedTask, "task", "files").Items; len(attachments) != 1 || integer(attachments[0], "id") != fileID {
		t.Fatalf("wrong attachments on inherited task: %v", attachments)
	}
	if result, refusal := room.readFile("Bob", fileID, 0); refusal != "" || text(result, "text") != "task notes" {
		t.Fatalf("read after reassignment: %v, %q", result, refusal)
	}
	if _, refusal := room.post("Bob", wire.Post{Kind: kindDone, Body: "Read the notes", ReplyTo: &taskID}); refusal != "" {
		t.Fatal(refusal)
	}
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != unknown {
		t.Errorf("read after task completion: %q, want %q", refusal, unknown)
	}
}

func TestProposalWithFilesIsRejected(t *testing.T) {
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("draft\n"), "draft.txt")
	if _, refusal := room.post("Ann", wire.Post{Body: "Sealed", Kind: kindProposal, Files: []int64{fileID}}); refusal != proposalFilesError {
		t.Errorf("refusal = %q, want %q", refusal, proposalFilesError)
	}
}

func TestOperatorPostWithFilesIsRejected(t *testing.T) {
	line := `{"version": 1, "key": "fake-operator-key-0001", "action": "operator_post", "directory": "/tmp", "conversation": "0123456789abcdef01234567", "submission_id": "s1", "body": "Hi"%s}`
	if _, err := wire.DecodeIncoming(fmt.Appendf(nil, line, "")); err != nil {
		t.Fatalf("operator_post without files: %v", err)
	}
	if _, err := wire.DecodeIncoming(fmt.Appendf(nil, line, `, "files": [1]`)); err == nil {
		t.Error("operator_post with files decoded")
	}

	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("draft\n"), "draft.txt")
	_, err := room.handler.writeResult(context.Background(), testWorkspace, func(ctx context.Context, tx *sql.Tx) (wire.Value, error) {
		human, err := writingActor(ctx, tx, room.conversation)
		if err != nil {
			return wire.Value{}, err
		}
		scope := writeScope{tx: tx, book: room.handler.book, now: room.now}
		return postInRound(ctx, scope, &human.participant, submissionRequest{submissionID: "h1", body: "Mine", kind: "note", files: []int64{fileID}})
	})
	if err == nil || err.Error() != humanFilesError {
		t.Errorf("human post with files: err = %v, want %q", err, humanFilesError)
	}
}

func TestRetryWithTheSameSubmissionReturnsTheSameMessage(t *testing.T) {
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("log\n"), "log.txt")
	request := wire.Post{SubmissionID: "s1", Body: "Log attached", Files: []int64{fileID}}
	first, refusal := room.post("Ann", request)
	if refusal != "" {
		t.Fatal(refusal)
	}
	again, refusal := room.post("Ann", request)
	if refusal != "" || integer(again, "message_id") != integer(first, "message_id") {
		t.Errorf("retry = %v %q, want message %d", again, refusal, integer(first, "message_id"))
	}
	if _, refusal := room.post("Ann", wire.Post{SubmissionID: "s1", Body: "Log attached"}); refusal != submissionIDReused {
		t.Errorf("retry without the files: refusal = %q", refusal)
	}
}

func TestPlainPostDeduplicatesOnlyAgainstPlainMessages(t *testing.T) {
	room := newFileRoom(t, false)
	first, refusal := room.post("Ann", wire.Post{
		Body: "Update", Files: []int64{room.mustShare("Ann", []byte("first"), "first.txt")},
	})
	if refusal != "" {
		t.Fatal(refusal)
	}
	plain := wire.Post{SubmissionID: "plain", Body: "Update"}
	posted, refusal := room.post("Ann", plain)
	if refusal != "" {
		t.Fatal(refusal)
	}
	plainID := integer(posted, "message_id")
	if plainID == integer(first, "message_id") {
		t.Fatal("plain post returned the attached message's ID")
	}
	if result, refusal := room.post("Ann", plain); refusal != "" || integer(result, "message_id") != plainID {
		t.Fatalf("plain retry: %v, %q", result, refusal)
	}
	if _, refusal := room.post("Ann", wire.Post{
		Body: plain.Body, Files: []int64{room.mustShare("Ann", []byte("second"), "second.txt")},
	}); refusal != "" {
		t.Fatal(refusal)
	}
	plain.SubmissionID = "plain-again"
	if result, refusal := room.post("Ann", plain); refusal != "" || integer(result, "message_id") != plainID {
		t.Errorf("plain duplicate after another attached post: %v, %q", result, refusal)
	}
}

func TestFileAttachedTwiceIsRejected(t *testing.T) {
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("log\n"), "log.txt")
	if _, refusal := room.post("Ann", wire.Post{Body: "First", Files: []int64{fileID}}); refusal != "" {
		t.Fatal(refusal)
	}
	_, refusal := room.post("Ann", wire.Post{Body: "Second", Files: []int64{fileID}})
	if want := fmt.Sprintf("File #%d is already attached to a message", fileID); refusal != want {
		t.Errorf("refusal = %q, want %q", refusal, want)
	}
	if _, refusal := room.post("Ann", wire.Post{Body: "Third", Files: []int64{fileID + 1, fileID + 1}}); refusal != fmt.Sprintf("File #%d is listed twice", fileID+1) {
		t.Errorf("duplicate IDs: refusal = %q", refusal)
	}
}

// shareAndPost shares a text file as Ann, attaches it to a note and returns the file ID,
// the message ID and the stored file's path.
func (room *fileRoom) shareAndPost() (int64, int64, string) {
	room.t.Helper()
	fileID := room.mustShare("Ann", []byte("evidence\n"), "evidence.txt")
	posted, refusal := room.post("Ann", wire.Post{Body: "Evidence", Files: []int64{fileID}})
	if refusal != "" {
		room.t.Fatal(refusal)
	}
	located, refusal := room.operator(&wire.OperatorFile{ConversationHeader: room.header(), File: fileID})
	if refusal != "" {
		room.t.Fatal(refusal)
	}
	return fileID, integer(posted, "message_id"), text(located, "path")
}

// assertGone fails the test when path still exists.
func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stored file still exists: %v", err)
	}
}

func TestCloseRemovesFilesAndReopenKeepsThemExpired(t *testing.T) {
	room := newFileRoom(t, false)
	fileID, messageID, path := room.shareAndPost()
	room.now++
	room.must(&wire.Close{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	assertGone(t, path)

	closed := room.must(&wire.ReadClosed{Workspace: testWorkspace, Conversation: room.conversation})
	attached, found := messageFiles(t, closed, messageID)
	if !found || len(attached.Items) != 1 || !field(attached.Items[0], "expired").Truthy() {
		t.Errorf("closed transcript files = %v, want one expired file", attached)
	}

	room.now++
	room.must(&wire.Reopen{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	read := room.must(&wire.Read{Workspace: testWorkspace, Token: room.tokens["Bob"]})
	if attached, _ := messageFiles(t, read, messageID); !field(attached.Items[0], "expired").Truthy() {
		t.Errorf("files after reopen = %v, want expired", attached)
	}
	expired := fmt.Sprintf("File #%d expired", fileID)
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != expired {
		t.Errorf("read after reopen: refusal = %q, want %q", refusal, expired)
	}
	if _, refusal := room.operator(&wire.OperatorFile{ConversationHeader: room.header(), File: fileID}); refusal != expired {
		t.Errorf("operator_file after reopen: refusal = %q", refusal)
	}
}

func TestOperatorCloseRemovesFiles(t *testing.T) {
	room := newFileRoom(t, false)
	_, _, path := room.shareAndPost()
	if _, refusal := room.operator(&wire.OperatorClose{ConversationHeader: room.header()}); refusal != "" {
		t.Fatal(refusal)
	}
	assertGone(t, path)
}

func TestOperatorShowReportsExpiryAndFilesRemovedBeforeReopen(t *testing.T) {
	room := newFileRoom(t, false)
	fileID, messageID, _ := room.shareAndPost()
	request := &wire.OperatorShow{ConversationHeader: room.header()}
	page, refusal := room.operator(request)
	if refusal != "" {
		t.Fatal(refusal)
	}
	attached, _ := messageFiles(t, page, messageID)
	if got, want := integer(attached.Items[0], "expires_at"), room.now+fileAgeSeconds; got != want {
		t.Errorf("expires_at = %d, want %d", got, want)
	}
	room.must(&wire.Close{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	room.must(&wire.Reopen{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	newID := room.mustShare("Ann", []byte("new file"), "new.txt")
	request.After = messageID
	page, refusal = room.operator(request)
	if refusal != "" {
		t.Fatal(refusal)
	}
	if got := integer(page, "files_removed_through"); got != fileID || got >= newID {
		t.Errorf("files_removed_through = %d, closed file = %d, live file = %d", got, fileID, newID)
	}
}

func TestFilesExpireAfter24Hours(t *testing.T) {
	room := newFileRoom(t, false)
	fileID, messageID, _ := room.shareAndPost()
	maxAge := int64(wire.MaxFileAge / time.Second)

	room.now = startUnix + maxAge - 1
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != "" {
		t.Errorf("read before expiry refused: %s", refusal)
	}
	room.now = startUnix + maxAge
	if _, refusal := room.readFile("Bob", fileID, 0); refusal != fmt.Sprintf("File #%d expired", fileID) {
		t.Errorf("read at expiry: refusal = %q", refusal)
	}
	read := room.must(&wire.Read{Workspace: testWorkspace, Token: room.tokens["Bob"]})
	if attached, _ := messageFiles(t, read, messageID); !field(attached.Items[0], "expired").Truthy() {
		t.Errorf("files at expiry = %v, want expired", attached)
	}
	unattached := room.mustShare("Ann", []byte("new\n"), "new.txt")
	room.now += maxAge
	if _, refusal := room.post("Ann", wire.Post{Body: "Late", Files: []int64{unattached}}); refusal != fmt.Sprintf("File #%d expired", unattached) {
		t.Errorf("post with an expired file: refusal = %q", refusal)
	}
}

func TestFilesPerMessageQuota(t *testing.T) {
	room := newFileRoom(t, false)
	var ids []int64
	for index := range wire.MaxFilesPerMessage + 1 {
		ids = append(ids, room.mustShare("Ann", fmt.Appendf(nil, "file %d\n", index), "file.txt"))
	}
	if _, refusal := room.post("Ann", wire.Post{Body: "Too many", Files: ids}); refusal != fmt.Sprintf(tooManyFilesFormat, wire.MaxFilesPerMessage) {
		t.Errorf("refusal = %q", refusal)
	}
	if _, refusal := room.post("Ann", wire.Post{Body: "Enough", Files: ids[:wire.MaxFilesPerMessage]}); refusal != "" {
		t.Errorf("post with %d files refused: %s", wire.MaxFilesPerMessage, refusal)
	}
}

// insertFakeFile records a file of size bytes for Lead without a stored file.
func (room *fileRoom) insertFakeFile(index int, size int64) {
	room.t.Helper()
	room.storeExec(`INSERT INTO shared_file (room, uploader, name, media_type, size, blob, created)
		SELECT ?, id, 'fake.txt', 'text/plain', ?, ?, ? FROM participant WHERE room = ? AND label = 'Lead'`,
		room.conversation, size, fmt.Sprintf("%032x.txt", index), room.now, room.conversation)
}

func TestLiveFilesQuota(t *testing.T) {
	room := newFileRoom(t, false)
	for index := range wire.MaxLiveFiles {
		room.insertFakeFile(index, 1)
	}
	if _, refusal := room.share("Ann", []byte("one more\n"), nil); refusal != fmt.Sprintf(liveFilesFormat, wire.MaxLiveFiles) {
		t.Errorf("refusal = %q", refusal)
	}
	if blobs := room.storedBlobs(); len(blobs) != 0 {
		t.Errorf("a refused share left stored files %v", blobs)
	}
	room.now += int64(wire.MaxFileAge / time.Second)
	if _, refusal := room.share("Ann", []byte("after expiry\n"), nil); refusal != "" {
		t.Errorf("share after the fake files expired refused: %s", refusal)
	}
}

func TestLiveFileBytesQuota(t *testing.T) {
	room := newFileRoom(t, false)
	room.insertFakeFile(0, wire.MaxLiveFileBytes-4)
	if _, refusal := room.share("Ann", []byte("abcd"), nil); refusal != "" {
		t.Errorf("share up to the byte quota refused: %s", refusal)
	}
	if _, refusal := room.share("Ann", []byte("e"), nil); refusal != fmt.Sprintf(liveFileBytesFormat, 64) {
		t.Errorf("refusal = %q", refusal)
	}
}

func TestShareIsRefusedWhenPausedRetiredOrClosed(t *testing.T) {
	room := newFileRoom(t, false)
	room.must(&wire.Pause{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	if _, refusal := room.share("Ann", []byte("x\n"), nil); refusal != conversationPaused {
		t.Errorf("paused: refusal = %q", refusal)
	}
	room.now++
	room.must(&wire.Resume{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	room.must(&wire.Retire{Workspace: testWorkspace, Token: room.tokens["Lead"], Name: "Bob"})
	if _, refusal := room.share("Bob", []byte("x\n"), nil); refusal != retiredError {
		t.Errorf("retired: refusal = %q", refusal)
	}
	room.now++
	room.must(&wire.Close{Workspace: testWorkspace, Token: room.tokens["Lead"]})
	if _, refusal := room.share("Ann", []byte("x\n"), nil); refusal != conversationClosed {
		t.Errorf("closed: refusal = %q", refusal)
	}
}

// readTextPages shares content as a text file, attaches it, and reads it as Bob. It
// checks that the pages join to content and returns them.
func readTextPages(t *testing.T, content string) []string {
	t.Helper()
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte(content), "long.txt")
	if _, refusal := room.post("Ann", wire.Post{Body: "Long log", Files: []int64{fileID}}); refusal != "" {
		t.Fatal(refusal)
	}
	joined, parts := room.readAll("Bob", fileID)
	if string(joined) != content {
		t.Fatalf("pages join to %d bytes, want %d", len(joined), len(content))
	}
	if _, found := parts[len(parts)-1].Get("next_offset"); found {
		t.Error("the last page has next_offset")
	}
	pages := make([]string, 0, len(parts))
	for _, part := range parts {
		page := text(part, "text")
		if len(page) > wire.TextPageBytes || !utf8.ValidString(page) {
			t.Errorf("page of %d bytes, valid UTF-8 %v", len(page), utf8.ValidString(page))
		}
		pages = append(pages, page)
	}
	return pages
}

func TestTextPagesEndOnALineBreak(t *testing.T) {
	var content strings.Builder
	for index := 0; content.Len() < 3*wire.TextPageBytes; index++ {
		fmt.Fprintf(&content, "line %d: résumé naïve ☃\n", index)
	}
	pages := readTextPages(t, content.String())
	if len(pages) < 4 {
		t.Fatalf("got %d pages, want at least 4", len(pages))
	}
	for _, page := range pages {
		if !strings.HasSuffix(page, "\n") {
			t.Errorf("page ends with %q, want a line break", page[len(page)-5:])
		}
	}
}

func TestTextPagesWithoutLineBreaksEndOnACharacter(t *testing.T) {
	content := strings.Repeat("☃", wire.TextPageBytes)
	pages := readTextPages(t, content)
	if len(pages) != 3 {
		t.Errorf("got %d pages, want 3", len(pages))
	}
}

func TestReadFileRejectsBadOffsets(t *testing.T) {
	room := newFileRoom(t, false)
	fileID := room.mustShare("Ann", []byte("☃ snow\n"), "snow.txt")
	if _, refusal := room.readFile("Ann", fileID, 1); refusal != fileOffsetInsideChar {
		t.Errorf("offset inside a character: refusal = %q", refusal)
	}
	if _, refusal := room.readFile("Ann", fileID, 100); refusal != fileOffsetPastEnd {
		t.Errorf("offset past the end: refusal = %q", refusal)
	}
}

func TestOperatorFileForLiveAndExpiredFiles(t *testing.T) {
	room := newFileRoom(t, false)
	picture := noisePNG(t, 8, 8)
	fileID := room.mustShare("Ann", picture, "tiny.png")
	located, refusal := room.operator(&wire.OperatorFile{ConversationHeader: room.header(), File: fileID})
	if refusal != "" {
		t.Fatal(refusal)
	}
	if got := strings.Join(located.Keys(), ","); got != "path,name,media_type" {
		t.Errorf("operator_file keys = %s", got)
	}
	path := text(located, "path")
	if filepath.Dir(path) != filepath.Join(room.dataDir, files.Directory) || text(located, "name") != "tiny.png" || text(located, "media_type") != "image/png" {
		t.Errorf("operator_file = %v", located)
	}
	if stored, err := os.ReadFile(path); err != nil || !bytes.Equal(stored, picture) {
		t.Errorf("stored file differs: %v", err)
	}
	if _, refusal := room.operator(&wire.OperatorFile{ConversationHeader: room.header(), File: fileID + 1}); refusal != fmt.Sprintf("Unknown file #%d", fileID+1) {
		t.Errorf("unknown file: refusal = %q", refusal)
	}
	room.now += int64(wire.MaxFileAge / time.Second)
	if _, refusal := room.operator(&wire.OperatorFile{ConversationHeader: room.header(), File: fileID}); refusal != fmt.Sprintf("File #%d expired", fileID) {
		t.Errorf("expired file: refusal = %q", refusal)
	}
}

func TestFileRequestsWakeNoRoom(t *testing.T) {
	room := newFileRoom(t, false)
	data := base64.StdEncoding.EncodeToString([]byte("note\n"))
	outcome, err := room.handler.Member(context.Background(), &wire.ShareFile{
		Workspace: testWorkspace, Token: room.tokens["Ann"], Upload: "quiet", Data: data, Final: true,
	}, time.Unix(room.now, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Notify) != 0 || len(outcome.Added) != 0 {
		t.Errorf("share_file outcome wakes %+v %+v", outcome.Notify, outcome.Added)
	}
	outcome, err = room.handler.Member(context.Background(), &wire.ReadFile{
		Workspace: testWorkspace, Token: room.tokens["Ann"], FileID: integer(outcome.Result, "file_id"),
	}, time.Unix(room.now, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Notify) != 0 || len(outcome.Added) != 0 {
		t.Errorf("read_file outcome wakes %+v %+v", outcome.Notify, outcome.Added)
	}
}
