package snglasync

import (
	"testing"
	"time"
)

func TestRunWaitsForTheLoop(t *testing.T) {
	posts := make(chan func())
	n, got := 0, make(chan int)
	go func() {
		Run(func(f func()) { posts <- f }, func() { n++ })
		got <- n
	}()
	(<-posts)()
	if v := <-got; v != 1 {
		t.Errorf("read %d after the write, want 1", v)
	}
}

func TestRunHandsAPanicBack(t *testing.T) {
	posts := make(chan func())
	got := make(chan any)
	go func() {
		defer func() { got <- recover() }()
		Run(func(f func()) { posts <- f }, func() { panic("no") })
	}()
	(<-posts)()
	if r := <-got; r != "no" {
		t.Errorf("recovered %v, want the panic of what ran", r)
	}
}

func TestRunFromTheLoop(t *testing.T) {
	defer loop.Store(nil)
	Loop()
	ran := false
	Run(func(func()) { t.Error("posted from the loop") }, func() { ran = true })
	if !ran {
		t.Error("did not run")
	}
}

func runFor(life int, f func()) (returned bool, panicked any) {
	posts, done := make(chan func()), make(chan struct{})
	Go(func() {
		defer close(done)
		defer func() { panicked = recover() }()
		Run(func(f func()) { posts <- f }, f)
		returned = true
	}, life)
	(<-posts)()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		panic("the goroutine is still running")
	}
	return returned, panicked
}

func fault() {
	var p *int
	*p = 1
}

func TestRunDropsAFaultOfWhatWasGivenUp(t *testing.T) {
	life := Begin()
	if returned, p := runFor(life, fault); returned || p == nil {
		t.Errorf("a live request's fault: returned %v, panic %v", returned, p)
	}
	End(life)
	if returned, p := runFor(life, fault); returned || p != nil {
		t.Errorf("an ended one's fault: returned %v, panic %v", returned, p)
	}
	if returned, p := runFor(life, func() { panic("raised") }); returned || p != "raised" {
		t.Errorf("an ended one's raise: returned %v, panic %v", returned, p)
	}
	if returned, p := runFor(life, func() {}); !returned || p != nil {
		t.Errorf("an ended one that reads nothing gone: returned %v, panic %v", returned, p)
	}
}

func TestRunLeavesAnEarlierTestsRequest(t *testing.T) {
	defer loop.Store(nil)
	life := Begin()
	Loop()
	if returned, p := runFor(life, func() { t.Error("ran") }); returned || p != nil {
		t.Errorf("returned %v, panic %v", returned, p)
	}
	if returned, _ := runFor(0, func() {}); !returned {
		t.Error("a request made under forever did not go on")
	}
	now := Begin()
	defer End(now)
	if returned, _ := runFor(now, func() {}); !returned {
		t.Error("this test's request did not go on")
	}
}

func TestRunKeepsAFaultWhileOneLifetimeIsLive(t *testing.T) {
	over, live := Begin(), Begin()
	End(over)
	defer End(live)
	for _, ids := range [][]int{nil, {0}, {over, 0}, {over, live}} {
		faulted := make(chan any)
		Go(func() {
			defer func() { faulted <- recover() }()
			Run(func(f func()) { f() }, fault)
		}, ids...)
		if p := <-faulted; p == nil {
			t.Errorf("%v: the fault was dropped", ids)
		}
	}
}
