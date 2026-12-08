//go:build windows

package winsec

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"

	tgerr "tg-agent-cli/internal/errors"
)

const cryptProtectUIForbidden = 0x01

var (
	modCrypt32             = windows.NewLazySystemDLL("crypt32.dll")
	procCryptProtectData   = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = modCrypt32.NewProc("CryptUnprotectData")
	dpapiEntropy           = []byte("tg-agent-cli:v1:dpapi")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func makeBlob(b []byte) dataBlob {
	if len(b) == 0 {
		return dataBlob{}
	}
	return dataBlob{
		cbData: uint32(len(b)),
		pbData: &b[0],
	}
}

// ProtectData encrypts plaintext using Win32 DPAPI bound to the current Windows user SID
// with CRYPTPROTECT_UI_FORBIDDEN so it never blocks on interactive prompts.
func ProtectData(plaintext []byte) ([]byte, error) {
	inBlob := makeBlob(plaintext)
	entBlob := makeBlob(dpapiEntropy)
	var outBlob dataBlob

	r1, _, callErr := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0, // szDataDescr
		uintptr(unsafe.Pointer(&entBlob)),
		0, // pvReserved
		0, // pPromptStruct
		uintptr(cryptProtectUIForbidden),
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return nil, tgerr.Internal("DPAPI CryptProtectData failed", callErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.pbData)))

	out := make([]byte, outBlob.cbData)
	if outBlob.cbData > 0 {
		copy(out, unsafe.Slice(outBlob.pbData, outBlob.cbData))
	}
	return out, nil
}

// UnprotectData decrypts a Win32 DPAPI blob previously encrypted by ProtectData.
func UnprotectData(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, tgerr.AuthRequired("encrypted secret blob is empty")
	}
	inBlob := makeBlob(ciphertext)
	entBlob := makeBlob(dpapiEntropy)
	var outBlob dataBlob

	r1, _, callErr := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0, // ppszDataDescr
		uintptr(unsafe.Pointer(&entBlob)),
		0, // pvReserved
		0, // pPromptStruct
		uintptr(cryptProtectUIForbidden),
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r1 == 0 {
		return nil, tgerr.AuthRequired("failed to decrypt DPAPI secret blob").WithCause(callErr)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(outBlob.pbData)))

	out := make([]byte, outBlob.cbData)
	if outBlob.cbData > 0 {
		copy(out, unsafe.Slice(outBlob.pbData, outBlob.cbData))
	}
	return out, nil
}

// WriteProtectedFile encrypts plaintext via DPAPI and atomically replaces path.
func WriteProtectedFile(path string, plaintext []byte) error {
	cipher, err := ProtectData(plaintext)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return tgerr.Internal("failed to create secrets directory", err)
	}
	tmp, err := os.CreateTemp(dir, ".dpapi-*.tmp")
	if err != nil {
		return tgerr.Internal("failed to create temporary secret file", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(cipher); err != nil {
		_ = tmp.Close()
		return tgerr.Internal("failed to write temporary secret file", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return tgerr.Internal("failed to sync temporary secret file", err)
	}
	if err := tmp.Close(); err != nil {
		return tgerr.Internal("failed to close temporary secret file", err)
	}

	fromPtr, err := windows.UTF16PtrFromString(tmpName)
	if err != nil {
		return tgerr.Internal("invalid temp path", err)
	}
	toPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return tgerr.Internal("invalid secret path", err)
	}
	if err := windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return tgerr.Internal(fmt.Sprintf("failed to atomically replace %s", path), err)
	}
	cleanup = false
	return nil
}

// ReadProtectedFile reads and decrypts a DPAPI-encrypted secret file.
func ReadProtectedFile(path string) ([]byte, error) {
	cipher, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, tgerr.AuthRequired(fmt.Sprintf("session secret not found at %s", path)).WithCause(err)
		}
		return nil, tgerr.AuthRequired(fmt.Sprintf("cannot read session secret at %s", path)).WithCause(err)
	}
	return UnprotectData(cipher)
}
