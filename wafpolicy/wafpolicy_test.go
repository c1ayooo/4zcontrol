package wafpolicy

import (
	"sync"
	"testing"
	"time"
)

func TestEvaluateConfirmsBlockedStatusCode(t *testing.T) {
	verdict, reason := Evaluate(Detection{StatusCode: 403}, Thresholds{BlockedStatuses: []int{403}})
	if verdict != VerdictConfirmed || reason != ReasonBlocked {
		t.Fatalf("Evaluate = %s/%s, want confirmed/blocked", verdict, reason)
	}
}

func TestEvaluateConfirmsRateLimitedStatusCode(t *testing.T) {
	verdict, reason := Evaluate(Detection{StatusCode: 429}, Thresholds{RateLimitedStatuses: []int{429}})
	if verdict != VerdictConfirmed || reason != ReasonRateLimited {
		t.Fatalf("Evaluate = %s/%s, want confirmed/rate_limited", verdict, reason)
	}
}

func TestEvaluateChallengeTakesPriorityOverBlock(t *testing.T) {
	// A challenge page often arrives on a status code that would otherwise
	// read as a block; the more specific diagnosis must win.
	verdict, reason := Evaluate(
		Detection{StatusCode: 403, Challenge: true},
		Thresholds{BlockedStatuses: []int{403}})
	if verdict != VerdictConfirmed || reason != ReasonChallenge {
		t.Fatalf("Evaluate = %s/%s, want confirmed/challenge", verdict, reason)
	}
}

func TestEvaluateChallengeAloneConfirms(t *testing.T) {
	verdict, reason := Evaluate(Detection{Challenge: true}, Thresholds{})
	if verdict != VerdictConfirmed || reason != ReasonChallenge {
		t.Fatalf("Evaluate = %s/%s, want confirmed/challenge", verdict, reason)
	}
}

func TestEvaluateFingerprintOnlyIsSuspected(t *testing.T) {
	verdict, reason := Evaluate(Detection{Fingerprints: []string{"Cloudflare (Cloudflare, Inc.)"}}, Thresholds{})
	if verdict != VerdictSuspected || reason != ReasonNone {
		t.Fatalf("Evaluate = %s/%s, want suspected with no reason", verdict, reason)
	}
}

func TestEvaluateEmptyThresholdsNeverConfirmsByStatus(t *testing.T) {
	// The package presets no status codes: without caller thresholds a bare
	// 403 is not a confirmation.
	verdict, reason := Evaluate(Detection{StatusCode: 403}, Thresholds{})
	if verdict != VerdictNone || reason != ReasonNone {
		t.Fatalf("Evaluate = %s/%s, want none with no preset codes", verdict, reason)
	}
}

func TestEvaluateNoEvidenceIsNone(t *testing.T) {
	verdict, reason := Evaluate(Detection{}, Thresholds{})
	if verdict != VerdictNone || reason != ReasonNone {
		t.Fatalf("Evaluate = %s/%s, want none", verdict, reason)
	}
}

func TestVerdictAndReasonCodes(t *testing.T) {
	for _, tc := range []struct {
		value interface{ String() string }
		want  string
	}{
		{VerdictNone, "none"},
		{VerdictSuspected, "suspected"},
		{VerdictConfirmed, "confirmed"},
		{ReasonNone, ""},
		{ReasonBlocked, "blocked"},
		{ReasonChallenge, "challenge"},
		{ReasonRateLimited, "rate_limited"},
	} {
		if got := tc.value.String(); got != tc.want {
			t.Fatalf("String() = %q, want %q", got, tc.want)
		}
	}
}

func TestWaitAllowsFirstSendWithoutHistory(t *testing.T) {
	now := utc("2026-03-10T08:00:00Z")
	send, wait := Wait(time.Time{}, now, time.Minute)
	if !send || wait != 0 {
		t.Fatalf("first send = %v/%v, want true/0", send, wait)
	}
}

func TestWaitBlocksUntilFullIntervalElapsed(t *testing.T) {
	// The interval is a minimum: sending exactly at last+minInterval is
	// allowed, one nanosecond earlier is not.
	last := utc("2026-03-10T08:00:00Z")
	const interval = time.Minute
	if send, wait := Wait(last, last.Add(interval-time.Nanosecond), interval); send || wait != time.Nanosecond {
		t.Fatalf("just before interval = %v/%v, want false/%v", send, wait, time.Nanosecond)
	}
	if send, wait := Wait(last, last.Add(interval), interval); !send || wait != 0 {
		t.Fatalf("exactly at interval = %v/%v, want true/0", send, wait)
	}
}

func TestWaitAllowsAfterClockBackward(t *testing.T) {
	last := utc("2026-03-10T08:00:00Z")
	if send, wait := Wait(last, last.Add(-time.Second), time.Minute); !send || wait != 0 {
		t.Fatalf("clock moved backwards = %v/%v, want true/0", send, wait)
	}
}

func TestGateDisabledNeverRestricts(t *testing.T) {
	gate := NewGate(time.Minute)
	now := utc("2026-03-10T08:00:00Z")
	gate.MarkSent(now)
	if send, wait := gate.CanSend(now.Add(time.Second)); !send || wait != 0 {
		t.Fatalf("disabled gate = %v/%v, want true/0", send, wait)
	}
	if gate.Enabled() {
		t.Fatal("fresh gate reported enabled")
	}
}

func TestGateSpacesSendsByMinimumInterval(t *testing.T) {
	gate := NewGate(time.Minute)
	gate.Enable()
	now := utc("2026-03-10T08:00:00Z")
	if send, wait := gate.CanSend(now); !send || wait != 0 {
		t.Fatalf("enabled gate before first send = %v/%v, want true/0", send, wait)
	}
	gate.MarkSent(now)
	if send, wait := gate.CanSend(now.Add(30 * time.Second)); send || wait != 30*time.Second {
		t.Fatalf("mid-interval = %v/%v, want false/30s", send, wait)
	}
	if send, wait := gate.CanSend(now.Add(time.Minute)); !send || wait != 0 {
		t.Fatalf("at interval = %v/%v, want true/0", send, wait)
	}
	if !gate.Enabled() {
		t.Fatal("enabled gate lost its state")
	}
}

func TestGateEnablingTwiceKeepsTimeline(t *testing.T) {
	gate := NewGate(time.Minute)
	gate.Enable()
	now := utc("2026-03-10T08:00:00Z")
	gate.MarkSent(now)
	gate.Enable()
	if send, wait := gate.CanSend(now.Add(time.Second)); send || wait != 59*time.Second {
		t.Fatalf("re-enable cleared the timeline = %v/%v, want false/59s", send, wait)
	}
}

// 复现的失败（旧实现）：与上次发送同一时刻被判成「已等待」，共享一条时间线
// 的两次调用（父子会话）或粗粒度时钟上连续两次快速调用被同时放行，节流形同虚设。
// 同一时刻没有流逝任何时间，应等满整个间隔；只有时钟倒退才算已等待。
func TestWaitAtTheSameInstantWaitsTheFullInterval(t *testing.T) {
	last := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if send, wait := Wait(last, last, time.Minute); send || wait != time.Minute {
		t.Fatalf("a call at the last send's instant: send=%t wait=%v, want the full interval", send, wait)
	}
	if send, wait := Wait(last, last.Add(time.Nanosecond), time.Minute); send || wait != time.Minute-time.Nanosecond {
		t.Fatalf("a call one nanosecond later: send=%t wait=%v", send, wait)
	}
	if send, wait := Wait(last, last.Add(-time.Nanosecond), time.Minute); !send || wait != 0 {
		t.Fatalf("a clock that moved backwards: send=%t wait=%v, want admitted", send, wait)
	}
}

func TestGateConcurrentUseNeverReportsNegativeWait(t *testing.T) {
	gate := NewGate(time.Minute)
	gate.Enable()
	base := utc("2026-03-10T08:00:00Z")
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			at := base.Add(time.Duration(i) * 100 * time.Millisecond)
			if send, wait := gate.CanSend(at); wait < 0 {
				t.Errorf("CanSend returned negative wait %v", wait)
			} else if send {
				gate.MarkSent(at)
			}
		}(i)
	}
	wg.Wait()
}

func TestShouldPauseOnlyConfirmed(t *testing.T) {
	for _, tc := range []struct {
		verdict    Verdict
		reason     Reason
		wantPause  bool
		wantReason Reason
	}{
		{VerdictConfirmed, ReasonBlocked, true, ReasonBlocked},
		{VerdictConfirmed, ReasonChallenge, true, ReasonChallenge},
		{VerdictConfirmed, ReasonRateLimited, true, ReasonRateLimited},
		{VerdictSuspected, ReasonNone, false, ReasonNone},
		{VerdictNone, ReasonNone, false, ReasonNone},
	} {
		got := ShouldPause(tc.verdict, tc.reason)
		if got.Pause != tc.wantPause || got.Reason != tc.wantReason {
			t.Fatalf("ShouldPause(%s,%s) = %+v, want pause=%v reason=%s",
				tc.verdict, tc.reason, got, tc.wantPause, tc.wantReason)
		}
	}
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
