package wafpolicy

import (
	"fmt"
	"slices"
	"strings"
)

// ConfigVersion is the only configuration schema this package accepts. Config
// carries it so a manifest persisted by a different schema version is rejected
// instead of silently misread.
const ConfigVersion = 1

// Config is the wire form of the caller's WAF identification policy: the two
// status-code groups and the challenge-page features, all operator supplied.
// The package presets no numbers — an all-empty Config means "nothing can be
// confirmed", the same no-fence outcome as not configuring at all.
type Config struct {
	Version             int      `json:"version"`
	BlockedStatuses     []int    `json:"blocked_statuses"`
	RateLimitedStatuses []int    `json:"rate_limited_statuses"`
	ChallengeFeatures   []string `json:"challenge_features"`
	// SlowdownMS is the minimum interval between the slowed session's outbound
	// calls once a WAF is identified, in milliseconds. Zero (the absent
	// field's decode) means no slowdown — the package presets no number — and
	// a negative value is a configuration typo that Validate refuses.
	SlowdownMS int `json:"slowdown_ms,omitempty"`
}

// Validate checks every field against the closed rules and returns the
// Thresholds Evaluate consumes. The challenge features are validated here and
// passed through verbatim on the Config itself (substrings, leading and
// trailing spaces kept): the caller judges Challenge against them, and
// rewriting them here would desynchronize the check from the match. Errors
// name the offending field, runwindow-style: version, each status group, each
// feature.
func Validate(cfg Config) (Thresholds, error) {
	if cfg.Version != ConfigVersion {
		return Thresholds{}, fmt.Errorf("version: 不支持的配置版本 %d（仅支持 %d）", cfg.Version, ConfigVersion)
	}
	blocked, err := validateStatuses("blocked_statuses", cfg.BlockedStatuses)
	if err != nil {
		return Thresholds{}, err
	}
	rateLimited, err := validateStatuses("rate_limited_statuses", cfg.RateLimitedStatuses)
	if err != nil {
		return Thresholds{}, err
	}
	for i, feature := range cfg.ChallengeFeatures {
		if strings.TrimSpace(feature) == "" {
			return Thresholds{}, fmt.Errorf("challenge_features[%d]: 特征串不能为空白，收到 %q", i, feature)
		}
	}
	if cfg.SlowdownMS < 0 {
		return Thresholds{}, fmt.Errorf("slowdown_ms: 出站最小间隔不能为负数，收到 %d", cfg.SlowdownMS)
	}
	return Thresholds{
		BlockedStatuses:     blocked,
		RateLimitedStatuses: rateLimited,
	}, nil
}

// validateStatuses checks one group: every status must be a real HTTP status
// (100–599) and the group must not name one twice — a repeated entry is a
// configuration typo, not a preference. Overlap between the two groups is
// allowed on purpose: Evaluate's fixed priority (challenge > block >
// rate limit) already defines which verdict wins, so the caller can park a
// shared status in the group whose reason it wants reported.
func validateStatuses(field string, statuses []int) ([]int, error) {
	out := make([]int, 0, len(statuses))
	for _, status := range statuses {
		if status < 100 || status > 599 {
			return nil, fmt.Errorf("%s: 状态码 %d 不在 100–599 内", field, status)
		}
		if slices.Contains(out, status) {
			return nil, fmt.Errorf("%s: 状态码 %d 在同一组里出现两次", field, status)
		}
		out = append(out, status)
	}
	return out, nil
}
