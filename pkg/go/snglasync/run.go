package snglasync

import (
	"bytes"
	"runtime"
	"sync/atomic"
)

var loop atomic.Pointer[string]

// Loop says the goroutine calling it is the one that runs what is posted, for
// a test, which calls the program's functions from there itself.
func Loop() {
	id := goroutine()
	loop.Store(&id)
	mu.Lock()
	first = next + 1
	mu.Unlock()
}

// Run hands f to post, which runs it on the program's loop, and returns once
// it has run. What f panics with, Run does. Called from the loop, it runs f.
func Run(post func(func()), f func()) {
	if onLoop() {
		f()
		return
	}
	done := make(chan any, 1)
	post(func() {
		defer func() { done <- recover() }()
		f()
	})
	if r := <-done; r != nil {
		panic(r)
	}
}

// RunFor is Run for a request made under life. Where the request has been
// given up, what it reads may be gone: a fault in f then ends the goroutine
// rather than the program. So does a life begun before the last Loop, which
// is an earlier test's; its f is not run.
func RunFor(life int, post func(func()), f func()) {
	if onLoop() {
		f()
		return
	}
	over := false
	Run(post, func() {
		if life != 0 && before(life) {
			over = true
			return
		}
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			if _, fault := r.(runtime.Error); !fault || !Ended(life) {
				panic(r)
			}
			over = true
		}()
		f()
	})
	if over {
		runtime.Goexit()
	}
}

func onLoop() bool {
	id := loop.Load()
	return id != nil && *id == goroutine()
}

func before(life int) bool {
	mu.Lock()
	defer mu.Unlock()
	return life < first
}

// goroutine is the calling goroutine's number, which only its stack says.
func goroutine() string {
	var buf [64]byte
	_, rest, _ := bytes.Cut(buf[:runtime.Stack(buf[:], false)], []byte(" "))
	id, _, _ := bytes.Cut(rest, []byte(" "))
	return string(id)
}
