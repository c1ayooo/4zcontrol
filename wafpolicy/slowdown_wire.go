package wafpolicy

import (
	"encoding/json"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/anypb"
)

// The pacing payload a control plane attaches to the one turn it resumes after
// a confirmed WAF stop. It rides the turn request's own extensions (JSON in an
// Any, the harness convention), so no protocol message is added. Both sides
// import this package — the control plane encodes, the node extension decodes —
// so the wire format cannot drift and neither side re-declares it.
const SlowdownExtensionURL = "type.googleapis.com/4zrcin.WafSlowdown"

// SlowdownPayload paces one turn's outbound tool calls: the session keeps at
// least MinIntervalMS between one call's start and the next. The interval is
// the project's own Config.SlowdownMS — the node never presets a number, and a
// non-positive value means no pacing.
type SlowdownPayload struct {
	MinIntervalMS int `json:"min_interval_ms"`
}

// Interval is the payload's minimum interval; ok is false for a non-positive
// value, which means no pacing.
func (p SlowdownPayload) Interval() (interval time.Duration, ok bool) {
	if p.MinIntervalMS <= 0 {
		return 0, false
	}
	return time.Duration(p.MinIntervalMS) * time.Millisecond, true
}

// SlowdownExtension encodes the pacing payload for one turn.
func SlowdownExtension(minIntervalMS int) (*anypb.Any, error) {
	raw, err := json.Marshal(SlowdownPayload{MinIntervalMS: minIntervalMS})
	if err != nil {
		return nil, fmt.Errorf("wafpolicy: 出站减速载荷无法编码：%w", err)
	}
	return &anypb.Any{TypeUrl: SlowdownExtensionURL, Value: raw}, nil
}

// SlowdownFromExtensions decodes the pacing payload from a turn request's
// extensions. ok is false when it is absent or malformed — the caller answers
// both with "no pacing": a payload that cannot be read never throttles.
func SlowdownFromExtensions(extensions []*anypb.Any) (SlowdownPayload, bool) {
	var payload SlowdownPayload
	for _, extension := range extensions {
		if extension == nil || extension.GetTypeUrl() != SlowdownExtensionURL {
			continue
		}
		if err := json.Unmarshal(extension.GetValue(), &payload); err != nil {
			return SlowdownPayload{}, false
		}
		return payload, true
	}
	return SlowdownPayload{}, false
}
