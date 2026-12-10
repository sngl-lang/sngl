package fynelayout

import (
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
)

// Toplevel is what a `ui.window` is on fyne: a node holding its content in a
// box, which the program attaches to the application (App) like any node to
// its parent. Attaching one creates the fyne.Window showing the box, and puts
// it on screen when it is visible; detaching one closes that window.
//
// So the window lives exactly as long as the node does in the tree: a window
// under `if details` is created when the condition turns true and closed,
// content and all, when it turns false. Hiding without closing is `visible`.
type Toplevel struct {
	*fyne.Container
	title   string
	visible bool
	w       fyne.Window
	// attached is whether the node is the application's child.
	attached bool
	// OnVisible is where the window reports a change of `visible` it made
	// itself: the window manager's close, or a start with nothing on screen.
	OnVisible func(bool)
	// OnClosed is the window's `@closed`, run after a window manager's close
	// has been reported as `visible = false`.
	OnClosed func()
	// OnKey is the window's `@key` (HearKeys): each key pressed in it, before
	// anything in it hears the key, reporting whether it stopped the key.
	OnKey func(e KeyPress) (stopped bool)
	// muted is a key being delivered that OnKey has heard already (PressKey).
	muted bool
	// heard is a key OnKey heard ahead of the step that delivers it, and
	// heardStopped its verdict (key.go).
	heard        string
	heardStopped bool
	// icon is the image source a `ui.window`'s favicon is.
	icon *ImageSource
	// back is the button over the content a Back among it shows, made the
	// first time one does, so a window that never goes back lays out as it
	// did.
	back *Button
}

// App is the parent a node at the root of the package body is attached to.
// It is no container a window shows: InsertBefore, SlotAnchor and Remove
// answer for the application when they are handed it.
var App = container.NewWithoutLayout()

var (
	app fyne.App
	// started is whether the loop is running: a window attached before then
	// is created when it starts.
	started bool
	// hidden is a start with no window on screen -- `@run` never called
	// `run` -- which a window's close does not end.
	hidden   bool
	attached []*Toplevel
	// anchor is a window never shown. fyne's driver quits when its last
	// window closes, and a window the tree destroys, or a start with none on
	// screen, is not the program ending.
	anchor fyne.Window
)

// NewToplevel makes a toplevel and its content box. The window is made when
// the node is attached to the application and the loop is running.
func NewToplevel() *Toplevel {
	t := &Toplevel{Container: NewVBox(), visible: true}
	toplevels[t.Container] = t
	return t
}

// SetTitle sets the title the window shows.
func (t *Toplevel) SetTitle(s string) {
	t.title = s
	if t.w != nil {
		t.w.SetTitle(s)
	}
}

// SetVisible shows or hides the window. The program writing the value the
// window already has -- its own report coming back through the binding --
// changes nothing.
func (t *Toplevel) SetVisible(v bool) {
	if t.visible == v {
		return
	}
	t.visible = v
	if t.w == nil {
		return
	}
	if v {
		t.w.Show()
	} else {
		t.w.Hide()
	}
}

// applyMenu sets the window's main menu from the entries among its content: a
// menu per top-level entry, holding its submenu, or the entry alone where it
// has none. A main menu draws no separators, so a top-level group's entries
// are menus in its place.
func (t *Toplevel) applyMenu() {
	for _, e := range entriesIn(t.Container) {
		e.adopt(t)
	}
	top := ungrouped(entriesIn(t.Container))
	if t.w == nil {
		return
	}
	if len(top) == 0 {
		if t.w.MainMenu() != nil {
			t.w.SetMainMenu(nil)
		}
		return
	}
	menus := make([]*fyne.Menu, 0, len(top))
	for _, e := range top {
		kids := e.entries()
		if len(kids) == 0 {
			kids = []*MenuEntry{e}
		}
		menus = append(menus, fyne.NewMenu(e.label, menuItems(kids)...))
	}
	t.w.SetMainMenu(fyne.NewMainMenu(menus...))
}

// ungrouped is entries with each group's entries in its place.
func ungrouped(entries []*MenuEntry) []*MenuEntry {
	var out []*MenuEntry
	for _, e := range entries {
		if e.group {
			out = append(out, ungrouped(e.entries())...)
		} else {
			out = append(out, e)
		}
	}
	return out
}

// menuItems is an item per entry, a group's entries in its place with a
// separator between them and the items on either side. A group with no
// entries draws nothing, and a group in a group is part of it.
func menuItems(entries []*MenuEntry) []*fyne.MenuItem {
	items := make([]*fyne.MenuItem, 0, len(entries))
	afterGroup := false
	for _, e := range entries {
		if e.group {
			inner := menuItems(ungrouped(e.entries()))
			if len(inner) == 0 {
				continue
			}
			if len(items) > 0 {
				items = append(items, fyne.NewMenuItemSeparator())
			}
			items = append(items, inner...)
			afterGroup = true
			continue
		}
		if afterGroup {
			items = append(items, fyne.NewMenuItemSeparator())
			afterGroup = false
		}
		it := fyne.NewMenuItem(e.label, e.Select)
		it.Disabled = e.disabled
		it.Checked = e.checked
		if kids := e.entries(); len(kids) > 0 {
			it.ChildMenu = fyne.NewMenu("", menuItems(kids)...)
		}
		items = append(items, it)
	}
	return items
}

// Visible is the value SetVisible last wrote or the window last reported.
func (t *Toplevel) Visible() bool { return t.visible }

// RequestClose closes the window the way the window manager's close button
// does.
func (t *Toplevel) RequestClose() {
	if t.w != nil {
		t.closeRequested()
	}
}

func (t *Toplevel) create() {
	if t.w != nil {
		return
	}
	t.w = app.NewWindow(t.title)
	// fyne lays SetContent's tree out against the current size, so the
	// content goes in before the resize.
	t.w.SetContent(t.Container)
	t.w.Resize(fyne.NewSize(480, 640))
	t.w.SetCloseIntercept(t.closeRequested)
	t.hearKeys()
	t.applyIcon()
	t.applyMenu()
}

func (t *Toplevel) report(v bool) {
	if t.visible == v {
		return
	}
	t.visible = v
	if t.OnVisible != nil {
		t.OnVisible(v)
	}
}

// closeRequested is the window manager's close. It is reported as the window
// going off screen, and then as `@closed`; what the handlers do decides what
// exists. A close that leaves nothing on screen ends the program, unless it
// started with nothing on screen.
func (t *Toplevel) closeRequested() {
	if t.w != nil {
		t.w.Hide()
	}
	t.report(false)
	if t.OnClosed != nil {
		t.OnClosed()
	}
	if hidden {
		return
	}
	for _, x := range attached {
		if x.w != nil && x.visible {
			return
		}
	}
	app.Quit()
}

// AppAttach makes o, a Toplevel, a child of the application. Before the loop
// starts it is created when the loop does; after, it is created at once, and
// put on screen when it is visible.
func AppAttach(o fyne.CanvasObject) {
	t, ok := o.(*Toplevel)
	if !ok || t.attached {
		return
	}
	t.attached = true
	attached = append(attached, t)
	toplevels[t.Container] = t
	if started {
		t.create()
		if t.visible {
			t.w.Show()
		}
	}
}

// AppDetach takes o out of the application, and closes its window.
func AppDetach(o fyne.CanvasObject) {
	t, ok := o.(*Toplevel)
	if !ok || !t.attached {
		return
	}
	t.attached = false
	attached = slices.DeleteFunc(attached, func(x *Toplevel) bool { return x == t })
	delete(toplevels, t.Container)
	if t.w != nil {
		w := t.w
		t.w = nil
		w.SetContent(container.NewStack())
		w.Close()
	}
}

// Remove takes o out of c, which a render slot does to each entry before it
// renders again: detaching a toplevel when c is the application.
func Remove(c *fyne.Container, o fyne.CanvasObject) {
	if c == App {
		AppDetach(o)
		return
	}
	c.Remove(o)
	menuMoved(c, o)
}

// RunWindows runs the loop over the toplevels attached so far and those
// attached later. show puts the visible ones on screen at start; without it
// the loop runs with nothing on screen, each window reporting itself hidden,
// until one is opened or attached. SIGINT and SIGTERM end the loop, so the
// program's main tears the application down before the process ends.
func RunWindows(a fyne.App, show bool) {
	app = a
	hidden = !show
	anchor = app.NewWindow("")
	started = true
	for _, t := range slices.Clone(attached) {
		t.create()
		switch {
		case show && t.visible:
			t.w.Show()
		case !show:
			t.report(false)
		}
	}
	// fyne's driver quits on these too, but registers from a goroutine Run
	// starts, and misses a signal sent while the loop starts up.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		if _, ok := <-sig; ok {
			fyne.Do(app.Quit)
		}
	}()
	app.Run()
	signal.Stop(sig)
	close(sig)
}

// Add puts o in the window's box, or makes it the window's icon when it is an
// image source: a `ui.window`'s favicon. A menu entry joins the window's menu.
func (t *Toplevel) Add(o fyne.CanvasObject) {
	if s, ok := o.(*ImageSource); ok {
		t.icon = s
		s.onChange = t.applyIcon
		t.applyIcon()
		return
	}
	Adopt(t.Container, o)
	t.Container.Add(o)
	menuMoved(t.Container, o)
}

func (t *Toplevel) applyIcon() {
	if t.w == nil || t.icon == nil {
		return
	}
	if r := t.icon.Resource(); r != nil {
		t.w.SetIcon(r)
	}
}

// RefuseRunAgain ends the process when an `@run` handler calls its `run` a
// second time: the tree run presents is built once, before the handler, and
// the first run tore it down. pos is where the handler is written.
func RefuseRunAgain(pos string) {
	fmt.Fprintf(os.Stderr, "%s: run called again; an application runs once per process\n", pos)
	os.Exit(2)
}
