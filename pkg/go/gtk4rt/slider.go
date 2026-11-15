//go:build !js

package gtk4rt

/*
#cgo pkg-config: gtk4
#include <gtk/gtk.h>
#include <stdlib.h>

extern void snglRtDispatch(int idx);
extern void snglToplevelGone(gpointer data, GObject *where);

// A range reports a change the user makes through `change-value`, before the
// value is applied, and every change through `value-changed`, after. The
// first marks the second as the user's; a value this package sets is marked
// quiet, so a mark a `change-value` that moved nothing left behind is
// cleared rather than taken for the user's.
static gboolean sngl_slider_user(GtkRange *r, GtkScrollType t, double v, gpointer data) {
    (void)t;
    (void)v;
    (void)data;
    g_object_set_data(G_OBJECT(r), "sngl-user", GINT_TO_POINTER(1));
    return FALSE;
}
static void sngl_slider_changed(GtkRange *r, gpointer data) {
    if (g_object_get_data(G_OBJECT(r), "sngl-quiet") != NULL) return;
    if (g_object_get_data(G_OBJECT(r), "sngl-user") == NULL) return;
    g_object_set_data(G_OBJECT(r), "sngl-user", NULL);
    snglRtDispatch(GPOINTER_TO_INT(data));
}
// A press and a release on the scale, heard in the capture phase, before the
// range's own gestures claim them, and passed on to them.
typedef struct { int press, release; } sngl_slider_hands;
static gboolean sngl_slider_event(GtkEventControllerLegacy *c, GdkEvent *e, gpointer data) {
    (void)c;
    sngl_slider_hands *h = data;
    switch (gdk_event_get_event_type(e)) {
    case GDK_BUTTON_PRESS:
    case GDK_TOUCH_BEGIN:
        snglRtDispatch(h->press);
        break;
    case GDK_BUTTON_RELEASE:
    case GDK_TOUCH_END:
    case GDK_TOUCH_CANCEL:
    case GDK_GRAB_BROKEN:
        snglRtDispatch(h->release);
        break;
    default:
        break;
    }
    return FALSE;
}
static void sngl_slider_free(gpointer data, GClosure *c) {
    (void)c;
    g_free(data);
}
// A horizontal scale drawing no value of its own and keeping every digit a
// drag reaches: GtkScale rounds a user's value to the one digit it draws.
static GtkWidget *sngl_slider_new(int changed, int press, int release) {
    GtkWidget *w = gtk_scale_new(GTK_ORIENTATION_HORIZONTAL, NULL);
    gtk_scale_set_draw_value(GTK_SCALE(w), FALSE);
    gtk_range_set_round_digits(GTK_RANGE(w), -1);
    gtk_widget_set_size_request(w, 160, -1);
    g_signal_connect(w, "change-value", G_CALLBACK(sngl_slider_user), NULL);
    g_signal_connect(w, "value-changed", G_CALLBACK(sngl_slider_changed), GINT_TO_POINTER(changed));
    GtkEventController *legacy = gtk_event_controller_legacy_new();
    gtk_event_controller_set_propagation_phase(legacy, GTK_PHASE_CAPTURE);
    sngl_slider_hands *h = g_new(sngl_slider_hands, 1);
    h->press = press;
    h->release = release;
    g_signal_connect_data(legacy, "event", G_CALLBACK(sngl_slider_event), h, sngl_slider_free, 0);
    gtk_widget_add_controller(w, legacy);
    return w;
}
static void sngl_slider_watch(GObject *o, int idx) {
    g_object_weak_ref(o, snglToplevelGone, GINT_TO_POINTER(idx));
}
static void sngl_slider_set(GtkWidget *w, double lo, double hi, double step, double v) {
    g_object_set_data(G_OBJECT(w), "sngl-quiet", GINT_TO_POINTER(1));
    gtk_range_set_range(GTK_RANGE(w), lo, hi);
    gtk_range_set_increments(GTK_RANGE(w), step, step);
    gtk_range_set_value(GTK_RANGE(w), v);
    g_object_set_data(G_OBJECT(w), "sngl-quiet", NULL);
    g_object_set_data(G_OBJECT(w), "sngl-user", NULL);
}
// A user's move of the thumb to v, as a key or a drag reports it; for tests.
static void sngl_slider_user_move(GtkWidget *w, double v) {
    gboolean stop = FALSE;
    g_signal_emit_by_name(w, "change-value", GTK_SCROLL_JUMP, v, &stop);
}
static double sngl_slider_get(GtkWidget *w) { return gtk_range_get_value(GTK_RANGE(w)); }
static void sngl_slider_label(GtkWidget *w, const char *label) {
    if (label[0] == '\0') {
        gtk_accessible_reset_property(GTK_ACCESSIBLE(w), GTK_ACCESSIBLE_PROPERTY_LABEL);
    } else {
        gtk_accessible_update_property(GTK_ACCESSIBLE(w), GTK_ACCESSIBLE_PROPERTY_LABEL, label, -1);
    }
}
*/
import "C"

import (
	"math"
	"unsafe"

	"duckfam.us/sngl/pkg/go/cbind"
)

// A slider is a `ui.slider` on gtk4: a horizontal GtkScale. Its value is the
// program's and one-way, and what it reports is a commit -- a drag let go, a
// key or a wheel moving it -- so the scale is watched for the user's changes
// and for a press and release, which no GTK signal of a range says.
//
// While a press is down the thumb is the user's, and a value the program
// writes meanwhile is dropped; the user's changes are held until the release
// commits the last of them. A value the user leaves stays until the program
// writes another.
type slider struct {
	min, max, step, value float64
	dragging, pending     bool
	onCommit              func(float64)
}

var sliders = map[Handle]*slider{}

func SliderNew() Handle {
	s := &slider{max: 1}
	var h Handle
	changed := cbind.Register(func() { s.changed(h) })
	press := cbind.Register(func() { s.dragging = true })
	release := cbind.Register(func() { s.release(h) })
	h = Handle(unsafe.Pointer(C.sngl_slider_new(C.int(changed), C.int(press), C.int(release))))
	sliders[h] = s
	gone := cbind.Register(func() {
		delete(sliders, h)
		cbind.Release(changed)
		cbind.Release(press)
		cbind.Release(release)
	})
	C.sngl_slider_watch((*C.GObject)(p(h)), C.int(gone))
	s.apply(h)
	return h
}

// release is the press let go, which commits what the user moved the thumb
// to while it was down.
func (s *slider) release(h Handle) {
	s.dragging = false
	if s.pending {
		s.pending = false
		s.commit(h)
	}
}

func (s *slider) changed(h Handle) {
	if s.dragging {
		s.pending = true
		return
	}
	s.commit(h)
}

// commit reports the value the scale holds, kept to the step from min.
func (s *slider) commit(h Handle) {
	v := float64(C.sngl_slider_get(widget(h)))
	if s.step > 0 {
		v = math.Min(s.min+math.Round((v-s.min)/s.step)*s.step, math.Max(s.min, s.max))
		s.set(h, v)
	}
	if s.onCommit != nil {
		s.onCommit(v)
	}
}

// apply writes the range and the program's value, quietly.
func (s *slider) apply(h Handle) {
	s.set(h, s.value)
}

func (s *slider) set(h Handle, v float64) {
	hi := math.Max(s.min, s.max)
	by := s.step
	if by <= 0 {
		by = (hi - s.min) / 20
	}
	C.sngl_slider_set(widget(h), C.double(s.min), C.double(hi), C.double(by), C.double(v))
}

// SliderSetValue is the program's value, which the thumb moves to unless the
// user holds it.
func SliderSetValue(h Handle, v float64) {
	if s := sliders[h]; s != nil {
		s.value = v
		if !s.dragging {
			s.apply(h)
		}
	}
}

func SliderSetMin(h Handle, v float64) {
	if s := sliders[h]; s != nil {
		s.min = v
		s.apply(h)
	}
}

func SliderSetMax(h Handle, v float64) {
	if s := sliders[h]; s != nil {
		s.max = v
		s.apply(h)
	}
}

func SliderSetStep(h Handle, v float64) {
	if s := sliders[h]; s != nil {
		s.step = v
		s.apply(h)
	}
}

// SliderSetLabel is the scale's accessible label.
func SliderSetLabel(h Handle, label string) {
	cs := C.CString(label)
	defer C.free(unsafe.Pointer(cs))
	C.sngl_slider_label(widget(h), cs)
}

func SliderSetDisabled(h Handle, disabled bool) {
	C.gtk_widget_set_sensitive(widget(h), gbool(!disabled))
}

func SliderSetFocusable(h Handle, focusable bool) {
	C.gtk_widget_set_focusable(widget(h), gbool(focusable))
}

// SliderOnCommit is the handler a `@commit` attaches.
func SliderOnCommit(h Handle, fn func(float64)) {
	if s := sliders[h]; s != nil {
		s.onCommit = fn
	}
}

// SliderCommit puts v under the thumb and reports it as the user's commit;
// for tests.
func SliderCommit(h Handle, v float64) {
	if s := sliders[h]; s != nil {
		s.set(h, v)
		s.commit(h)
	}
}

// sliderUserMove moves the thumb to v as the user does; for tests.
func sliderUserMove(h Handle, v float64) {
	C.sngl_slider_user_move(widget(h), C.double(v))
}

// sliderGet is the value the scale holds; for tests.
func sliderGet(h Handle) float64 { return float64(C.sngl_slider_get(widget(h))) }
