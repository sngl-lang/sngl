package sngl_test

import (
	"testing"

	"duckfam.us/sngl/internal/testinputs"
)

// A #[kt.override] func is a method of a Kotlin host class, so a build for a
// target that emits no Kotlin drops it: its Android-typed parameters have no
// spelling in Go, and nothing there can call it.
func TestKtOverrideDroppedOffKotlin(t *testing.T) {
	testinputs.Packages(t, ".", "./pkg/go/...", "./lib/...")
	archive := []byte(`-- app.sngl --
import android "sngl:platform/android"
import kt "sngl:language/kotlin"
import ui "sngl:ui"

#[kt.native("android.view.KeyEvent")]
struct KeyEvent {}

component keys ui.node {
    var down = false

    #[kt.override("onKeyDown", super=never)]
    func keyDown(code int, event KeyEvent) bool {
        return down && code == 4
    }

    #[kt.override("onCreate")]
    func created(saved option[android.Bundle]) {
        down = true
    }

    ui.text(value=down ? "down" : "up")
}

ui.app {
    keys()
}
`)
	for _, tg := range []pipelineTarget{{"go", "win32"}, {"go", "gtk4"}, {"go", "fyne"}, {"go", "bubbletea"}} {
		t.Run(tg.plat, func(t *testing.T) {
			if skip := runPipeline(t, archive, tg.lang, tg.plat); skip != "" {
				t.Fatalf("did not build: %s", skip)
			}
		})
	}
}
