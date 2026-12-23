package snglasync

import "testing"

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
