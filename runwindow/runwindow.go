// Package runwindow judges a daily run window: whether a given instant falls
// inside it, and when the window next opens or closes. Time is supplied by
// the caller; the package never reads the clock, stores anything, or pauses
// work — it only answers the two questions above.
//
// Ported from ARTEX-Pro server/task_run_window.go and db/task_run_window.go
// by Autumn-27, licensed AGPL-3.0; this repository is distributed with 4zrcin
// under AGPL-3.0. The source keeps one-shot start/pause instants, a legacy
// daily-pause mode, and a Postgres-backed revision protocol; only the daily
// window judgment is carried here, reshaped as a pure library with an
// explicit enabled flag, a schema version, and a caller-supplied clock.
package runwindow

import (
	"fmt"
	"time"
	_ "time/tzdata" // keep IANA resolution working on bare containers
)

// FormatVersion is the only configuration schema this package accepts. Config
// carries it so settings persisted by a different schema version are rejected
// instead of silently misread.
const FormatVersion = 1

// Config is the wire form of a daily run window. Validate it into a Schedule
// before use.
type Config struct {
	Version   int    `json:"version"`
	Enabled   bool   `json:"enabled"`
	StartTime string `json:"start_time"` // daily open, HH:MM in TimeZone
	PauseTime string `json:"pause_time"` // daily close, HH:MM in TimeZone
	TimeZone  string `json:"time_zone"`  // IANA name; "Local" is rejected
}

// Schedule is a validated window. Construct it only via Validate; the zero
// value behaves like a disabled window.
type Schedule struct {
	cfg         Config
	startMinute int
	pauseMinute int
	loc         *time.Location
}

// Validate checks every field — including when Enabled is false, so an
// invalid window cannot survive by being stored disabled — and returns the
// parsed schedule. Errors name the offending field.
func Validate(cfg Config) (Schedule, error) {
	if cfg.Version != FormatVersion {
		return Schedule{}, fmt.Errorf("version: 不支持的配置版本 %d（仅支持 %d）", cfg.Version, FormatVersion)
	}
	if cfg.TimeZone == "" || cfg.TimeZone == "Local" || len(cfg.TimeZone) > 100 {
		return Schedule{}, fmt.Errorf("time_zone: 请填写明确的 IANA 时区名")
	}
	loc, err := time.LoadLocation(cfg.TimeZone)
	if err != nil {
		return Schedule{}, fmt.Errorf("time_zone: 无效的 IANA 时区名 %q", cfg.TimeZone)
	}
	start, err := parseClock(cfg.StartTime)
	if err != nil {
		return Schedule{}, fmt.Errorf("start_time: %v", err)
	}
	pause, err := parseClock(cfg.PauseTime)
	if err != nil {
		return Schedule{}, fmt.Errorf("pause_time: %v", err)
	}
	if start == pause {
		return Schedule{}, fmt.Errorf("start_time: 与 pause_time 相同的窗口无法判定进出，请改为不同时刻")
	}
	return Schedule{cfg: cfg, startMinute: start, pauseMinute: pause, loc: loc}, nil
}

// parseClock accepts only strict HH:MM. The round-trip check rejects unpadded
// spellings such as 9:00 that time.Parse would otherwise accept.
func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || t.Format("15:04") != s {
		return 0, fmt.Errorf("必须为 HH:MM（收到 %q）", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// Contains reports whether at falls inside the window. It answers the shape
// of the window only: a disabled window is treated as never containing any
// instant. To decide whether work may run at at — where a disabled window
// means unrestricted — use Allows.
func (s Schedule) Contains(at time.Time) bool {
	if !s.enabled() {
		return false
	}
	return s.allows(at)
}

// Allows reports whether work may run at at; it is the entry callers use for
// that question. A disabled window is unrestricted and always allows.
// An enabled window allows exactly the instants inside it.
func (s Schedule) Allows(at time.Time) bool {
	if !s.enabled() {
		return true
	}
	return s.allows(at)
}

// Enabled reports whether this schedule restricts anything. A stored-but
// disabled window (or the zero value) is not: callers arm it if they like,
// but Allows stays true and no transition can ever fire. It answers the
// caller's "is a window armed at all" without reaching into the config.
func (s Schedule) Enabled() bool {
	return s.enabled()
}

// allows is the shared window membership check for the two entries above.
// The window is half-open: the start instant is inside, the pause instant is
// outside. When the start is later than the pause the session crosses
// midnight into the next local day.
func (s Schedule) allows(at time.Time) bool {
	y, m, d := at.In(s.loc).Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, s.loc)
	// A cross-midnight session that is still open in the early morning began
	// on the previous local date; today's session covers the rest.
	return s.sessionContains(at, dayStart.AddDate(0, 0, -1)) || s.sessionContains(at, dayStart)
}

// NextSwitch returns the earliest instant after at at which the window state
// flips — entering or leaving. Boundary instants that DST wipes out are
// resolved by the documented policy before comparison, so a flip caused by a
// postponed boundary is still reported at the transition itself. It returns
// the zero time when the window is disabled.
func (s Schedule) NextSwitch(at time.Time) time.Time {
	if !s.enabled() {
		return time.Time{}
	}
	inside := s.Contains(at)
	y, m, d := at.In(s.loc).Date()
	dayStart := time.Date(y, m, d, 0, 0, 0, 0, s.loc)
	var candidates []time.Time
	// A daily cycle is shorter than two local days, so boundaries within
	// [-2, +2] days always contain the next flip.
	for offset := -2; offset <= 2; offset++ {
		day := dayStart.AddDate(0, 0, offset)
		candidates = append(candidates,
			resolveWall(s.loc, day, s.startMinute),
			resolveWall(s.loc, day, s.pauseMinute))
	}
	for _, c := range candidates {
		if c.After(at) && s.Contains(c) != inside {
			return c
		}
	}
	return time.Time{}
}

func (s Schedule) enabled() bool {
	return s.cfg.Enabled && s.loc != nil
}

// sessionContains checks the half-open session [open, close) whose start
// boundary sits on the local calendar date of startDay.
func (s Schedule) sessionContains(at, startDay time.Time) bool {
	closeDay := startDay
	if s.pauseMinute < s.startMinute {
		closeDay = startDay.AddDate(0, 0, 1)
	}
	open := resolveWall(s.loc, startDay, s.startMinute)
	close := resolveWall(s.loc, closeDay, s.pauseMinute)
	return !at.Before(open) && at.Before(close)
}

// resolveWall returns the instant on the local calendar date of day when the
// wall clock reaches minuteOfDay, applying the DST policy documented in
// docs/4zcontrol.md: a boundary inside a spring-forward gap moves to the
// first valid instant after the gap (the transition itself); an ambiguous
// boundary takes its first occurrence.
func resolveWall(loc *time.Location, day time.Time, minuteOfDay int) time.Time {
	y, m, d := day.In(loc).Date()
	h, mm := minuteOfDay/60, minuteOfDay%60
	cand := time.Date(y, m, d, h, mm, 0, 0, loc)
	if wallSeconds(cand) == minuteOfDay*60 {
		return firstOccurrence(loc, cand, y, m, d, h, mm)
	}
	// The requested wall time does not exist. Go normalizes gap times
	// backwards, so the first valid instant must be found directly: the
	// earliest moment of the day whose wall clock reaches the requested
	// time is exactly the gap-ending transition.
	return firstInstantWithWallAtLeast(loc, time.Date(y, m, d, 0, 0, 0, 0, loc), minuteOfDay*60)
}

func wallSeconds(t time.Time) int {
	h, m, sec := t.Clock()
	return h*3600 + m*60 + sec
}

// firstOccurrence resolves an ambiguous (repeated) wall time to its earlier
// instant. time.Date already picks deterministically; when the day before ran
// on a different offset and that offset also reproduces the requested wall
// time, that reconstruction is the first occurrence. A differing previous-day
// offset with a non-matching reconstruction means the wall time is unique
// (e.g. the first valid time after a gap), so the original candidate stands.
func firstOccurrence(loc *time.Location, cand time.Time, y int, m time.Month, d, h, mm int) time.Time {
	_, offNow := cand.Zone()
	_, offPrev := cand.Add(-24 * time.Hour).Zone()
	if offNow == offPrev {
		return cand
	}
	earlier := time.Date(y, m, d, h, mm, 0, 0, time.FixedZone("", offPrev))
	if wallSeconds(earlier.In(loc)) == wallSeconds(cand) && earlier.Before(cand) {
		return earlier
	}
	return cand
}

// firstInstantWithWallAtLeast binary-searches the earliest second of the
// local day whose wall clock reads at least want seconds. The caller only
// invokes it for a wall time inside a spring-forward gap, where the wall
// clock never decreases during the day, so the predicate flips exactly at the
// gap-ending transition.
func firstInstantWithWallAtLeast(loc *time.Location, dayStart time.Time, want int) time.Time {
	lo := dayStart.Unix()
	hi := dayStart.Add(24*time.Hour - time.Second).Unix()
	for lo < hi {
		mid := lo + (hi-lo)/2
		if wallSeconds(time.Unix(mid, 0).In(loc)) >= want {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return time.Unix(lo, 0).In(loc)
}
