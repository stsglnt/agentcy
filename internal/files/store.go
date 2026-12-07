package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/witseko/agentcy/internal/paths"
	"github.com/witseko/agentcy/internal/wire"
)

// Directory is the subdirectory of the data directory that holds the shared files, and
// incomingDirectory the subdirectory of Directory that holds uploads in progress.
const (
	Directory         = "files"
	incomingDirectory = "incoming"
	partSuffix        = ".part"
)

// MaxUploadsInProgress caps the uploads in progress across every conversation.
const MaxUploadsInProgress = 16

// UploadIdleTimeout is how long an upload can go without a chunk before cleanup removes it.
const UploadIdleTimeout = 10 * time.Minute

// The patterns of the names in the files directory. Every name is checked against one of
// them before it is joined to a path, so no client text reaches a path.
var (
	stagingKeyPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	blobNamePattern   = regexp.MustCompile(`^[a-f0-9]{32}\.(png|jpg|gif|webp|txt)$`)
)

// The errors of the store. The texts are shown to the worker that shares the file.
var (
	ErrInvalidName       = errors.New("Invalid shared file name")
	ErrUploadOffset      = errors.New("Upload chunk does not continue the upload; start the upload again")
	ErrUploadTooLarge    = errors.New("File is larger than 2 MiB")
	ErrTooManyUploads    = errors.New("Too many uploads in progress; retry in a minute")
	ErrFilesDirectory    = errors.New("Shared files storage is full; retry after older files expire")
	ErrUploadNotFound    = errors.New("Upload not found; start the upload again")
	ErrSharedFileMissing = errors.New("Shared file no longer exists")
)

// Store keeps the shared files in Directory of the data directory: one read-only blob per
// file under a random name, and one private part file per upload in progress. It is safe
// for concurrent use; only the core opens it.
type Store struct {
	directory string
	// mutex serializes every change of the directory, so the caps on uploads and on the
	// directory size count a stable set of files.
	mutex sync.Mutex
}

// SweepCounts are the numbers of files that one Sweep deleted.
type SweepCounts struct {
	Blobs   int
	Uploads int
}

// Open returns the store of a data directory, creating Directory and its incoming
// subdirectory with mode 0700 when they are missing. Both must be private directories,
// as the data directory is.
func Open(dataDir string) (*Store, error) {
	directory := filepath.Join(dataDir, Directory)
	if err := paths.PrivateDirectory(directory); err != nil {
		return nil, err
	}
	if err := paths.PrivateDirectory(filepath.Join(directory, incomingDirectory)); err != nil {
		return nil, err
	}
	return &Store{directory: directory}, nil
}

// Append writes chunk at offset of the upload named by stagingKey, a digest of 64
// lowercase hex characters that the core derives. Offset 0 starts the upload and fails
// when a part file of that key already exists. Any other offset must equal the bytes
// written so far. A chunk that would exceed a byte cap ends the upload.
func (store *Store) Append(stagingKey string, offset int64, chunk []byte, now time.Time) error {
	if !stagingKeyPattern.MatchString(stagingKey) {
		return ErrInvalidName
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	path := store.partPath(stagingKey)
	handle, err := store.openPart(path, offset, now)
	if err != nil {
		return err
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != offset {
		return ErrUploadOffset
	}
	if offset+int64(len(chunk)) > wire.MaxImageBytes {
		return errors.Join(ErrUploadTooLarge, os.Remove(path))
	}
	total, err := store.directoryBytes()
	if err != nil {
		return errors.Join(err, removeIfPresent(path))
	}
	if total+int64(len(chunk)) > wire.MaxFilesDirectoryBytes {
		return errors.Join(ErrFilesDirectory, removeIfPresent(path))
	}
	_, err = handle.Write(chunk)
	return err
}

// openPart opens the part file of an upload for appending without following a symbolic
// link. Offset 0 creates it, after checking the cap on uploads in progress.
func (store *Store) openPart(path string, offset int64, now time.Time) (*os.File, error) {
	flags := os.O_WRONLY | os.O_APPEND | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if offset == 0 {
		if err := store.checkUploadSlot(now); err != nil {
			return nil, err
		}
		flags |= os.O_CREATE | os.O_EXCL
	}
	handle, err := os.OpenFile(path, flags, 0o600)
	switch {
	case err == nil:
		return handle, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrUploadNotFound
	case errors.Is(err, fs.ErrExist), errors.Is(err, syscall.ELOOP):
		return nil, ErrUploadOffset
	}
	return nil, err
}

// checkUploadSlot reclaims idle uploads when all slots are occupied.
func (store *Store) checkUploadSlot(now time.Time) error {
	uploads, err := store.countParts()
	if err != nil || uploads < MaxUploadsInProgress {
		return err
	}
	deleted, err := store.sweepUploads(now)
	if err != nil {
		return err
	}
	if uploads-deleted >= MaxUploadsInProgress {
		return ErrTooManyUploads
	}
	return nil
}

// Adopt ends the upload named by stagingKey: it reads the part file back, sniffs it,
// makes it read-only and moves it into Directory under a new random name. It returns
// that blob name and the file's metadata. A file that fails the sniff, or that would take
// the directory past wire.MaxFilesDirectoryBytes, is deleted and its error returned.
func (store *Store) Adopt(stagingKey string) (string, Metadata, error) {
	if !stagingKeyPattern.MatchString(stagingKey) {
		return "", Metadata{}, ErrInvalidName
	}
	store.mutex.Lock()
	defer store.mutex.Unlock()
	path := store.partPath(stagingKey)
	metadata, err := readPart(path)
	if err != nil {
		if errors.Is(err, ErrUploadNotFound) {
			return "", Metadata{}, err
		}
		return "", Metadata{}, errors.Join(err, removeIfPresent(path))
	}
	total, err := store.directoryBytes()
	if err != nil {
		return "", Metadata{}, err
	}
	if total > wire.MaxFilesDirectoryBytes {
		return "", Metadata{}, errors.Join(ErrFilesDirectory, os.Remove(path))
	}
	name, err := randomBlobName(metadata.Extension)
	if err != nil {
		return "", Metadata{}, err
	}
	if err := os.Rename(path, filepath.Join(store.directory, name)); err != nil {
		return "", Metadata{}, err
	}
	return name, metadata, nil
}

// readPart opens a part file without following a symbolic link, checks that it is a
// regular file within the largest cap, reads it through a bounded reader, sniffs it and
// makes it read-only.
func readPart(path string) (Metadata, error) {
	handle, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return Metadata{}, ErrUploadNotFound
	}
	if err != nil {
		return Metadata{}, err
	}
	defer handle.Close()
	info, err := handle.Stat()
	if err != nil {
		return Metadata{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > wire.MaxImageBytes {
		return Metadata{}, ErrUploadTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(handle, wire.MaxImageBytes+1))
	if err != nil {
		return Metadata{}, err
	}
	if len(data) > wire.MaxImageBytes {
		return Metadata{}, ErrUploadTooLarge
	}
	metadata, err := Sniff(data)
	if err != nil {
		return Metadata{}, err
	}
	if err := handle.Chmod(0o400); err != nil {
		return Metadata{}, err
	}
	return metadata, nil
}

// OpenBlob opens a stored file for reading without following a symbolic link and checks
// that it is a regular file. The caller closes it.
func (store *Store) OpenBlob(blobName string) (*os.File, error) {
	path, err := store.Path(blobName)
	if err != nil {
		return nil, err
	}
	handle, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) {
		return nil, ErrSharedFileMissing
	}
	if err != nil {
		return nil, err
	}
	info, err := handle.Stat()
	if err != nil || !info.Mode().IsRegular() {
		handle.Close()
		return nil, ErrSharedFileMissing
	}
	return handle, nil
}

// Path returns the absolute path of a stored file, after checking its name. It does not
// check that the file exists.
func (store *Store) Path(blobName string) (string, error) {
	if !blobNamePattern.MatchString(blobName) {
		return "", ErrInvalidName
	}
	return filepath.Join(store.directory, blobName), nil
}

// IsBlobName reports whether name has the form of a stored file name. A client that gets
// the path of a stored file checks its base name with it before opening the file.
func IsBlobName(name string) bool {
	return blobNamePattern.MatchString(name)
}

// Remove deletes stored files. A file that no longer exists is skipped. It tries every
// name and returns the errors together.
func (store *Store) Remove(blobNames []string) error {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	var problems []error
	for _, blobName := range blobNames {
		path, err := store.Path(blobName)
		if err == nil {
			err = removeIfPresent(path)
		}
		problems = append(problems, err)
	}
	return errors.Join(problems...)
}

// Sweep deletes the stored files last modified at least wire.MaxFileAge before now, and
// the uploads in progress whose last chunk is at least UploadIdleTimeout before now. It
// only touches names that match the store's patterns.
func (store *Store) Sweep(now time.Time) (SweepCounts, error) {
	store.mutex.Lock()
	defer store.mutex.Unlock()
	blobs, blobErr := sweepDirectory(store.directory, blobNamePattern.MatchString, now.Add(-wire.MaxFileAge))
	uploads, uploadErr := store.sweepUploads(now)
	return SweepCounts{Blobs: blobs, Uploads: uploads}, errors.Join(blobErr, uploadErr)
}

// sweepUploads removes staging parts that have exceeded the idle timeout.
func (store *Store) sweepUploads(now time.Time) (int, error) {
	return sweepDirectory(filepath.Join(store.directory, incomingDirectory), isPartName, now.Add(-UploadIdleTimeout))
}

// sweepDirectory deletes the regular files of directory whose names match and whose
// modification time is not after cutoff. It returns how many it deleted.
func sweepDirectory(directory string, matches func(name string) bool, cutoff time.Time) (int, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, err
	}
	deleted := 0
	var problems []error
	for _, entry := range entries {
		if !matches(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		if err := removeIfPresent(filepath.Join(directory, entry.Name())); err != nil {
			problems = append(problems, err)
			continue
		}
		deleted++
	}
	return deleted, errors.Join(problems...)
}

// countParts returns the number of uploads in progress.
func (store *Store) countParts() (int, error) {
	entries, err := os.ReadDir(filepath.Join(store.directory, incomingDirectory))
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		if isPartName(entry.Name()) {
			count++
		}
	}
	return count, nil
}

// directoryBytes returns the size of every stored file and every upload in progress
// together. Moving an upload into the store keeps the sum, so it is the size after the
// move.
func (store *Store) directoryBytes() (int64, error) {
	blobs, err := regularFileBytes(store.directory, blobNamePattern.MatchString)
	if err != nil {
		return 0, err
	}
	uploads, err := regularFileBytes(filepath.Join(store.directory, incomingDirectory), isPartName)
	if err != nil {
		return 0, err
	}
	return blobs + uploads, nil
}

// regularFileBytes returns the size of the regular files of directory whose names match.
func regularFileBytes(directory string, matches func(name string) bool) (int64, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		if !matches(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// partPath returns the part file of a checked staging key.
func (store *Store) partPath(stagingKey string) string {
	return filepath.Join(store.directory, incomingDirectory, stagingKey+partSuffix)
}

// isPartName reports the name of an upload in progress.
func isPartName(name string) bool {
	key, found := strings.CutSuffix(name, partSuffix)
	return found && stagingKeyPattern.MatchString(key)
}

// randomBlobName returns a new name of 32 random lowercase hex characters and extension.
func randomBlobName(extension string) (string, error) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return "", fmt.Errorf("random file name: %w", err)
	}
	return hex.EncodeToString(random) + "." + extension, nil
}

// removeIfPresent deletes a file and treats a file that no longer exists as deleted.
func removeIfPresent(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
