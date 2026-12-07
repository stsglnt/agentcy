package wire

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// TestLargestShareFileFitsOneRequestLine checks that a full chunk with the longest token,
// upload ID and name still fits MaxRequestBytes.
func TestLargestShareFileFitsOneRequestLine(t *testing.T) {
	name := strings.Repeat("\U0001F600", MaxFileNameLength)
	request := &ShareFile{
		Workspace: strings.Repeat("a", 64),
		Token:     strings.Repeat("\U0001F600", MaxKeyLength),
		Upload:    strings.Repeat("\U0001F600", MaxKeyLength),
		Offset:    MaxImageBytes - MaxUploadChunkBytes,
		Data:      base64.StdEncoding.EncodeToString(make([]byte, MaxUploadChunkBytes)),
		Final:     true,
		Name:      &name,
	}
	if err := Validate(request); err != nil {
		t.Fatal(err)
	}
	line := Encode(request).Compact()
	if len(line)+1 > MaxRequestBytes {
		t.Errorf("request line has %d bytes, cap %d", len(line)+1, MaxRequestBytes)
	}
	decoded, err := DecodeRequest([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	chunk, err := DecodeFileData(decoded.(*ShareFile).Data)
	if err != nil || !bytes.Equal(chunk, make([]byte, MaxUploadChunkBytes)) {
		t.Errorf("chunk does not round-trip (%v)", err)
	}
}
