package fynelayout_test

import (
	"testing"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"duckfam.us/sngl/pkg/go/fynelayout"
)

// Every sngl:ui Icon shows an icon and no text, on a button the same size
// whichever it is; a filled one is of high importance, and a disabled one
// is not tapped.
func TestIconButtonShowsEveryIconAtOneSize(t *testing.T) {
	fynetest.NewApp()
	b := fynelayout.NewButton("", nil)
	w := fynetest.NewWindow(b)
	defer w.Close()

	var size fyne.Size
	for _, name := range []string{"play", "pause", "stop", "skipPrevious", "skipNext", "seekBack", "seekForward"} {
		b.SetIcon(name)
		if b.Icon == nil || b.Text != "" {
			t.Fatalf("%s: icon %v, text %q", name, b.Icon, b.Text)
		}
		if size == (fyne.Size{}) {
			size = b.MinSize()
		} else if b.MinSize() != size {
			t.Fatalf("%s: size %v, where play's is %v", name, b.MinSize(), size)
		}
	}

	b.SetVariant("filled")
	if b.Importance != widget.HighImportance {
		t.Fatalf("filled is of importance %v", b.Importance)
	}
	b.SetVariant("plain")
	if b.Importance != widget.LowImportance {
		t.Fatalf("plain is of importance %v", b.Importance)
	}

	tapped := 0
	b.OnTapped = func() { tapped++ }
	b.SetDisabled(true)
	fynetest.Tap(b)
	b.SetDisabled(false)
	fynetest.Tap(b)
	if tapped != 1 {
		t.Fatalf("tapped %d times, once disabled and once not", tapped)
	}
}
