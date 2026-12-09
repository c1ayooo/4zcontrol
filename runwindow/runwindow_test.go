package runwindow

import (
	"strings"
	"testing"
	"time"
)

func mustSchedule(t *testing.T, cfg Config) Schedule {
	t.Helper()
	schedule, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate(%+v): %v", cfg, err)
	}
	return schedule
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestValidateRejectsUnsupportedVersion(t *testing.T) {
	cfg := Config{Version: 2, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"}
	_, err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("Validate(%+v) error = %v, want field name version", cfg, err)
	}
}

func TestValidateRejectsUnusableTimeZone(t *testing.T) {
	for _, timeZone := range []string{"", "Local", "Test/Unknown"} {
		cfg := Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: timeZone}
		if _, err := Validate(cfg); err == nil || !strings.Contains(err.Error(), "time_zone") {
			t.Fatalf("Validate(time_zone=%q) error = %v, want field name time_zone", timeZone, err)
		}
	}
}

func TestValidateRejectsMalformedClockFields(t *testing.T) {
	for _, tc := range []struct {
		field string
		value string
	}{
		{"start_time", "9:00"},
		{"start_time", "24:00"},
		{"start_time", "12:60"},
		{"start_time", ""},
		{"pause_time", "8:0"},
		{"pause_time", "24:00"},
	} {
		cfg := Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"}
		switch tc.field {
		case "start_time":
			cfg.StartTime = tc.value
		case "pause_time":
			cfg.PauseTime = tc.value
		}
		if _, err := Validate(cfg); err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Fatalf("Validate(%s=%q) error = %v, want field name %s", tc.field, tc.value, err, tc.field)
		}
	}
}

func TestValidateRejectsEqualStartAndPause(t *testing.T) {
	cfg := Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "08:00", TimeZone: "UTC"}
	_, err := Validate(cfg)
	if err == nil || !strings.Contains(err.Error(), "start_time") || !strings.Contains(err.Error(), "pause_time") {
		t.Fatalf("Validate(%+v) error = %v, want both field names", cfg, err)
	}
}

func TestValidateAcceptsDisabledConfigWithValidFields(t *testing.T) {
	cfg := Config{Version: 1, Enabled: false, StartTime: "08:00", PauseTime: "22:00", TimeZone: "Asia/Shanghai"}
	schedule := mustSchedule(t, cfg)
	if schedule.Contains(utc("2026-03-10T12:00:00Z")) {
		t.Fatal("disabled schedule reported an open window")
	}
	if got := schedule.NextSwitch(utc("2026-03-10T12:00:00Z")); !got.IsZero() {
		t.Fatalf("disabled schedule NextSwitch = %v, want zero", got)
	}
}

func TestContainsIsHalfOpenOnNormalOrder(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	for _, tc := range []struct {
		at   string
		want bool
	}{
		{"2026-03-10T07:59:59Z", false},
		{"2026-03-10T08:00:00Z", true},
		{"2026-03-10T12:00:00Z", true},
		{"2026-03-10T21:59:59Z", true},
		{"2026-03-10T22:00:00Z", false},
	} {
		if got := schedule.Contains(utc(tc.at)); got != tc.want {
			t.Fatalf("Contains(%s) = %v, want %v", tc.at, got, tc.want)
		}
	}
}

func TestContainsCrossesMidnightWhenStartAfterPause(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "22:00", PauseTime: "06:00", TimeZone: "Asia/Shanghai"})
	for _, tc := range []struct {
		at   string
		want bool
	}{
		{"2026-03-10T13:59:59Z", false}, // 21:59:59 local
		{"2026-03-10T14:00:00Z", true},  // 22:00 local, window opens
		{"2026-03-10T16:00:00Z", true},  // 00:00 local next day
		{"2026-03-10T21:59:59Z", true},  // 05:59:59 local next day
		{"2026-03-10T22:00:00Z", false}, // 06:00 local next day, window closed
		{"2026-03-11T04:00:00Z", false}, // 12:00 local
	} {
		if got := schedule.Contains(utc(tc.at)); got != tc.want {
			t.Fatalf("Contains(%s) = %v, want %v", tc.at, got, tc.want)
		}
	}
}

func TestNextSwitchFlipsAtCloseAndNextStart(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	for _, tc := range []struct {
		at   string
		want string
	}{
		{"2026-03-10T07:00:00Z", "2026-03-10T08:00:00Z"},
		{"2026-03-10T08:00:00Z", "2026-03-10T22:00:00Z"},
		{"2026-03-10T10:00:00Z", "2026-03-10T22:00:00Z"},
		{"2026-03-10T22:00:00Z", "2026-03-11T08:00:00Z"},
		{"2026-03-10T23:00:00Z", "2026-03-11T08:00:00Z"},
	} {
		if got := schedule.NextSwitch(utc(tc.at)); got.Equal(utc(tc.want)) != true {
			t.Fatalf("NextSwitch(%s) = %v, want %v", tc.at, got, tc.want)
		}
	}
}

func TestNextSwitchCrossMidnightMorningClosesSameDay(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "22:00", PauseTime: "06:00", TimeZone: "Asia/Shanghai"})
	if got := schedule.NextSwitch(utc("2026-03-10T19:00:00Z")); !got.Equal(utc("2026-03-10T22:00:00Z")) {
		t.Fatalf("inside cross-midnight session NextSwitch = %v, want 06:00 local close", got)
	}
	if got := schedule.NextSwitch(utc("2026-03-11T04:00:00Z")); !got.Equal(utc("2026-03-11T14:00:00Z")) {
		t.Fatalf("outside cross-midnight session NextSwitch = %v, want 22:00 local open", got)
	}
}

func TestContainsPostponesStartBoundaryInSpringGap(t *testing.T) {
	// America/New_York 2026-03-08: local 02:00-03:00 does not exist; the
	// 02:30 boundary moves to 07:00Z (03:00 EDT), not to Go's backward
	// normalization at 06:30Z.
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "02:30", PauseTime: "04:00", TimeZone: "America/New_York"})
	if schedule.Contains(utc("2026-03-08T06:30:00Z")) {
		t.Fatal("gap-shifted 01:30 EST instant was taken as the boundary")
	}
	if !schedule.Contains(utc("2026-03-08T07:00:00Z")) {
		t.Fatal("first valid instant after the gap was not inside the window")
	}
	if schedule.Contains(utc("2026-03-08T08:00:00Z")) {
		t.Fatal("pause boundary did not close the window")
	}
	if got := schedule.NextSwitch(utc("2026-03-07T20:00:00Z")); !got.Equal(utc("2026-03-08T07:00:00Z")) {
		t.Fatalf("NextSwitch across the gap day = %v, want 07:00Z", got)
	}
}

func TestContainsPostponesPauseBoundaryInSpringGap(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "01:30", PauseTime: "02:30", TimeZone: "America/New_York"})
	if !schedule.Contains(utc("2026-03-08T06:45:00Z")) {
		t.Fatal("window before the gap must stay open")
	}
	if schedule.Contains(utc("2026-03-08T07:00:00Z")) {
		t.Fatal("pause boundary postponed into the gap did not close the window at the transition")
	}
	if got := schedule.NextSwitch(utc("2026-03-08T06:00:00Z")); !got.Equal(utc("2026-03-08T06:30:00Z")) {
		t.Fatalf("NextSwitch = %v, want the 06:30Z open", got)
	}
}

func TestGapEmptiedSessionSkipsToNextDay(t *testing.T) {
	// 2026-03-08 in America/New_York: both boundaries fall into the same gap
	// and the day's session collapses to nothing; the next flip is the next
	// day's open.
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "02:00", PauseTime: "02:30", TimeZone: "America/New_York"})
	if schedule.Contains(utc("2026-03-08T07:00:00Z")) {
		t.Fatal("emptied session reported an open window")
	}
	// 2026-03-09 is already on EDT (UTC-4), so the next open is 06:00Z.
	if got := schedule.NextSwitch(utc("2026-03-08T06:00:00Z")); !got.Equal(utc("2026-03-09T06:00:00Z")) {
		t.Fatalf("NextSwitch past emptied session = %v, want next day's 06:00Z open", got)
	}
}

func TestNextSwitchOverlapTakesFirstOccurrence(t *testing.T) {
	// America/New_York 2026-11-01: local 01:00-02:00 happens twice; the
	// 01:30 pause boundary closes at its first occurrence (05:30Z).
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "00:30", PauseTime: "01:30", TimeZone: "America/New_York"})
	if got := schedule.NextSwitch(utc("2026-11-01T04:45:00Z")); !got.Equal(utc("2026-11-01T05:30:00Z")) {
		t.Fatalf("NextSwitch in overlap = %v, want first occurrence 05:30Z", got)
	}
	if schedule.Contains(utc("2026-11-01T06:30:00Z")) {
		t.Fatal("second occurrence of the pause boundary reopened the window")
	}
}

func TestContainsOverlapWindowCoversBothOccurrences(t *testing.T) {
	// On the fall-back day the repeated hour runs on EST, so the window
	// [01:30, 03:00) local lasts until 08:00Z, one hour longer than usual.
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "01:30", PauseTime: "03:00", TimeZone: "America/New_York"})
	if !schedule.Contains(utc("2026-11-01T05:30:00Z")) {
		t.Fatal("window did not open at the first occurrence of the start boundary")
	}
	if !schedule.Contains(utc("2026-11-01T06:30:00Z")) {
		t.Fatal("second occurrence of wall 01:30 left the window")
	}
	if !schedule.Contains(utc("2026-11-01T07:00:00Z")) {
		t.Fatal("repeated hour on EST left the window")
	}
	if schedule.Contains(utc("2026-11-01T08:00:00Z")) {
		t.Fatal("pause boundary at wall 03:00 EST did not close the window")
	}
}
