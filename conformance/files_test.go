//go:build conformance

package conformance

import (
	"encoding/base64"
	"testing"
)

// The two halves of a 2x2 red PNG of 73 bytes, as standard base64. The bytes are fixed
// here rather than encoded at run time, so the golden does not depend on the Go release.
const (
	pngFirstChunk  = "iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAEElEQQ=="
	pngSecondChunk = "VHjaY/jPwABEDBAKAB/uA/1jXrtbAAAAAElFTkSuQmCC"
	pngFirstLength = 40
)

// Shared files: a worker uploads an image and a text file in chunks through the socket
// action, attaches both to one message, and another member reads the message and each
// file. Unknown, foreign and twice-attached files are refused, and closing the
// conversation expires every file.
func TestSharedFiles(t *testing.T) {
	s := newScenario(t)
	created := s.member("lead creates", "create", fields{"brief": "Look at this", "initiator": "Lead", "invitees": []any{"Worker", "Peer"}})
	lead := created.text("token")
	worker := s.member("worker joins", "join", fields{"code": created.text("invitations", "Worker")}).text("token")
	peer := s.member("peer joins", "join", fields{"code": created.text("invitations", "Peer")}).text("token")
	other := s.member("lead creates a second conversation", "create", fields{"brief": "Elsewhere", "initiator": "Lead", "invitees": []any{"Worker"}}).text("token")

	s.member("worker sends the first image chunk", "share_file", fields{"token": worker, "upload": "upload-image", "offset": 0, "data": pngFirstChunk})
	s.member("a chunk that does not continue the upload", "share_file", fields{"token": worker, "upload": "upload-image", "offset": 7, "data": pngSecondChunk, "final": true})
	image := s.member("worker sends the final image chunk", "share_file", fields{"token": worker, "upload": "upload-image", "offset": pngFirstLength, "data": pngSecondChunk, "final": true, "name": "screenshot.png"})
	imageID := image.number("file_id")

	text := "first line of the log\nsecond line of the log\n"
	textData := base64.StdEncoding.EncodeToString([]byte(text))
	textFile := s.member("worker shares a text file in one final chunk", "share_file", fields{"token": worker, "upload": "upload-text", "offset": 0, "data": textData, "final": true, "name": "build.log"})
	textID := textFile.number("file_id")
	s.member("a file that is neither an image nor text", "share_file", fields{"token": worker, "upload": "upload-binary", "offset": 0, "data": base64.StdEncoding.EncodeToString([]byte("a\x00b")), "final": true})
	s.member("data that is not base64", "share_file", fields{"token": worker, "upload": "upload-bad", "offset": 0, "data": "not base64!"})

	s.member("peer cannot read a file that no message carries", "read_file", fields{"token": peer, "file_id": imageID})
	s.post("peer cannot attach a file it did not share", peer, fields{"body": "Borrowed", "files": []any{imageID}})
	s.post("a member of another conversation cannot attach the file", other, fields{"body": "Foreign", "files": []any{imageID}})
	s.post("an unknown file ID", worker, fields{"body": "Missing", "files": []any{9999}})
	s.post("five files are too many", worker, fields{"body": "Too many", "files": []any{1, 2, 3, 4, 5}})
	s.post("a file listed twice", worker, fields{"body": "Twice", "files": []any{imageID, imageID}})
	s.post("worker posts both files", worker, fields{"submission_id": "with-files", "body": "Red square and the build log", "files": []any{imageID, textID}})
	s.post("a retry with the same files returns the same message", worker, fields{"submission_id": "with-files", "body": "Red square and the build log", "files": []any{textID, imageID}})
	s.post("a file already attached to a message", worker, fields{"body": "Again", "files": []any{imageID}})

	s.member("peer reads the message with its files", "read", fields{"token": peer})
	s.member("peer reads the image", "read_file", fields{"token": peer, "file_id": imageID})
	s.member("peer reads the text", "read_file", fields{"token": peer, "file_id": textID})
	s.member("peer reads the text from an offset", "read_file", fields{"token": peer, "file_id": textID, "offset": 22})
	s.member("an offset past the end", "read_file", fields{"token": peer, "file_id": textID, "offset": 1000})
	s.member("an unknown file", "read_file", fields{"token": peer, "file_id": 9999})
	s.member("a member of another conversation reads the file", "read_file", fields{"token": other, "file_id": imageID})
	s.operator("the operator locates the image", "operator_file", fields{"conversation": created.text("conversation"), "file": imageID})

	s.member("lead closes", "close", fields{"token": lead, "summary": "Seen"})
	s.member("the image has expired", "read_file", fields{"token": peer, "file_id": imageID})
	s.member("peer reads the message: its files are expired", "read", fields{"token": peer})
	s.operator("the operator cannot locate an expired file", "operator_file", fields{"conversation": created.text("conversation"), "file": imageID})
}
