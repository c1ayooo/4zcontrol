// Package llmfail classifies model-gateway failures and decides whether a
// failure class must pause project work. It outputs the class, the pause
// verdict, and reason codes; registering the pause, auditing it, and
// notifying anyone stay with the shell.
//
// The matching table is carried verbatim — needles and order — from the
// shell 4zrcin internal/api/provider_failure.go, which this package replaces
// as the single copy. The timeout class is new here: provider-side timeout
// signals sit after rate limiting and before the transient fallback. The
// pause pattern (one event per failure; never re-announce while the same
// failure continues) follows ARTEX-Pro server/task_llm_pause.go by Autumn-27,
// licensed AGPL-3.0; this repository is distributed with 4zrcin under
// AGPL-3.0.
package llmfail

import (
	"strings"
	"sync"
)

// Failure is the closed set of gateway failure classes.
type Failure int

const (
	// None means there is no failure to classify.
	None Failure = iota
	// Auth: the provider rejected the credential (401/403, invalid key,
	// unauthorized).
	Auth
	// Quota: the credential is valid but out of quota/balance.
	Quota
	// Rate: throttled (429, rate limit, overloaded). The key is good and
	// in-run retries usually absorb it.
	Rate
	// Timeout: the provider itself timed the request out (408, timeout,
	// deadline exceeded). Retrying on a dead provider only burns rounds, so
	// this class pauses like a credential rejection.
	Timeout
	// Transient: anything else that failed the turn (network, 5xx, harness
	// error). Retrying may help, so this class never pauses.
	Transient
)

func (f Failure) String() string {
	switch f {
	case Auth:
		return "auth"
	case Quota:
		return "quota"
	case Rate:
		return "rate"
	case Timeout:
		return "timeout"
	case Transient:
		return "transient"
	default:
		return "none"
	}
}

// Pauses reports whether the class must pause project work: credential
// rejection, exhausted quota and provider timeouts do; rate limits and
// transient errors do not.
func (f Failure) Pauses() bool {
	return f == Auth || f == Quota || f == Timeout
}

// rule is one table row. Order is fixed: exact provider codes before fuzzy
// words, auth before quota before rate before timeout.
type rule struct {
	class   Failure
	needles []string
}

// rules is the one table the classifier reads. Needles are lowercase; the
// harness format is `API error (<NNN>): <message>` and vendor bodies use the
// code names below.
var rules = []rule{
	{Auth, []string{
		"api error (401)", "api error (403)",
		"invalid_api_key", "invalid api key", "incorrect api key",
		"unauthorized", "authentication", "authentication_error",
		"permission denied", "invalid token",
	}},
	{Quota, []string{
		"api error (402)",
		"insufficient_quota", "insufficient quota",
		"insufficient_balance", "insufficient balance",
		"quota exceeded", "quota_exceeded", "billing", "credit balance",
		"payment required", "余额", "欠费",
		"额度已用尽", "额度用尽", "额度不足", "配额不足", "配额已用完",
	}},
	{Rate, []string{
		"api error (429)", "rate limit", "rate_limit", "too many requests",
		"overloaded", "overloaded_error",
	}},
	{Timeout, []string{
		"api error (408)", "timeout", "timed out", "deadline exceeded",
	}},
}

// ByName resolves a class by its String() name ("auth"/"quota"/"rate"/
// "timeout"/"transient"); ok is false for anything else. Callers that carry
// the class as a string across a process boundary use this instead of a
// local switch, so a new class needs one edit here and nowhere else.
func ByName(name string) (Failure, bool) {
	for _, f := range []Failure{None, Auth, Quota, Rate, Timeout, Transient} {
		if f.String() == name {
			return f, true
		}
	}
	return None, false
}

// Classify maps one provider error text to a failure class. Blank input means
// there is no failure to classify; unmatched failure text is transient. Only
// provider contract text belongs here — feeding the caller's own network
// errors would read as provider timeouts and wrongly pause the project.
func Classify(text string) Failure {
	lower := strings.ToLower(text)
	if strings.TrimSpace(lower) == "" {
		return None
	}
	for _, r := range rules {
		for _, needle := range r.needles {
			if strings.Contains(lower, needle) {
				return r.class
			}
		}
	}
	return Transient
}

// Dedupe collapses consecutive failures of one class into a single pause
// announcement. State survives until Reset, which the caller performs when
// work resumes. It is safe for concurrent use.
type Dedupe struct {
	mu   sync.Mutex
	last Failure
}

// NewDedupe returns a dedupe with no failure seen yet.
func NewDedupe() *Dedupe {
	return &Dedupe{last: None}
}

// ShouldAnnounce reports whether this failure must be announced as a pause.
// None never announces and leaves the state untouched, so an unclassified
// turn cannot silently reopen a continuing failure. Any failure updates the
// last-seen class, so interleaved classes each announce once; a pausing class
// announces only when it differs from the previous failure.
func (d *Dedupe) ShouldAnnounce(f Failure) bool {
	if f == None {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	announce := f.Pauses() && f != d.last
	d.last = f
	return announce
}

// Reset clears the dedupe state so the next pausing failure announces again.
// Call it when work resumes.
func (d *Dedupe) Reset() {
	d.mu.Lock()
	d.last = None
	d.mu.Unlock()
}
