package discord

import (
	"context"
	"sync"
	"time"

	"github.com/neroka-app/neroka/internal/agent"
)

// budget is the context of a turn with a deadline that can move. It covers
// the model call; when a tool acknowledges long work, Put moves the deadline
// to cover that work, so the deadline counts from the acknowledgement. The
// typing indicator and the channel lock follow it.
type budget struct {
	parent   context.Context //nolint:containedctx // a deadline that moves has to carry its parent
	mu       sync.Mutex
	timer    *time.Timer
	done     chan struct{}
	deadline time.Time
	err      error
}

// newBudget starts a turn context with the first deadline.
func newBudget(parent context.Context, first time.Duration) *budget {
	b := &budget{parent: parent, done: make(chan struct{}), deadline: time.Now().Add(first)}
	b.parent = agent.WithBudget(parent, b)
	b.timer = time.AfterFunc(first, func() { b.expire() })
	return b
}

// Put implements agent.Budget: the deadline becomes now plus work. It does
// nothing once the turn is over.
func (b *budget) Put(work time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return
	}
	b.timer.Stop()
	b.timer = time.AfterFunc(work, b.expire)
	b.deadline = time.Now().Add(work)
}

// Stop ends the turn when its handler returns.
func (b *budget) Stop() {
	b.mu.Lock()
	b.timer.Stop()
	b.mu.Unlock()
	b.finish(context.Canceled)
}

func (b *budget) expire() { b.finish(context.DeadlineExceeded) }

func (b *budget) finish(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err == nil {
		b.err = err
		close(b.done)
	}
}

// Deadline implements context.Context.
func (b *budget) Deadline() (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deadline, true
}

// Done implements context.Context.
func (b *budget) Done() <-chan struct{} { return b.done }

// Err implements context.Context.
func (b *budget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

// Value implements context.Context.
func (b *budget) Value(key any) any { return b.parent.Value(key) }
