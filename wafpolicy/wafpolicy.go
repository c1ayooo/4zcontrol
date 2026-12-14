// Package wafpolicy decides outbound pacing and intent-scoped pauses once a
// WAF is identified. It only ever slows traffic down or stops the one intent
// that hit a confirmed WAF; it never reroutes egress or alters fingerprints.
//
// Ported from ARTEX-Pro agent/task_egress_proxy.go (the WAF noise-reduction
// gate that serialises outbound requests behind a minimum interval) and
// agent/tools_wafw00f.go (the probe result shape behind the verdict model),
// by Autumn-27, licensed AGPL-3.0; this repository is distributed with 4zrcin
// under AGPL-3.0. Unlike the source, the minimum interval and the decision
// thresholds are caller supplied — the package presets no numbers — and the
// serialisation discipline itself stays with the caller; this package only
// computes.
package wafpolicy

import (
	"slices"
	"sync"
	"time"
)

// Verdict is the closed set of identification outcomes for one target.
type Verdict int

const (
	// VerdictNone: no WAF evidence.
	VerdictNone Verdict = iota
	// VerdictSuspected: a fingerprint probe matched, nothing conclusive yet.
	VerdictSuspected
	// VerdictConfirmed: the WAF answered with block, challenge or rate-limit
	// evidence.
	VerdictConfirmed
)

func (v Verdict) String() string {
	switch v {
	case VerdictSuspected:
		return "suspected"
	case VerdictConfirmed:
		return "confirmed"
	default:
		return "none"
	}
}

// Reason is the closed set of confirmation cause codes. It is only valid
// alongside VerdictConfirmed.
type Reason int

const (
	ReasonNone Reason = iota
	// ReasonBlocked: the WAF refused the request outright.
	ReasonBlocked
	// ReasonChallenge: the WAF served a challenge page.
	ReasonChallenge
	// ReasonRateLimited: the WAF throttled the request.
	ReasonRateLimited
)

func (r Reason) String() string {
	switch r {
	case ReasonBlocked:
		return "blocked"
	case ReasonChallenge:
		return "challenge"
	case ReasonRateLimited:
		return "rate_limited"
	default:
		return ""
	}
}

// Detection is one round of evidence about a target, gathered by the caller
// from fingerprint probes and responses.
type Detection struct {
	// Fingerprints holds the WAF names a fingerprint probe matched (wafw00f
	// and friends); empty means no fingerprint evidence.
	Fingerprints []string
	// StatusCode is the latest response status from the target; 0 means no
	// response.
	StatusCode int
	// Challenge marks a response that carries a challenge page, as judged by
	// the caller — page markers are target-specific, so the package does not
	// match them.
	Challenge bool
}

// Thresholds carries the caller's decision thresholds. The package presets no
// status codes: with an empty Thresholds only the challenge flag confirms.
type Thresholds struct {
	// BlockedStatuses are the response statuses the caller treats as an
	// outright block (e.g. 403).
	BlockedStatuses []int
	// RateLimitedStatuses are the response statuses the caller treats as
	// throttling (e.g. 429).
	RateLimitedStatuses []int
}

// Evaluate collapses one round of evidence into a verdict. Confirmation
// reasons are mutually exclusive with a fixed priority — challenge first,
// because a challenge page often arrives on a status code that would
// otherwise read as a block, then block, then rate limit — and the reason is
// only valid when the verdict is confirmed.
func Evaluate(d Detection, t Thresholds) (Verdict, Reason) {
	if d.Challenge {
		return VerdictConfirmed, ReasonChallenge
	}
	if slices.Contains(t.BlockedStatuses, d.StatusCode) {
		return VerdictConfirmed, ReasonBlocked
	}
	if slices.Contains(t.RateLimitedStatuses, d.StatusCode) {
		return VerdictConfirmed, ReasonRateLimited
	}
	if len(d.Fingerprints) > 0 {
		return VerdictSuspected, ReasonNone
	}
	return VerdictNone, ReasonNone
}

// Wait is the pure gate decision: given the instant the last outbound request
// went out, the current instant and the caller's minimum interval, it reports
// whether another request may go out now and how long to wait otherwise. The
// interval is a minimum: sending exactly at last+minInterval is allowed. A
// zero last means nothing has been sent yet, and a clock that moved backwards
// (now before last) counts as waited. The same instant as the last send has
// elapsed nothing, so it waits the full interval: two calls a coarse clock
// stamps alike — a parent and a child sharing a timeline, or two quick calls
// in a row — are still spaced.
func Wait(last, now time.Time, minInterval time.Duration) (bool, time.Duration) {
	if last.IsZero() || now.Before(last) {
		return true, 0
	}
	elapsed := now.Sub(last)
	if elapsed >= minInterval {
		return true, 0
	}
	return false, minInterval - elapsed
}

// Gate is the concurrency-safe companion to Wait: it remembers enablement and
// the last send instant so several callers share one timeline. Serialisation
// itself stays with the caller — hold your own lock around the send.
type Gate struct {
	mu          sync.Mutex
	minInterval time.Duration
	enabled     bool
	last        time.Time
}

// NewGate returns a disabled gate with the caller's minimum interval. A
// non-positive interval means no spacing beyond serialisation.
func NewGate(minInterval time.Duration) *Gate {
	return &Gate{minInterval: minInterval}
}

// Interval is the minimum interval the gate was built with, so a caller can
// tell whether a turn's payload still describes the gate it is holding.
func (g *Gate) Interval() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.minInterval
}

// Enable turns the gate on once a WAF is identified (suspected or
// confirmed). Re-enabling an enabled gate keeps its timeline.
func (g *Gate) Enable() {
	g.mu.Lock()
	g.enabled = true
	g.mu.Unlock()
}

// Enabled reports whether the gate restricts outbound pacing.
func (g *Gate) Enabled() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.enabled
}

// CanSend applies Wait against the gate's own last-send instant. A disabled
// gate always allows.
func (g *Gate) CanSend(now time.Time) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enabled {
		return true, 0
	}
	return Wait(g.last, now, g.minInterval)
}

// MarkSent records a send so the next CanSend waits from here.
func (g *Gate) MarkSent(now time.Time) {
	g.mu.Lock()
	g.last = now
	g.mu.Unlock()
}

// Decision is the pause judgment. Scope is fixed by design: one confirmed
// verdict pauses only the intent that hit it, and performing the pause,
// registering it and auditing it stay with the caller.
type Decision struct {
	Pause  bool
	Reason Reason // valid only when Pause is true
}

// ShouldPause pauses on confirmed identifications only. A suspected verdict
// slows outbound traffic through the gate but never pauses.
func ShouldPause(v Verdict, r Reason) Decision {
	if v == VerdictConfirmed {
		return Decision{Pause: true, Reason: r}
	}
	return Decision{}
}
