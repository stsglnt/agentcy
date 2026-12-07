package files

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"unicode"
	"unicode/utf8"

	"github.com/witseko/agentcy/internal/wire"
)

// The media types of the accepted kinds of file.
const (
	MediaPNG  = "image/png"
	MediaJPEG = "image/jpeg"
	MediaGIF  = "image/gif"
	MediaWebP = "image/webp"
	MediaText = "text/plain"
)

// The errors of a file that cannot be shared. The core shows their texts to the worker,
// so each one says what to do.
var (
	ErrEmptyFile       = errors.New("File is empty")
	ErrUnsupportedFile = errors.New("File must be a PNG, JPEG, GIF or WebP image, or UTF-8 text without NUL or control characters other than tab and line breaks")
	ErrDamagedImage    = errors.New("Image header is damaged or incomplete")
	ErrImageTooLarge   = errors.New("Image is larger than 2 MiB. Downscale or recompress it first, for example with 'sips -Z 2000' on macOS")
	ErrImageTooWide    = errors.New("Image is larger than 2000 pixels on its longest side. Downscale it first, for example with 'sips -Z 2000' on macOS")
	ErrTextTooLarge    = errors.New("Text file is larger than 512 KiB. Share only the relevant part")
)

// The leading bytes of each image format, and the chunk that ends every PNG file.
var (
	pngSignature = []byte("\x89PNG\r\n\x1a\n")
	pngEnd       = []byte("\x00\x00\x00\x00IEND\xaeB\x60\x82")
	jpegStart    = []byte{0xff, 0xd8, 0xff}
	gif87        = []byte("GIF87a")
	gif89        = []byte("GIF89a")
)

// Metadata describes the content of a file: its media type, the extension of its stored
// name, its size in bytes, and the pixel size of an image (zero for text).
type Metadata struct {
	MediaType string
	Extension string
	Size      int64
	Width     int
	Height    int
}

// Sniff decides the kind of a file from its content alone and checks the caps of that
// kind. A PNG, JPEG or GIF is recognised by its leading bytes and its header is read with
// the standard library; a WebP header is parsed by hand. Anything else must be valid
// UTF-8 without NUL and without control characters other than tab, newline and carriage
// return; such a file is text, SVG included.
func Sniff(data []byte) (Metadata, error) {
	if len(data) == 0 {
		return Metadata{}, ErrEmptyFile
	}
	switch {
	case bytes.HasPrefix(data, pngSignature):
		return sniffPNG(data)
	case bytes.HasPrefix(data, jpegStart):
		return sniffStandardImage(data, MediaJPEG, "jpg", jpeg.DecodeConfig)
	case bytes.HasPrefix(data, gif87), bytes.HasPrefix(data, gif89):
		return sniffStandardImage(data, MediaGIF, "gif", gif.DecodeConfig)
	case isWebP(data):
		width, height, err := webPSize(data)
		if err != nil {
			return Metadata{}, err
		}
		return checkImage(Metadata{MediaType: MediaWebP, Extension: "webp", Size: int64(len(data)), Width: width, Height: height})
	}
	return sniffText(data)
}

// sniffPNG reads a PNG header and refuses bytes after the final IEND chunk, so a file
// cannot carry a second format behind the image.
func sniffPNG(data []byte) (Metadata, error) {
	if !bytes.HasSuffix(data, pngEnd) {
		return Metadata{}, ErrDamagedImage
	}
	return sniffStandardImage(data, MediaPNG, "png", png.DecodeConfig)
}

// sniffStandardImage reads the header of an image with a standard library decoder.
func sniffStandardImage(data []byte, mediaType, extension string, decodeConfig func(reader io.Reader) (image.Config, error)) (Metadata, error) {
	config, err := decodeConfig(bytes.NewReader(data))
	if err != nil {
		return Metadata{}, ErrDamagedImage
	}
	return checkImage(Metadata{MediaType: mediaType, Extension: extension, Size: int64(len(data)), Width: config.Width, Height: config.Height})
}

// checkImage applies the size and side caps to an image.
func checkImage(metadata Metadata) (Metadata, error) {
	if metadata.Width <= 0 || metadata.Height <= 0 {
		return Metadata{}, ErrDamagedImage
	}
	if metadata.Size > wire.MaxImageBytes {
		return Metadata{}, ErrImageTooLarge
	}
	if metadata.Width > wire.MaxImageSide || metadata.Height > wire.MaxImageSide {
		return Metadata{}, ErrImageTooWide
	}
	return metadata, nil
}

// sniffText accepts valid UTF-8 without NUL and without control characters other than
// tab, newline and carriage return, up to the text cap.
func sniffText(data []byte) (Metadata, error) {
	if !utf8.Valid(data) {
		return Metadata{}, ErrUnsupportedFile
	}
	if bytes.ContainsFunc(data, isForbiddenControl) {
		return Metadata{}, ErrUnsupportedFile
	}
	if len(data) > wire.MaxTextFileBytes {
		return Metadata{}, ErrTextTooLarge
	}
	return Metadata{MediaType: MediaText, Extension: "txt", Size: int64(len(data))}, nil
}

// isForbiddenControl reports a control character other than tab, newline and carriage
// return. NUL is one of them.
func isForbiddenControl(character rune) bool {
	return unicode.IsControl(character) && character != '\t' && character != '\n' && character != '\r'
}

// The layout of a WebP file: a RIFF header of 12 bytes, then the header of the first
// chunk (fourcc and size), then the chunk.
const (
	riffHeaderLength  = 12
	chunkHeaderLength = 8
	chunkStart        = riffHeaderLength + chunkHeaderLength
)

// isWebP reports a RIFF container of the WEBP form.
func isWebP(data []byte) bool {
	return len(data) >= riffHeaderLength && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP"
}

// webPSize returns the canvas size of a WebP file from its first chunk: "VP8 " (lossy),
// "VP8L" (lossless) or "VP8X" (extended). The RIFF size must cover exactly the file, so
// a truncated file or one with bytes after the container is refused.
func webPSize(data []byte) (int, int, error) {
	if len(data) < chunkStart {
		return 0, 0, ErrDamagedImage
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if uint64(riffSize)+8 != uint64(len(data)) {
		return 0, 0, ErrDamagedImage
	}
	switch string(data[12:16]) {
	case "VP8 ":
		return lossyWebPSize(data)
	case "VP8L":
		return losslessWebPSize(data)
	case "VP8X":
		return extendedWebPSize(data)
	}
	return 0, 0, ErrDamagedImage
}

// lossyWebPSize reads a VP8 key frame header: a 3-byte frame tag, the start code
// 9d 01 2a, then the width and height as 14-bit little-endian values.
func lossyWebPSize(data []byte) (int, int, error) {
	frame := data[chunkStart:]
	if len(frame) < 10 || frame[3] != 0x9d || frame[4] != 0x01 || frame[5] != 0x2a {
		return 0, 0, ErrDamagedImage
	}
	width := int(binary.LittleEndian.Uint16(frame[6:8]) & 0x3fff)
	height := int(binary.LittleEndian.Uint16(frame[8:10]) & 0x3fff)
	return width, height, nil
}

// losslessWebPSize reads a VP8L header: the signature byte 0x2f, then width minus one
// and height minus one as two 14-bit fields of a little-endian 32-bit value.
func losslessWebPSize(data []byte) (int, int, error) {
	header := data[chunkStart:]
	if len(header) < 5 || header[0] != 0x2f {
		return 0, 0, ErrDamagedImage
	}
	bits := binary.LittleEndian.Uint32(header[1:5])
	width := int(bits&0x3fff) + 1
	height := int((bits>>14)&0x3fff) + 1
	return width, height, nil
}

// extendedWebPSize reads a VP8X header: 4 bytes of flags, then canvas width minus one and
// height minus one as 24-bit little-endian values.
func extendedWebPSize(data []byte) (int, int, error) {
	header := data[chunkStart:]
	if len(header) < 10 {
		return 0, 0, ErrDamagedImage
	}
	width := int(uint24(header[4:7])) + 1
	height := int(uint24(header[7:10])) + 1
	return width, height, nil
}

// uint24 reads a 24-bit little-endian value.
func uint24(data []byte) uint32 {
	return uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16
}
