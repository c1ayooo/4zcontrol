package wafslowdown

import (
	"context"
	"testing"
	"time"

	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	agentsession "github.com/chainreactors/cyber/agent/session"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/aop/payloads"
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

// slowTurn wraps an interval in the turn payload the control plane attaches.
func slowTurn(session string, intervalMS int) *aop.RunTurnRequest {
	req := &aop.RunTurnRequest{SessionId: session}
	if intervalMS >= 0 {
		req.Extensions = []*anypb.Any{payloads.WafSlowdownExtension(payloads.WafSlowdownPayload{MinIntervalMS: intervalMS})}
	}
	return req
}

// call runs the extension's tool.before handler for one call of session.
func call(e *Extension, session string) (toolhooks.Admission, error) {
	ctx := operation.ContextWithInvocation(context.Background(), operation.Invocation{SessionID: session})
	return e.before(ctx, toolhooks.CallEvent{})
}

// TestBeforePacesConsecutiveCalls pins the slowdown: with a 1s interval, the
// first call of a slowed session goes out immediately, but a second call that
// arrives 400ms later is held back until the full interval has passed —
// 600ms of real waiting, observed through the fake clock.
func TestBeforePacesConsecutiveCalls(t *testing.T) {
	e, now := newTestExtension(t)
	if err := e.TurnDecorator()(slowTurn("s1", 1000), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator: %v", err)
	}
	if adm, err := call(e, "s1"); err != nil || adm.Deny != nil {
		t.Fatalf("first call must go out immediately: adm=%+v err=%v", adm, err)
	}
	*now = now.Add(400 * time.Millisecond)
	before := *now
	if adm, err := call(e, "s1"); err != nil || adm.Deny != nil {
		t.Fatalf("second call must be admitted after waiting: adm=%+v err=%v", adm, err)
	}
	if waited := (*now).Sub(before); waited != 600*time.Millisecond {
		t.Fatalf("second call waited %v, want 600ms (1s interval minus 400ms elapsed)", waited)
	}
}

// TestBeforePassesWithoutGate pins the default: a session whose turns carry
// no payload is never held back — slowdown must be explicitly carried per
// turn, and absence is the cleared state.
func TestBeforePassesWithoutGate(t *testing.T) {
	e, now := newTestExtension(t)
	if err := e.TurnDecorator()(slowTurn("s2", 0), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator: %v", err)
	}
	if err := e.TurnDecorator()(&aop.RunTurnRequest{SessionId: "s2"}, &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator (absent payload): %v", err)
	}
	start := *now
	for i := 0; i < 3; i++ {
		if adm, err := call(e, "s2"); err != nil || adm.Deny != nil {
			t.Fatalf("call %d: adm=%+v err=%v", i, adm, err)
		}
	}
	if (*now).Sub(start) != 0 {
		t.Fatalf("ungated session must not advance the clock")
	}
}

// TestPayloadRidingLaterTurnReplacesInterval pins per-turn state: a later
// turn with a new interval takes over, and a later turn without a payload
// clears the gate — the slowdown never outlives the run it belongs to.
func TestPayloadRidingLaterTurnReplacesInterval(t *testing.T) {
	e, now := newTestExtension(t)
	if err := e.TurnDecorator()(slowTurn("s3", 1000), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator: %v", err)
	}
	if _, err := call(e, "s3"); err != nil {
		t.Fatalf("first call: %v", err)
	}
	*now = now.Add(400 * time.Millisecond)
	if err := e.TurnDecorator()(slowTurn("s3", 500), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator (new interval): %v", err)
	}
	// A replaced gate starts its own timeline: each run's pacing begins at
	// its own turn, never borrowing the previous turn's send instant.
	before := *now
	if _, err := call(e, "s3"); err != nil {
		t.Fatalf("first call under new interval: %v", err)
	}
	if (*now).Sub(before) != 0 {
		t.Fatalf("a fresh turn must not inherit the previous turn's timeline")
	}
	*now = now.Add(100 * time.Millisecond)
	before = *now
	if _, err := call(e, "s3"); err != nil {
		t.Fatalf("second call under new interval: %v", err)
	}
	if waited := (*now).Sub(before); waited != 400*time.Millisecond {
		t.Fatalf("waited %v, want 400ms (500ms interval minus 100ms elapsed)", waited)
	}
	if err := e.TurnDecorator()(&aop.RunTurnRequest{SessionId: "s3"}, &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator (clear): %v", err)
	}
	*now = now.Add(100 * time.Millisecond)
	start := *now
	if _, err := call(e, "s3"); err != nil {
		t.Fatalf("call after clear: %v", err)
	}
	if (*now).Sub(start) != 0 {
		t.Fatalf("cleared session must not wait")
	}
}

// TestChildSessionInheritsGate pins the scope: a child session opened under a
// slowed parent shares the parent's timeline, so its outbound lands on the
// same paced schedule instead of bypassing the gate.
func TestChildSessionInheritsGate(t *testing.T) {
	e, now := newTestExtension(t)
	if err := e.TurnDecorator()(slowTurn("parent", 1000), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator: %v", err)
	}
	if _, err := call(e, "parent"); err != nil {
		t.Fatalf("parent call: %v", err)
	}
	*now = now.Add(400 * time.Millisecond)
	e.childOpened(context.Background(), agenthooks.SessionEvent{ParentID: "parent", SessionID: "child"})
	before := *now
	if _, err := call(e, "child"); err != nil {
		t.Fatalf("child call: %v", err)
	}
	if waited := (*now).Sub(before); waited != 600*time.Millisecond {
		t.Fatalf("child waited %v, want 600ms on the parent's timeline", waited)
	}
}

// TestSessionEndDropsGate pins the cleanup: a closed session's gate entry is
// dropped, so the table holds only live sessions.
func TestSessionEndDropsGate(t *testing.T) {
	e, _ := newTestExtension(t)
	if err := e.TurnDecorator()(slowTurn("s4", 1000), &agentsession.RunInput{}); err != nil {
		t.Fatalf("decorator: %v", err)
	}
	e.sessionClosedEvent(context.Background(), agenthooks.SessionEvent{SessionID: "s4"})
	e.mu.Lock()
	_, live := e.gates["s4"]
	e.mu.Unlock()
	if live {
		t.Fatal("a closed session must not keep its gate entry")
	}
}
