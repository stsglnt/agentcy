package wire

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MaxExportPayloadBytes caps the memory used for one encoded CLI export response.
const MaxExportPayloadBytes = 128 * 1024 * 1024

// ExportStreamRequest opts the CLI into receiving a length-prefixed response for a large
// bundle. Smaller replies and errors keep the regular JSON-line format.
type ExportStreamRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
	Stream       bool   `json:"stream"`
}

// WriteExportPayload sends one rendered snapshot after its byte count.
func WriteExportPayload(writer io.Writer, payload []byte) error {
	if _, err := fmt.Fprintf(writer, "{\"export_bytes\":%d}\n", len(payload)); err != nil {
		return err
	}
	for len(payload) > 0 {
		chunk := payload[:min(len(payload), MaxResponseBytes)]
		written, err := writer.Write(chunk)
		if err != nil {
			return err
		}
		if written != len(chunk) {
			return io.ErrShortWrite
		}
		payload = payload[written:]
	}
	return nil
}

// readExportPayload reads a regular response or the exact announced export size.
func readExportPayload(reader io.Reader) ([]byte, error) {
	buffer := bufio.NewReader(reader)
	line, err := ReadLine(buffer, MaxResponseBytes)
	if err != nil {
		return nil, err
	}
	var header struct {
		Size *int `json:"export_bytes"`
	}
	if err := json.Unmarshal(line, &header); err != nil || header.Size == nil {
		return line, nil
	}
	if *header.Size <= MaxResponseBytes || *header.Size > MaxExportPayloadBytes {
		return nil, errors.New("invalid export transfer size")
	}
	payload := make([]byte, *header.Size)
	_, err = io.ReadFull(buffer, payload)
	return payload, err
}
