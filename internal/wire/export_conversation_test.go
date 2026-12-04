package wire

import (
	"strings"
	"testing"
)

func TestExportConversationDecodeAndEncode(t *testing.T) {
	workspace := strings.Repeat("a", 64)
	conversation := strings.Repeat("b", 24)
	base := `{"workspace":"` + workspace + `","action":"export_conversation","conversation":"` + conversation + `"`
	request, err := DecodeRequest([]byte(base + `}`))
	if err != nil {
		t.Fatalf("decode without token: %v", err)
	}
	minimal := request.(*ExportConversation)
	if minimal.Token != nil || minimal.IncludeTranscript || minimal.All {
		t.Fatalf("unexpected defaults: %+v", minimal)
	}
	if encoded := Encode(minimal).Compact(); strings.Contains(encoded, `"token"`) || strings.Contains(encoded, `"all"`) {
		t.Errorf("a request without a token or all must omit them, got %s", encoded)
	}
	request, err = DecodeRequest([]byte(base + `,"token":"tok","include_transcript":true}`))
	if err != nil {
		t.Fatalf("decode with token: %v", err)
	}
	full := request.(*ExportConversation)
	if full.Token == nil || *full.Token != "tok" || !full.IncludeTranscript {
		t.Fatalf("unexpected request: %+v", full)
	}
	for _, bad := range []string{
		`{"workspace":"` + workspace + `","action":"export_conversation"}`,
		base + `,"token":""}`,
		base + `,"after":1}`,
		strings.Replace(base, conversation, "../etc", 1) + `}`,
	} {
		if _, err := DecodeRequest([]byte(bad)); err == nil {
			t.Errorf("expected an error for %s", bad)
		}
	}
}
