package shim

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/witseko/agentcy/internal/files"
	"github.com/witseko/agentcy/internal/wire"
)

// fileCore is a core that stores the chunks of share_file and serves the stored file to
// read_file the way the core does: an image in chunks of wire.ImageReadChunkBytes, a text
// as one page.
type fileCore struct {
	mutex     sync.Mutex
	chunks    []*wire.ShareFile
	reads     []*wire.ReadFile
	stored    []byte
	mediaType string
	textPage  string
}

// Exchange answers share_file and read_file and records each request.
func (core *fileCore) Exchange(_ context.Context, request wire.Request) (wire.Value, error) {
	core.mutex.Lock()
	defer core.mutex.Unlock()
	switch typed := request.(type) {
	case *wire.ShareFile:
		chunk := *typed
		core.chunks = append(core.chunks, &chunk)
		data, err := wire.DecodeFileData(typed.Data)
		if err != nil {
			return wire.Value{}, err
		}
		core.stored = append(core.stored, data...)
		if !typed.Final {
			return wire.Parse([]byte(fmt.Sprintf(`{"next_offset":%d}`, len(core.stored))))
		}
		return wire.Parse([]byte(fmt.Sprintf(`{"file_id":7,"name":"shot.png","media_type":"image/png","size":%d}`, len(core.stored))))
	case *wire.ReadFile:
		read := *typed
		core.reads = append(core.reads, &read)
		return core.readAnswer(typed.Offset), nil
	}
	return wire.NewObject(), nil
}

// readAnswer is the read_file answer at offset.
func (core *fileCore) readAnswer(offset int64) wire.Value {
	answer := wire.NewObject()
	answer.Set("file_id", wire.IntValue(7))
	answer.Set("name", wire.TextValue("shot.png"))
	answer.Set("media_type", wire.TextValue(core.mediaType))
	answer.Set("size", wire.IntValue(int64(len(core.stored))))
	answer.Set("offset", wire.IntValue(offset))
	if core.mediaType == files.MediaText {
		answer.Set("text", wire.TextValue(core.textPage))
		answer.Set("next_offset", wire.IntValue(int64(len(core.textPage))))
		return answer
	}
	end := min(offset+wire.ImageReadChunkBytes, int64(len(core.stored)))
	answer.Set("data", wire.TextValue(base64.StdEncoding.EncodeToString(core.stored[offset:end])))
	if end < int64(len(core.stored)) {
		answer.Set("next_offset", wire.IntValue(end))
	}
	return answer
}

// noisePNG returns a PNG of random pixels, which compresses badly: a side of 600 pixels
// gives more than one read chunk and many upload chunks.
func noisePNG(t *testing.T, side int) []byte {
	t.Helper()
	random := rand.New(rand.NewSource(1))
	picture := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			picture.SetNRGBA(x, y, color.NRGBA{uint8(random.Intn(256)), uint8(random.Intn(256)), uint8(random.Intn(256)), 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

// writeFile writes data to name in folder and returns its path.
func writeFile(t *testing.T, folder, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(folder, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// newFileServer builds the main shim on core with home as its agentcy home.
func newFileServer(t *testing.T, core Exchanger, home string, overHTTP bool) *mcp.Server {
	t.Helper()
	server, err := NewServer(Config{Workspace: testWorkspace, Version: "9.9.9", Core: core, DataDir: home, OverHTTP: overHTTP})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

// toolCallParams returns the params of a tools/call.
func toolCallParams(t *testing.T, name string, arguments map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"name": name, "arguments": arguments})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// checkImageResult checks that content is exactly a metadata text block and an image
// block with the bytes of want.
func checkImageResult(t *testing.T, content wire.Value, want []byte) {
	t.Helper()
	if len(content.Items) != 2 {
		t.Fatalf("result has %d blocks, want text and image: %.300s", len(content.Items), content.Compact())
	}
	text, image := content.Items[0], content.Items[1]
	if textField(text, "type") != "text" || textField(image, "type") != "image" {
		t.Fatalf("blocks are %s and %s, want text and image", textField(text, "type"), textField(image, "type"))
	}
	if keys := image.Keys(); !slices.Equal(keys, []string{"data", "mimeType", "type"}) {
		t.Errorf("image block members are %v", keys)
	}
	if mimeType := textField(image, "mimeType"); mimeType != files.MediaPNG {
		t.Errorf("image mimeType is %q", mimeType)
	}
	data, err := base64.StdEncoding.DecodeString(textField(image, "data"))
	if err != nil || !bytes.Equal(data, want) {
		t.Errorf("image bytes differ from the source: %d bytes, want %d", len(data), len(want))
	}
	metadata, err := wire.Parse([]byte(textField(text, "text")))
	if err != nil {
		t.Fatal(err)
	}
	if keys := metadata.Keys(); !slices.Equal(keys, []string{"file_id", "name", "media_type", "size"}) {
		t.Errorf("metadata members are %v", keys)
	}
}

func TestSharedImageRoundTripsByteForByteInBothEras(t *testing.T) {
	source := noisePNG(t, 600)
	if len(source) <= wire.ImageReadChunkBytes || len(source) > wire.MaxImageBytes {
		t.Fatalf("test image has %d bytes, want more than one read chunk and within the cap", len(source))
	}
	path := writeFile(t, t.TempDir(), "shot.png", source)
	for _, modern := range []bool{false, true} {
		core := &fileCore{mediaType: files.MediaPNG}
		client := connectRaw(t, newFileServer(t, core, t.TempDir(), false), modern, `{}`)
		shared, rpcError := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": path, "name": "shot.png"}))
		if rpcError != nil {
			t.Fatal(rpcError)
		}
		if text, isError := toolText(t, shared); isError || !strings.Contains(text, `"file_id": 7`) {
			t.Fatalf("modern=%v: share_file gave %q", modern, text)
		}
		checkChunks(t, core.chunks, source)
		read, rpcError := client.call("tools/call", toolCallParams(t, "read_file", map[string]any{"token": "t", "file_id": 7}))
		if rpcError != nil {
			t.Fatal(rpcError)
		}
		checkImageResult(t, resultMember(t, read, "content"), source)
		if len(core.reads) != 2 || core.reads[1].Offset != wire.ImageReadChunkBytes {
			t.Errorf("modern=%v: read_file made %d core reads", modern, len(core.reads))
		}
	}
}

// checkChunks checks that the chunks are one upload of source in order, with only the
// last one final.
func checkChunks(t *testing.T, chunks []*wire.ShareFile, source []byte) {
	t.Helper()
	if want := (len(source) + wire.MaxUploadChunkBytes - 1) / wire.MaxUploadChunkBytes; len(chunks) != want {
		t.Fatalf("%d chunks, want %d", len(chunks), want)
	}
	var assembled []byte
	for index, chunk := range chunks {
		if chunk.Upload != chunks[0].Upload || chunk.Upload == "" || chunk.Token != "t" {
			t.Errorf("chunk %d has upload %q and token %q", index, chunk.Upload, chunk.Token)
		}
		if chunk.Offset != int64(len(assembled)) || chunk.Final != (index == len(chunks)-1) {
			t.Errorf("chunk %d: offset %d, final %v", index, chunk.Offset, chunk.Final)
		}
		data, _ := wire.DecodeFileData(chunk.Data)
		assembled = append(assembled, data...)
	}
	if !bytes.Equal(assembled, source) {
		t.Error("the uploaded bytes differ from the source")
	}
}

func TestEachShareUsesAFreshUpload(t *testing.T) {
	path := writeFile(t, t.TempDir(), "note.txt", []byte("hello\n"))
	core := &fileCore{}
	client := connectRaw(t, newFileServer(t, core, t.TempDir(), false), true, `{}`)
	for range 2 {
		if _, rpcError := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": path})); rpcError != nil {
			t.Fatal(rpcError)
		}
	}
	if len(core.chunks) != 2 || core.chunks[0].Upload == core.chunks[1].Upload {
		t.Errorf("two shares used uploads %q and %q", core.chunks[0].Upload, core.chunks[1].Upload)
	}
	if core.chunks[0].Name != nil {
		t.Errorf("a share without name sent name %q", *core.chunks[0].Name)
	}
}

func TestDirectToolHandlerReturnsTextThenImage(t *testing.T) {
	source := noisePNG(t, 600)
	core := &fileCore{mediaType: files.MediaPNG, stored: source}
	shim := &shimServer{workspace: testWorkspace, core: core}
	handler := shim.toolHandler("read_file", shim.readFile)
	request := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "read_file", Arguments: json.RawMessage(`{"token":"t","file_id":7}`)}}
	result, err := handler(context.Background(), request)
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("result %+v, error %v", result, err)
	}
	if _, isText := result.Content[0].(*mcp.TextContent); !isText {
		t.Errorf("block 0 is %T", result.Content[0])
	}
	image, isImage := result.Content[1].(*mcp.ImageContent)
	if !isImage || image.MIMEType != files.MediaPNG || !bytes.Equal(image.Data, source) {
		t.Errorf("block 1 is %T, not the source image", result.Content[1])
	}
}

func TestTextReadIsOnePageWithNextOffset(t *testing.T) {
	core := &fileCore{mediaType: files.MediaText, stored: make([]byte, 40000), textPage: "line one\nline two\n"}
	for _, modern := range []bool{false, true} {
		client := connectRaw(t, newFileServer(t, core, t.TempDir(), false), modern, `{}`)
		read, rpcError := client.call("tools/call", toolCallParams(t, "read_file", map[string]any{"token": "t", "file_id": 7, "offset": 0}))
		if rpcError != nil {
			t.Fatal(rpcError)
		}
		text, isError := toolText(t, read)
		page, err := wire.Parse([]byte(text))
		if isError || err != nil {
			t.Fatalf("modern=%v: read_file gave %q", modern, text)
		}
		if textField(page, "text") != core.textPage || !page.Has("next_offset") {
			t.Errorf("modern=%v: page is %s", modern, page.Compact())
		}
	}
}

func TestImageReadRefusesAnOffset(t *testing.T) {
	core := &fileCore{mediaType: files.MediaPNG, stored: noisePNG(t, 600)}
	client := connectRaw(t, newFileServer(t, core, t.TempDir(), false), true, `{}`)
	read, _ := client.call("tools/call", toolCallParams(t, "read_file", map[string]any{"token": "t", "file_id": 7, "offset": wire.ImageReadChunkBytes}))
	if text, isError := toolText(t, read); !isError || !strings.HasSuffix(text, errImageOffset.Error()) {
		t.Errorf("image read with an offset gave %q", text)
	}
}

func TestShareFileRefusesUnsafeSources(t *testing.T) {
	outside, home := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	text := writeFile(t, outside, "note.txt", []byte("hello\n"))
	inHome := writeFile(t, filepath.Join(home, "files"), "copy.txt", []byte("hello\n"))
	if err := os.Symlink(text, filepath.Join(outside, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(outside, "home-link")); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(outside, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	large := writeFile(t, outside, "large.txt", nil)
	if err := os.Truncate(large, maxSourceBytes+1); err != nil {
		t.Fatal(err)
	}
	binary := writeFile(t, outside, "data.bin", []byte{0x00, 0x01, 0x02})
	cases := []struct {
		name, path string
		want       error
	}{
		{"relative path", "note.txt", errSourceNotAbsolute},
		{"missing file", filepath.Join(outside, "missing.txt"), errSourceNotFound},
		{"symlink", filepath.Join(outside, "link.txt"), errSourceSymlink},
		{"directory", outside, errSourceNotRegular},
		{"fifo", fifo, errSourceNotRegular},
		{"inside the home", inHome, errSourceInsideHome},
		{"the home itself", home, errSourceNotRegular},
		{"inside the home through a symlinked folder", filepath.Join(outside, "home-link", "files", "copy.txt"), errSourceInsideHome},
		{"over the cap", large, errSourceTooLarge},
		{"unsupported type", binary, files.ErrUnsupportedFile},
	}
	core := &fileCore{}
	client := connectRaw(t, newFileServer(t, core, home, false), true, `{}`)
	for _, test := range cases {
		result, rpcError := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": test.path}))
		if rpcError != nil {
			t.Fatalf("%s: %v", test.name, rpcError)
		}
		message, isError := toolText(t, result)
		if !isError || message != "Error executing tool share_file: "+test.want.Error() {
			t.Errorf("%s: got %q, want %q", test.name, message, test.want)
		}
		if strings.Contains(message, outside) || strings.Contains(message, home) || strings.Contains(message, filepath.Base(test.path)) {
			t.Errorf("%s: the error names the source: %q", test.name, message)
		}
	}
	if len(core.chunks) != 0 {
		t.Errorf("the core received %d chunks of refused files", len(core.chunks))
	}
}

func TestShareFileRefusesTheHomeUnderAnotherSpellingOnACaseInsensitiveDisk(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "agentcy-home")
	if err := os.MkdirAll(filepath.Join(home, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, home, "operator.key", []byte("secret-like text\n"))
	spelled := filepath.Join(parent, "AGENTCY-HOME", "operator.key")
	if _, err := os.Stat(spelled); err != nil {
		t.Skip("the temporary folder is on a case-sensitive file system")
	}
	core := &fileCore{}
	client := connectRaw(t, newFileServer(t, core, home, false), true, `{}`)
	result, rpcError := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": spelled}))
	if rpcError != nil {
		t.Fatal(rpcError)
	}
	message, isError := toolText(t, result)
	if !isError || message != "Error executing tool share_file: "+errSourceInsideHome.Error() {
		t.Errorf("got %q, want the inside-home refusal", message)
	}
	if len(core.chunks) != 0 {
		t.Errorf("the core received %d chunks of a file inside the home", len(core.chunks))
	}
}

func TestShareFileArgumentErrorsKeepTheSignatureOrder(t *testing.T) {
	core := &fileCore{}
	client := connectRaw(t, newFileServer(t, core, t.TempDir(), false), true, `{}`)
	result, _ := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"name": ""}))
	message, isError := toolText(t, result)
	token, path, name := strings.Index(message, "\ntoken\n"), strings.Index(message, "\npath\n"), strings.Index(message, "\nname\n")
	if !isError || !strings.Contains(message, "3 validation errors for share_fileArguments") || token < 0 || token > path || path > name {
		t.Errorf("argument errors: %q", message)
	}
	if len(core.chunks) != 0 {
		t.Error("the core received a chunk")
	}
}

func TestShareFileWithoutAHomeIsUnavailable(t *testing.T) {
	path := writeFile(t, t.TempDir(), "note.txt", []byte("hello\n"))
	client := connectRaw(t, newFileServer(t, &fileCore{}, "", false), true, `{}`)
	result, _ := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": path}))
	if message, isError := toolText(t, result); !isError || !strings.HasSuffix(message, errSharingUnavailable.Error()) {
		t.Errorf("share without a home gave %q", message)
	}
}

func TestHTTPServerReadsButDoesNotShareFiles(t *testing.T) {
	for _, modern := range []bool{false, true} {
		client := connectRaw(t, newFileServer(t, &fileCore{}, t.TempDir(), true), modern, `{}`)
		listed, rpcError := client.call("tools/list", `{}`)
		if rpcError != nil {
			t.Fatal(rpcError)
		}
		var names []string
		var post wire.Value
		for _, tool := range resultMember(t, listed, "tools").Items {
			names = append(names, textField(tool, "name"))
			if textField(tool, "name") == "post_message" {
				post = tool
			}
		}
		if slices.Contains(names, "share_file") || !slices.Contains(names, "read_file") {
			t.Errorf("modern=%v: HTTP tools are %v", modern, names)
		}
		if !schemaMember(post, "inputSchema.properties").Has("files") {
			t.Errorf("modern=%v: HTTP post_message lacks files", modern)
		}
		called, _ := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"token": "t", "path": "/tmp/x"}))
		if message, isError := toolText(t, called); !isError || message != "Unknown tool: share_file" {
			t.Errorf("modern=%v: HTTP share_file gave %q", modern, message)
		}
	}
}

func TestPostMessageForwardsFiles(t *testing.T) {
	core := &fakeCore{}
	client := connectRaw(t, newTestServer(t, core), true, `{}`)
	if _, rpcError := client.call("tools/call", toolCallParams(t, "post_message", map[string]any{"token": "t", "submission_id": "s", "body": "see the image", "files": []int{3, 4}})); rpcError != nil {
		t.Fatal(rpcError)
	}
	post, ok := core.requests[0].(*wire.Post)
	if !ok || !slices.Equal(post.Files, []int64{3, 4}) {
		t.Errorf("post sent %+v", core.requests[0])
	}
}

func TestFreshWorkerSharesAndReadsWithItsHiddenToken(t *testing.T) {
	source := noisePNG(t, 64)
	path := writeFile(t, t.TempDir(), "shot.png", source)
	core := &freshFileCore{fileCore: fileCore{mediaType: files.MediaPNG}}
	server, err := NewFreshWorkerServer(testWorkspace, "join-code", core, nil, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := connectRaw(t, server, false, `{}`)
	listed, _ := client.call("tools/list", `{}`)
	for _, want := range []string{`"name":"share_file"`, `"name":"read_file"`, `"files":`} {
		if !strings.Contains(listed, want) {
			t.Errorf("fresh tools lack %s", want)
		}
	}
	if _, rpcError := client.call("tools/call", `{"name":"join_conversation","arguments":{}}`); rpcError != nil {
		t.Fatal(rpcError)
	}
	shared, _ := client.call("tools/call", toolCallParams(t, "share_file", map[string]any{"path": path}))
	if text, isError := toolText(t, shared); isError {
		t.Fatalf("fresh share_file gave %q", text)
	}
	checkChunks(t, core.chunks, source)
	read, _ := client.call("tools/call", toolCallParams(t, "read_file", map[string]any{"file_id": 7}))
	checkImageResult(t, resultMember(t, read, "content"), source)
	if core.reads[0].Token != "t" {
		t.Errorf("fresh read_file sent token %q", core.reads[0].Token)
	}
}

// freshFileCore is a fileCore that also answers the fresh worker's join with token "t".
type freshFileCore struct {
	fileCore
}

// Exchange answers join and passes every other request to the fileCore.
func (core *freshFileCore) Exchange(ctx context.Context, request wire.Request) (wire.Value, error) {
	if _, isJoin := request.(*wire.Join); isJoin {
		return wire.Parse([]byte(`{"conversation":"c","token":"t","brief":"B"}`))
	}
	return core.fileCore.Exchange(ctx, request)
}
