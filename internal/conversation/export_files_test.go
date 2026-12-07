package conversation

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witseko/agentcy/internal/export"
)

func TestExportTranscriptListsFileMetadataWithoutBytesOrPath(t *testing.T) {
	room := newFileRoom(t, false)
	fileID, messageID, path := room.shareAndPost()

	exported := exportFiles(t, room.handler, t.TempDir(), room.conversation, room.now)

	transcript := exported[export.TranscriptPath]
	want := fmt.Sprintf("* File: #%d evidence.txt (text/plain, 9 B)\n", fileID)
	section := transcript[strings.Index(transcript, fmt.Sprintf("## m%d\n", messageID)):]
	if !strings.Contains(section, want) {
		t.Errorf("transcript lacks %q:\n%s", want, transcript)
	}
	for exportedPath, content := range exported {
		for _, secret := range []string{"evidence\n", path, filepath.Base(path)} {
			if strings.Contains(content, secret) {
				t.Errorf("%s holds %q", exportedPath, secret)
			}
		}
	}
}
