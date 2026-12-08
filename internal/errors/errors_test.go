package errors

import (
	stderrors "errors"
	"fmt"
	"testing"
)

func TestExitCodesMatchFrozenICD(t *testing.T) {
	cases := []struct {
		name string
		got  int
		want int
	}{
		{"ExitOK", ExitOK, 0},
		{"ExitInternal", ExitInternal, 1},
		{"ExitUsage", ExitUsage, 2},
		{"ExitAuth", ExitAuth, 3},
		{"ExitNotFound", ExitNotFound, 4},
		{"ExitPolicyDenied", ExitPolicyDenied, 5},
		{"ExitWriteGate", ExitWriteGate, 6},
		{"ExitRateLimited", ExitRateLimited, 7},
		{"ExitMediaLimit", ExitMediaLimit, 8},
		{"ExitTTYRequired", ExitTTYRequired, 9},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}

func TestAppErrorUnwrapAndExitCodeOf(t *testing.T) {
	rootCause := stderrors.New("disk busy")
	err := StateLockTimeout("state.lock", rootCause)

	if got := ExitCodeOf(err); got != ExitInternal {
		t.Fatalf("ExitCodeOf(StateLockTimeout) = %d, want %d", got, ExitInternal)
	}
	if !stderrors.Is(err, ErrStateLockTimeout) {
		t.Fatalf("expected errors.Is(err, ErrStateLockTimeout) == true")
	}
	if !stderrors.Is(err, rootCause) {
		t.Fatalf("expected errors.Is(err, rootCause) == true")
	}

	wrapped := fmt.Errorf("outer: %w", DisallowedTLMethod("ModeRead", 0xdeadbeef, "upload.getFile"))
	if !stderrors.Is(wrapped, ErrDisallowedTLMethod) {
		t.Fatalf("expected wrapped error to match ErrDisallowedTLMethod")
	}
	if ExitCodeOf(wrapped) != ExitInternal {
		t.Fatalf("ExitCodeOf(wrapped) = %d, want %d", ExitCodeOf(wrapped), ExitInternal)
	}

	if ExitCodeOf(nil) != ExitOK {
		t.Fatalf("ExitCodeOf(nil) = %d, want 0", ExitCodeOf(nil))
	}
	if ExitCodeOf(stderrors.New("plain")) != ExitInternal {
		t.Fatalf("ExitCodeOf(plain) = %d, want 1", ExitCodeOf(stderrors.New("plain")))
	}
}

func TestConstructorsExitCodesAndSentinels(t *testing.T) {
	cases := []struct {
		err      error
		wantExit int
		sentinel error
	}{
		{Internal("boom", nil), ExitInternal, ErrInternal},
		{StateLockTimeout("x", nil), ExitInternal, ErrStateLockTimeout},
		{DisallowedTLMethod("ModeRead", 1, "m"), ExitInternal, ErrDisallowedTLMethod},
		{Usage("bad flag"), ExitUsage, ErrUsage},
		{AuthRequired("missing"), ExitAuth, ErrAuthRequired},
		{NotFound("no chat"), ExitNotFound, ErrNotFound},
		{PolicyDenied("denied"), ExitPolicyDenied, ErrPolicyDenied},
		{WriteGate("locked"), ExitWriteGate, ErrWriteGate},
		{RateLimited("flood", 90, true), ExitRateLimited, ErrRateLimited},
		{MediaLimit("too big"), ExitMediaLimit, ErrMediaLimit},
		{TTYRequired("no tty"), ExitTTYRequired, ErrTTYRequired},
	}
	for _, tc := range cases {
		if got := ExitCodeOf(tc.err); got != tc.wantExit {
			t.Errorf("%v: ExitCodeOf = %d, want %d", tc.err, got, tc.wantExit)
		}
		if !stderrors.Is(tc.err, tc.sentinel) {
			t.Errorf("%v: did not match sentinel %v", tc.err, tc.sentinel)
		}
	}
}
