package main

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// systemClipboard returns a function that copies text with the desktop clipboard tool, or nil
// when the terminal clipboard (OSC 52) is the better choice: over SSH the desktop clipboard
// belongs to the remote machine, and without a desktop session there is no clipboard tool.
func systemClipboard() func(string) error {
	if remoteSession() {
		return nil
	}
	if runtime.GOOS == "darwin" {
		return pipeTo("/usr/bin/pbcopy")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-copy"); err == nil {
			return pipeTo(path)
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if path, err := exec.LookPath("xclip"); err == nil {
			return pipeTo(path, "-selection", "clipboard")
		}
		if path, err := exec.LookPath("xsel"); err == nil {
			return pipeTo(path, "--clipboard", "--input")
		}
	}
	return nil
}

// systemPaste returns a function that reads text with the desktop clipboard tool, or nil when
// only the terminal clipboard (OSC 52) can answer, for the same reasons as systemClipboard.
func systemPaste() func() (string, error) {
	if remoteSession() {
		return nil
	}
	if runtime.GOOS == "darwin" {
		return readFrom("/usr/bin/pbpaste")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if path, err := exec.LookPath("wl-paste"); err == nil {
			return readFrom(path, "--no-newline")
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if path, err := exec.LookPath("xclip"); err == nil {
			return readFrom(path, "-selection", "clipboard", "-out")
		}
		if path, err := exec.LookPath("xsel"); err == nil {
			return readFrom(path, "--clipboard", "--output")
		}
	}
	return nil
}

// remoteSession reports an SSH login, where the desktop clipboard belongs to the remote machine.
func remoteSession() bool {
	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != ""
}

// readFrom returns a function that runs a clipboard tool without a shell and returns its output.
func readFrom(path string, args ...string) func() (string, error) {
	return func() (string, error) {
		output, err := exec.Command(path, args...).Output()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", errors.New(strings.TrimSpace(string(exitErr.Stderr)))
		}
		return string(output), err
	}
}

// pipeTo returns a function that runs a clipboard tool without a shell and writes text to its input.
func pipeTo(path string, args ...string) func(string) error {
	return func(text string) error {
		command := exec.Command(path, args...)
		command.Stdin = strings.NewReader(text)
		return command.Run()
	}
}

// copyCmd copies text and reports the outcome through result. Without a desktop clipboard tool
// it asks the terminal to copy with OSC 52; the terminal does not confirm, so result gets nil.
func (m model) copyCmd(text string, result func(error) tea.Msg) tea.Cmd {
	if m.clipboard == nil {
		return tea.Batch(tea.SetClipboard(text), func() tea.Msg { return result(nil) })
	}
	copyFn := m.clipboard
	return func() tea.Msg { return result(copyFn(text)) }
}

// pastedMsg carries clipboard text read for the brief, or the reason it could not be read.
type pastedMsg struct {
	text string
	err  error
}

// pasteCmd reads the clipboard. Without a desktop clipboard tool it asks the terminal with
// OSC 52, and the reply arrives as tea.ClipboardMsg if the terminal supports clipboard reads.
func (m model) pasteCmd() tea.Cmd {
	if m.paste == nil {
		return tea.ReadClipboard
	}
	pasteFn := m.paste
	return func() tea.Msg {
		text, err := pasteFn()
		return pastedMsg{text: text, err: err}
	}
}
