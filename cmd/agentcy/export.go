package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/witseko/agentcy/internal/wire"
)

// exportUsage is the usage line of `agentcy export`.
const exportUsage = "usage: agentcy export CONVERSATION_ID --out DIR"

// Limits on the file list that the core returns. The core is trusted to follow them, but
// the command checks them before it writes anything.
const (
	maxExportFiles      = 10000
	maxExportPathLength = 240
	maxExportPathDepth  = 8
	// exportIndexName is the file whose frontmatter names the exported conversation.
	exportIndexName = "index.md"
	// exportConversationKey is the frontmatter key that binds a folder to one conversation.
	exportConversationKey = "x-agentcy-conversation"
	// maxIndexReadBytes caps how much of an existing index.md the command reads.
	maxIndexReadBytes = 1 << 20
)

// exportOptions holds the parsed arguments of `agentcy export`.
type exportOptions struct {
	directory    string
	conversation string
	out          string
}

// exportRequest is the operator_export request.
type exportRequest struct {
	Directory    string `json:"directory"`
	Conversation string `json:"conversation"`
}

// exportFile is one file of the operator_export result.
type exportFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// exportResult is the operator_export result: the whole bundle.
type exportResult struct {
	Conversation string       `json:"conversation"`
	Files        []exportFile `json:"files"`
}

// runExport writes the Open Knowledge Format bundle of one conversation to a folder.
func runExport(arguments []string) int {
	options, err := parseExportArguments(arguments)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Println(exportUsage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\nagentcy export: error: %s\n", exportUsage, err)
		return exitUsage
	}
	connection, err := connectCore(context.Background())
	if err != nil {
		return fail(fmt.Errorf("Cannot start the bridge core: %v", err))
	}
	connection.Close()
	dataDir, err := coreDataDir()
	if err != nil {
		return fail(err)
	}
	return exportConversation(context.Background(), wire.NewOperatorClient(dataDir), options, os.Stdout, os.Stderr)
}

// parseExportArguments parses the conversation ID and --out. It returns flag.ErrHelp for
// --help.
func parseExportArguments(arguments []string) (exportOptions, error) {
	if passesWorkspaceFlag(arguments) {
		return exportOptions{}, errors.New(workspaceFlagRemoved)
	}
	flags := flag.NewFlagSet("agentcy export", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	out := flags.String("out", "", "folder to write the export to")
	// The flag package stops at the first positional argument, so accept the ID before or
	// after the flags.
	var positional []string
	for {
		if err := flags.Parse(arguments); err != nil {
			return exportOptions{}, err
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		arguments = flags.Args()[1:]
	}
	if len(positional) != 1 {
		return exportOptions{}, errors.New("give exactly one conversation ID")
	}
	conversation := strings.TrimSpace(positional[0])
	if !conversationIDPattern.MatchString(conversation) {
		return exportOptions{}, fmt.Errorf("%q is not a conversation ID (24 lowercase hex characters)", conversation)
	}
	if strings.TrimSpace(*out) == "" {
		return exportOptions{}, errors.New("--out DIR is required")
	}
	absolute, err := filepath.Abs(*out)
	if err != nil {
		return exportOptions{}, err
	}
	directory, err := currentDirectory()
	if err != nil {
		return exportOptions{}, err
	}
	return exportOptions{directory: directory, conversation: conversation, out: absolute}, nil
}

// exportConversation asks the core for the bundle, checks it, and writes it. It writes
// nothing when a path is unsafe or the folder belongs to something else. It returns 1 on
// any failure.
func exportConversation(ctx context.Context, client operatorCaller, options exportOptions, stdout, stderr io.Writer) int {
	request := exportRequest{Directory: options.directory, Conversation: options.conversation}
	var result exportResult
	if err := client.Call(ctx, "operator_export", request, &result); err != nil {
		fmt.Fprintf(stderr, "Cannot export conversation %s: %v\n", options.conversation, err)
		return 1
	}
	if err := validateExportFiles(options.conversation, result); err != nil {
		fmt.Fprintf(stderr, "Refusing the export: %v\n", err)
		return 1
	}
	previous, err := prepareExportFolder(options.out, options.conversation)
	if err != nil {
		fmt.Fprintf(stderr, "Cannot use %s: %v\n", options.out, err)
		return 1
	}
	for _, file := range result.Files {
		if err := writeExportFile(options.out, file); err != nil {
			fmt.Fprintf(stderr, "Cannot write %s: %v\n", file.Path, err)
			return 1
		}
	}
	if previous {
		fmt.Fprintln(stdout, "The folder held an earlier export of this conversation. Files that this export no longer lists stay in place.")
	}
	fmt.Fprintf(stdout, "Exported conversation %s to %s (%d files)\n", options.conversation, options.out, len(result.Files))
	return 0
}

// validateExportFiles checks the whole file list before anything is written.
func validateExportFiles(conversation string, result exportResult) error {
	if result.Conversation != conversation {
		return fmt.Errorf("the core answered for conversation %q", result.Conversation)
	}
	if len(result.Files) == 0 || len(result.Files) > maxExportFiles {
		return fmt.Errorf("the core returned %d files", len(result.Files))
	}
	seen := map[string]bool{}
	for _, file := range result.Files {
		if err := validateExportPath(file.Path); err != nil {
			return fmt.Errorf("bad file path %q: %w", file.Path, err)
		}
		if seen[file.Path] {
			return fmt.Errorf("file path %q appears twice", file.Path)
		}
		seen[file.Path] = true
	}
	for path := range seen {
		for parent := filepath.ToSlash(filepath.Dir(path)); parent != "."; parent = filepath.ToSlash(filepath.Dir(parent)) {
			if seen[parent] {
				return fmt.Errorf("file path %q lies inside the file %q", path, parent)
			}
		}
	}
	if !seen[exportIndexName] {
		return fmt.Errorf("the core returned no %s", exportIndexName)
	}
	return nil
}

// validateExportPath accepts only a short relative forward-slash path that stays inside
// the export folder.
func validateExportPath(path string) error {
	if path == "" {
		return errors.New("empty path")
	}
	if len(path) > maxExportPathLength {
		return errors.New("path too long")
	}
	if strings.ContainsAny(path, "\\\x00") {
		return errors.New("path holds a backslash or NUL")
	}
	if strings.HasPrefix(path, "/") || filepath.IsAbs(path) {
		return errors.New("absolute path")
	}
	segments := strings.Split(path, "/")
	if len(segments) > maxExportPathDepth {
		return errors.New("path too deep")
	}
	for _, segment := range segments {
		// OKF ignores dot files, and a dot segment could reach .git or a temporary file.
		if segment == "" || strings.HasPrefix(segment, ".") {
			return errors.New("path holds an empty segment or one that starts with a dot")
		}
	}
	if filepath.Clean(filepath.FromSlash(path)) != filepath.FromSlash(path) {
		return errors.New("path is not clean")
	}
	return nil
}

// prepareExportFolder creates the folder when missing and accepts an existing one only
// when it is empty or holds an earlier export of the same conversation. It reports whether
// an earlier export was there.
func prepareExportFolder(folder, conversation string) (bool, error) {
	info, err := os.Lstat(folder)
	if errors.Is(err, os.ErrNotExist) {
		return false, os.MkdirAll(folder, 0o755)
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("the folder is a symbolic link")
	}
	if !info.IsDir() {
		return false, errors.New("not a folder")
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		return false, nil
	}
	found, err := indexConversation(filepath.Join(folder, exportIndexName))
	if err != nil || found != conversation {
		return false, fmt.Errorf("the folder is not empty and holds no earlier export of conversation %s", conversation)
	}
	return true, nil
}

// indexConversation returns the x-agentcy-conversation value of an index.md frontmatter
// block. It refuses a symbolic link or a file that is not regular.
func indexConversation(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("index.md is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, maxIndexReadBytes))
	if !scanner.Scan() || strings.TrimSpace(scanner.Text()) != "---" {
		return "", errors.New("index.md has no frontmatter")
	}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "---" {
			break
		}
		value, ok := strings.CutPrefix(line, exportConversationKey+":")
		if ok {
			return strings.Trim(strings.TrimSpace(value), `"'`), nil
		}
	}
	return "", errors.New("index.md names no conversation")
}

// writeExportFile writes one file below the root without following symbolic links. It
// creates missing subfolders, writes a temporary file in the target folder, and renames it
// into place.
func writeExportFile(root string, file exportFile) error {
	segments := strings.Split(file.Path, "/")
	folder := root
	for _, segment := range segments[:len(segments)-1] {
		folder = filepath.Join(folder, segment)
		if err := ensurePlainFolder(folder); err != nil {
			return err
		}
	}
	target := filepath.Join(folder, segments[len(segments)-1])
	if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
		return errors.New("the target exists and is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary, err := os.CreateTemp(folder, ".agentcy-export-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.WriteString(file.Content); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), target)
}

// ensurePlainFolder creates the folder when missing and refuses a symbolic link or a file
// in its place.
func ensurePlainFolder(folder string) error {
	info, err := os.Lstat(folder)
	if errors.Is(err, os.ErrNotExist) {
		return os.Mkdir(folder, 0o755)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link", folder)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", folder)
	}
	return nil
}
