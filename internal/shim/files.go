package shim

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// share_file reads a file on the worker's computer and sends its bytes to the core in
// chunks; the core never sees the path. read_file returns a text page as it comes, and
// collects every chunk of an image so the worker gets the whole image as one image block.

// The errors of a source file that share_file refuses. They are the shim's own texts and
// never hold the path, the name, or the content of the file: an operating system error
// names the path, so none reaches the worker or a log.
var (
	errSharingUnavailable = errors.New("File sharing is not available")
	errSourceNotAbsolute  = errors.New("Path must be absolute")
	errSourceNotFound     = errors.New("File not found")
	errSourceSymlink      = errors.New("Path is a symbolic link; share the file it points to")
	errSourceNotRegular   = errors.New("Path is not a regular file")
	errSourceUnreadable   = errors.New("File cannot be read")
	errSourceTooLarge     = fmt.Errorf("File is larger than %d MiB", maxSourceBytes/(1024*1024))
	errSourceInsideHome   = errors.New("Files inside the agentcy home cannot be shared")
	errSourceChanged      = errors.New("File changed while it was read; share it again")
	errImageOffset        = errors.New("Offset applies only to text files; read an image with offset 0")
)

// maxSourceBytes is the largest file that share_file reads: the cap of the largest kind.
// files.Sniff then applies the cap of the kind it finds.
const maxSourceBytes = max(wire.MaxImageBytes, wire.MaxTextFileBytes)

// The path argument of share_file. The shim reads it itself, because only the file's
// bytes go to the core; the other arguments bind to wire.ShareFile.
const (
	sourcePathArgument  = "path"
	maxSourcePathLength = 4096
)

// Argument bindings of the file tools. The fresh worker binds the same arguments without
// the token, which it holds itself.
var (
	shareFileArguments      = sameNames("token", "name")
	readFileArguments       = sameNames("token", "file_id", "offset")
	freshShareFileArguments = withoutToken(shareFileArguments)
	freshReadFileArguments  = withoutToken(readFileArguments)
)

// imageBlock is an image that a tool result carries as a content block after its JSON
// text.
type imageBlock struct {
	data      []byte
	mediaType string
}

// shareFile shares a file of this computer (share_file).
func (shim *shimServer) shareFile(call toolCall) (wire.Value, error) {
	return shim.shareFileFor(call, &wire.ShareFile{Workspace: shim.workspace}, shareFileArguments)
}

// readFile reads a shared file (read_file).
func (shim *shimServer) readFile(call toolCall) (wire.Value, error) {
	return shim.readFileFor(call, &wire.ReadFile{Workspace: shim.workspace}, readFileArguments)
}

// shareFileFor validates the arguments, reads and checks the source file, and uploads it.
// Nothing reaches the core when an argument or the file is refused.
func (shim *shimServer) shareFileFor(call toolCall, request *wire.ShareFile, bindings []wire.Argument) (wire.Value, error) {
	path, err := readShareArguments(call, request, bindings)
	if err != nil {
		return wire.Value{}, err
	}
	data, err := readSource(path, shim.dataDir)
	if err != nil {
		return wire.Value{}, err
	}
	return uploadFile(call.ctx, shim.core, request, bindings, data)
}

// readShareArguments fills request from the bound arguments and returns the path
// argument. Every argument error comes back in one validation error, in signature order.
func readShareArguments(call toolCall, request *wire.ShareFile, bindings []wire.Argument) (string, error) {
	bindErr := wire.ReadArguments(request, call.tool, call.arguments, bindings)
	path, pathProblem := sourcePath(call.arguments)
	if pathProblem == nil {
		return path, bindErr
	}
	var validation *wire.ValidationError
	if !errors.As(bindErr, &validation) {
		return "", &wire.ValidationError{Title: call.tool + "Arguments", Fields: []wire.FieldError{*pathProblem}}
	}
	// The path comes after the token and before every other argument.
	position := 0
	for position < len(validation.Fields) && validation.Fields[position].Location == "token" {
		position++
	}
	fields := append([]wire.FieldError{}, validation.Fields[:position]...)
	fields = append(fields, *pathProblem)
	validation.Fields = append(fields, validation.Fields[position:]...)
	return "", validation
}

// sourcePath reads the path argument: a string of 1 to maxSourcePathLength characters.
// The problem never holds the value.
func sourcePath(arguments wire.Value) (string, *wire.FieldError) {
	value, found := arguments.Get(sourcePathArgument)
	if !found {
		return "", &wire.FieldError{Location: sourcePathArgument, Message: "Field required", Type: "missing"}
	}
	path, problem := wire.CoerceString(value)
	if problem == nil {
		problem = wire.CheckLength(path, 1, maxSourcePathLength)
	}
	if problem != nil {
		problem.Location = sourcePathArgument
		return "", problem
	}
	return path, nil
}

// readSource reads a file to share. Every check runs on the open handle: the last path
// component must not be a symbolic link, the file must be regular (a FIFO does not block
// the open) and within maxSourceBytes, it must lie outside the agentcy home, and
// files.Sniff must accept its content.
func readSource(path, dataDir string) ([]byte, error) {
	if dataDir == "" {
		return nil, errSharingUnavailable
	}
	if !filepath.IsAbs(path) {
		return nil, errSourceNotAbsolute
	}
	handle, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, openError(err)
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return nil, errSourceUnreadable
	}
	if !info.Mode().IsRegular() {
		return nil, errSourceNotRegular
	}
	if info.Size() > maxSourceBytes {
		return nil, errSourceTooLarge
	}
	if err := checkOutsideHome(path, info, dataDir); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(handle, maxSourceBytes+1))
	if err != nil {
		return nil, errSourceUnreadable
	}
	if len(data) > maxSourceBytes {
		return nil, errSourceTooLarge
	}
	if _, err := files.Sniff(data); err != nil {
		return nil, err
	}
	return data, nil
}

// openError turns the failure to open a source file into a refusal without the path.
func openError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		return errSourceNotFound
	case errors.Is(err, syscall.ELOOP):
		return errSourceSymlink
	default:
		return errSourceUnreadable
	}
}

// checkOutsideHome refuses a file that is the agentcy home or lies under it, through
// symbolic links in any folder of either path. The resolved path must still name the
// open file, so a folder swapped after the open cannot hide the file's real place.
func checkOutsideHome(path string, opened fs.FileInfo, dataDir string) error {
	home, err := os.Stat(dataDir)
	if err != nil {
		return errSharingUnavailable
	}
	resolved, err := paths.RealPath(path, true)
	if err != nil {
		return errSourceChanged
	}
	current, err := os.Stat(resolved)
	if err != nil || !os.SameFile(current, opened) {
		return errSourceChanged
	}
	inside, err := isInside(resolved, home)
	if err != nil {
		return errSourceChanged
	}
	if inside {
		return errSourceInsideHome
	}
	return nil
}

// isInside reports whether the resolved path or one of its parent folders is the home.
// It compares folders by file identity, not by name, because a case-insensitive file
// system (the macOS default) also opens the home under another spelling.
func isInside(resolved string, home fs.FileInfo) (bool, error) {
	for current := resolved; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, home) {
			return true, nil
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}

// uploadFile sends data in chunks of wire.MaxUploadChunkBytes under a fresh upload ID and
// returns the answer to the final chunk. share_file is not idempotent, so no chunk is
// sent twice: when the connection breaks, the worker gets the error and a new call starts
// a new upload.
func uploadFile(ctx context.Context, core Exchanger, request *wire.ShareFile, bindings []wire.Argument, data []byte) (wire.Value, error) {
	upload, err := newUploadID()
	if err != nil {
		return wire.Value{}, err
	}
	request.Upload = upload
	for offset := 0; ; offset += wire.MaxUploadChunkBytes {
		end := min(offset+wire.MaxUploadChunkBytes, len(data))
		request.Offset = int64(offset)
		request.Data = base64.StdEncoding.EncodeToString(data[offset:end])
		request.Final = end == len(data)
		result, err := exchangeRest(ctx, core, request, bindings)
		if err != nil || request.Final {
			return result, err
		}
	}
}

// newUploadID returns a random upload ID, so no two share_file calls share an upload.
func newUploadID() (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

// readFileFor reads one shared file. A text page comes back as the core sends it. An
// image is read whole: the result is its metadata, and the image goes to the call's
// image blocks.
func (shim *shimServer) readFileFor(call toolCall, request *wire.ReadFile, bindings []wire.Argument) (wire.Value, error) {
	if err := wire.ReadArguments(request, call.tool, call.arguments, bindings); err != nil {
		return wire.Value{}, err
	}
	first, err := exchangeRest(call.ctx, shim.core, request, bindings)
	if err != nil || !first.Has("data") {
		return first, err
	}
	if request.Offset != 0 {
		return wire.Value{}, errImageOffset
	}
	image, err := readWholeImage(call.ctx, shim.core, request, first)
	if err != nil {
		return wire.Value{}, err
	}
	mediaType, _ := first.Get("media_type")
	*call.images = append(*call.images, imageBlock{data: image, mediaType: mediaType.StringOf()})
	metadata := first.Copy()
	for _, key := range []string{"offset", "data", "next_offset"} {
		metadata.Delete(key)
	}
	return metadata, nil
}

// readWholeImage collects the chunks of an image, starting with the first answer, and
// returns its bytes. Each chunk must continue the image and the whole must have the size
// that the core reported, so a wrong answer cannot loop or grow without bound.
func readWholeImage(ctx context.Context, core Exchanger, request *wire.ReadFile, part wire.Value) ([]byte, error) {
	size, _ := fieldInt(part, "size")
	if size <= 0 || size > wire.MaxImageBytes {
		return nil, wire.ErrInvalidResponse
	}
	image := make([]byte, 0, size)
	for {
		chunk, err := imageChunk(part, int64(len(image)))
		if err != nil || int64(len(image)+len(chunk)) > size {
			return nil, wire.ErrInvalidResponse
		}
		image = append(image, chunk...)
		next, more := fieldInt(part, "next_offset")
		if !more {
			break
		}
		if next != int64(len(image)) {
			return nil, wire.ErrInvalidResponse
		}
		request.Offset = next
		if part, err = core.Exchange(ctx, request); err != nil {
			return nil, err
		}
	}
	if int64(len(image)) != size {
		return nil, wire.ErrInvalidResponse
	}
	return image, nil
}

// imageChunk returns the decoded data of one read_file answer, which must start at offset
// and hold at least one byte.
func imageChunk(part wire.Value, offset int64) ([]byte, error) {
	if at, _ := fieldInt(part, "offset"); at != offset {
		return nil, wire.ErrInvalidResponse
	}
	data, _ := part.Get("data")
	chunk, err := base64.StdEncoding.DecodeString(data.StringOf())
	if err != nil || len(chunk) == 0 {
		return nil, wire.ErrInvalidResponse
	}
	return chunk, nil
}

// fieldInt returns the integer member key of an object and whether it is one.
func fieldInt(object wire.Value, key string) (int64, bool) {
	value, found := object.Get(key)
	if !found {
		return 0, false
	}
	return value.IntOf()
}

// shareFile shares a file for a joined fresh worker.
func (worker *freshWorker) shareFile(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.ShareFile{Workspace: worker.shim.workspace, Token: token}
		return worker.shim.shareFileFor(call, request, freshShareFileArguments)
	})
}

// readFile reads a shared file for a joined fresh worker.
func (worker *freshWorker) readFile(call toolCall) (wire.Value, error) {
	return worker.asMember(call, func(token string) (wire.Value, error) {
		request := &wire.ReadFile{Workspace: worker.shim.workspace, Token: token}
		return worker.shim.readFileFor(call, request, freshReadFileArguments)
	})
}
