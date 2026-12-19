package discord_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/neroka-app/neroka/internal/agent"
)

// gateResponder holds its first turn until released, and reports for every
// turn whether its context still had time when the turn began.
type gateResponder struct {
	entered chan struct{} // closed when the first turn began
	release chan struct{}
	once    sync.Once
	live    chan bool
}

func (g *gateResponder) Reply(ctx context.Context, _ agent.Request) agent.Reply {
	deadline, timed := ctx.Deadline()
	g.live <- timed && time.Until(deadline) > 700*time.Millisecond && ctx.Err() == nil
	g.once.Do(func() { close(g.entered); <-g.release })
	return agent.Reply{Messages: []string{"one"}, Outcome: agent.OutcomeReply}
}

func gate() *gateResponder {
	return &gateResponder{entered: make(chan struct{}), release: make(chan struct{}), live: make(chan bool, 4)}
}

// A burst in one channel: the second turn waits for the first and then runs
// on its own time, not on time that passed while it waited.
func TestABurstInAChannelRunsEachTurnOnItsOwnTime(t *testing.T) {
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, nil, "one")
	responder := gate()
	r.Responder = responder
	r.QueueWait, r.TurnTimeout = 5*time.Second, time.Second
	var done sync.WaitGroup
	done.Go(func() { r.Handle(context.Background(), message(1, userID)) })
	<-responder.entered
	done.Go(func() { r.Handle(context.Background(), message(2, userID)) })
	// the first turn holds the channel longer than half of a turn's time
	time.Sleep(600 * time.Millisecond)
	close(responder.release)
	done.Wait()
	first, second := <-responder.live, <-responder.live
	if !first || !second {
		t.Errorf("time left when the turns began: first %v, second %v", first, second)
	}
	if got := sender.messages(); len(got) != 2 || !slices.ContainsFunc(got, func(m sentMessage) bool { return m.Content == "one" }) {
		t.Errorf("messages %v", got)
	}
}

// A message that waits longer than the channel's queue is told so at once,
// instead of a turn that would begin after its time had passed: silence
// after an acknowledgement was the worst failure of a burst.
func TestAMessageThatWaitsTooLongIsToldSo(t *testing.T) {
	sender := &fakeSender{}
	r, _ := newRouter(t, sender, nil, "one")
	responder := gate()
	r.Responder = responder
	r.QueueWait = 50 * time.Millisecond
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		r.Handle(context.Background(), message(1, userID))
	}()
	<-responder.entered
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		r.Handle(context.Background(), message(2, userID))
	}()
	<-waited
	if got := sender.messages(); len(got) != 1 || got[0].Content != agent.NoticeBusy {
		t.Fatalf("while the first turn was still running, the channel got %v; want only the line that says so", got)
	}
	close(responder.release)
	<-firstDone
	if live := <-responder.live; !live {
		t.Errorf("the first turn ran without time: %v", live)
	}
	if got := sender.messages(); len(got) != 2 || got[0].Content != agent.NoticeBusy || got[1].Content != "one" {
		t.Errorf("messages %v", got)
	}
	if len(responder.live) != 0 {
		t.Error("the message that waited too long was answered by a turn after all")
	}
}
