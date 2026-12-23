/* What of gtk4's runtime SNGL cannot write, compiled into every gtk4
 * program: a C program compiles it beside its own, and Go's wrappers
 * (lib/platform/gtk4/cgo) include it. Everything else -- the widgets, the
 * toplevel, the application and its loop -- is gtk4.sngl's. Each part says
 * why it is C. */
#include "sngl_gtk.h"

#include <string.h>

/* --- The loop: signals, posted work, the timer ---
 *
 * SIGINT and SIGTERM are watched through glib-unix.h, which only a Unix
 * has; the posted work and loop wait are the C language runtime's ABI
 * (sngl.h, sngl_http.h); and the timer's tick is what go.native's
 * `schedules` flag names, which a SNGL body cannot carry. */
#ifdef G_OS_UNIX
#include <glib-unix.h>
#include <signal.h>
#endif

guint sngl_signal_watch(int which, GSourceFunc fn, gpointer data) {
#ifdef G_OS_UNIX
    return g_unix_signal_add(which == 0 ? SIGINT : SIGTERM, fn, data);
#else
    (void)which;
    (void)fn;
    (void)data;
    return 0;
#endif
}

typedef struct {
    SnglFn fn;
    void *ctx;
    GDestroyNotify release;
} SnglHandler;

static gboolean sngl_idle_run(gpointer data) {
    SnglHandler *h = data;
    h->fn(h->ctx);
    return G_SOURCE_REMOVE;
}

static void sngl_idle_free(gpointer data) {
    SnglHandler *h = data;
    if (h->release) h->release(h->ctx);
    g_free(h);
}

/* sngl_loop_wait (sngl_http.h) runs what the main loop has, waiting for
 * something where it has nothing: a request's answer is posted to it. */
bool sngl_loop_wait(void) {
    g_main_context_iteration(NULL, TRUE);
    return true;
}

/* sngl_post (sngl.h) runs from the main loop when it is next idle. */
void sngl_post(void (*fn)(void *ctx), void *ctx, void (*release)(void *ctx)) {
    SnglHandler *h = g_new0(SnglHandler, 1);
    h->fn = fn;
    h->ctx = ctx;
    h->release = release;
    g_idle_add_full(G_PRIORITY_DEFAULT_IDLE, sngl_idle_run, h, sngl_idle_free);
}

/* --- A question ---
 *
 * GtkAlertDialog is 4.10's, which deprecates the GtkMessageDialog before
 * it, and its answer is a GAsyncResult only a callback reads. */

static int sngl_ask_yes;

static void sngl_ask_done(SnglHandler *h, int yes) {
    int outer = sngl_ask_yes;
    sngl_ask_yes = yes;
    h->fn(h->ctx);
    sngl_ask_yes = outer;
    sngl_idle_free(h);
}

int sngl_ask_answer(void) { return sngl_ask_yes; }

static GtkWindow *sngl_window_in_use(void) {
    GtkWindow *found = NULL;
    GListModel *all = gtk_window_get_toplevels();
    for (guint i = 0; i < g_list_model_get_n_items(all); i++) {
        GtkWindow *w = g_list_model_get_item(all, i);
        g_object_unref(w);
        bool active = gtk_window_is_active(w);
        /* A dialog goes with the window it is over, and takes what is over it. */
        while (gtk_window_get_destroy_with_parent(w) && gtk_window_get_transient_for(w)) {
            w = gtk_window_get_transient_for(w);
        }
        if (gtk_widget_get_visible(GTK_WIDGET(w)) && (!found || active)) found = w;
    }
    return found;
}

#if GTK_CHECK_VERSION(4, 10, 0)
static void sngl_ask_chosen(GObject *dialog, GAsyncResult *result, gpointer data) {
    sngl_ask_done(data, gtk_alert_dialog_choose_finish(GTK_ALERT_DIALOG(dialog), result, NULL) == 1);
}
#else
static void sngl_ask_response(GtkDialog *dialog, int response, gpointer data) {
    gtk_window_destroy(GTK_WINDOW(dialog));
    sngl_ask_done(data, response == GTK_RESPONSE_OK);
}
#endif

void sngl_ask(const char *message, SnglFn answered, void *ctx, GDestroyNotify release) {
    SnglHandler *h = g_new0(SnglHandler, 1);
    h->fn = answered;
    h->ctx = ctx;
    h->release = release;
    GtkWindow *over = sngl_window_in_use();
    if (!over) {
        sngl_ask_done(h, 0);
        return;
    }
#if GTK_CHECK_VERSION(4, 10, 0)
    const char *buttons[] = {g_dgettext("gtk40", "_Cancel"), g_dgettext("gtk40", "_OK"), NULL};
    GtkAlertDialog *dialog = gtk_alert_dialog_new("%s", message);
    gtk_alert_dialog_set_buttons(dialog, buttons);
    gtk_alert_dialog_set_cancel_button(dialog, 0);
    gtk_alert_dialog_set_default_button(dialog, 1);
    gtk_alert_dialog_choose(dialog, over, NULL, sngl_ask_chosen, h);
    g_object_unref(dialog);
#else
    GtkWidget *dialog = gtk_message_dialog_new(over, GTK_DIALOG_MODAL, GTK_MESSAGE_QUESTION, GTK_BUTTONS_OK_CANCEL, "%s", message);
    g_signal_connect(dialog, "response", G_CALLBACK(sngl_ask_response), h);
    gtk_window_present(GTK_WINDOW(dialog));
#endif
}

/* --- An alert (design/stdlib.md) --- */

#define SNGL_TOAST_MS 3000

typedef struct {
    int how;
    char *severity, *message;
} SnglAlert;

static GtkWidget *sngl_alert_icon(const char *severity, int size) {
    const char *name = "dialog-information-symbolic", *look = "accent";
    if (g_str_has_prefix(severity, "warn")) {
        name = "dialog-warning-symbolic";
        look = "warning";
    } else if (strcmp(severity, "error") == 0) {
        name = "dialog-error-symbolic";
        look = "error";
    } else if (strcmp(severity, "success") == 0) {
        name = "object-select-symbolic";
        look = "success";
    }
    GtkWidget *icon = gtk_image_new_from_icon_name(name);
    gtk_image_set_pixel_size(GTK_IMAGE(icon), size);
    gtk_widget_add_css_class(icon, look);
    return icon;
}

/* GTK has no work area to ask for, so a third of the monitor is left to the
 * desktop's own. */
static GtkWidget *sngl_scrolled(GtkWindow *over, GtkWidget *label) {
    int wide, tall;
    GdkRectangle screen = {0};
    GdkSurface *surface = gtk_native_get_surface(GTK_NATIVE(over));
    GdkMonitor *monitor = surface ? gdk_display_get_monitor_at_surface(gdk_surface_get_display(surface), surface) : NULL;
    if (!monitor) return label;
    gdk_monitor_get_geometry(monitor, &screen);
    int most = screen.height * 2 / 3 - 150;
    gtk_widget_measure(label, GTK_ORIENTATION_HORIZONTAL, -1, NULL, &wide, NULL, NULL);
    gtk_widget_measure(label, GTK_ORIENTATION_VERTICAL, wide, NULL, &tall, NULL, NULL);
    if (tall <= most) return label;
    GtkWidget *view = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(view), GTK_POLICY_NEVER, GTK_POLICY_ALWAYS);
    gtk_scrolled_window_set_overlay_scrolling(GTK_SCROLLED_WINDOW(view), FALSE);
    gtk_scrolled_window_set_min_content_height(GTK_SCROLLED_WINDOW(view), MAX(most, 60));
    gtk_scrolled_window_set_propagate_natural_width(GTK_SCROLLED_WINDOW(view), TRUE);
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(view), label);
    return view;
}

static GtkWidget *sngl_alert_row(GtkWindow *over, const SnglAlert *a, int icon) {
    GtkWidget *row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 12);
    GtkWidget *label = gtk_label_new(a->message);
    gtk_label_set_wrap(GTK_LABEL(label), TRUE);
    gtk_label_set_wrap_mode(GTK_LABEL(label), PANGO_WRAP_WORD_CHAR);
    gtk_label_set_max_width_chars(GTK_LABEL(label), 60);
    gtk_label_set_xalign(GTK_LABEL(label), 0);
    gtk_box_append(GTK_BOX(row), sngl_alert_icon(a->severity, icon));
    gtk_box_append(GTK_BOX(row), sngl_scrolled(over, label));
    return row;
}

static void sngl_alert_dialog(GtkWindow *over, const SnglAlert *a) {
    const char *title = g_str_has_prefix(a->severity, "warn") ? "Warning" : strcmp(a->severity, "error") == 0 ? "Error" : "Information";
    GtkWidget *dialog = g_object_new(GTK_TYPE_WINDOW, "accessible-role", GTK_ACCESSIBLE_ROLE_ALERT_DIALOG, "title", title,
                                     "transient-for", over, "destroy-with-parent", TRUE, "resizable", FALSE, NULL);
    GtkWidget *box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 18);
    gtk_widget_set_margin_top(box, 18);
    gtk_widget_set_margin_bottom(box, 18);
    gtk_widget_set_margin_start(box, 18);
    gtk_widget_set_margin_end(box, 18);
    GtkWidget *ok = gtk_button_new_with_mnemonic(g_dgettext("gtk40", "_OK"));
    gtk_widget_set_halign(ok, GTK_ALIGN_END);
    g_signal_connect_swapped(ok, "clicked", G_CALLBACK(gtk_window_destroy), dialog);
    gtk_box_append(GTK_BOX(box), sngl_alert_row(over, a, 32));
    gtk_box_append(GTK_BOX(box), ok);
    gtk_window_set_child(GTK_WINDOW(dialog), box);
    gtk_window_set_default_widget(GTK_WINDOW(dialog), ok);
    GtkEventController *keys = gtk_shortcut_controller_new();
    gtk_shortcut_controller_add_shortcut(GTK_SHORTCUT_CONTROLLER(keys), gtk_shortcut_new(gtk_keyval_trigger_new(GDK_KEY_Escape, 0), gtk_named_action_new("window.close")));
    gtk_widget_add_controller(dialog, keys);
    gtk_window_present(GTK_WINDOW(dialog));
}

static void sngl_toast_drop(GtkWidget *popover) {
    if (gtk_widget_get_parent(popover)) gtk_widget_unparent(popover);
}

static gboolean sngl_toast_over(gpointer popover) {
    sngl_toast_drop(popover);
    return G_SOURCE_REMOVE;
}

/* A popover that grows once mapped is taken down; left on a hidden window it
 * hangs that window's next map. */
static void sngl_toast(GtkWindow *over, const SnglAlert *a) {
    GdkRectangle at = {gtk_widget_get_width(GTK_WIDGET(over)) / 2, gtk_widget_get_height(GTK_WIDGET(over)) - 16, 1, 1};
    GtkWidget *last = sngl_weak(G_OBJECT(over), "sngl-toast");
    if (last && gtk_widget_get_parent(last)) {
        GdkRectangle under;
        int high;
        gtk_popover_get_pointing_to(GTK_POPOVER(last), &under);
        gtk_widget_measure(last, GTK_ORIENTATION_VERTICAL, -1, NULL, &high, NULL, NULL);
        if (under.y > 2 * high) at.y = under.y - high;
    }
    GtkWidget *popover = gtk_popover_new();
    gtk_popover_set_autohide(GTK_POPOVER(popover), FALSE);
    gtk_popover_set_has_arrow(GTK_POPOVER(popover), FALSE);
    gtk_popover_set_position(GTK_POPOVER(popover), GTK_POS_TOP);
    gtk_popover_set_pointing_to(GTK_POPOVER(popover), &at);
    gtk_popover_set_child(GTK_POPOVER(popover), sngl_alert_row(over, a, 16));
    gtk_widget_set_can_focus(popover, FALSE);
    gtk_widget_set_parent(popover, GTK_WIDGET(over));
    g_signal_connect_object(over, "unmap", G_CALLBACK(sngl_toast_drop), popover, G_CONNECT_SWAPPED);
    g_signal_connect_object(over, "destroy", G_CALLBACK(sngl_toast_drop), popover, G_CONNECT_SWAPPED);
    sngl_weak_set(G_OBJECT(over), "sngl-toast", popover);
    g_timeout_add_full(G_PRIORITY_DEFAULT, SNGL_TOAST_MS, sngl_toast_over, g_object_ref(popover), g_object_unref);
    gtk_popover_popup(GTK_POPOVER(popover));
}

static void sngl_alert_show(void *ctx) {
    SnglAlert *a = ctx;
    GtkWindow *over = a->how ? sngl_window_in_use() : NULL;
    if (!over) {
        g_printerr("%s: %s\n", a->severity, a->message);
    } else if (a->how == 2) {
        sngl_toast(over, a);
    } else {
        sngl_alert_dialog(over, a);
    }
}

static void sngl_alert_free(void *ctx) {
    SnglAlert *a = ctx;
    g_free(a->severity);
    g_free(a->message);
    g_free(a);
}

void sngl_alert(int how, const char *severity, const char *message) {
    SnglAlert *a = g_new0(SnglAlert, 1);
    a->how = how;
    a->severity = g_strdup(severity ? severity : "");
    a->message = g_strdup(message ? message : "");
    if (how) {
        sngl_post(sngl_alert_show, a, sngl_alert_free);
        return;
    }
    sngl_alert_show(a);
    sngl_alert_free(a);
}

struct SnglSchedule {
    guint id;
    SnglFn fn;
    void *ctx;
    GDestroyNotify release;
};

static gboolean sngl_tick(gpointer data) {
    SnglSchedule *s = data;
    s->fn(s->ctx);
    return G_SOURCE_CONTINUE;
}

/* The source's own release, once it is removed: the callback's context,
 * then the schedule. */
static void sngl_schedule_free(gpointer data) {
    SnglSchedule *s = data;
    if (s->release) s->release(s->ctx);
    g_free(s);
}

SnglSchedule *sngl_every(int ms, SnglFn fn, void *ctx, GDestroyNotify release) {
    if (ms <= 0) {
        if (release) release(ctx);
        return NULL;
    }
    SnglSchedule *s = g_new0(SnglSchedule, 1);
    s->fn = fn;
    s->ctx = ctx;
    s->release = release;
    s->id = g_timeout_add_full(G_PRIORITY_DEFAULT, (guint)ms, sngl_tick, s, sngl_schedule_free);
    return s;
}

void sngl_schedule_cancel(SnglSchedule *s) {
    if (s) g_source_remove(s->id);
}

/* --- A snapshot's drawing ---
 *
 * gtk4.sngl picks and presents the window a snapshot draws (_captureWindow)
 * and puts back what it took; the drawing is here because the renderer's
 * realize and the texture's download differ by GTK_CHECK_VERSION. */
/* A tick that keeps a blocking iteration from parking past a deadline. */
static gboolean sngl_capture_tick(gpointer data) {
    (void)data;
    return G_SOURCE_CONTINUE;
}

bool sngl_draw(GtkWidget *win, int width, int height, unsigned char **rgba, int *w, int *h, const char **why) {
    /* Mapped is not yet laid out: the compositor's map arrives before GTK
     * allocates, and a widget of no width draws nothing. */
    gint64 deadline = g_get_monotonic_time() + 2 * G_USEC_PER_SEC;
    guint tick = g_timeout_add(5, sngl_capture_tick, NULL);
    while (!(gtk_widget_get_mapped(win) && gtk_widget_get_width(win) > 0) && g_get_monotonic_time() < deadline) {
        g_main_context_iteration(NULL, TRUE);
    }
    while (g_main_context_iteration(NULL, FALSE)) {
    }
    bool ok = false;
    /* Nor is laid out drawn: a window the compositor has mapped may have
     * had no frame yet, and draws nothing until the loop gives it one. */
    GdkPaintable *paintable = gtk_widget_paintable_new(win);
    GskRenderNode *node = NULL;
    for (;;) {
        GtkSnapshot *snap = gtk_snapshot_new();
        gdk_paintable_snapshot(paintable, GDK_SNAPSHOT(snap), width, height);
        node = gtk_snapshot_free_to_node(snap);
        if (node != NULL || g_get_monotonic_time() >= deadline) break;
        g_main_context_iteration(NULL, TRUE);
    }
    g_source_remove(tick);
    GskRenderer *renderer = gsk_cairo_renderer_new();
#if GTK_CHECK_VERSION(4, 14, 0)
    bool realized = gsk_renderer_realize_for_display(renderer, gdk_display_get_default(), NULL);
#else
    bool realized = gsk_renderer_realize(renderer, NULL, NULL);
#endif
    if (node == NULL) {
        *why = "the window drew nothing";
    } else if (!realized) {
        *why = "the cairo renderer would not start";
    } else {
        graphene_rect_t bounds = GRAPHENE_RECT_INIT(0, 0, (float)width, (float)height);
        GdkTexture *tex = gsk_renderer_render_texture(renderer, node, &bounds);
        int tw = gdk_texture_get_width(tex), th = gdk_texture_get_height(tex);
        *rgba = g_malloc((size_t)tw * (size_t)th * 4);
#if GTK_CHECK_VERSION(4, 10, 0)
        GdkTextureDownloader *dl = gdk_texture_downloader_new(tex);
        gdk_texture_downloader_set_format(dl, GDK_MEMORY_R8G8B8A8);
        gdk_texture_downloader_download_into(dl, *rgba, (gsize)tw * 4);
        gdk_texture_downloader_free(dl);
#else
        /* Cairo's ARGB32, a word a pixel, premultiplied, which a window's
         * opaque pixels are unchanged by. */
        gdk_texture_download(tex, *rgba, (gsize)tw * 4);
        for (size_t i = 0; i < (size_t)tw * (size_t)th; i++) {
            guint32 px;
            memcpy(&px, *rgba + i * 4, 4);
            (*rgba)[i * 4] = (unsigned char)(px >> 16);
            (*rgba)[i * 4 + 1] = (unsigned char)(px >> 8);
            (*rgba)[i * 4 + 2] = (unsigned char)px;
            (*rgba)[i * 4 + 3] = (unsigned char)(px >> 24);
        }
#endif
        *w = tw;
        *h = th;
        g_object_unref(tex);
        ok = true;
    }
    if (realized) {
        gsk_renderer_unrealize(renderer);
    }
    g_object_unref(renderer);
    if (node) {
        gsk_render_node_unref(node);
    }
    g_object_unref(paintable);
    return ok;
}

int sngl_draw_file(GtkWidget *win, const char *path, int width, int height) {
    unsigned char *rgba = NULL;
    int w = 0, h = 0;
    const char *why = "nothing is shown";
    if (win == NULL || !sngl_draw(win, width, height, &rgba, &w, &h, &why)) {
        g_printerr("sngl: capture: %s\n", why);
        return 1;
    }
    FILE *f = fopen(path, "wb");
    if (f == NULL) {
        g_free(rgba);
        return 1;
    }
    unsigned char head[8];
    for (int i = 0; i < 4; i++) {
        head[i] = (unsigned char)((unsigned)w >> (8 * i));
        head[4 + i] = (unsigned char)((unsigned)h >> (8 * i));
    }
    size_t n = (size_t)w * (size_t)h * 4;
    bool ok = fwrite(head, 1, 8, f) == 8 && fwrite(rgba, 1, n, f) == n;
    ok = fclose(f) == 0 && ok;
    g_free(rgba);
    return ok ? 0 : 1;
}

/* --- A widget's look ---
 *
 * A widget kept without a reference, since g_object_add_weak_pointer writes
 * through a pointer no SNGL value is, and a CSS provider loaded on either
 * side of GTK_CHECK_VERSION(4, 12, 0). */
// A widget kept on o under key without a reference, which reads as NULL
// once it is finalized, and is let go as key is set to NULL.
static void sngl_weak_free(gpointer data) {
    GtkWidget **slot = data;
    if (*slot) g_object_remove_weak_pointer(G_OBJECT(*slot), (gpointer *)slot);
    g_free(slot);
}

void sngl_weak_set(GObject *o, const char *key, GtkWidget *w) {
    GtkWidget **slot = g_new(GtkWidget *, 1);
    *slot = w;
    g_object_add_weak_pointer(G_OBJECT(w), (gpointer *)slot);
    g_object_set_data_full(o, key, slot, sngl_weak_free);
}

GtkWidget *sngl_weak(GObject *o, const char *key) {
    GtkWidget **slot = g_object_get_data(o, key);
    return slot ? *slot : NULL;
}

void sngl_css_load(GtkCssProvider *css, const char *rule) {
#if GTK_CHECK_VERSION(4, 12, 0)
    gtk_css_provider_load_from_string(css, rule);
#else
    gtk_css_provider_load_from_data(css, rule, -1);
#endif
}

/* --- The files a program carries ---
 *
 * Its entry's table and each Go hands: arrays of C structs, which SNGL
 * cannot walk. */
/* The files the program carries: its entry's table, and each Go hands. */
static const SnglAsset *sngl_carried_table;
static SnglAsset *sngl_carried_files;
static size_t sngl_ncarried_files;

void sngl_gtk_carry(const SnglAsset *assets) {
    sngl_carried_table = assets;
}

void sngl_gtk_carry_file(const char *name, const char *data, int len) {
    size_t n = len > 0 ? (size_t)len : 0;
    unsigned char *copy = g_malloc(n ? n : 1);
    memcpy(copy, data, n);
    sngl_carried_files = g_renew(SnglAsset, sngl_carried_files, sngl_ncarried_files + 1);
    sngl_carried_files[sngl_ncarried_files++] = (SnglAsset){g_strdup(name), copy, n};
}

/* The file the program carries name names, from its entry's table or
 * those Go handed, or NULL. */
const SnglAsset *sngl_carried(const char *name) {
    for (const SnglAsset *a = sngl_carried_table; a && a->name; a++) {
        if (strcmp(a->name, name) == 0) return a;
    }
    for (size_t i = 0; i < sngl_ncarried_files; i++) {
        if (strcmp(sngl_carried_files[i].name, name) == 0) return &sngl_carried_files[i];
    }
    return NULL;
}

/* --- A calendar ---
 *
 * gtk_calendar_select_day, which GTK 4.20 deprecates for set_date, which
 * the older ones lack: a call written in SNGL cannot say it knows, and every
 * build of a program calling it would warn. */
/* select_day is the call every GTK 4 has; 4.20 deprecates it for set_date,
 * which the older ones lack. A call written in SNGL cannot say it knows, and
 * every build of a program calling it would warn. */
void sngl_calendar_select_date(GtkWidget *w, GDateTime *day) {
    G_GNUC_BEGIN_IGNORE_DEPRECATIONS
    gtk_calendar_select_day(GTK_CALENDAR(w), day);
    G_GNUC_END_IGNORE_DEPRECATIONS
}

void sngl_menu_append_section(GMenu *m, const char *label, GMenuModel *section) {
    g_menu_append_section(m, label && *label ? label : NULL, section);
}
