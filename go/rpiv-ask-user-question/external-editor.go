package rpivaskuserquestion

// Ports state/external-editor.ts (v2.15.0): edit a custom answer with the
// configured external-editor command.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ExternalEditorTui is the TUI lifecycle the editor flow drives.
type ExternalEditorTui interface {
	Stop()
	Start()
	RequestRender(force bool)
}

// EditorCommandResolver returns the configured external-editor command ("" when
// none is configured).
type EditorCommandResolver func() string

// ResolveEditorCommand builds a resolver from $VISUAL / $EDITOR, matching Pi's
// settings precedence: VISUAL wins, then EDITOR.
func ResolveEditorCommand(lookup func(string) string) EditorCommandResolver {
	if lookup == nil {
		lookup = os.Getenv
	}
	return func() string {
		if visual := strings.TrimSpace(lookup("VISUAL")); visual != "" {
			return visual
		}
		return strings.TrimSpace(lookup("EDITOR"))
	}
}

// LaunchNotice is the line printed while the editor owns the terminal.
const LaunchNoticeFormat = "Launching external editor: %s\nPi will resume when the editor exits.\n"

// EditWithExternalEditor mirrors editWithExternalEditor: write the value to a
// temp .md file, hand the terminal to the editor, and read the result back with
// one trailing newline normalized away.
func EditWithExternalEditor(
	tui ExternalEditorTui,
	command, value string,
	run func(editor string, args []string, file string) error,
) (string, error) {
	tempDir, err := os.MkdirTemp("", "rpiv-ask-user-question-")
	if err != nil {
		return "", err
	}
	tempFile := filepath.Join(tempDir, "answer.md")

	editor, args, parseErr := parseEditorCommand(command)
	if parseErr != nil {
		cleanupTemp(tempDir)
		return "", parseErr
	}
	if editor == "" {
		cleanupTemp(tempDir)
		return "", errEmptyEditorCommand
	}

	writeErr := os.WriteFile(tempFile, []byte(value), 0o600)
	if writeErr != nil {
		cleanupTemp(tempDir)
		return "", writeErr
	}

	stopped := false
	if tui != nil {
		tui.Stop()
		stopped = true
	}
	defer func() {
		cleanupTemp(tempDir)
		if stopped && tui != nil {
			tui.Start()
			tui.RequestRender(true)
		}
	}()

	if run == nil {
		run = runEditorProcess
	}
	if err := run(editor, args, tempFile); err != nil {
		return "", err
	}
	edited, err := os.ReadFile(tempFile)
	if err != nil {
		return "", err
	}
	return stripOneTrailingNewline(string(edited)), nil
}

// stripOneTrailingNewline mirrors `.replace(/\r?\n$/, "")`: remove at most one
// trailing CRLF or LF.
func stripOneTrailingNewline(text string) string {
	if strings.HasSuffix(text, "\r\n") {
		return text[:len(text)-2]
	}
	if strings.HasSuffix(text, "\n") {
		return text[:len(text)-1]
	}
	return text
}

// errUnclosedEditorQuote is returned when $VISUAL/$EDITOR has an unclosed quote.
var errUnclosedEditorQuote = errors.New("external editor command contains an unclosed quote")

// errExternalEditorUnsupported is returned when the host TUI cannot be
// suspended safely (fused in-process extension or non-TTY stdio).
var errExternalEditorUnsupported = errors.New("external editor is unavailable because host TUI cannot be suspended in fused or non-TTY mode; edit inline instead")

// splitEditorCommand splits an external-editor command string into executable
// and arguments with quote-aware, consecutive-whitespace-safe tokenization.
// Unclosed quotes or blank input yield ("", nil).
func splitEditorCommand(command string) (string, []string) {
	editor, args, err := parseEditorCommand(command)
	if err != nil {
		return "", nil
	}
	return editor, args
}

// parseEditorCommand parses an editor command line respecting single quotes,
// double quotes, backslash escapes (outside single quotes on non-Windows;
// escaped quotes on Windows so drive paths keep their backslashes), and
// collapsing consecutive whitespace without producing empty arguments.
func parseEditorCommand(command string) (string, []string, error) {
	var tokens []string
	var cur strings.Builder
	started := false
	inSingle := false
	inDouble := false

	for i := 0; i < len(command); i++ {
		ch := command[i]
		switch {
		case inSingle:
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
		case inDouble:
			if ch == '"' {
				inDouble = false
			} else if ch == '\\' && i+1 < len(command) &&
				(command[i+1] == '"' || (runtime.GOOS != "windows" && command[i+1] == '\\')) {
				i++
				cur.WriteByte(command[i])
			} else {
				cur.WriteByte(ch)
			}
		default:
			switch ch {
			case ' ', '\t', '\n', '\r':
				if started {
					tokens = append(tokens, cur.String())
					cur.Reset()
					started = false
				}
			case '\'':
				inSingle = true
				started = true
			case '"':
				inDouble = true
				started = true
			case '\\':
				if runtime.GOOS != "windows" && i+1 < len(command) {
					i++
					cur.WriteByte(command[i])
					started = true
				} else {
					cur.WriteByte(ch)
					started = true
				}
			default:
				cur.WriteByte(ch)
				started = true
			}
		}
	}
	if inSingle || inDouble {
		return "", nil, errUnclosedEditorQuote
	}
	if started {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return "", nil, nil
	}
	return tokens[0], tokens[1:], nil
}

// isFusedExtensionProcess reports whether this extension is running in-process
// (fused inside PiG) rather than in an isolated subprocess or packed cell.
// Subprocess / packed cell transport always sets at least one PIG_EXT_SOCKET*
// or PIG_EXT_PACKED_CELL / PIG_EXT_ACTIVE_MEMBERS variable.
func isFusedExtensionProcess(getenv func(string) string, environ func() []string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	if environ == nil {
		environ = os.Environ
	}
	if strings.TrimSpace(getenv("PIG_EXT_SOCKET")) != "" ||
		strings.TrimSpace(getenv("PIG_EXT_PACKED_CELL")) != "" ||
		strings.TrimSpace(getenv("PIG_EXT_ACTIVE_MEMBERS")) != "" {
		return false
	}
	for _, entry := range environ() {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(key, "PIG_EXT_SOCKET_") && strings.TrimSpace(getenv(key)) != "" {
			return false
		}
	}
	return true
}

// checkExternalEditorTTY verifies that launching a child editor bound to
// os.Stdin/os.Stdout is safe: refused in fused mode (pigsdk forbids fused
// extensions from writing os.Stdout and exposes no TUI suspend hook) and
// refused when stdio is not an interactive TTY. Overridable in tests.
var checkExternalEditorTTY = func() error {
	if isFusedExtensionProcess(os.Getenv, os.Environ) {
		return errExternalEditorUnsupported
	}
	if !isTerminalFile(os.Stdin) || !isTerminalFile(os.Stdout) {
		return errExternalEditorUnsupported
	}
	return nil
}

// runEditorProcess runs the editor directly without shell interpolation on any
// platform (no `cmd /C` on Windows) after verifying fused/TTY safety.
func runEditorProcess(editor string, args []string, file string) error {
	if err := checkExternalEditorTTY(); err != nil {
		return err
	}
	full := append(append([]string{}, args...), file)
	cmd := exec.Command(editor, full...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			if signal := exitErr.String(); signal != "" {
				return &editorExitError{reason: signal}
			}
		}
		return err
	}
	return nil
}

// editorExitError is "External editor exited with <reason>".
type editorExitError struct{ reason string }

func (e *editorExitError) Error() string { return "External editor exited with " + e.reason }

// errEmptyEditorCommand is the empty-command rejection.
var errEmptyEditorCommand = &editorExitError{reason: "External editor command is empty"}

// cleanupTemp removes the temp dir, best effort.
func cleanupTemp(dir string) {
	_ = os.RemoveAll(dir)
}
