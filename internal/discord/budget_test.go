package discord

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBudgetMovesItsDeadline(t *testing.T) {
	b := newBudget(context.Background(), time.Hour)
	defer b.Stop()
	first, ok := b.Deadline()
	if !ok {
		t.Fatal("a budget has a deadline")
	}
	b.Put(2 * time.Hour)
	second, _ := b.Deadline()
	if !second.After(first.Add(30*time.Minute)) || b.Err() != nil {
		t.Errorf("deadline %v then %v, err %v; want it moved", first, second, b.Err())
	}
	b.Stop()
	if !errors.Is(b.Err(), context.Canceled) {
		t.Errorf("err %v after Stop, want canceled", b.Err())
	}
	b.Put(time.Hour)
	if !errors.Is(b.Err(), context.Canceled) {
		t.Error("a stopped budget cannot come back")
	}
}

func TestBudgetExpires(t *testing.T) {
	b := newBudget(context.Background(), 10*time.Millisecond)
	defer b.Stop()
	<-b.Done()
	if !errors.Is(b.Err(), context.DeadlineExceeded) {
		t.Errorf("err %v, want a deadline", b.Err())
	}
}
