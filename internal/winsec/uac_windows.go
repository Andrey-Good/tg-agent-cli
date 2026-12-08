//go:build windows

package winsec

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	tgerr "tg-agent-cli/internal/errors"
)

var (
	modShell32          = windows.NewLazySystemDLL("shell32.dll")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")
)

const (
	seeMaskNoCloseProcess = 0x00000040
	swShowNormal          = 1
)

type shellExecuteInfo struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       uintptr
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       windows.Handle
}

// IsProcessElevated reports whether the current Windows process token has elevated Admin privileges (High IL).
func IsProcessElevated() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

// ComposeWindowsCommandLine builds a Win32 CommandLineToArgvW-safe argument string using
// golang.org/x/sys/windows.ComposeCommandLine so untrusted strings (quotes, trailing backslashes,
// spaces, flags) can NEVER inject extra arguments into an elevated UAC child process.
func ComposeWindowsCommandLine(args []string) string {
	return windows.ComposeCommandLine(args)
}

// RunElevatedSelf launches the current executable via UAC ("runas") in a separate High-IL console,
// waits for it to exit, and propagates its exit code.
func RunElevatedSelf(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return tgerr.Internal("cannot determine current executable path for UAC", err)
	}
	verbPtr, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return tgerr.Internal("invalid UAC verb", err)
	}
	filePtr, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return tgerr.Internal("invalid executable path", err)
	}
	params := ComposeWindowsCommandLine(args)
	paramsPtr, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return tgerr.Internal("invalid UAC parameters", err)
	}

	sei := shellExecuteInfo{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfo{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: paramsPtr,
		nShow:        swShowNormal,
	}

	r1, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r1 == 0 {
		return tgerr.TTYRequired("UAC elevation was cancelled or failed").WithCause(callErr)
	}
	if sei.hProcess != 0 {
		defer windows.CloseHandle(sei.hProcess)
		_, _ = windows.WaitForSingleObject(sei.hProcess, windows.INFINITE)
		var code uint32
		if err := windows.GetExitCodeProcess(sei.hProcess, &code); err == nil && code != 0 {
			return &tgerr.AppError{
				ExitCode: int(code),
				Code:     tgerr.CodePolicyDenied,
				Message:  fmt.Sprintf("elevated UAC command exited with code %d", code),
			}
		}
	}
	return nil
}
