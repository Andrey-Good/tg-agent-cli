package timeparse

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tgerr "tg-agent-cli/internal/errors"
)

// BoundKind determines how minute-precision and ambiguous DST timestamps snap.
type BoundKind int

const (
	BoundFrom   BoundKind = iota // Minute snaps to :00; ambiguous fall-back DST picks earlier instant
	BoundTo                      // Minute snaps to :59; ambiguous fall-back DST picks later instant
	BoundAround                  // Minute snaps to :00; ambiguous fall-back DST picks earlier instant
)

var (
	fixedOffsetRe = regexp.MustCompile(`^([+-])(\d{2}):(\d{2})$`)
	relativeRe    = regexp.MustCompile(`^-(\d+)([smhd])$`)
)

// ParseTimezone parses --tz <IANA|±HH:MM|local|UTC> into a *time.Location.
func ParseTimezone(tz string) (*time.Location, error) {
	s := strings.TrimSpace(tz)
	if s == "" || strings.EqualFold(s, "local") {
		return time.Local, nil
	}
	if strings.EqualFold(s, "UTC") || strings.EqualFold(s, "Z") {
		return time.UTC, nil
	}
	if m := fixedOffsetRe.FindStringSubmatch(s); m != nil {
		sign := 1
		if m[1] == "-" {
			sign = -1
		}
		hours, _ := strconv.Atoi(m[2])
		mins, _ := strconv.Atoi(m[3])
		if hours > 14 || mins > 59 {
			return nil, tgerr.Usage(fmt.Sprintf("invalid timezone offset %q", tz))
		}
		offsetSec := sign * (hours*3600 + mins*60)
		return time.FixedZone(s, offsetSec), nil
	}
	loc, err := time.LoadLocation(s)
	if err != nil {
		return nil, tgerr.Usage(fmt.Sprintf("unknown timezone %q (expected IANA name, ±HH:MM, local, or UTC)", tz)).WithCause(err)
	}
	return loc, nil
}

// ParseTime parses a CLI timestamp in any frozen ICD §2.2 format:
//   - Relative: "-15m", "-2h", "-3d", "-30s"
//   - RFC3339 / RFC3339Nano
//   - "YYYY-MM-DD HH:MM:SS" or "YYYY-MM-DDTHH:MM:SS"
//   - "YYYY-MM-DD HH:MM" or "YYYY-MM-DDTHH:MM" (:00 for From/Around, :59 for To)
//   - "YYYY-MM-DD" (00:00:00 for From/Around, 23:59:59 for To)
//
// Enforces INV-HIST-02 conservative DST semantics for naive local times in IANA zones:
//   - Spring-forward nonexistent hour shifts forward to the first valid instant after the gap.
//   - Fall-back repeated (ambiguous) hour chooses the FIRST occurrence for BoundFrom/BoundAround
//     and the SECOND occurrence for BoundTo, so no messages are ever lost across DST transitions.
func ParseTime(raw string, loc *time.Location, kind BoundKind, now time.Time) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, tgerr.Usage("time argument cannot be empty")
	}

	// 1. Relative offset: -15m, -2h, -3d, -45s
	if m := relativeRe.FindStringSubmatch(s); m != nil {
		val, err := strconv.Atoi(m[1])
		if err != nil || val <= 0 {
			return time.Time{}, tgerr.Usage(fmt.Sprintf("invalid relative time %q", raw))
		}
		var dur time.Duration
		switch m[2] {
		case "s":
			dur = time.Duration(val) * time.Second
		case "m":
			dur = time.Duration(val) * time.Minute
		case "h":
			dur = time.Duration(val) * time.Hour
		case "d":
			dur = time.Duration(val) * 24 * time.Hour
		}
		return now.In(loc).Add(-dur), nil
	}

	// 2. Explicit RFC3339 / RFC3339Nano (already carries timezone offset)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.In(loc), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(loc), nil
	}

	// Normalize space/T separator for naive local timestamps.
	norm := strings.ReplaceAll(s, "T", " ")

	// 3. Full second precision: "YYYY-MM-DD HH:MM:SS"
	if t, err := time.Parse("2006-01-02 15:04:05", norm); err == nil {
		return resolveNaiveLocal(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), loc, kind), nil
	}

	// 4. Minute precision: "YYYY-MM-DD HH:MM" (BoundTo snaps to :59)
	if t, err := time.Parse("2006-01-02 15:04", norm); err == nil {
		sec := 0
		if kind == BoundTo {
			sec = 59
		}
		return resolveNaiveLocal(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), sec, loc, kind), nil
	}

	// 5. Date-only precision: "YYYY-MM-DD" (BoundTo snaps to 23:59:59)
	if t, err := time.Parse("2006-01-02", norm); err == nil {
		if kind == BoundTo {
			return resolveNaiveLocal(t.Year(), t.Month(), t.Day(), 23, 59, 59, loc, kind), nil
		}
		return resolveNaiveLocal(t.Year(), t.Month(), t.Day(), 0, 0, 0, loc, kind), nil
	}

	return time.Time{}, tgerr.Usage(fmt.Sprintf(
		"invalid time %q (expected YYYY-MM-DD, YYYY-MM-DD HH:MM[:SS], RFC3339, or relative -15m/-2h/-3d)", raw,
	))
}

// ParseWindow parses optional --from, --to, and --around strings and enforces ICD §2.2 & INV-HIST-02:
//   - --around cannot be combined with --from or --to -> ExitUsage
//   - --from > --to -> ExitUsage
func ParseWindow(fromStr, toStr, aroundStr string, loc *time.Location, now time.Time) (fromT, toT, aroundT *time.Time, err error) {
	hasFrom := strings.TrimSpace(fromStr) != ""
	hasTo := strings.TrimSpace(toStr) != ""
	hasAround := strings.TrimSpace(aroundStr) != ""

	if hasAround && (hasFrom || hasTo) {
		return nil, nil, nil, tgerr.Usage("--around cannot be combined with --from or --to")
	}

	if hasAround {
		t, err := ParseTime(aroundStr, loc, BoundAround, now)
		if err != nil {
			return nil, nil, nil, err
		}
		return nil, nil, &t, nil
	}

	if hasFrom {
		t, err := ParseTime(fromStr, loc, BoundFrom, now)
		if err != nil {
			return nil, nil, nil, err
		}
		fromT = &t
	}
	if hasTo {
		t, err := ParseTime(toStr, loc, BoundTo, now)
		if err != nil {
			return nil, nil, nil, err
		}
		toT = &t
	}
	if fromT != nil && toT != nil && fromT.After(*toT) {
		return nil, nil, nil, tgerr.Usage(fmt.Sprintf(
			"invalid time window: --from (%s) is after --to (%s)",
			fromT.Format(time.RFC3339), toT.Format(time.RFC3339),
		))
	}
	return fromT, toT, nil, nil
}

// resolveNaiveLocal resolves a wall-clock (Y,M,D,h,m,s) in loc with conservative DST rules:
//   - If wall-clock matches 2 distinct UTC instants (fall-back fold):
//       BoundFrom / BoundAround -> earlier instant (first occurrence)
//       BoundTo                 -> later instant (second occurrence)
//   - If wall-clock matches 0 UTC instants (spring-forward gap):
//       shifts forward to the first valid instant after the transition gap.
func resolveNaiveLocal(year int, month time.Month, day, hour, minute, sec int, loc *time.Location, kind BoundKind) time.Time {
	// Probe the candidate UTC instant corresponding to this wall clock +/- 26h in coarse offset steps
	// around Go's baseline time.Date result to find every exact wall-clock match (handles ±1h, ±30m, etc.).
	base := time.Date(year, month, day, hour, minute, sec, 0, loc)
	matchesWall := func(t time.Time) bool {
		lt := t.In(loc)
		return lt.Year() == year && lt.Month() == month && lt.Day() == day &&
			lt.Hour() == hour && lt.Minute() == minute && lt.Second() == sec
	}

	// Collect candidate offsets observed within [-24h, +24h] of base.
	offsets := make(map[int]struct{})
	for _, delta := range []time.Duration{-24 * time.Hour, -3 * time.Hour, -time.Hour, 0, time.Hour, 3 * time.Hour, 24 * time.Hour} {
		_, off := base.Add(delta).In(loc).Zone()
		offsets[off] = struct{}{}
	}

	wallUTC := time.Date(year, month, day, hour, minute, sec, 0, time.UTC)
	var valid []time.Time
	for off := range offsets {
		cand := time.Unix(wallUTC.Unix()-int64(off), 0).In(loc)
		if matchesWall(cand) {
			valid = append(valid, cand)
		}
	}

	if len(valid) == 1 {
		return valid[0]
	}
	if len(valid) >= 2 {
		earliest := valid[0]
		latest := valid[0]
		for _, c := range valid[1:] {
			if c.Before(earliest) {
				earliest = c
			}
			if c.After(latest) {
				latest = c
			}
		}
		if kind == BoundTo {
			return latest
		}
		return earliest
	}

	// Nonexistent spring-forward gap: find exact first valid instant after the transition.
	// Using the pre-gap offset (the larger negative / smaller positive offset before transition),
	// binary search for the transition boundary where offset jumps forward.
	minOff := 1 << 30
	maxOff := -(1 << 30)
	for off := range offsets {
		if off < minOff {
			minOff = off
		}
		if off > maxOff {
			maxOff = off
		}
	}
	// The nonexistent local time lies strictly between [wallUTC - maxOff, wallUTC - minOff].
	lo := wallUTC.Unix() - int64(maxOff)
	hi := wallUTC.Unix() - int64(minOff)
	if lo > hi {
		lo, hi = hi, lo
	}
	_, loOff := time.Unix(lo, 0).In(loc).Zone()
	// Find smallest unix second in [lo, hi] whose zone offset differs from loOff (i.e. post-transition instant).
	for lo < hi {
		mid := lo + (hi-lo)/2
		_, midOff := time.Unix(mid, 0).In(loc).Zone()
		if midOff == loOff {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return time.Unix(lo, 0).In(loc)
}

// ParseByteSize parses human-readable media size limits such as "50MB", "2GB", "512KB", "1048576".
func ParseByteSize(raw string) (int64, error) {
	s := strings.TrimSpace(strings.ToUpper(raw))
	if s == "" {
		return 0, tgerr.Usage("size cannot be empty")
	}
	type suffix struct {
		unit string
		mult int64
	}
	suffixes := []suffix{
		{"GIB", 1024 * 1024 * 1024},
		{"GB", 1024 * 1024 * 1024},
		{"MIB", 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KIB", 1024},
		{"KB", 1024},
		{"B", 1},
	}
	mult := int64(1)
	numPart := s
	for _, sf := range suffixes {
		if strings.HasSuffix(s, sf.unit) {
			numPart = strings.TrimSpace(strings.TrimSuffix(s, sf.unit))
			mult = sf.mult
			break
		}
	}
	if numPart == "" {
		return 0, tgerr.Usage(fmt.Sprintf("invalid byte size %q", raw))
	}
	f, err := strconv.ParseFloat(numPart, 64)
	if err != nil || f <= 0 {
		return 0, tgerr.Usage(fmt.Sprintf("invalid byte size %q", raw))
	}
	return int64(f * float64(mult)), nil
}
