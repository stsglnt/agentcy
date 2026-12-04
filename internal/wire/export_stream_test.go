package wire

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// TestExportTransferKeepsLargeRepliesIntact includes bytes read ahead with the header.
func TestExportTransferKeepsLargeRepliesIntact(t *testing.T) {
	payload := bytes.Repeat([]byte("export payload\n"), MaxResponseBytes/15+1)
	var encoded bytes.Buffer
	if err := WriteExportPayload(&encoded, payload); err != nil {
		t.Fatal(err)
	}
	complete := append([]byte(nil), encoded.Bytes()...)
	if got, err := readExportPayload(&encoded); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("large payload: got %d bytes, error %v", len(got), err)
	}
	truncated := bytes.NewReader(complete[:len(complete)-1])
	if _, err := readExportPayload(truncated); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated payload: %v", err)
	}
}
