package main

import (
	"context"
	"testing"
)

func TestStopReview(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Review{ID: "x", Status: "running", cancel: cancel}
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if !r.stopReq || ctx.Err() == nil {
		t.Fatal("stop must flag the review and cancel its context")
	}
	done := &Review{ID: "y", Status: "done", cancel: func() {}}
	if done.stop() == nil {
		t.Fatal("stopping a finished review must fail")
	}
}
