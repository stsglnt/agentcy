package main

// This file decides whether a shell command line holds a heavy command, such as a test
// suite or a build, that should run behind `agentcy run`. The Claude Code, Codex, and
// Cursor hooks share it. The hooks are a reminder, not a security control, so the check is
// conservative: a line it cannot read with confidence is never heavy. The file also holds
// the input reader and the wrapper command that the hooks use.

import (
	"io"
	"path/filepath"
	"strings"
)

// heavyGuidance is the sentence the plan gives every worker about queued runs.
const heavyGuidance = "Start it in the background when your host can, or set the shell tool timeout to its maximum; a queued run can wait for minutes. Do not pass explicit parallelism flags."

// commandWord is one shell word with its quotes removed and its start in the line.
type commandWord struct {
	text  string
	start int
}

// simpleCommand is the words of one command between separators and its end in the line.
type simpleCommand struct {
	words []commandWord
	end   int
}

// heavyRule matches a program and the arguments that follow it. Each entry of arguments
// lists the accepted words at that position. No entries means any arguments match.
type heavyRule struct {
	programs  []string
	arguments [][]string
}

// heavyScripts lists the script names that `npm run` and its relatives treat as heavy.
var heavyScripts = []string{"test", "build", "lint", "typecheck"}

// heavyRunners lists the tools that `npx`, `pnpm exec`, and `yarn` start as heavy.
var heavyRunners = []string{"jest", "vitest", "tsc", "playwright"}

// heavyRules is the table of heavy commands. It names common test runners and build
// tools only, because a false alarm costs the agent a turn.
var heavyRules = []heavyRule{
	{programs: []string{"go"}, arguments: [][]string{{"test", "build", "vet", "install", "generate"}}},
	{programs: []string{
		"make", "gmake", "ninja", "ctest", "pytest", "py.test", "tox", "nox", "jest", "vitest",
		"tsc", "mvn", "gradle", "gradlew", "xcodebuild", "golangci-lint", "mypy", "pyright",
	}},
	{programs: []string{"cmake"}, arguments: [][]string{{"--build"}}},
	{programs: []string{"python", "python3"}, arguments: [][]string{{"-m"}, {"pytest"}}},
	{programs: []string{"uv"}, arguments: [][]string{{"run"}, {"pytest"}}},
	{programs: []string{"cargo"}, arguments: [][]string{{"build", "test", "check", "clippy", "bench", "run", "doc", "nextest"}}},
	{programs: []string{"npm", "pnpm", "yarn", "bun"}, arguments: [][]string{{"test", "build"}}},
	{programs: []string{"npm", "pnpm", "yarn", "bun"}, arguments: [][]string{{"run"}, heavyScripts}},
	{programs: []string{"npx", "yarn"}, arguments: [][]string{heavyRunners}},
	{programs: []string{"pnpm"}, arguments: [][]string{{"exec"}, heavyRunners}},
	{programs: []string{"bazel"}, arguments: [][]string{{"build", "test"}}},
	{programs: []string{"swift", "dotnet"}, arguments: [][]string{{"build", "test"}}},
	{programs: []string{"docker"}, arguments: [][]string{{"build"}}},
	{programs: []string{"docker"}, arguments: [][]string{{"compose"}, {"build"}}},
}

// commandPrefixWords are words that start another program; the check looks past them.
var commandPrefixWords = map[string]bool{"time": true, "nice": true, "env": true, "command": true}

// heavyReason reports whether command holds a heavy command that does not run behind
// runCommand, and returns the text that tells the agent how to wrap it.
func heavyReason(command, runCommand string) (string, bool) {
	commands, ok := splitCommandLine(command)
	if !ok {
		return "", false
	}
	for _, simple := range commands {
		programIndex, heavy := heavyProgram(simple.words)
		if !heavy {
			continue
		}
		heavyPart := strings.TrimSpace(command[simple.words[programIndex].start:simple.end])
		if len(commands) == 1 {
			prefix := command[:simple.words[programIndex].start]
			wrapped := strings.TrimSpace(prefix + runCommand + " " + heavyPart)
			return "This computer is shared with other agents, and `" + heavyPart +
				"` is a heavy command (a test suite or a build). Run it through the agentcy queue instead: `" +
				wrapped + "`. " + heavyGuidance, true
		}
		return "This computer is shared with other agents, and this command line has a heavy part (a test suite or a build): `" +
			heavyPart + "`. Put `" + runCommand + "` in front of that part, for example `" +
			runCommand + " " + heavyPart + "`. " + heavyGuidance, true
	}
	return "", false
}

// heavyProgram returns the index of the program word in words and whether the program
// and its first arguments match the heavy table. A run behind `agentcy run` is never heavy.
func heavyProgram(words []commandWord) (int, bool) {
	index := programIndex(words)
	if index >= len(words) {
		return 0, false
	}
	program := filepath.Base(words[index].text)
	arguments := make([]string, 0, len(words)-index-1)
	for _, word := range words[index+1:] {
		arguments = append(arguments, word.text)
	}
	if program == "agentcy" && len(arguments) > 0 && arguments[0] == "run" {
		return 0, false
	}
	for _, rule := range heavyRules {
		if ruleMatches(rule, program, arguments) {
			return index, true
		}
	}
	return 0, false
}

// programIndex skips leading VAR=value assignments, the prefix words time, nice, env,
// and command, and the options of those prefix words. It returns the index of the program.
func programIndex(words []commandWord) int {
	index := 0
	afterPrefix := false
	for index < len(words) {
		text := words[index].text
		switch {
		case isAssignment(text):
			index++
		case commandPrefixWords[text]:
			afterPrefix = true
			index++
		case afterPrefix && text == "-n":
			// nice -n 10 COMMAND: the option takes the next word as its value.
			index += 2
		case afterPrefix && strings.HasPrefix(text, "-"):
			index++
		default:
			return index
		}
	}
	return index
}

// isAssignment reports whether word is a shell variable assignment such as CGO_ENABLED=0.
func isAssignment(word string) bool {
	name, _, found := strings.Cut(word, "=")
	if !found || name == "" {
		return false
	}
	for position, character := range name {
		letter := character == '_' || (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z')
		digit := character >= '0' && character <= '9'
		if !letter && !(digit && position > 0) {
			return false
		}
	}
	return true
}

// ruleMatches reports whether program and arguments match rule.
func ruleMatches(rule heavyRule, program string, arguments []string) bool {
	if !containsWord(rule.programs, program) || len(arguments) < len(rule.arguments) {
		return false
	}
	for position, accepted := range rule.arguments {
		if !containsWord(accepted, arguments[position]) {
			return false
		}
	}
	return true
}

// containsWord reports whether words holds word.
func containsWord(words []string, word string) bool {
	for _, candidate := range words {
		if candidate == word {
			return true
		}
	}
	return false
}

// lineScanner splits a shell command line into simple commands. It knows quotes,
// backslashes, and the separators &&, ||, ;, |, &, and newline. It gives up on command
// substitution, subshells, and heredocs.
type lineScanner struct {
	line     string
	position int
	commands []simpleCommand
	current  simpleCommand
	word     strings.Builder
	inWord   bool
	start    int
}

// splitCommandLine returns the simple commands of line, without empty ones. The second
// result is false when the line holds syntax the scanner does not read with confidence.
func splitCommandLine(line string) ([]simpleCommand, bool) {
	scanner := lineScanner{line: line}
	for scanner.position < len(line) {
		if !scanner.step() {
			return nil, false
		}
	}
	scanner.endCommand(len(line))
	return scanner.commands, true
}

// step reads one token at the scanner position. It returns false on syntax it refuses.
func (scanner *lineScanner) step() bool {
	character := scanner.line[scanner.position]
	switch {
	case character == '\'' || character == '"':
		return scanner.quoted(character)
	case character == '\\':
		return scanner.escaped()
	case character == '`' || character == '(' || character == ')' || scanner.startsWith("$(") || scanner.startsWith("<<"):
		return false
	case character == ' ' || character == '\t':
		scanner.endWord()
		scanner.position++
	case scanner.separatorLength() > 0:
		length := scanner.separatorLength()
		scanner.endCommand(scanner.position)
		scanner.position += length
	default:
		scanner.addByte(character)
		scanner.position++
	}
	return true
}

// separatorLength returns the length of the command separator at the scanner position,
// or 0. An ampersand inside a redirection such as 2>&1 or &> is not a separator.
func (scanner *lineScanner) separatorLength() int {
	switch {
	case scanner.startsWith("&&"), scanner.startsWith("||"):
		return 2
	case scanner.startsWith(";"), scanner.startsWith("|"), scanner.startsWith("\n"):
		return 1
	case scanner.startsWith("&"):
		if scanner.startsWith("&>") || (scanner.position > 0 && strings.ContainsRune("<>", rune(scanner.line[scanner.position-1]))) {
			return 0
		}
		return 1
	}
	return 0
}

// quoted reads a quoted string that opens with quote. A double-quoted string that holds
// a command substitution, or a quote that never closes, is refused.
func (scanner *lineScanner) quoted(quote byte) bool {
	scanner.markWord()
	scanner.position++
	for scanner.position < len(scanner.line) {
		character := scanner.line[scanner.position]
		if character == quote {
			scanner.position++
			return true
		}
		if quote == '"' && (character == '`' || scanner.startsWith("$(")) {
			return false
		}
		if quote == '"' && character == '\\' && scanner.position+1 < len(scanner.line) {
			scanner.position++
			character = scanner.line[scanner.position]
		}
		scanner.word.WriteByte(character)
		scanner.position++
	}
	return false
}

// escaped reads a backslash and the character it protects.
func (scanner *lineScanner) escaped() bool {
	if scanner.position+1 >= len(scanner.line) {
		return false
	}
	next := scanner.line[scanner.position+1]
	scanner.position += 2
	if next == '\n' {
		return true
	}
	scanner.addByte(next)
	return true
}

// startsWith reports whether the line continues with prefix at the scanner position.
func (scanner *lineScanner) startsWith(prefix string) bool {
	return strings.HasPrefix(scanner.line[scanner.position:], prefix)
}

// markWord records the start of a word when no word is open.
func (scanner *lineScanner) markWord() {
	if !scanner.inWord {
		scanner.inWord = true
		scanner.start = scanner.position
	}
}

// addByte appends character to the open word, opening one when needed.
func (scanner *lineScanner) addByte(character byte) {
	scanner.markWord()
	scanner.word.WriteByte(character)
}

// endWord closes the open word, if any, and adds it to the current command.
func (scanner *lineScanner) endWord() {
	if !scanner.inWord {
		return
	}
	scanner.current.words = append(scanner.current.words, commandWord{text: scanner.word.String(), start: scanner.start})
	scanner.word.Reset()
	scanner.inWord = false
}

// endCommand closes the current command at end and keeps it when it has words.
func (scanner *lineScanner) endCommand(end int) {
	scanner.endWord()
	if len(scanner.current.words) > 0 {
		scanner.current.end = end
		scanner.commands = append(scanner.commands, scanner.current)
	}
	scanner.current = simpleCommand{}
}

// maxHookInputBytes bounds the hook payload a host sends on standard input. A shell
// command larger than this is let through unchecked.
const maxHookInputBytes = 1 << 20

// hookRunCommand returns the wrapper command a hook tells the agent to use: the path of
// this agentcy, quoted for a shell when needed, followed by " run --". It returns "" when
// the path cannot be used, and the hooks then let every command through.
func hookRunCommand(executable string) string {
	quoted, err := hookExecutable(executable)
	if err != nil {
		return ""
	}
	return quoted + " run --"
}

// readHookInput reads one hook payload from input. It returns false when the payload is
// empty, larger than maxHookInputBytes, or cannot be read.
func readHookInput(input io.Reader) ([]byte, bool) {
	content, err := io.ReadAll(io.LimitReader(input, maxHookInputBytes+1))
	if err != nil || len(content) == 0 || len(content) > maxHookInputBytes {
		return nil, false
	}
	return content, true
}
