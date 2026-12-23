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
}

// Run hands f to post, which runs it on the program's loop, and returns once
// it has run. What f panics with, Run does. Called from the loop, it runs f.
func Run(post func(func()), f func()) {
	if id := loop.Load(); id != nil && *id == goroutine() {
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

// goroutine is the calling goroutine's number, which only its stack says.
func goroutine() string {
	var buf [64]byte
	_, rest, _ := bytes.Cut(buf[:runtime.Stack(buf[:], false)], []byte(" "))
	id, _, _ := bytes.Cut(rest, []byte(" "))
	return string(id)
}
