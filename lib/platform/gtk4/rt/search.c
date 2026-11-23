/* A window's search field on GTK, for a program in either language. A
 * search is a hidden widget among the window's content, as a way back is,
 * which has the window show a search toggle in its header bar -- over the
 * content where it has none -- and a GtkSearchBar under it, holding a
 * GtkSearchEntry. Control+F opens the bar too, and Escape in the entry
 * closes it. Opening and closing it, by the toggle, the shortcut or Escape,
 * is reported through on_searching; each edit through on_query; and the
 * entry activated, Enter, through on_search. A handler takes nothing, and
 * reads what it is told off the runtime while it runs (sngl_search_heard_open,
 * sngl_search_heard_text). */
#include "sngl_gtk.h"

typedef struct {
    SnglFn fn;
    void *ctx;
    GDestroyNotify release;
} SnglSearchHandler;

typedef struct {
    char *hint;
    char *query;
    bool searching;
    SnglSearchHandler on_searching, on_query, on_search;
} SnglSearch;

/* What a window shows for the search among its content. The bar stays with
 * the content, which outlives a window made around it; the toggle and the
 * shortcut are the window's. */
typedef struct {
    GtkWidget *bar, *entry, *toggle;
    bool in_header;
} SnglSearchUI;

static bool sngl_heard_open;
static char *sngl_heard_text;

int sngl_search_heard_open(void) {
    return sngl_heard_open;
}

const char *sngl_search_heard_text(void) {
    return sngl_heard_text ? sngl_heard_text : "";
}

static void sngl_search_tell(SnglSearch *s, SnglSearchHandler *h) {
    if (!h->fn) return;
    sngl_heard_open = s->searching;
    g_free(sngl_heard_text);
    sngl_heard_text = g_strdup(s->query ? s->query : "");
    h->fn(h->ctx);
}

static SnglSearch *sngl_search_of(GtkWidget *w) {
    return w ? g_object_get_data(G_OBJECT(w), "sngl-search") : NULL;
}

static void sngl_search_drop(SnglSearchHandler *h) {
    if (h->release) h->release(h->ctx);
}

static void sngl_search_free(gpointer data) {
    SnglSearch *s = data;
    sngl_search_drop(&s->on_searching);
    sngl_search_drop(&s->on_query);
    sngl_search_drop(&s->on_search);
    g_free(s->hint);
    g_free(s->query);
    g_free(s);
}

GtkWidget *sngl_search_new(void) {
    GtkWidget *w = gtk_label_new(NULL);
    gtk_widget_set_visible(w, FALSE);
    g_object_set_data_full(G_OBJECT(w), "sngl-search", g_new0(SnglSearch, 1), sngl_search_free);
    return w;
}

bool sngl_search_is(GtkWidget *w) {
    return sngl_search_of(w) != NULL;
}

/* The first search among a window's content, or NULL. */
static SnglSearch *sngl_search_in(GtkWidget *box) {
    for (GtkWidget *c = gtk_widget_get_first_child(box); c; c = gtk_widget_get_next_sibling(c)) {
        SnglSearch *s = sngl_search_of(c);
        if (s) return s;
    }
    return NULL;
}

bool sngl_search_has(GtkWidget *box) {
    return sngl_search_in(box) != NULL;
}

static void sngl_search_changed(GtkWidget *w) {
    GtkWidget *box = gtk_widget_get_parent(w);
    if (box && g_object_get_data(G_OBJECT(box), "sngl-toplevel")) sngl_search_apply(box);
}

void sngl_search_set_hint(GtkWidget *w, const char *hint) {
    SnglSearch *s = sngl_search_of(w);
    if (!s || g_strcmp0(s->hint, hint) == 0) return;
    g_free(s->hint);
    s->hint = g_strdup(hint);
    sngl_search_changed(w);
}

/* The program writing the value the bar already has -- its own report
 * coming back -- changes nothing. */
void sngl_search_set_searching(GtkWidget *w, int v) {
    SnglSearch *s = sngl_search_of(w);
    if (!s || s->searching == (v != 0)) return;
    s->searching = v != 0;
    sngl_search_changed(w);
}

/* What the entry holds, which is no edit to report. */
void sngl_search_set_query(GtkWidget *w, const char *q) {
    SnglSearch *s = sngl_search_of(w);
    if (!s || g_strcmp0(s->query ? s->query : "", q) == 0) return;
    g_free(s->query);
    s->query = g_strdup(q);
    sngl_search_changed(w);
}

static void sngl_search_on(GtkWidget *w, size_t at, SnglFn fn, void *ctx, GDestroyNotify release) {
    SnglSearch *s = sngl_search_of(w);
    if (!s) {
        if (release) release(ctx);
        return;
    }
    SnglSearchHandler *h = (SnglSearchHandler *)((char *)s + at);
    sngl_search_drop(h);
    h->fn = fn;
    h->ctx = ctx;
    h->release = release;
}

void sngl_search_on_searching(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release) {
    sngl_search_on(w, G_STRUCT_OFFSET(SnglSearch, on_searching), fn, ctx, release);
}

void sngl_search_on_query(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release) {
    sngl_search_on(w, G_STRUCT_OFFSET(SnglSearch, on_query), fn, ctx, release);
}

void sngl_search_on_search(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release) {
    sngl_search_on(w, G_STRUCT_OFFSET(SnglSearch, on_search), fn, ctx, release);
}

static SnglSearchUI *sngl_search_ui(GtkWidget *box, bool make) {
    SnglSearchUI *u = g_object_get_data(G_OBJECT(box), "sngl-search-ui");
    if (!u && make) {
        u = g_new0(SnglSearchUI, 1);
        g_object_set_data_full(G_OBJECT(box), "sngl-search-ui", u, g_free);
    }
    return u;
}

static bool sngl_search_open(SnglSearchUI *u) {
    return u && u->bar && gtk_search_bar_get_search_mode(GTK_SEARCH_BAR(u->bar));
}

/* The bar opening or closing, which focuses the entry as it opens. */
static void sngl_search_mode_changed(GObject *bar, GParamSpec *spec, gpointer box) {
    (void)bar;
    (void)spec;
    SnglSearch *s = sngl_search_in(box);
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (!s || !u || !u->bar) return;
    bool open = sngl_search_open(u);
    if (open) gtk_widget_grab_focus(u->entry);
    if (s->searching == open) return;
    s->searching = open;
    sngl_search_tell(s, &s->on_searching);
}

static void sngl_search_edited(GtkEditable *entry, gpointer box) {
    SnglSearch *s = sngl_search_in(box);
    if (!s) return;
    const char *q = gtk_editable_get_text(entry);
    if (g_strcmp0(s->query ? s->query : "", q) == 0) return;
    g_free(s->query);
    s->query = g_strdup(q);
    sngl_search_tell(s, &s->on_query);
}

static void sngl_search_activated(GtkSearchEntry *entry, gpointer box) {
    SnglSearch *s = sngl_search_in(box);
    if (!s) return;
    g_free(s->query);
    s->query = g_strdup(gtk_editable_get_text(GTK_EDITABLE(entry)));
    sngl_search_tell(s, &s->on_search);
}

/* Control+F: the bar opened, or focused where it is open. */
static void sngl_search_show(GtkWidget *box) {
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (!sngl_search_in(box) || !u || !u->bar) return;
    gtk_search_bar_set_search_mode(GTK_SEARCH_BAR(u->bar), TRUE);
    gtk_widget_grab_focus(u->entry);
}

/* A GtkShortcutFunc is (widget, args, user_data) -> gboolean. */
static gboolean sngl_search_shortcut(GtkWidget *w, GVariant *args, gpointer box) {
    (void)w;
    (void)args;
    sngl_search_show(box);
    return TRUE;
}

/* Gives the window its search bar, prepended to its content where it holds
 * a search and has none yet, and, once there is a window around the content,
 * its toggle -- in the header bar where it has one, over the content where
 * it has none -- and Control+F. */
static void sngl_search_build(GtkWidget *box, GtkWidget *header) {
    if (!sngl_search_in(box)) return;
    SnglSearchUI *u = sngl_search_ui(box, true);
    if (!u->bar) {
        u->bar = gtk_search_bar_new();
        u->entry = gtk_search_entry_new();
        gtk_widget_set_hexpand(u->entry, TRUE);
        gtk_search_bar_set_child(GTK_SEARCH_BAR(u->bar), u->entry);
        gtk_search_bar_connect_entry(GTK_SEARCH_BAR(u->bar), GTK_EDITABLE(u->entry));
        gtk_box_prepend(GTK_BOX(box), u->bar);
        g_signal_connect(u->bar, "notify::search-mode-enabled", G_CALLBACK(sngl_search_mode_changed), box);
        g_signal_connect(u->entry, "changed", G_CALLBACK(sngl_search_edited), box);
        g_signal_connect(u->entry, "activate", G_CALLBACK(sngl_search_activated), box);
    }
    GtkWindow *win = sngl_toplevel_window(box);
    if (!u->toggle && win) {
        u->toggle = gtk_toggle_button_new();
        gtk_button_set_icon_name(GTK_BUTTON(u->toggle), "system-search-symbolic");
        g_object_bind_property(u->toggle, "active", u->bar, "search-mode-enabled", G_BINDING_BIDIRECTIONAL | G_BINDING_SYNC_CREATE);
        u->in_header = header != NULL;
        if (header) {
            gtk_header_bar_pack_end(GTK_HEADER_BAR(header), u->toggle);
        } else {
            gtk_widget_set_halign(u->toggle, GTK_ALIGN_END);
            gtk_box_prepend(GTK_BOX(box), u->toggle);
        }
        GtkEventController *c = gtk_shortcut_controller_new();
        gtk_shortcut_controller_add_shortcut(GTK_SHORTCUT_CONTROLLER(c),
            gtk_shortcut_new(gtk_shortcut_trigger_parse_string("<Control>f"),
                gtk_callback_action_new(sngl_search_shortcut, box, NULL)));
        gtk_widget_add_controller(GTK_WIDGET(win), c);
    }
}

/* A window destroyed takes a toggle in its header bar with it; one over the
 * content stays there. */
void sngl_search_forget(GtkWidget *box) {
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (u && u->in_header) u->toggle = NULL;
}

/* Shows the bar and the toggle while the window holds a search, and puts
 * the search's state on them. */
void sngl_search_apply_in(GtkWidget *box, GtkWidget *header) {
    sngl_search_build(box, header);
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (!u || !u->bar) return;
    SnglSearch *s = sngl_search_in(box);
    gtk_widget_set_visible(u->bar, s != NULL);
    if (u->toggle) gtk_widget_set_visible(u->toggle, s != NULL);
    if (!s) return;
    gtk_search_entry_set_placeholder_text(GTK_SEARCH_ENTRY(u->entry), s->hint ? s->hint : "");
    const char *q = s->query ? s->query : "";
    if (g_strcmp0(gtk_editable_get_text(GTK_EDITABLE(u->entry)), q) != 0) {
        gtk_editable_set_text(GTK_EDITABLE(u->entry), q);
    }
    if (sngl_search_open(u) != s->searching) {
        gtk_search_bar_set_search_mode(GTK_SEARCH_BAR(u->bar), s->searching);
    }
}

void sngl_search_apply(GtkWidget *box) {
    sngl_search_apply_in(box, sngl_bar_header(box));
}

/* Control+F pressed by a test, which the window's shortcut answers as GTK's
 * own would, and is whether the search took it. */
bool sngl_search_key(GtkWidget *box, const char *key, bool ctrl, bool alt, bool meta) {
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (g_strcmp0(key, "f") != 0 || !ctrl || alt || meta || !sngl_search_in(box) || !u || !u->bar) return false;
    sngl_search_show(box);
    return true;
}

/* A key a test presses in a window it built no GtkWindow around, which has
 * no focus to ask: while the search bar is open its entry has it, so the key
 * is the entry's. It is whether the entry took the key. */
bool sngl_search_type(GtkWidget *box, const char *key, bool shift) {
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (!sngl_search_in(box) || !sngl_search_open(u)) return false;
    GtkEditable *text = gtk_editable_get_delegate(GTK_EDITABLE(u->entry));
    if (g_strcmp0(key, "Enter") == 0) {
        g_signal_emit_by_name(u->entry, "activate");
        return true;
    }
    sngl_text_key(GTK_WIDGET(text), key, shift);
    return true;
}

/* Escape that nothing took closing the bar while it is open, before the
 * window goes back, and is whether it closed. */
bool sngl_search_close(GtkWidget *box) {
    SnglSearchUI *u = sngl_search_ui(box, false);
    if (!sngl_search_in(box) || !sngl_search_open(u)) return false;
    gtk_search_bar_set_search_mode(GTK_SEARCH_BAR(u->bar), FALSE);
    return true;
}
