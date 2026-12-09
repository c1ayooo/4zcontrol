package wafpolicy

import (
	"strings"
	"testing"
)

// TestValidateAcceptsWellFormedConfig pins the happy path: a versioned config
// with any mix of groups and features validates, and the returned thresholds
// carry the status groups through so Evaluate never sees a second decode.
func TestValidateAcceptsWellFormedConfig(t *testing.T) {
	cfg := Config{
		Version:             ConfigVersion,
		BlockedStatuses:     []int{403},
		RateLimitedStatuses: []int{429},
		ChallengeFeatures:   []string{"Attention Required", "cf-mitigated"},
	}
	thresholds, err := Validate(cfg)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !equalInts(thresholds.BlockedStatuses, []int{403}) || !equalInts(thresholds.RateLimitedStatuses, []int{429}) {
		t.Fatalf("thresholds = %+v, want the two groups carried through", thresholds)
	}
	// an all-empty config is legal: it means "nothing can be confirmed", the
	// same no-fence outcome as not configuring at all
	thresholds, err = Validate(Config{Version: ConfigVersion})
	if err != nil {
		t.Fatalf("Validate(empty): %v", err)
	}
	if len(thresholds.BlockedStatuses) != 0 || len(thresholds.RateLimitedStatuses) != 0 {
		t.Fatalf("empty config thresholds = %+v, want empty", thresholds)
	}
}

// TestValidateRejectsBadConfig pins the field-named errors: a wrong version,
// an out-of-range status, a duplicate inside one group and a blank feature
// each refuse with the field named.
func TestValidateRejectsBadConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{
			name: "wrong version",
			cfg:  Config{Version: 2},
			want: "version",
		},
		{
			name: "zero version",
			cfg:  Config{},
			want: "version",
		},
		{
			name: "status below 100",
			cfg:  Config{Version: ConfigVersion, BlockedStatuses: []int{99}},
			want: "blocked_statuses",
		},
		{
			name: "status above 599",
			cfg:  Config{Version: ConfigVersion, RateLimitedStatuses: []int{600}},
			want: "rate_limited_statuses",
		},
		{
			name: "duplicate in one group",
			cfg:  Config{Version: ConfigVersion, BlockedStatuses: []int{403, 403}},
			want: "blocked_statuses",
		},
		{
			name: "blank feature",
			cfg:  Config{Version: ConfigVersion, ChallengeFeatures: []string{"  "}},
			want: "challenge_features",
		},
		{
			name: "empty feature string",
			cfg:  Config{Version: ConfigVersion, ChallengeFeatures: []string{"", "cf-mitigated"}},
			want: "challenge_features[0]",
		},
		{
			name: "negative slowdown",
			cfg:  Config{Version: ConfigVersion, SlowdownMS: -1},
			want: "slowdown_ms",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Validate(tc.cfg)
			if err == nil {
				t.Fatalf("Validate(%+v): want error", tc.cfg)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}

// TestValidateSlowdownZeroMeansOff pins the no-preset rule for the outbound
// slowdown interval: zero (the absent field's decode) is a legal config that
// means "no slowdown", not an error and not a default number; only a negative
// value is a configuration typo and refuses with the field named.
func TestValidateSlowdownZeroMeansOff(t *testing.T) {
	if _, err := Validate(Config{Version: ConfigVersion, SlowdownMS: 0}); err != nil {
		t.Fatalf("Validate(zero slowdown): %v", err)
	}
	if _, err := Validate(Config{Version: ConfigVersion, SlowdownMS: 2000}); err != nil {
		t.Fatalf("Validate(positive slowdown): %v", err)
	}
}

// TestValidateKeepsFeaturesVerbatim pins the pass-through rule: a feature with
// leading or trailing spaces is kept exactly as written — the caller matches
// substrings against the bytes it configured, and a silent trim would desync
// the check from the match.
func TestValidateKeepsFeaturesVerbatim(t *testing.T) {
	cfg := Config{
		Version:           ConfigVersion,
		ChallengeFeatures: []string{" Attention Required ", "请完成安全验证"},
	}
	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.ChallengeFeatures[0] != " Attention Required " {
		t.Fatalf("feature was rewritten to %q, want verbatim", cfg.ChallengeFeatures[0])
	}
}

// TestValidateOverlapBetweenGroupsIsAllowed pins the deliberate non-check:
// the same status in both groups is not an error — Evaluate's fixed priority
// (challenge > block > rate limit) defines which reason a shared status
// reports, so the caller may park 403 in blocked only and still know what
// happens.
func TestValidateOverlapBetweenGroupsIsAllowed(t *testing.T) {
	cfg := Config{
		Version:             ConfigVersion,
		BlockedStatuses:     []int{403},
		RateLimitedStatuses: []int{403, 429},
	}
	if _, err := Validate(cfg); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	v, reason := Evaluate(Detection{StatusCode: 403}, Thresholds{BlockedStatuses: []int{403}, RateLimitedStatuses: []int{403, 429}})
	if v != VerdictConfirmed || reason != ReasonBlocked {
		t.Fatalf("shared status verdict = %v/%v, want confirmed/blocked (priority decides)", v, reason)
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
