package wafslowdown

import (
	"context"
	"testing"
	"time"

	"github.com/c1ayooo/4zcontrol/wafpolicy"
	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/core/operation"
	toolhooks "github.com/chainreactors/cyber/core/tool/hooks"
	"google.golang.org/protobuf/types/known/anypb"
)

// newTestExtension builds an extension on a fake clock. pause advances the
// fake clock by the waited duration, so a test proves the gate actually held
// the call back instead of real-sleeping through it.
func newTestExtension(t *testing.T) (*Extension, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	e := New()
	e.now = func() time.Time { return now }
	e.pause = func(ctx context.Context, d time.Duration) error {
		now = now.Add(d)
		return ctx.Err()
	}
	return e, &now
}

// paced is the extension list of a turn the control plane slowed down.
func paced(t *testing.T, intervalMS int) []*anypb.Any {
	t.Helper()
	extension, err := wafpolicy.SlowdownExtension(intervalMS)
	if err != nil {
		t.Fatal(err)
	}
	return []*anypb.Any{extension}
}

// callContext is the context of one tool call: the invocation names the
// session and the turn, and the run context carries the turn's extensions.
func callContext(session, turn string, extensions []*anypb.Any) context.Context {
	ctx := operation.ContextWithTurnExtensions(context.Background(), extensions)
	return operation.ContextWithInvocation(ctx, operation.Invocation{SessionID: session, TurnID: turn})
}

func call(e *Extension, ctx context.Context) (toolhooks.Admission, error) {
	return e.before(ctx, toolhooks.CallEvent{})
}

func mustCall(t *testing.T, e *Extension, ctx context.Context) {
	t.Helper()
	if adm, err := call(e, ctx); err != nil || adm.Deny != nil {
		t.Fatalf("call: adm=%+v err=%v", adm, err)
	}
}

// TestBeforePacesConsecutiveCalls pins the slowdown: with a 1s interval, the
// first call of a slowed turn goes out immediately, but a second call that
// arrives 400ms later is held back until the full interval has passed — 600ms
// of real waiting, observed through the fake clock.
func TestBeforePacesConsecutiveCalls(t *testing.T) {
	e, now := newTestExtension(t)
	mustCall(t, e, callContext("s1", "turn-1", paced(t, 1000)))
	*now = now.Add(400 * time.Millisecond)
	before := *now
	mustCall(t, e, callContext("s1", "turn-1", paced(t, 1000)))
	if waited := now.Sub(before); waited != 600*time.Millisecond {
		t.Fatalf("second call waited %v, want 600ms (1s interval minus 400ms elapsed)", waited)
	}
}

// TestRequestWithoutPayloadIsNeverPaced pins the default: a turn whose request
// carries no payload — or one with a non-positive interval — is never held
// back. Slowdown is carried per turn; absence is the unthrottled state.
func TestRequestWithoutPayloadIsNeverPaced(t *testing.T) {
	e, now := newTestExtension(t)
	start := *now
	for i := 0; i < 3; i++ {
		mustCall(t, e, callContext("s2", "turn-1", nil))
	}
	for i := 0; i < 3; i++ {
		mustCall(t, e, callContext("s2", "turn-1", paced(t, 0)))
	}
	if now.Sub(start) != 0 {
		t.Fatalf("an unpaced session must not advance the clock (%v)", now.Sub(start))
	}
}

// TestMalformedPayloadNeverThrottles: a payload that cannot be read is the
// same as none — a control plane that sent garbage never slows the node.
func TestMalformedPayloadNeverThrottles(t *testing.T) {
	e, now := newTestExtension(t)
	broken := []*anypb.Any{{TypeUrl: wafpolicy.SlowdownExtensionURL, Value: []byte(`{"min_interval_ms":`)}}[0]
	start := *now
	for i := 0; i < 2; i++ {
		mustCall(t, e, callContext("s5", "turn-1", []*anypb.Any{broken}))
	}
	if now.Sub(start) != 0 {
		t.Fatal("a malformed payload throttled the session")
	}
}

// TestANewTurnStartsItsOwnTimeline pins per-turn state: a later turn of the
// same session begins its own timeline (never borrowing the previous turn's
// send instant), a new interval takes over, and a turn without a payload is
// not paced — the slowdown never outlives the turn it belongs to.
func TestANewTurnStartsItsOwnTimeline(t *testing.T) {
	e, now := newTestExtension(t)
	mustCall(t, e, callContext("s3", "turn-1", paced(t, 1000)))
	*now = now.Add(400 * time.Millisecond)

	before := *now
	mustCall(t, e, callContext("s3", "turn-2", paced(t, 1000)))
	if now.Sub(before) != 0 {
		t.Fatalf("a fresh turn must not inherit the previous turn's timeline (waited %v)", now.Sub(before))
	}
	*now = now.Add(100 * time.Millisecond)
	before = *now
	mustCall(t, e, callContext("s3", "turn-2", paced(t, 1000)))
	if waited := now.Sub(before); waited != 900*time.Millisecond {
		t.Fatalf("waited %v, want 900ms (1s interval minus 100ms elapsed)", waited)
	}

	// A new interval replaces the timeline: its first call is not held back.
	before = *now
	mustCall(t, e, callContext("s3", "turn-2", paced(t, 500)))
	if now.Sub(before) != 0 {
		t.Fatalf("a new interval must start its own timeline (waited %v)", now.Sub(before))
	}
	*now = now.Add(100 * time.Millisecond)
	before = *now
	mustCall(t, e, callContext("s3", "turn-2", paced(t, 500)))
	if waited := now.Sub(before); waited != 400*time.Millisecond {
		t.Fatalf("waited %v, want 400ms (500ms interval minus 100ms elapsed)", waited)
	}

	// A later turn without the payload is not paced.
	*now = now.Add(10 * time.Millisecond)
	before = *now
	mustCall(t, e, callContext("s3", "turn-3", nil))
	if now.Sub(before) != 0 {
		t.Fatalf("a turn without the payload waited %v", now.Sub(before))
	}
}

// TestChildSessionSharesTheParentsTimeline pins the scope: a child session
// opened under a slowed parent shares the parent's timeline, so its outbound
// lands on the same paced schedule instead of bypassing the gate — across its
// own later turns too, which carry no payload of their own.
func TestChildSessionSharesTheParentsTimeline(t *testing.T) {
	e, now := newTestExtension(t)
	mustCall(t, e, callContext("parent", "turn-1", paced(t, 1000)))
	*now = now.Add(400 * time.Millisecond)
	if _, err := e.childOpened(context.Background(), agenthooks.SessionEvent{ParentID: "parent", SessionID: "child"}); err != nil {
		t.Fatal(err)
	}

	before := *now
	mustCall(t, e, callContext("child", "child-turn-1", nil))
	if waited := now.Sub(before); waited != 600*time.Millisecond {
		t.Fatalf("child waited %v, want 600ms on the parent's timeline", waited)
	}
	// The child's next turn still has no payload and keeps the shared timeline.
	*now = now.Add(100 * time.Millisecond)
	before = *now
	mustCall(t, e, callContext("child", "child-turn-2", nil))
	if waited := now.Sub(before); waited != 900*time.Millisecond {
		t.Fatalf("child's second turn waited %v, want 900ms on the shared timeline", waited)
	}
	// An unrelated session opened without a parent is not paced.
	before = *now
	mustCall(t, e, callContext("stranger", "turn-1", nil))
	if now.Sub(before) != 0 {
		t.Fatal("a session with no slowed parent was paced")
	}
}

// TestParentAndChildAreNotAdmittedOnTheSameInstant: two sessions sharing a
// timeline make consecutive calls; the second waits out the interval even
// though it arrives at once.
func TestParentAndChildAreNotAdmittedOnTheSameInstant(t *testing.T) {
	e, now := newTestExtension(t)
	mustCall(t, e, callContext("parent", "turn-1", paced(t, 1000)))
	if _, err := e.childOpened(context.Background(), agenthooks.SessionEvent{ParentID: "parent", SessionID: "child"}); err != nil {
		t.Fatal(err)
	}
	before := *now
	mustCall(t, e, callContext("child", "child-turn-1", nil))
	if waited := now.Sub(before); waited != 1000*time.Millisecond {
		t.Fatalf("the child's immediate call waited %v, want the full 1s interval", waited)
	}
}

// TestCancelledContextStopsTheWait: a cancelled turn must not keep holding a
// call that will never run — the wait ends with the context's error.
func TestCancelledContextStopsTheWait(t *testing.T) {
	e, now := newTestExtension(t)
	ctx, cancel := context.WithCancel(callContext("s6", "turn-1", paced(t, 60000)))
	mustCall(t, e, ctx)
	e.pause = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_ = now
	if _, err := call(e, ctx); err != context.Canceled {
		t.Fatalf("a cancelled wait returned %v, want context.Canceled", err)
	}
}

// TestSessionEndDropsTimeline pins the cleanup: a closed session's timeline is
// dropped, so the table holds only live sessions.
func TestSessionEndDropsTimeline(t *testing.T) {
	e, _ := newTestExtension(t)
	mustCall(t, e, callContext("s4", "turn-1", paced(t, 1000)))
	if _, err := e.sessionClosedEvent(context.Background(), agenthooks.SessionEvent{SessionID: "s4"}); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	_, live := e.timelines["s4"]
	e.mu.Unlock()
	if live {
		t.Fatal("a closed session must not keep its timeline")
	}
}
