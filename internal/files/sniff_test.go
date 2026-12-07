package files

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/wire"
)

// encodedPNG returns a PNG of the given size.
func encodedPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// encodedJPEG returns a JPEG of the given size.
func encodedJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, image.NewGray(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// encodedGIF returns a GIF of the given size.
func encodedGIF(t *testing.T, width, height int) []byte {
	t.Helper()
	var buffer bytes.Buffer
	palette := color.Palette{color.Black, color.White}
	if err := gif.Encode(&buffer, image.NewPaletted(image.Rect(0, 0, width, height), palette), nil); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// riff wraps a WebP chunk in a RIFF container whose size covers exactly the result.
func riff(fourcc string, payload []byte) []byte {
	chunk := append([]byte(fourcc), binary.LittleEndian.AppendUint32(nil, uint32(len(payload)))...)
	chunk = append(chunk, payload...)
	body := append([]byte("WEBP"), chunk...)
	return append(append([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body)))...), body...)
}

// lossyWebP returns a WebP with a VP8 key frame header of the given size.
func lossyWebP(width, height int) []byte {
	frame := []byte{0x10, 0x02, 0x00, 0x9d, 0x01, 0x2a}
	frame = binary.LittleEndian.AppendUint16(frame, uint16(width))
	frame = binary.LittleEndian.AppendUint16(frame, uint16(height))
	return riff("VP8 ", append(frame, 0, 0))
}

// losslessWebP returns a WebP with a VP8L header of the given size.
func losslessWebP(width, height int) []byte {
	bits := uint32(width-1) | uint32(height-1)<<14
	return riff("VP8L", binary.LittleEndian.AppendUint32([]byte{0x2f}, bits))
}

// extendedWebP returns a WebP with a VP8X header of the given canvas size.
func extendedWebP(width, height int) []byte {
	header := []byte{0, 0, 0, 0}
	for _, value := range []int{width - 1, height - 1} {
		header = append(header, byte(value), byte(value>>8), byte(value>>16))
	}
	return riff("VP8X", header)
}

// withChunkBeforeEnd returns a PNG with an extra chunk of size bytes before IEND, which a
// header read does not look at.
func withChunkBeforeEnd(data []byte, size int) []byte {
	body := bytes.Clone(data[:len(data)-len(pngEnd)])
	body = binary.BigEndian.AppendUint32(body, uint32(size))
	body = append(body, "zzZz"...)
	body = append(body, make([]byte, size+4)...)
	return append(body, pngEnd...)
}

func TestSniffAcceptsEachKind(t *testing.T) {
	cases := []struct {
		name          string
		data          []byte
		mediaType     string
		extension     string
		width, height int
	}{
		{"png", encodedPNG(t, 30, 20), MediaPNG, "png", 30, 20},
		{"png at the side cap", encodedPNG(t, wire.MaxImageSide, 1), MediaPNG, "png", wire.MaxImageSide, 1},
		{"jpeg", encodedJPEG(t, 16, 8), MediaJPEG, "jpg", 16, 8},
		{"gif", encodedGIF(t, 5, 7), MediaGIF, "gif", 5, 7},
		{"webp lossy", lossyWebP(640, 480), MediaWebP, "webp", 640, 480},
		{"webp lossless", losslessWebP(300, 200), MediaWebP, "webp", 300, 200},
		{"webp extended", extendedWebP(2000, 1000), MediaWebP, "webp", 2000, 1000},
		{"text", []byte("line one\n\tline two\r\n"), MediaText, "txt", 0, 0},
		{"svg is text", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`), MediaText, "txt", 0, 0},
		{"utf-8 with a byte order mark", []byte("\xef\xbb\xbfhello"), MediaText, "txt", 0, 0},
		{"text at the cap", bytes.Repeat([]byte("a"), wire.MaxTextFileBytes), MediaText, "txt", 0, 0},
	}
	for _, entry := range cases {
		metadata, err := Sniff(entry.data)
		if err != nil {
			t.Errorf("%s: %v", entry.name, err)
			continue
		}
		want := Metadata{MediaType: entry.mediaType, Extension: entry.extension, Size: int64(len(entry.data)), Width: entry.width, Height: entry.height}
		if metadata != want {
			t.Errorf("%s: %+v, want %+v", entry.name, metadata, want)
		}
	}
}

func TestSniffRefusesBadFiles(t *testing.T) {
	validPNG := encodedPNG(t, 4, 4)
	lossy := lossyWebP(10, 10)
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, ErrEmptyFile},
		{"utf-16 with a byte order mark", []byte("\xff\xfeh\x00i\x00"), ErrUnsupportedFile},
		{"utf-16 without a byte order mark", []byte("h\x00i\x00"), ErrUnsupportedFile},
		{"NUL in text", []byte("one\x00two"), ErrUnsupportedFile},
		{"escape character in text", []byte("red \x1b[31m text"), ErrUnsupportedFile},
		{"C1 control in text", []byte("a\u0085b"), ErrUnsupportedFile},
		{"invalid utf-8", []byte("caf\xe9"), ErrUnsupportedFile},
		{"text over the cap", bytes.Repeat([]byte("a"), wire.MaxTextFileBytes+1), ErrTextTooLarge},
		{"truncated png header", validPNG[:20], ErrDamagedImage},
		{"png signature and end only", append(bytes.Clone(pngSignature), pngEnd...), ErrDamagedImage},
		{"png with trailing data", append(bytes.Clone(validPNG), "PK\x03\x04"...), ErrDamagedImage},
		{"truncated jpeg header", []byte{0xff, 0xd8, 0xff, 0xe0, 0x00}, ErrDamagedImage},
		{"truncated gif header", []byte("GIF89a\x01"), ErrDamagedImage},
		{"truncated webp", lossy[:len(lossy)-1], ErrDamagedImage},
		{"webp with trailing data", append(bytes.Clone(lossy), 0), ErrDamagedImage},
		{"webp without a start code", riff("VP8 ", make([]byte, 12)), ErrDamagedImage},
		{"webp with an unknown chunk", riff("ALPH", make([]byte, 12)), ErrDamagedImage},
		{"png wider than the side cap", encodedPNG(t, wire.MaxImageSide+1, 1), ErrImageTooWide},
		{"gif taller than the side cap", encodedGIF(t, 1, wire.MaxImageSide+1), ErrImageTooWide},
		{"webp wider than the side cap", extendedWebP(3000, 10), ErrImageTooWide},
		{"png over the size cap", withChunkBeforeEnd(validPNG, wire.MaxImageBytes), ErrImageTooLarge},
	}
	for _, entry := range cases {
		if _, err := Sniff(entry.data); !errors.Is(err, entry.want) {
			t.Errorf("%s: %v, want %v", entry.name, err, entry.want)
		}
	}
}

func TestImageCapErrorsSuggestDownscaling(t *testing.T) {
	for _, err := range []error{ErrImageTooLarge, ErrImageTooWide} {
		if !strings.Contains(err.Error(), "sips -Z 2000") {
			t.Errorf("%q does not tell the worker how to downscale", err)
		}
	}
}
