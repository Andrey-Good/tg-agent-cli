package errors

import (
	stderrors "errors"
	"fmt"
)

// Deterministic CLI exit codes frozen in docs/architecture/03-cli-and-policy-icd.md §4.1.
const (
	ExitOK           = 0
	ExitInternal     = 1
	ExitUsage        = 2
	ExitAuth         = 3
	ExitNotFound     = 4
	ExitPolicyDenied = 5
	ExitWriteGate    = 6
	ExitRateLimited  = 7
	ExitMediaLimit   = 8
	ExitTTYRequired  = 9

	// Compatibility aliases.
	ExitError       = ExitInternal
	ExitWriteLocked = ExitWriteGate
	ExitIO          = ExitMediaLimit
)

// Symbolic error codes matching the frozen ICD.
const (
	CodeOK                 = "OK"
	CodeInternal           = "E_INTERNAL"
	CodeStateLockTimeout   = "E_STATE_LOCK_TIMEOUT"
	CodeDisallowedTLMethod = "E_DISALLOWED_TL_METHOD"
	CodeUsage              = "E_USAGE"
	CodeAuthRequired       = "E_AUTH_REQUIRED"
	CodeNotFound           = "E_NOT_FOUND"
	CodePolicyDenied       = "E_POLICY_DENIED"
	CodeWriteGate          = "E_WRITE_GATE"
	CodeRateLimited        = "E_RATE_LIMITED"
	CodeMediaLimit         = "E_MEDIA_LIMIT"
	CodeTTYRequired        = "E_TTY_REQUIRED"
)

// Sentinel errors for errors.Is checks across packages.
var (
	ErrInternal           = stderrors.New(CodeInternal)
	ErrStateLockTimeout   = stderrors.New(CodeStateLockTimeout)
	ErrDisallowedTLMethod = stderrors.New(CodeDisallowedTLMethod)
	ErrUsage              = stderrors.New(CodeUsage)
	ErrAuthRequired       = stderrors.New(CodeAuthRequired)
	ErrNotFound           = stderrors.New(CodeNotFound)
	ErrPolicyDenied       = stderrors.New(CodePolicyDenied)
	ErrWriteGate          = stderrors.New(CodeWriteGate)
	ErrRateLimited        = stderrors.New(CodeRateLimited)
	ErrMediaLimit         = stderrors.New(CodeMediaLimit)
	ErrTTYRequired        = stderrors.New(CodeTTYRequired)
)

// AppError is the structured error carried through the CLI and serialized on --json failures.
type AppError struct {
	ExitCode      int            `json:"exit_code"`
	Code          string         `json:"code"`
	Message       string         `json:"message"`
	Hint          string         `json:"hint,omitempty"`
	RetryAfterSec int            `json:"retry_after_sec,omitempty"`
	Partial       bool           `json:"partial,omitempty"`
	Details       map[string]any `json:"details,omitempty"`
	Cause         error          `json:"-"`
	Sentinel      error          `json:"-"`
}

func (e *AppError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Code, e.Cause)
	}
	return e.Code
}

// Unwrap supports both Sentinel matching and underlying cause inspection via errors.Is / errors.As.
func (e *AppError) Unwrap() []error {
	if e == nil {
		return nil
	}
	var errs []error
	if e.Sentinel != nil {
		errs = append(errs, e.Sentinel)
	}
	if e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}

// WithHint attaches an actionable remediation hint.
func (e *AppError) WithHint(hint string) *AppError {
	e.Hint = hint
	return e
}

// WithDetail attaches structured metadata for JSON output.
func (e *AppError) WithDetail(key string, val any) *AppError {
	if e.Details == nil {
		e.Details = make(map[string]any)
	}
	e.Details[key] = val
	return e
}

// WithCause attaches an underlying error while preserving exit code and sentinel.
func (e *AppError) WithCause(err error) *AppError {
	e.Cause = err
	return e
}

func Internal(msg string, cause error) *AppError {
	return &AppError{
		ExitCode: ExitInternal,
		Code:     CodeInternal,
		Message:  msg,
		Cause:    cause,
		Sentinel: ErrInternal,
	}
}

func StateLockTimeout(path string, cause error) *AppError {
	return &AppError{
		ExitCode: ExitInternal,
		Code:     CodeStateLockTimeout,
		Message:  fmt.Sprintf("timed out waiting for state lock %q", path),
		Hint:     "another tg process is writing state; retry the command or increase --timeout",
		Cause:    cause,
		Sentinel: ErrStateLockTimeout,
	}
}

func DisallowedTLMethod(mode string, typeID uint32, methodName string) *AppError {
	return &AppError{
		ExitCode: ExitInternal,
		Code:     CodeDisallowedTLMethod,
		Message:  fmt.Sprintf("TL method %s (0x%08x) is disallowed in invoker mode %s", methodName, typeID, mode),
		Sentinel: ErrDisallowedTLMethod,
		Details: map[string]any{
			"mode":        mode,
			"type_id":     fmt.Sprintf("0x%08x", typeID),
			"method_name": methodName,
		},
	}
}

func Usage(msg string) *AppError {
	return &AppError{
		ExitCode: ExitUsage,
		Code:     CodeUsage,
		Message:  msg,
		Sentinel: ErrUsage,
	}
}

func AuthRequired(msg string) *AppError {
	return &AppError{
		ExitCode: ExitAuth,
		Code:     CodeAuthRequired,
		Message:  msg,
		Hint:     "run 'tg auth login --qr' in an interactive console",
		Sentinel: ErrAuthRequired,
	}
}

func NotFound(msg string) *AppError {
	return &AppError{
		ExitCode: ExitNotFound,
		Code:     CodeNotFound,
		Message:  msg,
		Sentinel: ErrNotFound,
	}
}

func PolicyDenied(msg string) *AppError {
	return &AppError{
		ExitCode: ExitPolicyDenied,
		Code:     CodePolicyDenied,
		Message:  msg,
		Sentinel: ErrPolicyDenied,
	}
}

func WriteGate(msg string) *AppError {
	return &AppError{
		ExitCode: ExitWriteGate,
		Code:     CodeWriteGate,
		Message:  msg,
		Sentinel: ErrWriteGate,
	}
}

func RateLimited(msg string, retryAfterSec int, partial bool) *AppError {
	return &AppError{
		ExitCode:      ExitRateLimited,
		Code:          CodeRateLimited,
		Message:       msg,
		RetryAfterSec: retryAfterSec,
		Partial:       partial,
		Sentinel:      ErrRateLimited,
	}
}

func MediaLimit(msg string) *AppError {
	return &AppError{
		ExitCode: ExitMediaLimit,
		Code:     CodeMediaLimit,
		Message:  msg,
		Sentinel: ErrMediaLimit,
	}
}

func TTYRequired(msg string) *AppError {
	return &AppError{
		ExitCode: ExitTTYRequired,
		Code:     CodeTTYRequired,
		Message:  msg,
		Hint:     "run this command manually in an interactive Windows console / terminal",
		Sentinel: ErrTTYRequired,
	}
}

// AsAppError extracts an *AppError or wraps any plain error as ExitInternal.
func AsAppError(err error) *AppError {
	if err == nil {
		return nil
	}
	var ae *AppError
	if stderrors.As(err, &ae) {
		return ae
	}
	return Internal(err.Error(), err)
}

// ExitCodeOf returns the deterministic CLI exit code for err.
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	return AsAppError(err).ExitCode
}
