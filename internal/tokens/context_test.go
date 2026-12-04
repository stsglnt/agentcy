package tokens

import (
	"strings"
	"testing"
)

func TestContextPercentBounds(t *testing.T) {
	cases := []struct {
		name                     string
		tokens, window, fallback int64
		want                     int64
		known                    bool
	}{
		{"reported window", 100_000, 400_000, 200_000, 25, true},
		{"fallback window", 100_000, 0, 200_000, 50, true},
		{"rounds down", 149_999, 0, 200_000, 74, true},
		{"fill equal to the fallback", 200_000, 0, 200_000, 100, true},
		{"fill above the fallback is unknown", 400_000, 0, 200_000, 0, false},
		{"fill above a reported window caps at 100", 500_000, 400_000, 200_000, 100, true},
		{"reported window below 1000 falls back", 100_000, 999, 200_000, 50, true},
		{"small window and large fill is unknown", 300_000, 5, 200_000, 0, false},
		{"empty", 0, 0, 200_000, 0, true},
		{"no window at all", 5, 0, 0, 0, false},
	}
	for _, test := range cases {
		got, known := ContextPercent(test.tokens, test.window, test.fallback)
		if got != test.want || known != test.known {
			t.Errorf("%s: ContextPercent = %d, %v; want %d, %v", test.name, got, known, test.want, test.known)
		}
	}
}

// A member's usage carries context_percent only once it reported a context fill, with
// the reported window or else the tokens.json window.
func TestMemberUsageCarriesContextPercent(t *testing.T) {
	slot := reported("m", SourceReported, 10, 5)
	if usage := BuildMemberUsage(slot, nil, nil); usage.ContextPercent != nil || strings.Contains(usage.Value().Compact(), "context_percent") {
		t.Fatalf("usage without a context report has a context percent: %s", usage.Value().Compact())
	}
	fill := int64(150_000)
	slot.ContextTokens = &fill
	if got := BuildMemberUsage(slot, nil, nil).Value().Compact(); !strings.HasSuffix(got, `"context_percent":75}`) {
		t.Errorf("default window: %s", got)
	}
	if got := BuildMemberUsage(slot, mustParse(t, `{"context_window": 1000000}`), nil).Value().Compact(); !strings.HasSuffix(got, `"context_percent":15}`) {
		t.Errorf("tokens.json window: %s", got)
	}
	slot.ContextWindow = 300_000
	if got := BuildMemberUsage(slot, mustParse(t, `{"context_window": 1000000}`), nil).Value().Compact(); !strings.HasSuffix(got, `"context_percent":50}`) {
		t.Errorf("reported window: %s", got)
	}
	// A fill above the assumed window with no reported window leaves the percent out.
	slot.ContextWindow = 0
	fill = 400_000
	if usage := BuildMemberUsage(slot, nil, nil); usage.ContextPercent != nil || strings.Contains(usage.Value().Compact(), "context_percent") {
		t.Errorf("fill above the default window: %s", usage.Value().Compact())
	}
}
