/* A `ui.slider` on GTK, for a program in either language: a horizontal
 * GtkScale. Its value is the program's and one-way, and what it reports is a
 * commit -- a drag let go, a key or a wheel moving it -- so the scale is
 * watched for the user's changes and for a press and release, which no GTK
 * signal of a range says.
 *
 * While a press is down the thumb is the user's, and a value the program
 * writes meanwhile is dropped; the user's changes are held until the release
 * commits the last of them. A value the user leaves stays until the program
 * writes another. */
#include "sngl_gtk.h"

#include <math.h>

typedef struct {
    double min, max, step, value;
    bool dragging, pending, quiet, user;
    SnglFn on_commit;
    void *ctx;
    GDestroyNotify release;
} SnglSlider;

static SnglSlider *sngl_slider_of(GtkWidget *w) {
    return w ? g_object_get_data(G_OBJECT(w), "sngl-slider") : NULL;
}

static void sngl_slider_free(gpointer data) {
    SnglSlider *s = data;
    if (s->release) s->release(s->ctx);
    g_free(s);
}

/* Writes the range and v, quietly. */
static void sngl_slider_put(GtkWidget *w, SnglSlider *s, double v) {
    double hi = fmax(s->min, s->max);
    double by = s->step > 0 ? s->step : (hi - s->min) / 20;
    s->quiet = true;
    gtk_range_set_range(GTK_RANGE(w), s->min, hi);
    gtk_range_set_increments(GTK_RANGE(w), by, by);
    gtk_range_set_value(GTK_RANGE(w), v);
    s->quiet = false;
    s->user = false;
}

/* Reports the value the scale holds, kept to the step from min. */
static void sngl_slider_report(GtkWidget *w, SnglSlider *s) {
    double v = gtk_range_get_value(GTK_RANGE(w));
    if (s->step > 0) {
        v = fmin(s->min + round((v - s->min) / s->step) * s->step, fmax(s->min, s->max));
        sngl_slider_put(w, s, v);
    }
    if (s->on_commit) s->on_commit(s->ctx);
}

/* A range reports a change the user makes through `change-value`, before the
 * value is applied, and every change through `value-changed`, after. The
 * first marks the second as the user's; a value the runtime sets is quiet,
 * so a mark a `change-value` that moved nothing left behind is cleared
 * rather than taken for the user's. */
static gboolean sngl_slider_user(GtkRange *r, GtkScrollType t, double v, gpointer data) {
    (void)r;
    (void)t;
    (void)v;
    ((SnglSlider *)data)->user = true;
    return FALSE;
}

static void sngl_slider_changed(GtkRange *r, gpointer data) {
    SnglSlider *s = data;
    if (s->quiet || !s->user) return;
    s->user = false;
    if (s->dragging) {
        s->pending = true;
        return;
    }
    sngl_slider_report(GTK_WIDGET(r), s);
}

/* A press and a release on the scale, heard in the capture phase, before the
 * range's own gestures claim them, and passed on to them. A release commits
 * what the user moved the thumb to while the press was down. */
static gboolean sngl_slider_event(GtkEventControllerLegacy *c, GdkEvent *e, gpointer data) {
    SnglSlider *s = data;
    switch (gdk_event_get_event_type(e)) {
    case GDK_BUTTON_PRESS:
    case GDK_TOUCH_BEGIN:
        s->dragging = true;
        break;
    case GDK_BUTTON_RELEASE:
    case GDK_TOUCH_END:
    case GDK_TOUCH_CANCEL:
    case GDK_GRAB_BROKEN:
        s->dragging = false;
        if (s->pending) {
            s->pending = false;
            sngl_slider_report(gtk_event_controller_get_widget(GTK_EVENT_CONTROLLER(c)), s);
        }
        break;
    default:
        break;
    }
    return FALSE;
}

/* A horizontal scale drawing no value of its own and keeping every digit a
 * drag reaches: GtkScale rounds a user's value to the one digit it draws. */
GtkWidget *sngl_slider_new(void) {
    GtkWidget *w = gtk_scale_new(GTK_ORIENTATION_HORIZONTAL, NULL);
    SnglSlider *s = g_new0(SnglSlider, 1);
    s->max = 1;
    g_object_set_data_full(G_OBJECT(w), "sngl-slider", s, sngl_slider_free);
    gtk_scale_set_draw_value(GTK_SCALE(w), FALSE);
    gtk_range_set_round_digits(GTK_RANGE(w), -1);
    gtk_widget_set_size_request(w, 160, -1);
    g_signal_connect(w, "change-value", G_CALLBACK(sngl_slider_user), s);
    g_signal_connect(w, "value-changed", G_CALLBACK(sngl_slider_changed), s);
    GtkEventController *legacy = gtk_event_controller_legacy_new();
    gtk_event_controller_set_propagation_phase(legacy, GTK_PHASE_CAPTURE);
    g_signal_connect(legacy, "event", G_CALLBACK(sngl_slider_event), s);
    gtk_widget_add_controller(w, legacy);
    sngl_slider_put(w, s, s->value);
    return w;
}

/* The program's value, which the thumb moves to unless the user holds it. */
void sngl_slider_set_value(GtkWidget *w, double v) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) return;
    s->value = v;
    if (!s->dragging) sngl_slider_put(w, s, v);
}

void sngl_slider_set_min(GtkWidget *w, double v) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) return;
    s->min = v;
    sngl_slider_put(w, s, s->value);
}

void sngl_slider_set_max(GtkWidget *w, double v) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) return;
    s->max = v;
    sngl_slider_put(w, s, s->value);
}

void sngl_slider_set_step(GtkWidget *w, double v) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) return;
    s->step = v;
    sngl_slider_put(w, s, s->value);
}

/* The scale's accessible label. */
void sngl_slider_set_label(GtkWidget *w, const char *label) {
    if (label[0] == '\0') {
        gtk_accessible_reset_property(GTK_ACCESSIBLE(w), GTK_ACCESSIBLE_PROPERTY_LABEL);
    } else {
        gtk_accessible_update_property(GTK_ACCESSIBLE(w), GTK_ACCESSIBLE_PROPERTY_LABEL, label, -1);
    }
}

void sngl_slider_set_disabled(GtkWidget *w, int disabled) {
    gtk_widget_set_sensitive(w, !disabled);
}

void sngl_slider_set_focusable(GtkWidget *w, int focusable) {
    gtk_widget_set_focusable(w, focusable);
}

void sngl_slider_on_commit(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) {
        if (release) release(ctx);
        return;
    }
    if (s->release) s->release(s->ctx);
    s->on_commit = fn;
    s->ctx = ctx;
    s->release = release;
}

double sngl_slider_value(GtkWidget *w) {
    return gtk_range_get_value(GTK_RANGE(w));
}

void sngl_slider_commit(GtkWidget *w, double v) {
    SnglSlider *s = sngl_slider_of(w);
    if (!s) return;
    sngl_slider_put(w, s, v);
    sngl_slider_report(w, s);
}
