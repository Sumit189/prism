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
	if err := s.acquire(context.Background(), holder{id: "first"}, false, nil); err != nil {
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
			s.acquire(context.Background(), holder{id: name}, high, func(ahead int, _ []string) {
				if ahead != wantAhead {
					t.Errorf("%s: %d ahead, want %d", name, ahead, wantAhead)
				}
				close(queued)
			})
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			s.release(holder{id: name})
		}()
		<-queued
	}
	for i, name := range []string{"auto1", "auto2", "auto3"} {
		wait(name, false, i)
	}
	// one that gives up while waiting leaves the queue
	ctx, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error)
	go func() { gaveUp <- s.acquire(ctx, holder{id: "gone"}, false, nil) }()
	time.Sleep(10 * time.Millisecond)
	cancel()
	if err := <-gaveUp; err == nil {
		t.Fatal("a cancelled waiter got the slot")
	}
	wait("person1", true, 0)
	wait("person2", true, 1)
	s.release(holder{id: "first"})
	wg.Wait()
	if want := []string{"person1", "person2", "auto1", "auto2", "auto3"}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
	if len(s.running)+len(s.high)+len(s.low) != 0 {
		t.Errorf("slot left running=%v high=%d low=%d", s.running, len(s.high), len(s.low))
	}
	// handed over at the moment its waiter gave up: passed on, not lost
	s.acquire(context.Background(), holder{id: "a"}, false, nil)
	w := &waiter{holder{id: "b"}, make(chan struct{})}
	s.mu.Lock()
	s.low = append(s.low, w)
	s.mu.Unlock()
	s.release(holder{id: "a"}) // hands it to w, whose waiter is gone
	s.mu.Lock()
	waiting := s.drop(w)
	s.mu.Unlock()
	if waiting {
		t.Fatal("handed-over waiter still listed")
	}
	s.release(holder{id: "b"}) // what acquire does when it finds it was handed the slot as it gave up
	if len(s.running) != 0 {
		t.Error("the slot was lost")
	}
}

// Several places: two holders never share a pull request, the one behind goes first instead, and raising the limit
// starts waiting reviews at once.
func TestSlotSeveralAtOnce(t *testing.T) {
	limit := 2
	s := &slot{limit: func() int { return limit }}
	got := make(chan string, 10)
	start := func(id, key string) {
		queued := make(chan struct{})
		go func() {
			s.acquire(context.Background(), holder{id, key}, false, func(int, []string) { close(queued) })
			got <- id
		}()
		select {
		case <-queued:
		case id := <-got:
			got <- id
		}
	}
	next := func() string {
		select {
		case id := <-got:
			return id
		case <-time.After(5 * time.Second):
			t.Fatal("nobody got a place")
			return ""
		}
	}
	start("a1", "a")
	if id := next(); id != "a1" {
		t.Fatal(id)
	}
	start("a2", "a") // a place is free, but its pull request is being reviewed
	start("b1", "b")
	if id := next(); id != "b1" {
		t.Fatalf("%s ran beside another review of its pull request", id)
	}
	start("c1", "c")
	limit = 3
	s.wake()
	if id := next(); id != "c1" {
		t.Fatalf("raising the limit started %s", id)
	}
	s.release(holder{"a1", "a"})
	if id := next(); id != "a2" {
		t.Fatal(id)
	}
}
