package timeparse

import (
	"testing"
	"time"
	_ "time/tzdata" // Embed IANA tzdata so DST tests work identically on Windows without OS zoneinfo!

	tgerr "tg-agent-cli/internal/errors"
)

func TestParseTimezoneAndFixedOffsets(t *testing.T) {
	loc, err := ParseTimezone("+05:00")
	if err != nil {
		t.Fatalf("+05:00 failed: %v", err)
	}
	_, off := time.Date(2026, 12, 8, 12, 0, 0, 0, loc).Zone()
	if off != 5*3600 {
		t.Fatalf("expected +18000s, got %d", off)
	}

	locUTC, err := ParseTimezone("UTC")
	if err != nil || locUTC != time.UTC {
		t.Fatalf("UTC failed: %v %v", locUTC, err)
	}

	locNY, err := ParseTimezone("America/New_York")
	if err != nil || locNY == nil {
		t.Fatalf("America/New_York failed: %v", err)
	}

	if _, err := ParseTimezone("Mars/Olympus_Mons"); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on invalid tz, got %v", err)
	}
	if _, err := ParseTimezone("+25:00"); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on invalid offset, got %v", err)
	}
}

func TestWindowMinuteBoundsInversionAndRelative(t *testing.T) {
	loc, _ := ParseTimezone("+05:00")
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, loc)

	// Minute precision: --from snaps to :00, --to snaps to :59.
	fromT, toT, aroundT, err := ParseWindow("2026-12-08 14:30", "2026-12-08 14:45", "", loc, now)
	if err != nil {
		t.Fatalf("valid window failed: %v", err)
	}
	if aroundT != nil || fromT.Second() != 0 || toT.Second() != 59 {
		t.Fatalf("unexpected snapping: from=%s to=%s", fromT, toT)
	}

	// Same minute --from "14:30" --to "14:30" covers full minute [14:30:00, 14:30:59].
	f2, t2, _, err := ParseWindow("2026-12-08 14:30", "2026-12-08 14:30", "", loc, now)
	if err != nil || t2.Sub(*f2) != 59*time.Second {
		t.Fatalf("same-minute window = (%v, %v, %v)", f2, t2, err)
	}

	// Inverted --from > --to MUST return ExitUsage (2).
	if _, _, _, err := ParseWindow("2026-12-08 15:00", "2026-12-08 14:00", "", loc, now); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on --from > --to, got %v", err)
	}

	// --around combined with --from MUST return ExitUsage (2).
	if _, _, _, err := ParseWindow("2026-12-08 14:00", "", "2026-12-08 14:30", loc, now); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
		t.Fatalf("expected ExitUsage on --around + --from, got %v", err)
	}

	// Relative time "-2h"
	relFrom, _, _, err := ParseWindow("-2h", "", "", loc, now)
	if err != nil || !relFrom.Equal(now.Add(-2*time.Hour)) {
		t.Fatalf("relative -2h failed: got %v, err %v", relFrom, err)
	}
}

func TestConservativeDSTHandlingFallBackAndSpringForward(t *testing.T) {
	// 1. America/New_York fall-back DST on 2026-11-01: 01:30 occurs TWICE (EDT -04:00 and EST -05:00).
	ny, err := ParseTimezone("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, ny)

	fromT, err := ParseTime("2026-11-01 01:30", ny, BoundFrom, now)
	if err != nil {
		t.Fatal(err)
	}
	toT, err := ParseTime("2026-11-01 01:30", ny, BoundTo, now)
	if err != nil {
		t.Fatal(err)
	}
	_, fromOff := fromT.Zone()
	_, toOff := toT.Zone()
	if fromOff != -4*3600 {
		t.Fatalf("fall-back --from expected EDT (-04:00 = -14400), got %d (%s)", fromOff, fromT)
	}
	if toOff != -5*3600 {
		t.Fatalf("fall-back --to expected EST (-05:00 = -18000), got %d (%s)", toOff, toT)
	}
	// Window covers the full repeated hour + 59s = 3659s!
	if diff := toT.Sub(fromT); diff != 3659*time.Second {
		t.Fatalf("expected conservative fall-back span 3659s, got %s", diff)
	}

	// 2. Europe/Berlin fall-back DST on 2026-10-25: 02:15 occurs TWICE (CEST +02:00 and CET +01:00).
	berlin, err := ParseTimezone("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	bFrom, err := ParseTime("2026-10-25 02:15", berlin, BoundFrom, now)
	if err != nil {
		t.Fatal(err)
	}
	bTo, err := ParseTime("2026-10-25 02:15", berlin, BoundTo, now)
	if err != nil {
		t.Fatal(err)
	}
	_, bfOff := bFrom.Zone()
	_, btOff := bTo.Zone()
	if bfOff != 2*3600 || btOff != 1*3600 {
		t.Fatalf("Berlin fall-back offsets = (%d, %d), want (+7200, +3600)", bfOff, btOff)
	}

	// 3. America/New_York spring-forward DST on 2026-03-08: 02:30 DOES NOT EXIST (01:59:59 EST -> 03:00:00 EDT).
	springT, err := ParseTime("2026-03-08 02:30", ny, BoundFrom, now)
	if err != nil {
		t.Fatal(err)
	}
	_, spOff := springT.Zone()
	if spOff != -4*3600 || springT.Hour() != 3 || springT.Minute() != 0 || springT.Second() != 0 {
		t.Fatalf("spring-forward gap should snap to first valid instant 03:00:00 EDT, got %s", springT)
	}
}

func TestParseByteSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"50MB", 50 * 1024 * 1024},
		{"2GB", 2 * 1024 * 1024 * 1024},
		{"512KB", 512 * 1024},
		{"1024B", 1024},
		{"4096", 4096},
	}
	for _, tc := range cases {
		got, err := ParseByteSize(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseByteSize(%q) = (%d, %v), want (%d, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "0MB", "-5MB", "abc"} {
		if _, err := ParseByteSize(bad); tgerr.ExitCodeOf(err) != tgerr.ExitUsage {
			t.Errorf("ParseByteSize(%q) expected ExitUsage, got %v", bad, err)
		}
	}
}
