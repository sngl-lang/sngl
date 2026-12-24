package bubbletea

import "testing"

// asyncRunSrc starts work that waits to be let go, then reads and writes the
// state a later click writes meanwhile: written as a literal, named, and held
// in state. It also keeps a closure in state that a later click calls.
const asyncRunSrc = `
import async "sngl:async"
import go "sngl:language/go"
import time "sngl:time"
import ui "sngl:ui"

#[go.native("duckfam.us/sngl/codegen/platform/bubbletea/internal/asynchook", "asynchook.Wait")]
#[go.async]
func wait()

#[go.native("duckfam.us/sngl/codegen/platform/bubbletea/internal/asynchook", "asynchook.Report")]
func report(v int)

var (
    n = 1
    xs list[int] = [1]
    seen = 0
    later func() = func() {}
    held func() = func() {}
)

#[go.native("time", "time.AfterFunc", schedules)]
func afterFunc(d time.duration, f func())

func bumped() {
    n = n + 1
}

func work() {
    wait()
    n = n + xs[0]
    report(n)
}

ui.app(title="Async") {
    ui.button(text="read", @click {
        async.start(func() {
            wait()
            n = n + xs[0]
            report(n)
        })
    })
    ui.button(text="set", @click {
        n = 5
    })
    ui.button(text="bump", @click {
        n = 9
        xs[0] = 9
    })
    ui.button(text="arm", @click {
        later = func() {
            seen = n
        }
    })
    ui.button(text="fire", @click {
        later()
    })
    ui.button(text="named", @click {
        async.start(work)
    })
    ui.button(text="hold", @click {
        held = func() {
            n = n + 1
        }
    })
    ui.button(text="held", @click {
        async.start(held)
    })
    ui.button(text="after", @click {
        afterFunc(1ms, func() {
            n = n + 1
        })
    })
    ui.button(text="afterNamed", @click {
        afterFunc(1ms, bumped)
    })
}
`

const asyncRunDriver = `package ui

import (
	"testing"

	"charm.land/bubbletea/v2"

	"duckfam.us/sngl/codegen/platform/bubbletea/internal/asynchook"
)

func press(m Model, focus int) Model {
	m.__focusID = focus
	nm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return nm.(Model)
}

// What follows a wait runs in an Update of its own: it reads what the Updates
// since wrote, writes what the program shows, and races with none of them.
func TestStartedWorkGoesOnInAnUpdate(t *testing.T) {
	for _, start := range []int{0, 5} {
		m := press(New(), 1)
		m = press(m, start)
		m = press(m, 2)
		asynchook.Release()
		next, _ := m.Update(__snglAwaitPost())
		m = next.(Model)
		if v := <-asynchook.Reported(); v != 18 || m.n != 18 {
			t.Fatalf("work %d reported %d and left n=%d, want 18", start, v, m.n)
		}
	}
}

// One held in state writes the live state too.
func TestStartedHeldFuncWritesTheLiveState(t *testing.T) {
	m := press(New(), 6)
	m = press(m, 1)
	m = press(m, 7)
	if m.n != 6 {
		t.Fatalf("n=%d, want 6", m.n)
	}
}

// What a scheduler of the program's own calls, from a goroutine of its own, is
// run in an Update.
func TestAProgramsSchedulerCallsBackInAnUpdate(t *testing.T) {
	for _, start := range []int{8, 9} {
		m := press(New(), start)
		m = press(m, 1)
		next, _ := m.Update(__snglAwaitPost())
		m = next.(Model)
		if m.n != 6 {
			t.Fatalf("callback %d left n=%d, want 6", start, m.n)
		}
	}
}

// A closure kept in state and called by a later Update writes the state
// that Update hands back.
func TestAKeptClosureWritesTheLiveState(t *testing.T) {
	m := press(New(), 3)
	m.n = 7
	m = press(m, 4)
	if m.seen != 7 {
		t.Fatalf("seen=%d, want 7", m.seen)
	}
}
`

// TestStartedWorkAndKeptClosuresInTheEmittedProgram runs the emitted program
// under the race detector.
func TestStartedWorkAndKeptClosuresInTheEmittedProgram(t *testing.T) {
	runEmittedProgram(t, asyncRunSrc, asyncRunDriver, "-race")
}
