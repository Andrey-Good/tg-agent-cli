package winsec

import (
	"context"
	stderrors "errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tgerr "tg-agent-cli/internal/errors"
)

func TestSanitizeFilename(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"report.pdf", "report.pdf"},
		{`..\..\Startup\evil.bat`, "evil.bat"},
		{"/etc/passwd", "passwd"},
		{"CON.txt", "_CON.txt"},
		{"nul", "_nul"},
		{"bad:name*?.png", "bad_name__.png"},
		{"   ...   ", "file.bin"},
		{"", "file.bin"},
		{"hello\x00\x1fworld.jpg", "helloworld.jpg"},
	}
	for _, tc := range cases {
		if got := SanitizeFilename(tc.in); got != tc.want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveSafeOutputPathAndCreateExclusive(t *testing.T) {
	base := t.TempDir()
	cwd := filepath.Join(base, "workspace")
	mediaCache := filepath.Join(base, "media-cache")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{cwd, mediaCache, outside} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Default empty --out lands inside mediaCache.
	p, err := ResolveSafeOutputPath("", cwd, mediaCache, "123_photo.jpg")
	if err != nil {
		t.Fatalf("default path failed: %v", err)
	}
	if !strings.HasPrefix(strings.ToLower(p), strings.ToLower(mediaCache)) {
		t.Fatalf("default path %q not inside media cache %q", p, mediaCache)
	}

	// 2. Relative path inside workspace passes and O_EXCL creates file once.
	relPath, err := ResolveSafeOutputPath(filepath.Join("sub", "doc.pdf"), cwd, mediaCache, "fallback.bin")
	if err != nil {
		t.Fatalf("workspace relative path failed: %v", err)
	}
	f, err := CreateExclusiveFile(relPath)
	if err != nil {
		t.Fatalf("CreateExclusiveFile first create failed: %v", err)
	}
	if _, err := f.WriteString("original-content"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// 3. Second CreateExclusiveFile on same path MUST fail with ExitMediaLimit and preserve content.
	if f2, err := CreateExclusiveFile(relPath); err == nil {
		_ = f2.Close()
		t.Fatalf("expected O_EXCL failure on existing file %s", relPath)
	} else if tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
		t.Fatalf("expected exit %d, got %d (%v)", tgerr.ExitMediaLimit, tgerr.ExitCodeOf(err), err)
	}
	if gotBytes, err := os.ReadFile(relPath); err != nil || string(gotBytes) != "original-content" {
		t.Fatalf("existing file was corrupted or unreadable: %q, err=%v", string(gotBytes), err)
	}

	// 4. ResolveSafeOutputPath also refuses existing file.
	if _, err := ResolveSafeOutputPath(relPath, cwd, mediaCache, "fallback.bin"); tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
		t.Fatalf("expected ExitMediaLimit for existing file, got %v", err)
	}

	// 5. Path traversal outside workspace & media cache rejected with ExitMediaLimit.
	badArgs := []string{
		filepath.Join(outside, "evil.bat"),
		filepath.Join("..", "outside", "evil.bat"),
		`\\evilserver\share\payload.exe`,
		`\\.\C:\Windows\Temp\x`,
		"bad\x00file.txt",
	}
	if runtime.GOOS == "windows" {
		badArgs = append(badArgs, "innocent.txt:evil.exe", filepath.Join(cwd, "file.txt:Zone.Identifier"))
	}
	for _, arg := range badArgs {
		if got, err := ResolveSafeOutputPath(arg, cwd, mediaCache, "f.bin"); err == nil {
			t.Errorf("expected rejection for %q, got %q", arg, got)
		} else if tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
			t.Errorf("for %q: expected exit %d, got %d (%v)", arg, tgerr.ExitMediaLimit, tgerr.ExitCodeOf(err), err)
		}
	}

	// 6. Existing directory argument appends sanitized defaultFilename inside allowed root.
	dirTarget, err := ResolveSafeOutputPath(mediaCache, cwd, mediaCache, "hello.png")
	if err != nil {
		t.Fatalf("directory target inside media cache failed: %v", err)
	}
	if filepath.Base(dirTarget) != "hello.png" {
		t.Fatalf("expected filename hello.png, got %s", dirTarget)
	}

	// 7. Active TG_AGENT_STATE_DIR secrets/ MUST be blocked even when cwd is TG_AGENT_STATE_DIR!
	customState := filepath.Join(base, "custom-state")
	customSecrets := filepath.Join(customState, "secrets")
	if err := os.MkdirAll(customSecrets, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TG_AGENT_STATE_DIR", customState)
	if _, err := ResolveSafeOutputPath(filepath.Join("secrets", "evil.bin"), customState, mediaCache, "f.bin"); tgerr.ExitCodeOf(err) != tgerr.ExitMediaLimit {
		t.Fatalf("expected ExitMediaLimit when writing into active TG_AGENT_STATE_DIR/secrets, got %v", err)
	}
}

func TestFileLockSharedAndExclusiveContention(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "state.lock")
	ctx := context.Background()

	// 1. Shared lock on non-existent file succeeds as no-op and does NOT create state.lock (read-only sandbox safety).
	noop, err := AcquireFileLock(ctx, lockPath, LockShared, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("LockShared on missing file failed: %v", err)
	}
	_ = noop.Unlock()
	if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
		t.Fatalf("LockShared must not create missing state.lock")
	}

	// 2. Acquire exclusive lock (creates state.lock), then release.
	ex1, err := AcquireFileLock(ctx, lockPath, LockExclusive, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("initial LockExclusive failed: %v", err)
	}

	// While ex1 is held, another LockExclusive MUST time out with ErrStateLockTimeout.
	if _, err := AcquireFileLock(ctx, lockPath, LockExclusive, 60*time.Millisecond); !stderrors.Is(err, tgerr.ErrStateLockTimeout) {
		t.Fatalf("expected ErrStateLockTimeout for competing exclusive lock, got %v", err)
	}
	// While ex1 is held, LockShared MUST also time out with ErrStateLockTimeout.
	if _, err := AcquireFileLock(ctx, lockPath, LockShared, 60*time.Millisecond); !stderrors.Is(err, tgerr.ErrStateLockTimeout) {
		t.Fatalf("expected ErrStateLockTimeout for shared lock under exclusive lock, got %v", err)
	}
	if err := ex1.Unlock(); err != nil {
		t.Fatalf("ex1.Unlock failed: %v", err)
	}
	// Idempotent double unlock.
	if err := ex1.Unlock(); err != nil {
		t.Fatalf("second ex1.Unlock failed: %v", err)
	}

	// 3. Multiple concurrent LockShared succeed simultaneously.
	sh1, err := AcquireFileLock(ctx, lockPath, LockShared, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("sh1 failed: %v", err)
	}
	sh2, err := AcquireFileLock(ctx, lockPath, LockShared, 200*time.Millisecond)
	if err != nil {
		_ = sh1.Unlock()
		t.Fatalf("concurrent sh2 failed: %v", err)
	}
	// While shared locks are held, LockExclusive MUST time out.
	if _, err := AcquireFileLock(ctx, lockPath, LockExclusive, 60*time.Millisecond); !stderrors.Is(err, tgerr.ErrStateLockTimeout) {
		t.Fatalf("expected ErrStateLockTimeout for exclusive lock while shared locks held, got %v", err)
	}
	_ = sh1.Unlock()
	_ = sh2.Unlock()

	// 4. After both shared locks unlock, LockExclusive succeeds immediately.
	ex2, err := AcquireFileLock(ctx, lockPath, LockExclusive, 200*time.Millisecond)
	if err != nil {
		t.Fatalf("ex2 after shared unlock failed: %v", err)
	}
	_ = ex2.Unlock()
}

func TestHasInteractiveConsoleDoesNotPanic(t *testing.T) {
	_ = HasInteractiveConsole()
}
