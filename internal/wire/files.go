package wire

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// MaxFileDataLength is the longest data text of one share_file request: the standard
// base64 encoding of MaxUploadChunkBytes, which fits a request line of MaxRequestBytes.
const MaxFileDataLength = (MaxUploadChunkBytes + 2) / 3 * 4

// errFileData is the one error of a data text that is not a valid chunk.
var errFileData = fmt.Errorf("Data must be standard base64 of at most %d bytes", MaxUploadChunkBytes)

// ShareFile sends one chunk of a file to share in the caller's conversation. Upload is
// the client's ID of the upload, Offset the byte position of the chunk, and Data the
// chunk in standard base64. The chunk with Final set ends the upload. Name is the display
// name of the file; it never names a path.
type ShareFile struct {
	Workspace string
	Token     string
	Upload    string
	Offset    int64
	Data      string
	Final     bool
	Name      *string
}

// ReadFile reads a shared file that the caller can see: the part of an image or the page
// of a text that starts at Offset.
type ReadFile struct {
	Workspace string
	Token     string
	FileID    int64
	Offset    int64
}

// OperatorFile asks for the location of one shared file of a conversation, so the human
// can open it.
type OperatorFile struct {
	ConversationHeader
	File int64
}

// Action returns "share_file".
func (*ShareFile) Action() string { return "share_file" }

// Action returns "read_file".
func (*ReadFile) Action() string { return "read_file" }

// Action returns "operator_file".
func (*OperatorFile) Action() string { return "operator_file" }

func (request *ShareFile) schema() requestSchema {
	return requestSchema{title: "ShareFile", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&textField{"upload", &request.Upload, checkKey},
		&intField{key: "offset", target: &request.Offset, limits: IntRange{Minimum: 0, Maximum: MaxImageBytes}, required: true},
		&textField{"data", &request.Data, checkFileData},
		&boolField{key: "final", target: &request.Final},
		&optionalTextField{key: "name", target: &request.Name, rule: checkFileName},
	)}
}

func (request *ReadFile) schema() requestSchema {
	return requestSchema{title: "ReadFile", fields: append(memberFields(&request.Workspace, &request.Token, request.Action()),
		&intField{key: "file_id", target: &request.FileID, limits: MessageRange, required: true},
		&intField{key: "offset", target: &request.Offset, limits: CursorRange},
	)}
}

func (request *OperatorFile) schema() requestSchema {
	return requestSchema{title: "OpenFile", fields: withAction(conversationFields(&request.ConversationHeader), request.Action(),
		&intField{key: "file", target: &request.File, limits: MessageRange, required: true},
	)}
}

// DecodeFileData returns the bytes of a share_file data text: standard base64 with
// padding and no line breaks, at most MaxUploadChunkBytes once decoded. The base64
// decoder skips line breaks, so they are refused first.
func DecodeFileData(data string) ([]byte, error) {
	if len(data) > MaxFileDataLength || strings.ContainsAny(data, "\r\n") {
		return nil, errFileData
	}
	chunk, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(chunk) > MaxUploadChunkBytes {
		return nil, errFileData
	}
	return chunk, nil
}

// checkFileData checks the base64 chunk of a share_file request.
func checkFileData(errors *fieldErrors, location string, text *string) {
	if _, err := DecodeFileData(*text); err != nil {
		errors.add(location, valueError(err.Error()))
	}
}

// NormalizeFileName strips the display name of a shared file and validates it: 1 to
// MaxFileNameLength code points, no control or format characters, no path separator, and
// not "." or "..". The name is only shown; it never reaches a path.
func NormalizeFileName(text string) (string, *FieldError) {
	stripped := strings.TrimSpace(text)
	if err := CheckLength(stripped, 1, MaxFileNameLength); err != nil {
		return "", err
	}
	if strings.ContainsFunc(stripped, isHiddenCharacter) {
		return "", valueError("Name must not contain control or format characters")
	}
	if strings.ContainsAny(stripped, `/\`) || stripped == "." || stripped == ".." {
		return "", valueError("Name must be a file name without a folder")
	}
	return stripped, nil
}

// checkFileName strips and checks the display name of a shared file.
func checkFileName(errors *fieldErrors, location string, text *string) {
	normalize(errors, location, text, NormalizeFileName)
}

// distinctFilesRule checks that a post lists each file ID once.
func distinctFilesRule(files []int64) string {
	seen := map[int64]bool{}
	for _, file := range files {
		if seen[file] {
			return fmt.Sprintf("files: file ID %d is listed twice", file)
		}
		seen[file] = true
	}
	return ""
}
