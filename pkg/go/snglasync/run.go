package snglasync

import (
	"bytes"
	"runtime"
	"slices"
	"sync"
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

// lives holds, by goroutine, the lifetimes Go started it under.
var lives sync.Map

// Go runs f on a goroutine of its own, for the requests made under ids. Once
// every one has ended, what f reads through Run may be gone: a fault there ends
// the goroutine rather than the program. Run does the same, without reading,
// where one of ids was begun before the last Loop and so is an earlier test's.
func Go(f func(), ids ...int) {
	go func() {
		id := goroutine()
		lives.Store(id, ids)
		defer lives.Delete(id)
		f()
	}()
}

// Run hands f to post, which runs it on the program's loop, and returns once
// it has run. What f panics with, Run does. Called from the loop, it runs f.
func Run(post func(func()), f func()) {
	id := goroutine()
	if l := loop.Load(); l != nil && *l == id {
		f()
		return
	}
	var ids []int
	if v, ok := lives.Load(id); ok {
		ids = v.([]int)
	}
	over := false
	done := make(chan any, 1)
	post(func() {
		defer func() {
			r := recover()
			if _, fault := r.(runtime.Error); fault && givenUp(ids) {
				over, r = true, nil
			}
			done <- r
		}()
		if over = earlier(ids); !over {
			f()
		}
	})
	if r := <-done; r != nil {
		panic(r)
	}
	if over {
		runtime.Goexit()
	}
}

func givenUp(ids []int) bool {
	return len(ids) > 0 && !slices.ContainsFunc(ids, func(id int) bool { return !Ended(id) })
}

func earlier(ids []int) bool {
	mu.Lock()
	defer mu.Unlock()
	return slices.ContainsFunc(ids, func(id int) bool { return id != 0 && id < first })
}

// goroutine is the calling goroutine's number, which only its stack says.
func goroutine() string {
	var buf [64]byte
	_, rest, _ := bytes.Cut(buf[:runtime.Stack(buf[:], false)], []byte(" "))
	id, _, _ := bytes.Cut(rest, []byte(" "))
	return string(id)
}
