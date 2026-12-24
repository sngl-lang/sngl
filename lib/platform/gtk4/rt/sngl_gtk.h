/* What of gtk4's runtime is C, for a program in either language: the
 * timer, the posted work and loop wait the C language runtime calls, the
 * watch on SIGINT and SIGTERM, a snapshot's drawing, and what of a look, a
 * calendar and a carried file SNGL cannot write. The toplevel, the
 * application and its loop are gtk4.sngl's. A C program compiles it beside
 * its own; Go reaches it through lib/platform/gtk4/cgo. */
#ifndef SNGL_GTK_H
#define SNGL_GTK_H

#include <gtk/gtk.h>
#include <stdbool.h>
#include <unistd.h>

#include "sngl_http.h"

/* The function type a callback crosses as: the closure's dispatcher, which
 * finds it through ctx. */
typedef void (*SnglFn)(void *ctx);

/* sngl_post runs fn from the main loop when it is next idle, then release
 * with its ctx: how work another thread finished reaches GTK, which owns its
 * widgets from the loop's thread. */
void sngl_post(SnglFn fn, void *ctx, GDestroyNotify release);

/* sngl_ask puts message up in a dialog over the window in use, on the loop's
 * thread, and runs answered once the user has; sngl_ask_answer is, while it
 * runs, whether they confirmed. No window to ask in answers no. */
void sngl_ask(const char *message, SnglFn answered, void *ctx, GDestroyNotify release);
int sngl_ask_answer(void);

/* sngl_alert tells the user message from any thread and returns at once: how
 * is 1 for a dialog of severity (info, warn, error), 2 for a toast of it, and
 * 0 for a line on stderr, which either is where no window is on screen. */
void sngl_alert(int how, const char *severity, const char *message);

/* What of a widget's look gtk4.sngl does not write itself: a
 * widget kept on o under key without a reference, NULL once it is
 * finalized; and a CSS provider loaded as the GTK built against takes it. */
void sngl_weak_set(GObject *o, const char *key, GtkWidget *w);
GtkWidget *sngl_weak(GObject *o, const char *key);
void sngl_css_load(GtkCssProvider *css, const char *rule);

/* sngl_signal_watch has fn called with data on the main loop as the process
 * is sent SIGINT (which 0) or SIGTERM (which 1), until the source it answers
 * is removed; 0 where the system sends neither. */
guint sngl_signal_watch(int which, GSourceFunc fn, gpointer data);

/* sngl_draw draws win, a window gtk4.sngl has presented, at width by height,
 * as a test's snapshot sees it, once it is laid out: into *rgba, which the
 * caller frees, *w by *h pixels, red, green, blue and alpha, from the top.
 * False, with *why set, where it drew nothing. sngl_draw_file writes what it
 * draws to path as its width and height, each four bytes little-endian, and
 * then its pixels, and is not zero, with why on stderr, where win is NULL or
 * nothing could be drawn. */
bool sngl_draw(GtkWidget *win, int width, int height, unsigned char **rgba, int *w, int *h, const char **why);
int sngl_draw_file(GtkWidget *win, const char *path, int width, int height);

/* An image is a box holding the source it shows, a GtkPicture showing a
 * picture or what a drawing paints: gtk4.sngl's, which reads the bytes a
 * URL names. A file a program carries is one of the table its entry hands
 * sngl_gtk_carry, ending at a NULL name, or one sngl_gtk_carry_file was
 * handed, as a Go program hands each it embeds, which sngl_carried finds
 * by name. */
typedef struct {
    const char *name;
    const unsigned char *data;
    size_t len;
} SnglAsset;

extern const SnglAsset sngl_assets[];
void sngl_gtk_carry(const SnglAsset *assets);
void sngl_gtk_carry_file(const char *name, const char *data, int len);
const SnglAsset *sngl_carried(const char *name);

/* What sngl_http_start hands a fetch's answer to (gtk4.sngl's picture). */
typedef void (*SnglHttpDone)(sngl_http_answer *a, void *ctx);

/* A timer's schedule: fn runs with ctx every ms milliseconds, on the main
 * loop's thread, until sngl_schedule_cancel removes it, which releases ctx.
 * A period of 0 or less arms nothing and answers NULL, which cancels as a
 * no-op, as does a schedule never armed. */
typedef struct SnglSchedule SnglSchedule;
SnglSchedule *sngl_every(int ms, SnglFn fn, void *ctx, GDestroyNotify release);
void sngl_schedule_cancel(SnglSchedule *s);

/* A window's search field (search.c): a hidden widget among its content,
 * which has the window show a search bar, a toggle opening it and Control+F.
 * The window's header bar and its GtkWindow are what gtk4.sngl keeps on the
 * content's box, under "sngl-header" and "sngl-window". Each handler takes
 * nothing and reads what it is told while it runs: sngl_search_heard_open is
 * whether the bar is open, sngl_search_heard_text what its entry holds.
 * sngl_search_is is whether w is a search, and sngl_search_has whether box
 * holds one; sngl_search_apply shows what box's search says, and
 * sngl_search_forget drops the toggle of a window destroyed. For a test's
 * key: sngl_search_key is Control+F and sngl_search_close an Escape nothing
 * took, each whether the search took it, and sngl_search_typing the text a
 * key goes to with no window to hold focus. */
GtkWidget *sngl_search_new(void);
void sngl_search_set_hint(GtkWidget *w, const char *hint);
void sngl_search_set_searching(GtkWidget *w, int v);
void sngl_search_set_query(GtkWidget *w, const char *q);
void sngl_search_on_searching(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release);
void sngl_search_on_query(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release);
void sngl_search_on_search(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release);
int sngl_search_heard_open(void);
const char *sngl_search_heard_text(void);
int sngl_search_is(GtkWidget *w);
int sngl_search_has(GtkWidget *box);
void sngl_search_apply(GtkWidget *box);
void sngl_search_forget(GtkWidget *box);
int sngl_search_key(GtkWidget *box, const char *key, int ctrl, int alt, int meta);
GtkWidget *sngl_search_typing(GtkWidget *box);
int sngl_search_close(GtkWidget *box);

/* A slider is a horizontal GtkScale whose value is the program's
 * (slider.c). Its on_commit runs as the user lets go of a value, which
 * sngl_slider_value then reads; sngl_slider_commit puts v under the thumb
 * and reports it, as a test does. */
GtkWidget *sngl_slider_new(void);
void sngl_slider_set_value(GtkWidget *w, double v);
void sngl_slider_set_min(GtkWidget *w, double v);
void sngl_slider_set_max(GtkWidget *w, double v);
void sngl_slider_set_step(GtkWidget *w, double v);
void sngl_slider_set_label(GtkWidget *w, const char *label);
void sngl_slider_set_disabled(GtkWidget *w, int disabled);
void sngl_slider_set_focusable(GtkWidget *w, int focusable);
void sngl_slider_on_commit(GtkWidget *w, SnglFn fn, void *ctx, GDestroyNotify release);
double sngl_slider_value(GtkWidget *w);
void sngl_slider_commit(GtkWidget *w, double v);

/* sngl_calendar_select_date selects day on w, a calendar, as
 * gtk_calendar_select_day does, which GTK 4.20 deprecates. */
void sngl_calendar_select_date(GtkWidget *w, GDateTime *day);

/* sngl_menu_append_section appends section to m, headed by label where it is
 * not empty: a program passing a string where g_menu_append_section takes
 * one or NULL boxed it in every build. */
void sngl_menu_append_section(GMenu *m, const char *label, GMenuModel *section);

#endif
