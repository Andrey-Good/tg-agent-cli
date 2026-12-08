//go:build windows

package winsec

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"

	tgerr "tg-agent-cli/internal/errors"
)

// HasInteractiveConsole reports whether the current process is attached to a real Windows console
// by opening CONIN$ and calling GetConsoleMode — independent of whether os.Stdin is piped.
func HasInteractiveConsole() bool {
	p, err := windows.UTF16PtrFromString("CONIN$")
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil || h == windows.InvalidHandle {
		return false
	}
	defer windows.CloseHandle(h)

	var mode uint32
	return windows.GetConsoleMode(h, &mode) == nil
}

// RequireInteractiveConsole returns ExitTTYRequired (exit code 9) when no real console is attached.
func RequireInteractiveConsole() error {
	if !HasInteractiveConsole() {
		return tgerr.TTYRequired("no interactive Windows console (CONIN$) attached")
	}
	return nil
}

// WriteConsoleDirect writes text directly to the Windows console output buffer (CONOUT$)
// instead of os.Stderr so redirected stderr pipes cannot capture interactive challenge codes.
func WriteConsoleDirect(text string) error {
	p, err := windows.UTF16PtrFromString("CONOUT$")
	if err != nil {
		return tgerr.TTYRequired("cannot open CONOUT$").WithCause(err)
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil || h == windows.InvalidHandle {
		return tgerr.TTYRequired("cannot open interactive console CONOUT$").WithCause(err)
	}
	defer windows.CloseHandle(h)

	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return tgerr.TTYRequired("CONOUT$ is not a valid Windows console").WithCause(err)
	}

	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return tgerr.Internal("invalid UTF-16 console text", err)
	}
	if len(u16) <= 1 {
		return nil
	}
	var written uint32
	return windows.WriteConsole(h, &u16[0], uint32(len(u16)-1), &written, nil)
}

// ReadHiddenConsoleLine reads a secret line directly from CONIN$ with console echo disabled.
func ReadHiddenConsoleLine(prompt string) (string, error) {
	p, err := windows.UTF16PtrFromString("CONIN$")
	if err != nil {
		return "", tgerr.TTYRequired("cannot open CONIN$").WithCause(err)
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil || h == windows.InvalidHandle {
		return "", tgerr.TTYRequired("cannot open interactive console CONIN$").WithCause(err)
	}
	var oldMode uint32
	if err := windows.GetConsoleMode(h, &oldMode); err != nil {
		_ = windows.CloseHandle(h)
		return "", tgerr.TTYRequired("CONIN$ is not a valid Windows console").WithCause(err)
	}

	if prompt != "" {
		if err := WriteConsoleDirect(prompt); err != nil {
			_, _ = fmt.Fprint(os.Stderr, prompt)
		}
	}

	newMode := oldMode &^ windows.ENABLE_ECHO_INPUT
	if err := windows.SetConsoleMode(h, newMode); err != nil {
		_ = windows.CloseHandle(h)
		return "", tgerr.Internal("failed to disable console echo", err)
	}

	// os.NewFile takes ownership of handle h and closes it on f.Close().
	f := os.NewFile(uintptr(h), "CONIN$")
	defer func() {
		_ = windows.SetConsoleMode(h, oldMode)
		if prompt != "" {
			if err := WriteConsoleDirect("\r\n"); err != nil {
				_, _ = fmt.Fprintln(os.Stderr)
			}
		}
		_ = f.Close()
	}()

	reader := bufio.NewReader(f)
	line, readErr := reader.ReadString('\n')
	if readErr != nil && len(line) == 0 {
		return "", tgerr.Internal("failed to read secret from CONIN$", readErr)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
