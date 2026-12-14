package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

// The one review slot goes to a review a person started before every automatic one queued earlier, then in order
// of arrival; a waiter that gives up leaves the queue, and one given the slot as it gave up passes it on.
func TestSlotPersonFirst(t *testing.T) {
	s := &slot{}
	if err := s.acquire(context.Background(), false, nil); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	wait := func(name string, high bool, wantAhead int) {
		queued := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.acquire(context.Background(), high, func(ahead int) {
				if ahead != wantAhead {
					t.Errorf("%s: %d ahead, want %d", name, ahead, wantAhead)
				}
				close(queued)
			})
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			s.release()
		}()
		<-queued
	}
	for i, name := range []string{"auto1", "auto2", "auto3"} {
		wait(name, false, i)
	}
	// one that gives up while waiting leaves the queue
	ctx, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error)
	go func() { gaveUp <- s.acquire(ctx, false, nil) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	if err := <-gaveUp; err == nil {
		t.Fatal("a cancelled waiter got the slot")
	}
	wait("person1", true, 0)
	wait("person2", true, 1)
	s.release()
	wg.Wait()
	if want := []string{"person1", "person2", "auto1", "auto2", "auto3"}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
	if s.busy || len(s.high)+len(s.low) != 0 {
		t.Errorf("slot left busy=%v high=%d low=%d", s.busy, len(s.high), len(s.low))
	}
	// handed over at the moment its waiter gave up: passed on, not lost
	s.acquire(context.Background(), false, nil)
	ch := make(chan struct{})
	s.mu.Lock()
	s.low = append(s.low, ch)
	s.mu.Unlock()
	s.release() // hands it to ch, whose waiter is gone
	s.mu.Lock()
	waiting := s.drop(ch)
	s.mu.Unlock()
	if waiting {
		t.Fatal("handed-over waiter still listed")
	}
	s.release() // what acquire does when it finds it was handed the slot as it gave up
	if s.busy {
		t.Error("the slot was lost")
	}
}
