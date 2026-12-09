package runwindow

import (
	"testing"
)

func TestAllowsOnDisabledWindowIsAlwaysTrue(t *testing.T) {
	// A disabled window means unrestricted: it must never read as "outside
	// the window", or callers would judge a disabled project as unable to
	// run all day.
	schedule := mustSchedule(t, Config{Version: 1, Enabled: false, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	for _, at := range []string{
		"2026-03-10T06:00:00Z",
		"2026-03-10T08:00:00Z",
		"2026-03-10T12:00:00Z",
		"2026-03-10T22:00:00Z",
		"2026-03-10T23:00:00Z",
	} {
		if !schedule.Allows(utc(at)) {
			t.Fatalf("Allows(%s) = false on a disabled window, want true", at)
		}
	}
	if got := schedule.NextSwitch(utc("2026-03-10T12:00:00Z")); !got.IsZero() {
		t.Fatalf("disabled window NextSwitch = %v, want zero", got)
	}
}

func TestAllowsMatchesContainsAtBoundariesWhenEnabled(t *testing.T) {
	schedule := mustSchedule(t, Config{Version: 1, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	for _, tc := range []struct {
		at     string
		inside bool
	}{
		{"2026-03-10T07:59:59Z", false},
		{"2026-03-10T08:00:00Z", true},
		{"2026-03-10T12:00:00Z", true},
		{"2026-03-10T21:59:59Z", true},
		{"2026-03-10T22:00:00Z", false},
	} {
		at := utc(tc.at)
		if got, want := schedule.Allows(at), schedule.Contains(at); got != want || got != tc.inside {
			t.Fatalf("Allows(%s) = %v, Contains = %v, want both %v", tc.at, got, want, tc.inside)
		}
	}
}

func TestEnabledReportsWhetherTheWindowRestricts(t *testing.T) {
	enabled := mustSchedule(t, Config{Version: FormatVersion, Enabled: true, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	if !enabled.Enabled() {
		t.Fatal("enabled schedule reported not enabled")
	}
	disabled := mustSchedule(t, Config{Version: FormatVersion, Enabled: false, StartTime: "08:00", PauseTime: "22:00", TimeZone: "UTC"})
	if disabled.Enabled() {
		t.Fatal("disabled schedule reported enabled")
	}
	var zero Schedule
	if zero.Enabled() {
		t.Fatal("zero schedule reported enabled")
	}
}
