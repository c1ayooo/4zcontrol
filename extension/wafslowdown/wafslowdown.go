// Package wafslowdown is the node side of the WAF outbound slowdown (the
// second WAF phase): after a confirmed WAF stop, the operator's 继续 resumes
// the intent and the control plane attaches a pacing payload to that turn;
// this extension serialises the session's outbound tool calls behind the
// minimum interval the project's waf_policy carries. It only ever slows
// traffic down — no rerouting, no fingerprinting, no pause: a confirmed hit
// still parks the intent back in the shell, unchanged.
//
// The pacing timeline is a wafpolicy.Gate, shared by the session and its
// child sessions (a child inherits its parent's gate at open). The gate is
// consulted at the tool.before boundary — the only outbound choke point the
// engine has — and the interval is measured from the previous send's start;
// a call that runs long therefore paces the next one strictly later, never
// earlier. A turn whose extensions carry no payload (or a non-positive
// interval) clears the session's gate: slowdown is per-turn carried state,
// so it cannot outlive the run it belongs to, and a lost payload fails safe
// to the unthrottled world rather than throttling someone else's run.
package wafslowdown

import (
	"context"
	"sync"
	"time"

	"github.com/c1ayooo/4zcontrol/wafpolicy"
	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	agentsession "github.com/chainreactors/cyber/agent/session"
	aop "github.com/chainreactors/cyber/aop"
	"github.com/chainreactors/cyber/aop/payloads"
	"github.com/chainreactors/cyber/core/extension"
	"github.com/chainreactors/cyber/core/hooks"
	"github.com/chainreactors/cyber/core/operation"
	toolhooks "github.com/chainreactors/cyber/core/tool/hooks"
)

// Extension owns the per-session gates and subscribes the three boundaries:
// the turn decorator (per-turn carried state), tool.before (pacing) and the
// session lifecycle (inheritance and cleanup).
type Extension struct {
	mu    sync.Mutex
	gates map[string]*wafpolicy.Gate
	subs  []*hooks.Subscription
	// now and pause are test seams: now is the timeline's clock, pause sleeps
	// out one wait. The defaults are the real clock and a cancellable timer.
	now   func() time.Time
	pause func(ctx context.Context, d time.Duration) error
}

// New builds the extension with the real clock.
func New() *Extension {
	return &Extension{
		gates: map[string]*wafpolicy.Gate{},
		now:   time.Now,
		pause: sleepPause,
	}
}

// sleepPause waits out one gate wait, aborting when the context is done —
// a cancelled turn must not keep holding a call that will never run.
func sleepPause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Load borrows the hook registry and subscribes the boundaries.
func (e *Extension) Load(scope *extension.Scope) error {
	registry, err := extension.Use[*hooks.Registry](scope)
	if err != nil {
		return err
	}
	const source = "4zwafslowdown"
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subs = append(e.subs,
		toolhooks.Before.On(registry, source, e.before),
		agenthooks.SessionStart.On(registry, source, e.childOpened),
		agenthooks.SessionEnd.On(registry, source, e.sessionClosedEvent),
	)
	return nil
}

// Close unsubscribes and clears the table: no gate survives the extension
// that owned it.
func (e *Extension) Close(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, sub := range e.subs {
		sub.Close(context.Background())
	}
	e.subs = nil
	e.gates = map[string]*wafpolicy.Gate{}
	return nil
}

// TurnDecorator resolves the per-turn pacing payload. A payload with a
// positive interval installs (or replaces) the session's gate; absence or a
// non-positive interval clears it — both spell "no slowdown this turn".
func (e *Extension) TurnDecorator() agentsession.RunTurnDecorator {
	return func(req *aop.RunTurnRequest, _ *agentsession.RunInput) error {
		if req == nil {
			return nil
		}
		ext := payloads.ExtensionWithURL(req.GetExtensions(), payloads.WafSlowdownURLs)
		payload, ok := payloads.ParseWafSlowdown(ext)
		if !ok || payload.MinIntervalMS <= 0 {
			e.clear(req.GetSessionId())
			return nil
		}
		gate := wafpolicy.NewGate(time.Duration(payload.MinIntervalMS) * time.Millisecond)
		gate.Enable()
		e.set(req.GetSessionId(), gate)
		return nil
	}
}

// before is the tool.before handler: a session without a gate admits
// immediately; a gated session waits out the remaining interval and records
// its send before the call runs. The gate only computes the wait — the
// serialisation is the agent loop's own one-call-at-a-time execution, which
// is why no lock is held across the call (holding one would deadlock a
// subagent child inheriting the same gate).
func (e *Extension) before(ctx context.Context, ev toolhooks.CallEvent) (toolhooks.Admission, error) {
	session := operation.InvocationFromContext(ctx).SessionID
	gate := e.gateOf(session)
	if gate == nil {
		return toolhooks.Admission{}, nil
	}
	for {
		ok, wait := gate.CanSend(e.now())
		if ok {
			gate.MarkSent(e.now())
			return toolhooks.Admission{}, nil
		}
		if err := e.pause(ctx, wait); err != nil {
			return toolhooks.Admission{}, err
		}
	}
}

// childOpened copies the parent's gate to the child session at open: the
// child's outbound lands on the parent's paced timeline, not around it.
func (e *Extension) childOpened(_ context.Context, ev agenthooks.SessionEvent) (struct{}, error) {
	if ev.ParentID == "" {
		return struct{}{}, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if gate, ok := e.gates[ev.ParentID]; ok {
		if _, live := e.gates[ev.SessionID]; !live {
			e.gates[ev.SessionID] = gate
		}
	}
	return struct{}{}, nil
}

// sessionClosedEvent drops the session's gate entry (the hook shape of
// sessionClosed).
func (e *Extension) sessionClosedEvent(_ context.Context, ev agenthooks.SessionEvent) (struct{}, error) {
	e.sessionClosed(ev.SessionID)
	return struct{}{}, nil
}

func (e *Extension) sessionClosed(session string) {
	e.mu.Lock()
	delete(e.gates, session)
	e.mu.Unlock()
}

func (e *Extension) gateOf(session string) *wafpolicy.Gate {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.gates[session]
}

func (e *Extension) set(session string, gate *wafpolicy.Gate) {
	e.mu.Lock()
	e.gates[session] = gate
	e.mu.Unlock()
}

func (e *Extension) clear(session string) {
	e.mu.Lock()
	delete(e.gates, session)
	e.mu.Unlock()
}
