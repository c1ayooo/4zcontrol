package wafpolicy

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/anypb"
)

// The wire format is pinned byte for byte: the control plane and the node
// extension both import this package, and a harness built from either side
// must read what the other wrote.
func TestSlowdownExtensionWireFormat(t *testing.T) {
	extension, err := SlowdownExtension(1500)
	if err != nil {
		t.Fatal(err)
	}
	if extension.GetTypeUrl() != "type.googleapis.com/4zrcin.WafSlowdown" {
		t.Fatalf("type URL = %q", extension.GetTypeUrl())
	}
	if string(extension.GetValue()) != `{"min_interval_ms":1500}` {
		t.Fatalf("value = %s", extension.GetValue())
	}

	payload, ok := SlowdownFromExtensions([]*anypb.Any{
		{TypeUrl: "type.googleapis.com/cyber.agent.AgentRunOptions"},
		extension,
	})
	if !ok || payload.MinIntervalMS != 1500 {
		t.Fatalf("decoded %+v ok=%t", payload, ok)
	}
	interval, paced := payload.Interval()
	if !paced || interval != 1500*time.Millisecond {
		t.Fatalf("interval = %v paced=%t", interval, paced)
	}
}

// A payload that is absent, foreign or unreadable is "no pacing", and so is a
// non-positive interval: nothing here ever throttles on a value it could not
// make sense of.
func TestSlowdownFromExtensionsAnswersNoPacing(t *testing.T) {
	other := &anypb.Any{TypeUrl: "type.googleapis.com/other.Payload", Value: []byte(`{"min_interval_ms":5}`)}
	zero, _ := SlowdownExtension(0)
	negative, _ := SlowdownExtension(-3)
	for name, extensions := range map[string][]*anypb.Any{
		"nil":       nil,
		"empty":     {},
		"nil entry": {nil},
		"foreign":   {other},
		"malformed": {{TypeUrl: SlowdownExtensionURL, Value: []byte(`{"min_interval_ms":`)}},
	} {
		if payload, ok := SlowdownFromExtensions(extensions); ok {
			t.Errorf("%s: decoded %+v from an unreadable list", name, payload)
		}
	}
	// A payload that reads back but carries no interval is carried and not pacing.
	wrongShape := &anypb.Any{TypeUrl: SlowdownExtensionURL, Value: []byte(`{"interval":1500}`)}
	for name, extension := range map[string]*anypb.Any{"zero": zero, "negative": negative, "no interval field": wrongShape} {
		payload, ok := SlowdownFromExtensions([]*anypb.Any{extension})
		if interval, paced := payload.Interval(); !ok || paced || interval != 0 {
			t.Errorf("%s: interval=%v paced=%t, want carried but not pacing", name, interval, paced)
		}
	}
}
