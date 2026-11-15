//go:build !js

package gtk4rt

/*
#cgo pkg-config: gtk4
#include <gtk/gtk.h>

extern void snglRtDispatch(int idx);
extern void snglMenuEntryGone(gpointer data, GObject *where);

static void sngl_search_watch(GObject *o, int idx) {
    g_object_weak_ref(o, snglMenuEntryGone, GINT_TO_POINTER(idx));
}

// A GtkShortcutFunc is (widget, args, user_data) -> gboolean, which the
// dispatcher's trampolines do not fit.
static gboolean sngl_search_shortcut(GtkWidget *w, GVariant *args, gpointer data) {
    (void)w;
    (void)args;
    snglRtDispatch(GPOINTER_TO_INT(data));
    return TRUE;
}

// sngl_search_bar makes a GtkSearchBar holding a GtkSearchEntry it is
// connected to: Escape in the entry closes the bar.
static GtkWidget *sngl_search_bar(GtkWidget **entry) {
    GtkWidget *bar = gtk_search_bar_new();
    *entry = gtk_search_entry_new();
    gtk_widget_set_hexpand(*entry, TRUE);
    gtk_search_bar_set_child(GTK_SEARCH_BAR(bar), *entry);
    gtk_search_bar_connect_entry(GTK_SEARCH_BAR(bar), GTK_EDITABLE(*entry));
    return bar;
}

// sngl_search_toggle makes the toggle opening bar, its `active` bound to the
// bar's search mode both ways.
static GtkWidget *sngl_search_toggle(GtkWidget *bar) {
    GtkWidget *toggle = gtk_toggle_button_new();
    gtk_button_set_icon_name(GTK_BUTTON(toggle), "system-search-symbolic");
    g_object_bind_property(toggle, "active", bar, "search-mode-enabled", G_BINDING_BIDIRECTIONAL | G_BINDING_SYNC_CREATE);
    return toggle;
}

// sngl_search_shortcut_on has Control+F on win dispatch idx.
static void sngl_search_shortcut_on(GtkWidget *win, int idx) {
    GtkEventController *c = gtk_shortcut_controller_new();
    gtk_shortcut_controller_add_shortcut(GTK_SHORTCUT_CONTROLLER(c),
        gtk_shortcut_new(gtk_shortcut_trigger_parse_string("<Control>f"),
            gtk_callback_action_new(sngl_search_shortcut, GINT_TO_POINTER(idx), NULL)));
    gtk_widget_add_controller(win, c);
}
*/
import "C"

import (
	"unsafe"

	"duckfam.us/sngl/pkg/go/cbind"
)

// A search is a window's search field, while the window is searchable: a
// hidden widget among the window's content, as a way back is, which has the
// window show a search toggle in its header bar -- over the content where it
// has none -- and a GtkSearchBar under it, holding a GtkSearchEntry. Control+F
// opens the bar too, and Escape in the entry closes it. Opening and closing
// it, by the toggle, the shortcut or Escape, is reported as `searching`; each
// edit as `query`; and the entry activated, Enter, as `@search`.
type search struct {
	hint        string
	searching   bool
	query       string
	onSearching func(bool)
	onQuery     func(string)
	onSearch    func(string)
}

var searches = map[Handle]*search{}

// SearchNew makes a window's search, closed and empty.
func SearchNew() Handle {
	h := Nothing()
	searches[h] = &search{}
	gone := cbind.Register(func() { delete(searches, h) })
	C.sngl_search_watch((*C.GObject)(p(h)), C.int(gone))
	return h
}

// SearchSetHint sets the entry's placeholder.
func SearchSetHint(h Handle, hint string) {
	if s := searches[h]; s != nil && s.hint != hint {
		s.hint = hint
		s.changed(h)
	}
}

// SearchSetSearching opens or closes the bar. The program writing the value
// the bar already has -- its own report coming back through the binding --
// changes nothing.
func SearchSetSearching(h Handle, v bool) {
	if s := searches[h]; s != nil && s.searching != v {
		s.searching = v
		s.changed(h)
	}
}

// SearchSetQuery sets what the entry holds, which is no edit to report.
func SearchSetQuery(h Handle, q string) {
	if s := searches[h]; s != nil && s.query != q {
		s.query = q
		s.changed(h)
	}
}

// SearchOnSearching is where opening and closing the bar is reported.
func SearchOnSearching(h Handle, fn func(bool)) {
	if s := searches[h]; s != nil {
		s.onSearching = fn
	}
}

// SearchOnQuery is where each edit of the entry is reported.
func SearchOnQuery(h Handle, fn func(string)) {
	if s := searches[h]; s != nil {
		s.onQuery = fn
	}
}

// SearchOnSearch is the entry's `@search`, Enter in it.
func SearchOnSearch(h Handle, fn func(string)) {
	if s := searches[h]; s != nil {
		s.onSearch = fn
	}
}

// report is the window changing `searching` itself.
func (s *search) report(v bool) {
	if s.searching == v {
		return
	}
	s.searching = v
	if s.onSearching != nil {
		s.onSearching(v)
	}
}

func (s *search) changed(h Handle) {
	if t := searchHost(h); t != nil {
		t.applySearch()
	}
}

// searchHost is the window whose content holds the search h.
func searchHost(h Handle) *toplevel {
	parent := ParentOf(h)
	if parent == nil {
		return nil
	}
	return topOf(parent)
}

// searchOf is the first search among the window's content, or nil.
func (t *toplevel) searchOf() *search {
	for _, c := range children(t.box) {
		if s := searches[c]; s != nil {
			return s
		}
	}
	return nil
}

// buildSearch gives the window its search bar, prepended to its content
// where it holds a search and has none yet, and, once there is a window
// around the content, its toggle -- in the header bar where it has one, over
// the content where it has none -- and Control+F. The bar stays with the
// content, which outlives a window a harness makes around it, and is there
// without one, as a test builds the content; the toggle and the shortcut are
// the window's.
func (t *toplevel) buildSearch() {
	if t.searchOf() == nil {
		return
	}
	if t.searchBar == nil {
		var entry *C.GtkWidget
		t.searchBar = C.sngl_search_bar(&entry)
		t.searchEntry = entry
		C.gtk_box_prepend((*C.GtkBox)(p(t.box)), t.searchBar)
		Connect(Handle(unsafe.Pointer(t.searchBar)), "notify::search-mode-enabled", t.searchModeChanged)
		Connect(Handle(unsafe.Pointer(entry)), "changed", t.searchEdited)
		Connect(Handle(unsafe.Pointer(entry)), "activate", t.searchActivated)
	}
	if t.searchToggle == nil && t.win != nil {
		t.searchToggle = C.sngl_search_toggle(t.searchBar)
		if t.bar != nil {
			C.gtk_header_bar_pack_end((*C.GtkHeaderBar)(unsafe.Pointer(t.bar)), t.searchToggle)
		} else {
			C.gtk_widget_set_halign(t.searchToggle, C.GTK_ALIGN_END)
			C.gtk_box_prepend((*C.GtkBox)(p(t.box)), t.searchToggle)
		}
		C.sngl_search_shortcut_on((*C.GtkWidget)(unsafe.Pointer(t.win)), C.int(cbind.Register(t.openSearch)))
	}
}

// applySearch shows the bar and the toggle while the window holds a search,
// and puts the search's state on them.
func (t *toplevel) applySearch() {
	t.buildSearch()
	if t.searchBar == nil {
		return
	}
	s := t.searchOf()
	C.gtk_widget_set_visible(t.searchBar, gbool(s != nil))
	if t.searchToggle != nil {
		C.gtk_widget_set_visible(t.searchToggle, gbool(s != nil))
	}
	if s == nil {
		return
	}
	entry := Handle(unsafe.Pointer(t.searchEntry))
	hint, free := cstr(s.hint)
	C.gtk_search_entry_set_placeholder_text((*C.GtkSearchEntry)(unsafe.Pointer(t.searchEntry)), hint)
	free()
	EditableSetText(entry, s.query)
	open := C.gtk_search_bar_get_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar))) != 0
	if open != s.searching {
		C.gtk_search_bar_set_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar)), gbool(s.searching))
	}
}

// openSearch is Control+F: the bar opened, or focused where it is open.
func (t *toplevel) openSearch() {
	if t.searchOf() == nil || t.searchBar == nil {
		return
	}
	C.gtk_search_bar_set_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar)), 1)
	C.gtk_widget_grab_focus(t.searchEntry)
}

// searchModeChanged reports the bar opening or closing, and focuses the
// entry as it opens.
func (t *toplevel) searchModeChanged() {
	s := t.searchOf()
	if s == nil || t.searchBar == nil {
		return
	}
	open := C.gtk_search_bar_get_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar))) != 0
	if open {
		C.gtk_widget_grab_focus(t.searchEntry)
	}
	s.report(open)
}

func (t *toplevel) searchEdited() {
	s := t.searchOf()
	if s == nil {
		return
	}
	q := EditableGetText(Handle(unsafe.Pointer(t.searchEntry)))
	if q == s.query {
		return
	}
	s.query = q
	if s.onQuery != nil {
		s.onQuery(q)
	}
}

func (t *toplevel) searchActivated() {
	s := t.searchOf()
	if s == nil || s.onSearch == nil {
		return
	}
	s.onSearch(EditableGetText(Handle(unsafe.Pointer(t.searchEntry))))
}

// keySearch is Control+F pressed by a test, which the window's shortcut
// answers as GTK's own would, and is whether the search took it.
func (t *toplevel) keySearch(key string, ctrl, alt, meta bool) bool {
	if key != "f" || !ctrl || alt || meta || t.searchOf() == nil || t.searchBar == nil {
		return false
	}
	t.openSearch()
	return true
}

// typeSearch is a key a test presses in a window it built no GtkWindow
// around, which has no focus to ask: while the search bar is open its entry
// has it, as the bar focuses it as it opens, so the key is the entry's. It is
// whether the entry took the key.
func (t *toplevel) typeSearch(key string, shift bool) bool {
	if t.searchOf() == nil || t.searchBar == nil || C.gtk_search_bar_get_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar))) == 0 {
		return false
	}
	textKey(unsafe.Pointer(C.gtk_editable_get_delegate((*C.GtkEditable)(unsafe.Pointer(t.searchEntry)))), key, shift)
	return true
}

// closeSearch is Escape that nothing took closing the bar while it is open,
// before the window goes back, and is whether it closed.
func (t *toplevel) closeSearch() bool {
	if t.searchOf() == nil || t.searchBar == nil || C.gtk_search_bar_get_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar))) == 0 {
		return false
	}
	C.gtk_search_bar_set_search_mode((*C.GtkSearchBar)(unsafe.Pointer(t.searchBar)), 0)
	return true
}
