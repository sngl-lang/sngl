package sngl_test

import (
	"strings"
	"testing"

	"duckfam.us/sngl/internal/testinputs"
)

// ktOverrideOffKotlin are the targets emitting no Kotlin a #[kt.override]
// func is built for: nothing hooks it to a host method there, and it is
// an ordinary func.
var ktOverrideOffKotlin = []pipelineTarget{{"go", "win32"}, {"go", "gtk4"}, {"go", "fyne"}, {"go", "bubbletea"}, {"go", "html"}}

// A #[kt.override] func is a func the host class also calls. A build for a
// target that emits no Kotlin has no host to call it, so it is what any func
// is there: shaken when nothing reaches it, generated when something does, and
// declined when what reaches it takes a type only Android spells.
func TestKtOverrideOffKotlin(t *testing.T) {
	testinputs.Packages(t, ".", "./pkg/go/...", "./lib/...")
	const header = `-- app.sngl --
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

    #[kt.override("onKeyUp", super=never)]
    func keyUp(code int) bool {
        down = false
        return code == 4
    }
`
	cases := []struct {
		name, body, declines string
	}{
		// Nothing calls any of them, so none is generated, the
		// Android-typed two included.
		{name: "unreached", body: `
    ui.text(value=down ? "down" : "up")
`},
		// The program calls keyUp, whose types every target spells.
		{name: "portable", body: `
    ui.button(text=down ? "down" : "up", @click {
        keyUp(4)
    })
`},
		// The program calls created, which takes an android.Bundle.
		{name: "android-typed", declines: "app.sngl:16:5: func keys.created names Bundle, the Kotlin class android.os.Bundle", body: `
    ui.button(text=down ? "down" : "up", @click {
        created(null)
    })
`},
	}
	for _, c := range cases {
		archive := []byte(header + c.body + "}\n\nui.app {\n    keys()\n}\n")
		for _, tg := range ktOverrideOffKotlin {
			t.Run(c.name+"/"+tg.plat, func(t *testing.T) {
				skip := runPipeline(t, archive, tg.lang, tg.plat)
				switch {
				case c.declines == "" && skip != "":
					t.Fatalf("did not build: %s", skip)
				case c.declines != "" && (!strings.HasPrefix(skip, "declined: ") || !strings.Contains(skip, c.declines)):
					t.Fatalf("want a decline naming %s, got %q", c.declines, skip)
				}
			})
		}
	}
}
