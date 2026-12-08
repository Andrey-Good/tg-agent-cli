package winsec

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	tgerr "tg-agent-cli/internal/errors"
)

// DefaultStateDir returns %LOCALAPPDATA%\tg-agent-cli on Windows or ~/.config/tg-agent-cli on POSIX.
func DefaultStateDir() (string, error) {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "tg-agent-cli"), nil
		}
	}
	if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
		return filepath.Join(cfg, "tg-agent-cli"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", tgerr.Internal("cannot determine state directory", err)
	}
	return filepath.Join(home, ".config", "tg-agent-cli"), nil
}

// DefaultSecretsDir returns the isolated secrets subdirectory for session.dpapi.
func DefaultSecretsDir() (string, error) {
	stateDir, err := DefaultStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(stateDir, "secrets"), nil
}

// DefaultMediaCacheDir returns the non-secret media cache directory readable by agent tools.
// Windows: %LOCALAPPDATA%\Temp\tg-agent-media
// POSIX:   ${XDG_CACHE_HOME:-~/.cache}/tg-agent-cli/media
func DefaultMediaCacheDir() (string, error) {
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "Temp", "tg-agent-media"), nil
		}
		return filepath.Join(os.TempDir(), "tg-agent-media"), nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "tg-agent-cli", "media"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", tgerr.Internal("cannot determine media cache directory", err)
	}
	return filepath.Join(home, ".cache", "tg-agent-cli", "media"), nil
}

// DefaultHardenedPolicyDir returns %ProgramData%\tg-agent-cli on Windows or /etc/tg-agent-cli on POSIX.
func DefaultHardenedPolicyDir() string {
	if runtime.GOOS == "windows" {
		if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
			return filepath.Join(pd, "tg-agent-cli")
		}
		return `C:\ProgramData\tg-agent-cli`
	}
	return "/etc/tg-agent-cli"
}

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizeFilename converts an untrusted Telegram filename into a safe single-component filename.
func SanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "file.bin"
	}
	// Strip any path prefix from both POSIX and Windows separators.
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}

	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == '<' || r == '>' || r == ':' || r == '"' || r == '/' || r == '\\' || r == '|' || r == '?' || r == '*':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.Trim(b.String(), ". ")
	if clean == "" || clean == "." || clean == ".." {
		return "file.bin"
	}

	// Guard against Windows reserved DOS device names (CON, NUL.txt, etc.).
	base := clean
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	if _, reserved := windowsReservedNames[strings.ToUpper(base)]; reserved {
		clean = "_" + clean
	}

	// Cap filename length to keep paths well below MAX_PATH.
	runes := []rune(clean)
	if len(runes) > 120 {
		ext := filepath.Ext(clean)
		if len([]rune(ext)) > 20 {
			ext = ""
		}
		keep := 120 - len([]rune(ext))
		if keep < 1 {
			keep = 120
			ext = ""
		}
		clean = string(runes[:keep]) + ext
	}
	return clean
}

// ResolveSafeOutputPath validates --out path confinement per INV-MEDIA-01.
// The resolved target must stay strictly inside cwd OR mediaCacheDir, must not use
// NTFS ADS/device syntax, must not traverse symlinks outside those roots, and must not already exist.
func ResolveSafeOutputPath(outArg, cwd, mediaCacheDir, defaultFilename string) (string, error) {
	safeDefault := SanitizeFilename(defaultFilename)
	if strings.TrimSpace(mediaCacheDir) == "" {
		var err error
		mediaCacheDir, err = DefaultMediaCacheDir()
		if err != nil {
			return "", err
		}
	}
	if strings.TrimSpace(cwd) == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", tgerr.MediaLimit("cannot determine working directory").WithCause(err)
		}
	}

	canonCWD, err := canonicalizeRoot(cwd)
	if err != nil {
		return "", tgerr.MediaLimit("cannot canonicalize working directory").WithCause(err)
	}
	canonMedia, err := canonicalizeRoot(mediaCacheDir)
	if err != nil {
		return "", tgerr.MediaLimit("cannot canonicalize media cache directory").WithCause(err)
	}

	var rawTarget string
	if strings.TrimSpace(outArg) == "" {
		rawTarget = filepath.Join(canonMedia, safeDefault)
	} else {
		if err := validateRawOutArg(outArg); err != nil {
			return "", err
		}
		trimmed := strings.TrimSpace(outArg)
		endsWithSep := strings.HasSuffix(trimmed, "/") || strings.HasSuffix(trimmed, `\`)
		if filepath.IsAbs(trimmed) {
			rawTarget = filepath.Clean(trimmed)
		} else {
			rawTarget = filepath.Clean(filepath.Join(canonCWD, trimmed))
		}
		if endsWithSep {
			rawTarget = filepath.Join(rawTarget, safeDefault)
		} else if info, statErr := os.Lstat(rawTarget); statErr == nil {
			if info.IsDir() {
				rawTarget = filepath.Join(rawTarget, safeDefault)
			} else {
				return "", tgerr.MediaLimit(fmt.Sprintf("output file already exists: %s (create-only, overwrite forbidden)", rawTarget))
			}
		}
	}

	canonTarget, err := canonicalizeTarget(rawTarget)
	if err != nil {
		return "", tgerr.MediaLimit("failed to resolve output path").WithCause(err)
	}

	// Refuse writing directly into secrets directory (both default AND active TG_AGENT_STATE_DIR).
	var protectedDirs []string
	if secretsDir, sErr := DefaultSecretsDir(); sErr == nil {
		protectedDirs = append(protectedDirs, secretsDir)
	}
	if activeState := strings.TrimSpace(os.Getenv("TG_AGENT_STATE_DIR")); activeState != "" {
		protectedDirs = append(protectedDirs, filepath.Join(activeState, "secrets"))
	}
	for _, secDir := range protectedDirs {
		if canonSecrets, cErr := canonicalizeRoot(secDir); cErr == nil {
			if isPathWithin(canonTarget, canonSecrets) {
				return "", tgerr.MediaLimit("refusing to write media inside secrets directory")
			}
		}
	}

	if !isPathWithin(canonTarget, canonCWD) && !isPathWithin(canonTarget, canonMedia) {
		return "", tgerr.MediaLimit(fmt.Sprintf(
			"output path %q escapes allowed roots (workspace %q or media cache %q)",
			outArg, canonCWD, canonMedia,
		))
	}

	// Final existence check (also catches dangling symlinks via Lstat).
	if _, err := os.Lstat(canonTarget); err == nil {
		return "", tgerr.MediaLimit(fmt.Sprintf("output file already exists: %s (create-only, overwrite forbidden)", canonTarget))
	}

	return canonTarget, nil
}

// CreateExclusiveFile creates a brand-new file using O_WRONLY|O_CREATE|O_EXCL (Win32 CREATE_NEW).
// Existing files are never overwritten and return ExitMediaLimit (exit code 8).
func CreateExclusiveFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, tgerr.MediaLimit("failed to create output directory").WithCause(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			return nil, tgerr.MediaLimit(fmt.Sprintf("output file already exists: %s (O_EXCL)", path)).WithCause(err)
		}
		return nil, tgerr.MediaLimit(fmt.Sprintf("failed to create output file %s", path)).WithCause(err)
	}
	return f, nil
}

func validateRawOutArg(outArg string) error {
	if strings.ContainsRune(outArg, 0) {
		return tgerr.MediaLimit("output path contains NUL byte")
	}
	trimmed := strings.TrimSpace(outArg)
	// Reject UNC / Win32 device prefixes (\\server\share, \\.\, \\?\, //server/share).
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `//`) {
		return tgerr.MediaLimit("UNC and device paths are disallowed for --out")
	}
	// Reject NTFS ADS syntax (colons anywhere except Windows drive letter index 1).
	if runtime.GOOS == "windows" {
		check := trimmed
		if len(check) >= 2 && check[1] == ':' && isASCIIAlpha(check[0]) {
			check = check[2:]
		}
		if strings.ContainsRune(check, ':') {
			return tgerr.MediaLimit("NTFS alternate data stream syntax (':') is disallowed in --out")
		}
	}
	return nil
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func canonicalizeRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return canonicalizeTarget(abs)
}

// canonicalizeTarget resolves symlinks on the deepest existing ancestor and appends
// the remaining clean relative segments.
func canonicalizeTarget(target string) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	var tail []string
	cur := abs
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			res := filepath.Clean(resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				res = filepath.Join(res, tail[i])
			}
			return res, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// Reached filesystem root without finding existing directory.
			return abs, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// isPathWithin reports whether target is strictly inside root (or equal to root).
func isPathWithin(target, root string) bool {
	t := filepath.Clean(target)
	r := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		t = strings.ToLower(t)
		r = strings.ToLower(r)
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}
