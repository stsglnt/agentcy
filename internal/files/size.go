package files

import "fmt"

// SizeText returns a byte count as people read it: bytes below 1 KB, whole kilobytes
// below 1 MB, and megabytes with one decimal above. A kilobyte is 1024 bytes.
func SizeText(size int64) string {
	const kilobyte, megabyte = 1024, 1024 * 1024
	switch {
	case size < kilobyte:
		return fmt.Sprintf("%d B", size)
	case size < megabyte:
		return fmt.Sprintf("%d KB", (size+kilobyte/2)/kilobyte)
	default:
		return fmt.Sprintf("%.1f MB", float64(size)/megabyte)
	}
}
