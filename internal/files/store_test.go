package files

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witseko/agentcy/internal/wire"
)

// stagingKey returns a valid staging key that differs for each number.
func stagingKey(number int) string {
	return fmt.Sprintf("%064x", number)
}

// newStore opens a store in a new private data directory.
func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dataDir := t.TempDir()
	if err := os.Chmod(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return store, filepath.Join(dataDir, Directory)
}

// incomingPath returns the part file of a staging key in a files directory.
func incomingPath(directory, key string) string {
	return filepath.Join(directory, incomingDirectory, key+partSuffix)
}

// upload appends data in chunks of wire.MaxUploadChunkBytes.
func upload(t *testing.T, store *Store, key string, data []byte) {
	t.Helper()
	for offset := 0; offset < len(data); offset += wire.MaxUploadChunkBytes {
		end := min(offset+wire.MaxUploadChunkBytes, len(data))
		if err := store.Append(key, int64(offset), data[offset:end], time.Now()); err != nil {
			t.Fatalf("append at %d: %v", offset, err)
		}
	}
}

// assertMissing fails when path exists.
func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s still exists (%v)", filepath.Base(path), err)
	}
}

func TestOpenCreatesPrivateDirectories(t *testing.T) {
	_, directory := newStore(t)
	for _, path := range []string{directory, filepath.Join(directory, incomingDirectory)} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: mode %v, want a directory with mode 700", filepath.Base(path), info.Mode())
		}
	}
}

func TestUploadIsAdoptedUnderARandomReadOnlyName(t *testing.T) {
	store, directory := newStore(t)
	data := encodedPNG(t, 300, 200)
	data = withChunkBeforeEnd(data, 3*wire.MaxUploadChunkBytes)
	upload(t, store, stagingKey(1), data)
	name, metadata, err := store.Adopt(stagingKey(1))
	if err != nil {
		t.Fatal(err)
	}
	if !blobNamePattern.MatchString(name) || !strings.HasSuffix(name, ".png") {
		t.Errorf("blob name %q", name)
	}
	want := Metadata{MediaType: MediaPNG, Extension: "png", Size: int64(len(data)), Width: 300, Height: 200}
	if metadata != want {
		t.Errorf("metadata %+v, want %+v", metadata, want)
	}
	assertMissing(t, incomingPath(directory, stagingKey(1)))
	info, err := os.Lstat(filepath.Join(directory, name))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Errorf("blob mode %v, want 400", info.Mode().Perm())
	}
	handle, err := store.OpenBlob(name)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	stored, err := io.ReadAll(handle)
	if err != nil || !bytes.Equal(stored, data) {
		t.Errorf("stored bytes differ (%v)", err)
	}
}

func TestAppendRefusesAChunkThatDoesNotContinueTheUpload(t *testing.T) {
	store, _ := newStore(t)
	if err := store.Append(stagingKey(1), 0, []byte("abc"), time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int64{0, 2, 5} {
		if err := store.Append(stagingKey(1), offset, []byte("d"), time.Now()); !errors.Is(err, ErrUploadOffset) {
			t.Errorf("offset %d: %v, want ErrUploadOffset", offset, err)
		}
	}
	if err := store.Append(stagingKey(1), 3, []byte("def"), time.Now()); err != nil {
		t.Errorf("offset 3: %v", err)
	}
	if err := store.Append(stagingKey(2), 3, []byte("x"), time.Now()); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("chunk of an upload that never started: %v, want ErrUploadNotFound", err)
	}
}

func TestAppendDeletesAnUploadOverTheCap(t *testing.T) {
	store, directory := newStore(t)
	upload(t, store, stagingKey(1), make([]byte, wire.MaxImageBytes))
	err := store.Append(stagingKey(1), wire.MaxImageBytes, []byte("x"), time.Now())
	if !errors.Is(err, ErrUploadTooLarge) {
		t.Fatalf("%v, want ErrUploadTooLarge", err)
	}
	assertMissing(t, incomingPath(directory, stagingKey(1)))
}

func TestAppendAndAdoptDoNotFollowASymbolicLink(t *testing.T) {
	store, directory := newStore(t)
	target := filepath.Join(t.TempDir(), "target.txt")
	if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := incomingPath(directory, stagingKey(1))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int64{0, int64(len("secret"))} {
		if err := store.Append(stagingKey(1), offset, []byte("more"), time.Now()); err == nil {
			t.Errorf("append at %d through a symbolic link was accepted", offset)
		}
	}
	if _, _, err := store.Adopt(stagingKey(1)); err == nil {
		t.Error("adopting a symbolic link was accepted")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "secret" {
		t.Errorf("target changed to %q (%v)", data, err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("target mode changed to %v (%v)", info.Mode().Perm(), err)
	}
}

func TestNamesAreCheckedBeforeAnyPathJoin(t *testing.T) {
	store, _ := newStore(t)
	for _, key := range []string{"", "../" + stagingKey(1)[3:], strings.Repeat("A", 64), stagingKey(1) + "0"} {
		if err := store.Append(key, 0, []byte("x"), time.Now()); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Append(%q): %v, want ErrInvalidName", key, err)
		}
		if _, _, err := store.Adopt(key); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Adopt(%q): %v, want ErrInvalidName", key, err)
		}
	}
	for _, name := range []string{"../../etc/passwd", "0123456789abcdef0123456789abcdef.exe", "0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef.png/x"} {
		if _, err := store.Path(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Path(%q): %v, want ErrInvalidName", name, err)
		}
		if _, err := store.OpenBlob(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("OpenBlob(%q): %v, want ErrInvalidName", name, err)
		}
		if err := store.Remove([]string{name}); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Remove(%q): %v, want ErrInvalidName", name, err)
		}
	}
}

func TestUploadsInProgressAreCapped(t *testing.T) {
	store, _ := newStore(t)
	for number := range MaxUploadsInProgress {
		if err := store.Append(stagingKey(number), 0, []byte("x"), time.Now()); err != nil {
			t.Fatalf("upload %d: %v", number, err)
		}
	}
	if err := store.Append(stagingKey(MaxUploadsInProgress), 0, []byte("x"), time.Now()); !errors.Is(err, ErrTooManyUploads) {
		t.Fatalf("%v, want ErrTooManyUploads", err)
	}
	if err := store.Append(stagingKey(0), 1, []byte("y"), time.Now()); err != nil {
		t.Errorf("an upload in progress cannot continue: %v", err)
	}
	if _, _, err := store.Adopt(stagingKey(0)); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(stagingKey(MaxUploadsInProgress), 0, []byte("x"), time.Now()); err != nil {
		t.Errorf("after one upload ended: %v", err)
	}
}

func TestAdoptRefusesAFileThatFillsTheDirectory(t *testing.T) {
	store, directory := newStore(t)
	upload(t, store, stagingKey(1), []byte("one byte too many"))
	// A sparse file of the full directory size uses no disk space.
	filler, err := os.Create(filepath.Join(directory, "0123456789abcdef0123456789abcdef.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := filler.Truncate(wire.MaxFilesDirectoryBytes); err != nil {
		t.Fatal(err)
	}
	filler.Close()
	if _, _, err := store.Adopt(stagingKey(1)); !errors.Is(err, ErrFilesDirectory) {
		t.Fatalf("%v, want ErrFilesDirectory", err)
	}
	assertMissing(t, incomingPath(directory, stagingKey(1)))
}

func TestAppendEnforcesDirectoryQuotaIncludingPendingUploads(t *testing.T) {
	store, directory := newStore(t)
	filler := filepath.Join(directory, "0123456789abcdef0123456789abcdef.txt")
	if err := os.WriteFile(filler, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filler, wire.MaxFilesDirectoryBytes-3); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	started, refused := stagingKey(1), stagingKey(2)
	if err := store.Append(started, 0, []byte("abc"), now); err != nil {
		t.Fatalf("append up to the cap: %v", err)
	}
	if err := store.Append(refused, 0, []byte("d"), now); !errors.Is(err, ErrFilesDirectory) {
		t.Errorf("start over the cap: %v, want ErrFilesDirectory", err)
	}
	assertMissing(t, incomingPath(directory, refused))
	if err := store.Append(started, 3, []byte("d"), now); !errors.Is(err, ErrFilesDirectory) {
		t.Errorf("continue over the cap: %v, want ErrFilesDirectory", err)
	}
	assertMissing(t, incomingPath(directory, started))
	if err := store.Append(refused, 0, []byte("abc"), now); err != nil {
		t.Errorf("reuse space after a refused upload: %v", err)
	}
}

func TestStartingUploadReclaimsAnIdleSlot(t *testing.T) {
	store, directory := newStore(t)
	now := time.Now().Truncate(time.Second)
	for number := range MaxUploadsInProgress {
		if err := store.Append(stagingKey(number), 0, []byte("x"), now); err != nil {
			t.Fatal(err)
		}
	}
	oldest := incomingPath(directory, stagingKey(0))
	cutoff := now.Add(-UploadIdleTimeout)
	if err := os.Chtimes(oldest, cutoff, cutoff); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(stagingKey(MaxUploadsInProgress), 0, []byte("new"), now); err != nil {
		t.Fatalf("starting with an idle slot: %v", err)
	}
	assertMissing(t, oldest)
	if err := store.Append(stagingKey(1), 1, []byte("y"), now); err != nil {
		t.Errorf("continuing a live upload: %v", err)
	}
}

func TestAdoptDeletesAFileThatFailsTheSniff(t *testing.T) {
	store, directory := newStore(t)
	upload(t, store, stagingKey(1), []byte("binary\x00data"))
	if _, _, err := store.Adopt(stagingKey(1)); !errors.Is(err, ErrUnsupportedFile) {
		t.Fatalf("%v, want ErrUnsupportedFile", err)
	}
	assertMissing(t, incomingPath(directory, stagingKey(1)))
	if _, _, err := store.Adopt(stagingKey(1)); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("second adopt: %v, want ErrUploadNotFound", err)
	}
}

func TestRemoveDeletesFilesAndSkipsMissingOnes(t *testing.T) {
	store, directory := newStore(t)
	upload(t, store, stagingKey(1), []byte("hello"))
	name, _, err := store.Adopt(stagingKey(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Remove([]string{name, "ffffffffffffffffffffffffffffffff.txt"}); err != nil {
		t.Fatal(err)
	}
	assertMissing(t, filepath.Join(directory, name))
	if _, err := store.OpenBlob(name); !errors.Is(err, ErrSharedFileMissing) {
		t.Errorf("OpenBlob after Remove: %v, want ErrSharedFileMissing", err)
	}
}

func TestSweepDeletesOldFilesAndStaleUploads(t *testing.T) {
	store, directory := newStore(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	files := map[string]time.Time{
		"00000000000000000000000000000001.png":            now.Add(-wire.MaxFileAge),
		"00000000000000000000000000000002.txt":            now.Add(-wire.MaxFileAge + time.Second),
		"not-a-blob.txt":                                  now.Add(-48 * time.Hour),
		incomingDirectory + "/" + stagingKey(1) + ".part": now.Add(-UploadIdleTimeout),
		incomingDirectory + "/" + stagingKey(2) + ".part": now.Add(-UploadIdleTimeout + time.Second),
		incomingDirectory + "/other.part":                 now.Add(-48 * time.Hour),
	}
	for name, modified := range files {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := store.Sweep(now)
	if err != nil {
		t.Fatal(err)
	}
	if counts != (SweepCounts{Blobs: 1, Uploads: 1}) {
		t.Errorf("counts %+v, want one blob and one upload", counts)
	}
	assertMissing(t, filepath.Join(directory, "00000000000000000000000000000001.png"))
	assertMissing(t, incomingPath(directory, stagingKey(1)))
	for _, kept := range []string{"00000000000000000000000000000002.txt", "not-a-blob.txt", incomingDirectory + "/" + stagingKey(2) + ".part", incomingDirectory + "/other.part"} {
		if _, err := os.Lstat(filepath.Join(directory, kept)); err != nil {
			t.Errorf("%s was deleted: %v", kept, err)
		}
	}
}
