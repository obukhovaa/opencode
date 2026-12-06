package permission

import (
	"context"
	"sync"
)

// WithWaitGroup reports a wait to the inherited observer only while every
// unfinished member is waiting. The caller must call done once per member,
// after that member's permission requests have returned.
func WithWaitGroup(ctx context.Context, members int) (groupCtx context.Context, done func()) {
	parent, ok := ctx.Value(waitObserverKeyType{}).(WaitObserver)
	if members < 2 || !ok {
		return ctx, func() {}
	}
	group := &waitGroup{parent: parent, remaining: members}
	return context.WithValue(ctx, waitObserverKeyType{}, group), group.done
}

type waitGroup struct {
	mu        sync.Mutex
	parent    WaitObserver
	remaining int
	waiting   int
	paused    bool
}

func (g *waitGroup) WaitStarted() { g.update(0, 1) }
func (g *waitGroup) WaitEnded()   { g.update(0, -1) }
func (g *waitGroup) done()        { g.update(-1, 0) }

func (g *waitGroup) update(remaining, waiting int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.remaining += remaining
	g.waiting += waiting
	paused := g.remaining > 0 && g.remaining == g.waiting
	if paused == g.paused {
		return
	}
	g.paused = paused
	if paused {
		g.parent.WaitStarted()
	} else {
		g.parent.WaitEnded()
	}
}
