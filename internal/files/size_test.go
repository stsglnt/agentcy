package files

import "testing"

func TestSizeTextUsesReadableUnits(t *testing.T) {
	cases := map[int64]string{
		0:               "0 B",
		1023:            "1023 B",
		1024:            "1 KB",
		240 * 1024:      "240 KB",
		1024 * 1024:     "1.0 MB",
		2 * 1024 * 1024: "2.0 MB",
		1536 * 1024:     "1.5 MB",
	}
	for size, want := range cases {
		if got := SizeText(size); got != want {
			t.Errorf("SizeText(%d) = %q, want %q", size, got, want)
		}
	}
}

func TestIsBlobNameAcceptsOnlyStoredNames(t *testing.T) {
	accepted := []string{"0123456789abcdef0123456789abcdef.png", "0123456789abcdef0123456789abcdef.txt"}
	refused := []string{
		"", "0123456789abcdef0123456789abcdef", "0123456789ABCDEF0123456789abcdef.png",
		"0123456789abcdef0123456789abcdef.svg", "../0123456789abcdef0123456789abcdef.png",
		"0123456789abcdef0123456789abcdef.png.part", "screenshot.png",
	}
	for _, name := range accepted {
		if !IsBlobName(name) {
			t.Errorf("IsBlobName(%q) = false", name)
		}
	}
	for _, name := range refused {
		if IsBlobName(name) {
			t.Errorf("IsBlobName(%q) = true", name)
		}
	}
}
