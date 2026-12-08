//go:build !windows

package winsec

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	tgerr "tg-agent-cli/internal/errors"
)

// HasInteractiveConsole reports whether /dev/tty can be opened on POSIX.
func HasInteractiveConsole() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// RequireInteractiveConsole returns ExitTTYRequired (exit code 9) when /dev/tty is unavailable.
func RequireInteractiveConsole() error {
	if !HasInteractiveConsole() {
		return tgerr.TTYRequired("no interactive terminal (/dev/tty) attached")
	}
	return nil
}

// WriteConsoleDirect writes directly to /dev/tty on POSIX platforms.
func WriteConsoleDirect(text string) error {
	f, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		return tgerr.TTYRequired("cannot open /dev/tty").WithCause(err)
	}
	defer f.Close()
	_, err = f.WriteString(text)
	return err
}

// ReadHiddenConsoleLine reads a line from /dev/tty on non-Windows platforms.
func ReadHiddenConsoleLine(prompt string) (string, error) {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", tgerr.TTYRequired("cannot open /dev/tty").WithCause(err)
	}
	defer f.Close()

	if prompt != "" {
		_, _ = fmt.Fprint(os.Stderr, prompt)
	}
	reader := bufio.NewReader(f)
	line, readErr := reader.ReadString('\n')
	if readErr != nil && len(line) == 0 {
		return "", tgerr.Internal("failed to read line from /dev/tty", readErr)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
