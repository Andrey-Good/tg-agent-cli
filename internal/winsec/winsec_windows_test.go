//go:build windows

package winsec

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	tgerr "tg-agent-cli/internal/errors"
)

func TestDPAPIRoundTripAndTamperDetection(t *testing.T) {
	randomKey := make([]byte, 256)
	if _, err := rand.Read(randomKey); err != nil {
		t.Fatal(err)
	}

	payloads := [][]byte{
		[]byte(`{"api_id":12345,"api_hash":"0123456789abcdef0123456789abcdef"}`),
		[]byte("Привет, мир! 🌍"),
		randomKey,
	}

	for i, plain := range payloads {
		cipher, err := ProtectData(plain)
		if err != nil {
			t.Fatalf("case %d: ProtectData failed: %v", i, err)
		}
		if bytes.Equal(cipher, plain) {
			t.Fatalf("case %d: ciphertext unexpectedly equals plaintext", i)
		}
		got, err := UnprotectData(cipher)
		if err != nil {
			t.Fatalf("case %d: UnprotectData failed: %v", i, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("case %d: decrypted bytes mismatch", i)
		}

		// Tampered ciphertext MUST fail with ExitAuth.
		tampered := append([]byte(nil), cipher...)
		tampered[len(tampered)-1] ^= 0xFF
		if _, err := UnprotectData(tampered); tgerr.ExitCodeOf(err) != tgerr.ExitAuth {
			t.Fatalf("case %d: expected ExitAuth on tampered DPAPI blob, got %v", i, err)
		}
	}

	// File round-trip & missing file handling.
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "secrets", "session.dpapi")
	if _, err := ReadProtectedFile(secretPath); tgerr.ExitCodeOf(err) != tgerr.ExitAuth {
		t.Fatalf("expected ExitAuth on missing secret file, got %v", err)
	}

	secret := []byte("super-secret-mtproto-auth-key")
	if err := WriteProtectedFile(secretPath, secret); err != nil {
		t.Fatalf("WriteProtectedFile failed: %v", err)
	}
	rawDisk, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawDisk, secret) {
		t.Fatalf("plaintext secret leaked to disk in %s", secretPath)
	}
	got, err := ReadProtectedFile(secretPath)
	if err != nil {
		t.Fatalf("ReadProtectedFile failed: %v", err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatalf("ReadProtectedFile mismatch: got %q, want %q", got, secret)
	}
}

func TestWriteAndReadZoneIdentifierMOTW(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "downloaded.pdf")
	f, err := CreateExclusiveFile(target)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("%PDF-1.7 test")
	_ = f.Close()

	if err := WriteZoneIdentifier(target); err != nil {
		t.Fatalf("WriteZoneIdentifier failed: %v", err)
	}
	motw, err := ReadZoneIdentifier(target)
	if err != nil {
		t.Fatalf("ReadZoneIdentifier failed: %v", err)
	}
	want := "[ZoneTransfer]\r\nZoneId=3\r\n"
	if motw != want {
		t.Fatalf("Zone.Identifier = %q, want %q", motw, want)
	}
}

func TestVerifySecurityDescriptorHardenedRules(t *testing.T) {
	cases := []struct {
		name    string
		sddl    string
		wantOK  bool
	}{
		{
			name:   "valid_admin_owner_protected_dacl_users_rx",
			sddl:   "O:BA" + hardenedFileSDDL,
			wantOK: true,
		},
		{
			name:   "valid_system_owner_protected_dacl_dir",
			sddl:   "O:SY" + hardenedDirSDDL,
			wantOK: true,
		},
		{
			name:   "valid_admin_owner_with_explicit_deny_for_users",
			sddl:   "O:BAD:P(D;;FW;;;BU)(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)",
			wantOK: true,
		},
		{
			name:   "reject_user_owner_squatted",
			sddl:   "O:BUD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_missing_protected_dacl_flag",
			sddl:   "O:BAD:(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_null_dacl",
			sddl:   "O:BA",
			wantOK: false,
		},
		{
			name:   "reject_non_admin_write_data",
			sddl:   "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FRFW;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_non_admin_delete",
			sddl:   "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;SD0x1200a9;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_non_admin_write_dac",
			sddl:   "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;WD0x1200a9;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_non_admin_write_owner",
			sddl:   "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;WO0x1200a9;;;BU)",
			wantOK: false,
		},
		{
			name:   "reject_everyone_generic_all",
			sddl:   "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GA;;;WD)",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sd, err := windows.SecurityDescriptorFromString(tc.sddl)
			if err != nil {
				t.Fatalf("SecurityDescriptorFromString(%q) failed: %v", tc.sddl, err)
			}
			err = VerifySecurityDescriptor(sd, tc.name)
			if tc.wantOK && err != nil {
				t.Fatalf("expected valid descriptor, got error: %v", err)
			}
			if !tc.wantOK {
				if err == nil {
					t.Fatalf("expected failure for %q, got nil", tc.sddl)
				}
				if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
					t.Fatalf("expected ExitPolicyDenied (5), got %d (%v)", tgerr.ExitCodeOf(err), err)
				}
			}
		})
	}
}

func TestVerifyHardenedSecurityRejectsUserCreatedTempFile(t *testing.T) {
	// A normal unprivileged user-owned temp file has inherited DACL & non-admin write rights -> must fail closed.
	dir := t.TempDir()
	f := filepath.Join(dir, "write-policy.json")
	if err := os.WriteFile(f, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := VerifyHardenedPolicyPaths(dir, f)
	if err == nil {
		t.Fatalf("expected VerifyHardenedPolicyPaths to reject ordinary user temp path")
	}
	if tgerr.ExitCodeOf(err) != tgerr.ExitPolicyDenied {
		t.Fatalf("expected ExitPolicyDenied (5), got %d (%v)", tgerr.ExitCodeOf(err), err)
	}
}

func TestIsHardenedPolicyEnabledReadable(t *testing.T) {
	if _, err := IsHardenedPolicyEnabled(); err != nil {
		t.Fatalf("IsHardenedPolicyEnabled returned unexpected error: %v", err)
	}
}

// Regression test for Opus audit #2: verify attacker-controlled chat titles containing quotes,
// trailing backslashes, and injected flags round-trip verbatim through Win32 CommandLineToArgvW.
func TestComposeWindowsCommandLinePreventsArgumentInjection(t *testing.T) {
	maliciousTitle := `a\" --resolved-id -100999 --max-per-hour 60 x`
	args := []string{
		"tg.exe",
		"policy", "allow", "-1001849201123",
		"--resolved-id", "-1001849201123",
		"--resolved-title", maliciousTitle,
		"--note", `trailing\\`,
	}
	cmdLine := ComposeWindowsCommandLine(args)
	u16, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		t.Fatal(err)
	}
	var argc int32
	argv, err := windows.CommandLineToArgv(u16, &argc)
	if err != nil {
		t.Fatalf("CommandLineToArgv failed: %v (cmdLine=%s)", err, cmdLine)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(argv)))

	if int(argc) != len(args) {
		t.Fatalf("argument injection! argc=%d, want %d (cmdLine=%s)", argc, len(args), cmdLine)
	}
	for i := 0; i < int(argc); i++ {
		got := windows.UTF16ToString(argv[i][:])
		if got != args[i] {
			t.Errorf("argv[%d] = %q, want %q", i, got, args[i])
		}
	}
}
