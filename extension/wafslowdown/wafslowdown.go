// Package wafslowdown is the node side of the WAF outbound slowdown (the
// second WAF phase): after a confirmed WAF stop, the operator's 继续 resumes
// the intent and the control plane attaches a pacing payload (wafpolicy's
// SlowdownExtension) to that turn; this extension holds the session's outbound
// tool calls at least the payload's interval apart. It only ever slows traffic
// down — no rerouting, no fingerprinting, no pause: a confirmed hit still parks
// the intent back in the control plane, unchanged.
//
// The payload is read at the tool.before boundary — the only outbound choke
// point the engine has — from the run context, where the harness puts a turn's
// request extensions (cyber-harness local patch 38). So the pacing is per-turn
// carried state: a new turn of the same session starts its own timeline, a turn
// whose request carries no payload is not paced at all, and a lost payload fails
// safe to the unthrottled world rather than throttling someone else's run.
//
// The interval is measured from the previous send's start: a call that runs
// long therefore paces the next one strictly later, never earlier. A child
// session (a subagent) runs turns of its own without the payload, so at
// session_start it shares its parent's timeline — the child's outbound lands on
// the parent's paced schedule, not around it.
package wafslowdown

import (
	"context"
	"sync"
	"time"

	"github.com/c1ayooo/4zcontrol/wafpolicy"
	agenthooks "github.com/chainreactors/cyber/agent/hooks"
	"github.com/chainreactors/cyber/core/extension"
	"github.com/chainreactors/cyber/core/hooks"
	"github.com/chainreactors/cyber/core/operation"
	toolhooks "github.com/chainreactors/cyber/core/tool/hooks"
)

const source = "4zwafslowdown"

// timeline is one paced schedule, keyed by session. A child that inherited its
// parent's pacing shares the parent's gate pointer, so both land on one
// timeline.
type timeline struct {
	gate *wafpolicy.Gate
	// turn is the turn the timeline was started on: the next turn of the same
	// session starts fresh instead of borrowing this turn's send instant.
	turn string
	// inherited marks a child's entry: it has no payload of its own, so a
	// request without one must not clear it.
	inherited bool
}

// Extension owns the per-session timelines and subscribes three boundaries:
// tool.before (pacing) and the session lifecycle (inheritance and cleanup).
type Extension struct {
	mu        sync.Mutex
	timelines map[string]*timeline
	subs      []*hooks.Subscription
	// now and pause are test seams: now is the timeline's clock, pause sleeps
	// out one wait. The defaults are the real clock and a cancellable timer.
	now   func() time.Time
	pause func(ctx context.Context, d time.Duration) error
}

// New builds the extension with the real clock.
func New() *Extension {
	return &Extension{
		timelines: map[string]*timeline{},
		now:       time.Now,
		pause:     sleepPause,
	}
}

// sleepPause waits out one gate wait, aborting when the context is done — a
// cancelled turn must not keep holding a call that will never run.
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
	e.mu.Lock()
	defer e.mu.Unlock()
	e.subs = append(e.subs,
		toolhooks.Before.On(registry, source, e.before),
		agenthooks.SessionStart.On(registry, source, e.childOpened),
		agenthooks.SessionEnd.On(registry, source, e.sessionClosedEvent),
	)
	return nil
}

// Close unsubscribes and clears the table: no timeline survives the extension
// that owned it.
func (e *Extension) Close(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, sub := range e.subs {
		sub.Close(context.Background())
	}
	e.subs = nil
	e.timelines = map[string]*timeline{}
	return nil
}

// before is the tool.before handler. The session's timeline follows what the
// current turn's request carries: a positive interval paces this session, a
// request without one leaves an ordinary session alone (and drops whatever an
// earlier turn left), and a child keeps the timeline it inherited. The gate
// only computes the wait — the agent loop's own one-call-at-a-time execution
// is the serialisation, which is why no lock is held across the call (holding
// one would deadlock a subagent child sharing the same gate). The check and
// the mark are one step under the extension's lock, so a parent and a child
// sharing a timeline cannot both be admitted on the same instant.
func (e *Extension) before(ctx context.Context, ev toolhooks.CallEvent) (toolhooks.Admission, error) {
	invocation := operation.InvocationFromContext(ctx)
	payload, carried := wafpolicy.SlowdownFromExtensions(operation.TurnExtensionsFromContext(ctx))
	interval, paced := payload.Interval()

	var gate *wafpolicy.Gate
	e.mu.Lock()
	current := e.timelines[invocation.SessionID]
	switch {
	case carried && paced:
		// A new turn, or a new interval, starts its own timeline: pacing
		// begins at this turn, never borrowing the previous turn's sends. An
		// inherited timeline at the same interval stays shared.
		fresh := current == nil || current.gate.Interval() != interval || (!current.inherited && current.turn != invocation.TurnID)
		if fresh {
			current = &timeline{gate: wafpolicy.NewGate(interval), turn: invocation.TurnID}
			e.timelines[invocation.SessionID] = current
		}
		current.gate.Enable()
		gate = current.gate
	case current != nil && current.inherited:
		// A child of a slowed parent: nothing to change.
		gate = current.gate
	default:
		delete(e.timelines, invocation.SessionID)
	}
	e.mu.Unlock()
	if gate == nil {
		return toolhooks.Admission{}, nil
	}
	for {
		e.mu.Lock()
		admitted, wait := gate.CanSend(e.now())
		if admitted {
			gate.MarkSent(e.now())
		}
		e.mu.Unlock()
		if admitted {
			return toolhooks.Admission{}, nil
		}
		if err := e.pause(ctx, wait); err != nil {
			return toolhooks.Admission{}, err
		}
	}
}

// childOpened shares the parent's timeline with a child session at open: the
// child's outbound lands on the parent's paced schedule, not around it.
func (e *Extension) childOpened(_ context.Context, ev agenthooks.SessionEvent) (struct{}, error) {
	if ev.ParentID == "" {
		return struct{}{}, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if parent, ok := e.timelines[ev.ParentID]; ok {
		if _, live := e.timelines[ev.SessionID]; !live {
			e.timelines[ev.SessionID] = &timeline{gate: parent.gate, turn: parent.turn, inherited: true}
		}
	}
	return struct{}{}, nil
}

// sessionClosedEvent drops the session's timeline (the hook shape of
// sessionClosed).
func (e *Extension) sessionClosedEvent(_ context.Context, ev agenthooks.SessionEvent) (struct{}, error) {
	e.mu.Lock()
	delete(e.timelines, ev.SessionID)
	e.mu.Unlock()
	return struct{}{}, nil
}
