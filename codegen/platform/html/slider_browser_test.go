//go:build !js

package html

import (
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// A slider's thumb is the finger's while it drags: the program writing the
// value it follows -- a playing track's position, here a timer's -- does not
// pull the thumb back, and letting go commits where the finger left it,
// once. After the release the thumb follows the program again.
func TestASliderKeepsItsThumbWhileItIsDragged(t *testing.T) {
	src := `
import ui "sngl:ui"
import time "sngl:time"
component App() ui.node {
    var at = 0.0
    var ticks = 0
    var odd = false
    var seen = "none"
    var heard = 0
    ui.vbox {
        ui.slider(value=at, max=1, style={width=200px}, @change(v) {
            heard = heard + 1
            seen = v > 0.5 ? "right" : "left"
        })
        ui.text(value="{seen} {heard}")
    }
    time.timer(interval=20ms, @tick {
        ticks = ticks + 1
        odd = !odd
        at = odd ? 0.1 : 0.0
    })
}
ui.window(title="S") { App() }
`
	inBrowser(t, src, func(page *rod.Page) {
		r := page.MustElement(`input[type="range"]`)
		box := r.MustShape().Box()
		y := box.Y + box.Height/2
		page.Mouse.MustMoveTo(box.X+box.Width*0.1, y)
		page.Mouse.MustDown(proto.InputMouseButtonLeft)
		if err := page.Mouse.MoveLinear(proto.Point{X: box.X + box.Width*0.9, Y: y}, 5); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		if v := r.MustEval(`() => Number(this.value)`).Num(); v < 0.5 {
			t.Errorf("the program's writes pulled the held thumb back to %v", v)
		}
		if got := page.MustElement("span").MustText(); !strings.HasPrefix(got, "none 0") {
			t.Errorf("the drag committed before it was let go: %q", got)
		}
		page.Mouse.MustUp(proto.InputMouseButtonLeft)
		time.Sleep(100 * time.Millisecond)
		if got := page.MustElement("span").MustText(); !strings.HasPrefix(got, "right 1") {
			t.Errorf("letting go should commit where the finger left the thumb, once; the page reads %q", got)
		}
		time.Sleep(100 * time.Millisecond)
		if v := r.MustEval(`() => Number(this.value)`).Num(); v > 0.2 {
			t.Errorf("after the release the thumb stayed at %v rather than following the program", v)
		}
	})
}
