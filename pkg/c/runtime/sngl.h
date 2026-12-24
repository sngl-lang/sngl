/* The runtime every C program SNGL writes includes: strings, the arena they
 * are made in, and the operations C has no spelling for. It compiles as C11
 * and as C17, and needs nothing beyond the C library. */
#ifndef SNGL_H
#define SNGL_H

#include <setjmp.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

/* A string is its bytes and their length, with a NUL after them, so it is
 * handed to a `char *` parameter as it is. It is a value: passed and
 * returned as two words, and never written once made. */
typedef struct sngl_string {
	const char *ptr;
	size_t len;
} sngl_string;

/* A string literal, its length counted by the compiler. */
#define SNGL_STR(lit) ((sngl_string){(lit), sizeof(lit) - 1})

/* sngl_alloc is n bytes from the turn's arena, which sngl_turn_end gives
 * back all at once. A value that outlives the turn is copied out of it.
 *
 * A turn is one pass through the event loop: start-up, a handler, a draw, a
 * timer's tick, a test. Each is bracketed by sngl_turn_enter and
 * sngl_turn_leave, which nest, as a handler a signal runs inside another
 * does; the outermost leave ends the turn. sngl_turn_end ends it whatever
 * the depth, as the test agent does after a test a failure left. */
void *sngl_alloc(size_t n);
void sngl_turn_enter(void);
void sngl_turn_leave(void);
void sngl_turn_end(void);

/* A callback C makes into the program -- a signal, a timer, an idle -- gives
 * back what it made of the arena as it returns, whatever turn it ran in:
 * sngl_call_enter marks where the arena stands and enters a turn, and
 * sngl_call_leave leaves it and gives back what was made since the mark.
 * What it stored was kept, and it returns nothing the arena holds. */
typedef struct sngl_mark {
	void *chunk;
	size_t used;
} sngl_mark;
sngl_mark sngl_call_enter(void);
void sngl_call_leave(sngl_mark m);

/* What a holder keeps -- a var, a field, an element, a closure's
 * environment -- outlives the turn, so it is copied out of the arena as it
 * is stored. sngl_keep_alloc is n bytes of the heap, kept; sngl_string_keep
 * is s copied there. sngl_drop gives a kept block back once the turn ends,
 * since a local of the turn may still read what a holder held; a block not
 * kept, or dropped already, is left alone. */
void *sngl_keep_alloc(size_t n);
sngl_string sngl_string_keep(sngl_string s);
void sngl_drop(const void *p);

/* A kept string's bytes, or a kept list's or map's buffer, is shared by
 * every holder keeping it rather than copied for each: sngl_share is a
 * holder taking p, kept, and is whether it could. It cannot where p is not
 * kept or its holders last wrote it at another length than len, which a
 * value read before a holder's push, remove or clear still says. A holder
 * writing a buffer in place copies it first where sngl_shared says another
 * holds it, and records the length it leaves (sngl_kept_len). sngl_drop is
 * one holder letting go, and gives the block back with the last;
 * sngl_let_go_shared is that where another still holds p, which leaves
 * what p holds to the others, and is whether one did. A buffer whose
 * elements may hold a counted block is never shared, since the collector of
 * cycles visits it once for each holder. */
bool sngl_share(const void *p, int64_t len);
bool sngl_shared(const void *p);
bool sngl_let_go_shared(const void *p);
void sngl_kept_len(const void *p, int64_t len);
/* A map's keys and values are shared and let go of together. */
bool sngl_share_map(const void *keys, const void *vals, int64_t len);
bool sngl_let_go_shared_map(const void *keys, const void *vals);

/* sngl_keep_copy is a kept copy of the n bytes at p: a box, which the
 * record it is gives back as it is destroyed. sngl_kept_blocks is how many
 * blocks are kept, which a test of what a program holds reads. */
void *sngl_keep_copy(const void *p, size_t n);
int64_t sngl_kept_blocks(void);

/* sngl_visit is handed each counted block a value holds, by the visit of a
 * counted block or an environment, which the collector of cycles walks
 * them by. */
typedef void (*sngl_visit)(void *box);

/* A counted block is shared by every holder of it, a var a closure writes
 * boxed: sngl_counted_new is a kept copy of the n bytes at p, which no
 * holder holds yet; release gives back what it holds, rekeep keeps it
 * again, and visit hands fn each counted block it holds, NULL where it can
 * hold none. sngl_counted_retain
 * is a holder taking p, and sngl_counted_release one letting go: the last
 * to let go gives it back, as a holder's drop does, and one taking it again
 * the same turn keeps it again. One the turn made and no holder took is
 * given back as the turn ends, as a string the turn made is.
 *
 * Counting gives back no cycle -- a closure stored in the var it calls --
 * so the turn's end collects them, once nothing but holders can reach a
 * block: a block let go of but still held is tried, and those its holders
 * all hold from inside the blocks tried are given back. */
void *sngl_counted_new(const void *p, size_t n, void (*release)(void *), void (*rekeep)(void *), void (*visit)(void *, sngl_visit));
void *sngl_counted_retain(void *p);
void sngl_counted_release(void *p);

/* sngl_heap_copy is a copy of the n bytes at p on the heap, which outlives
 * every turn: a callback's context, which its release frees. */
void *sngl_heap_copy(const void *p, size_t n);

/* sngl_alloc_copy is a copy of the n bytes at p in the turn's arena. */
void *sngl_alloc_copy(const void *p, size_t n);

/* A closure's environment begins with how it is kept: it is made in the
 * turn's arena, as a string is, and keeping it makes a counted copy (keep),
 * keeping what the closure captured with it, which counted says it is.
 * sngl_env_keep is env taken by a holder, NULL for none: one the turn made
 * is copied, and a counted one is shared, counting one more holder, so
 * keeping a closure costs the same whatever it captured. sngl_env_drop is a
 * holder letting go of a counted env, the last giving back what it kept,
 * and leaves alone one the turn made; sngl_env_visit hands fn a counted
 * env, which the collector of cycles walks into. sngl_closure_release is
 * the release of a callback's context, a function value on the heap whose
 * environment was kept as it crossed to C. */
typedef struct sngl_env {
	void *(*keep)(const void *env);
	bool counted;
} sngl_env;
void *sngl_env_keep(const void *env);
void sngl_env_drop(void *env);
void sngl_env_visit(const void *env, sngl_visit fn);

/* Keeping, giving back or visiting a value walks what it holds, a frame or
 * more of the C stack for each value nested in another: a closure the turn
 * made captured by one it made, a recursive type's value. sngl_deeper enters one,
 * which panics past SNGL_MAX_DEPTH rather than overflow the stack, and
 * sngl_shallower leaves it. */
#define SNGL_MAX_DEPTH 2000
#define SNGL_QUOTE_(x) #x
#define SNGL_QUOTE(x) SNGL_QUOTE_(x)
void sngl_deeper(void);
void sngl_shallower(void);
void sngl_closure_release(void *ctx);

/* sngl_cstring is s as a C string the callee may keep and the program frees,
 * as Go's C.CString makes one. */
char *sngl_cstring(sngl_string s);

/* sngl_utf16 is s encoded as NUL-terminated UTF-16 in the turn's arena, the
 * way Win32 takes a string (LPCWSTR): valid for the call it is handed to. A
 * byte that begins no UTF-8 sequence is U+FFFD. */
const unsigned short *sngl_utf16(sngl_string s);

/* sngl_string_bytes is a string of the n bytes at p, copied into the
 * arena with the NUL after them every string has. */
sngl_string sngl_string_bytes(const char *p, size_t n);

/* sngl_string_copy is the C string s as a string, copied into the turn's
 * arena: what a library hands back is its own to change or free. NULL is
 * the empty string. */
sngl_string sngl_string_copy(const char *s);

/* The program stops, writing msg, as a raise nothing catches does. */
_Noreturn void sngl_panic(const char *msg);

/* A catch point: a block whose raise the program answers, a boundary's or a
 * window's @error. sngl_catching is the innermost one, each pointing up to
 * the one around it. A block pushes its own before it runs and takes it off
 * however it leaves; a raise takes it off on its way to `at`, and leaves the
 * error in sngl_raised, which the handler copies into message and kind as it
 * starts: C leaves indeterminate a local of the function that called setjmp
 * written after it, as the raise would have written the point. */
typedef struct sngl_catch {
	jmp_buf at;
	struct sngl_catch *up;
	sngl_string message;
	sngl_string kind;
} sngl_catch;
extern _Thread_local sngl_catch *sngl_catching;
extern _Thread_local struct sngl_raised {
	sngl_string message;
	sngl_string kind;
} sngl_raised;

/* A handler reads nothing the block it catches for wrote: the block's
 * locals are out of its scope and a parameter is never written. So no value
 * a longjmp could have clobbered is read after one, which GCC cannot see,
 * and warns of for every temporary the block makes. */
#if defined(__GNUC__) && !defined(__clang__)
#pragma GCC diagnostic ignored "-Wclobbered"
#endif

/* sngl_raise jumps to the innermost catch point with the error, or ends the
 * program, as a panic, where there is none. */
_Noreturn void sngl_raise(sngl_string message, sngl_string kind);

/* sngl_panic_hook, where set, is called with a panic's message first: the
 * test agent fails the test running and goes on to the next. */
extern void (*sngl_panic_hook)(const char *msg);

sngl_string sngl_concat(sngl_string a, sngl_string b);
bool sngl_string_eq(sngl_string a, sngl_string b);
int sngl_string_cmp(sngl_string a, sngl_string b);

/* The string operations sngl:builtin declares, by character -- a Unicode
 * code point -- where they index, as every target counts. Case mapping is
 * C's own: ASCII, Latin-1, Greek and Cyrillic, which needs no table. */
int64_t sngl_string_length(sngl_string s);
int64_t sngl_string_index_of(sngl_string s, sngl_string sub);
sngl_string sngl_string_substring(sngl_string s, int64_t start, int64_t end);
sngl_string sngl_string_upper(sngl_string s);
sngl_string sngl_string_lower(sngl_string s);
sngl_string sngl_string_trim(sngl_string s);
sngl_string sngl_string_replace(sngl_string s, sngl_string old, sngl_string new_);
/* sngl_int_parse and sngl_float_parse write the number s writes to out, as
 * int.parse and float.parse read one, and say whether it writes one. */
bool sngl_int_parse(sngl_string s, int64_t base, int64_t *out);
bool sngl_float_parse(sngl_string s, double *out);

/* sngl_string_find is the byte offset of the first sub in s at or after
 * from, or -1. */
int64_t sngl_string_find(sngl_string s, sngl_string sub, int64_t from);

/* A value's format, as `{x}` writes it and every target writes it. */
sngl_string sngl_int_format(int64_t v);
sngl_string sngl_uint_format(uint64_t v);
sngl_string sngl_float_format(double v);
sngl_string sngl_float32_format(float v);

/* One base's magnitude of a unit as it is displayed, `3px`: whole as an
 * integer, otherwise as a float writes. */
sngl_string sngl_unit_term(double mag, sngl_string base);

/* color.hex: `#rrggbb`, or `#rrggbbaa` where the color is not opaque. */
sngl_string sngl_color_hex(uint8_t r, uint8_t g, uint8_t b, uint8_t a);

/* int(s) and float(s): the number the whole of s writes, in decimal with a
 * dot whatever the locale, or 0 where it writes none, as Go's strconv.Atoi
 * and ParseFloat answer. */
int64_t sngl_int_of(sngl_string s);
double sngl_float_of(sngl_string s);
sngl_string sngl_bool_format(bool v);

/* int(f): f truncated toward zero, the nearest int where f is past either
 * end, and 0 for NaN, as Kotlin's toLong answers -- where C's own cast is
 * undefined. */
int64_t sngl_float_int(double v);

/* An async lifetime is held by its number, 0 for `forever`, which never
 * ends: sngl_async_begin makes one, sngl_async_end ends it, and
 * sngl_async_ended asks. */
int64_t sngl_async_begin(void);
void sngl_async_end(int64_t id);
bool sngl_async_ended(int64_t id);

/* sngl_post runs fn with ctx once, from the platform's loop after the turn
 * that posted it, and releases ctx after: what a post is on a program in
 * C, whose work all runs on the loop's thread. The platform's runtime
 * defines it. */
void sngl_post(void (*fn)(void *ctx), void *ctx, void (*release)(void *ctx));

/* sngl_work_start is async.start: fn runs as sngl_post would run it, but on
 * a stack of its own (sngl_work.c), so where it waits -- a request -- it
 * gives the loop back rather than run it inside the wait. Waits begun one
 * inside another's then end in whatever order their answers arrive, where a
 * nested loop would finish each only after those begun inside it.
 * sngl_work_self is the work running, NULL on the loop's own stack;
 * sngl_work_wait gives the loop back until sngl_work_wake, which the loop
 * calls, resumes the work there. The turn stays open while a work waits, as
 * it did while a wait ran the loop inside it, since what the work read
 * before is read after. */
void sngl_work_start(void (*fn)(void *ctx), void *ctx, void (*release)(void *ctx));
void *sngl_work_self(void);
void sngl_work_wait(void);
void sngl_work_wake(void *work);

/* sngl_work_ask has ask, a platform's sngl_ask, put message to the user from
 * the loop, and gives the loop back until they have answered: whether answer,
 * its sngl_ask_answer, says they confirmed. */
bool sngl_work_ask(void (*ask)(const char *message, void (*answered)(void *ctx), void *ctx, void (*release)(void *ctx)), int (*answer)(void), sngl_string message);

/* sngl_compute runs fn with ctx on a thread of its own and waits for it as a
 * request is waited for: the loop goes on, whether on a work's stack or not.
 * sngl_thread_leave is that thread ending, leaving what it made for
 * sngl_thread_join to give the turn that waited. sngl_loop_wait handles what
 * the loop has, waiting for something where it has nothing; the platform's
 * runtime defines it. */
typedef struct sngl_thread_left {
	void *arena;
	void **dropped;
	size_t ndropped;
	void *kept;
	size_t nkept;
} sngl_thread_left;
void sngl_compute(void (*fn)(void *ctx), void *ctx);
void sngl_thread_leave(sngl_thread_left *left);
void sngl_thread_join(sngl_thread_left *left);
bool sngl_loop_wait(void);

/* A work runs with an arena and catch points of its own: sngl_stack_swap
 * exchanges the running ones for *arena and *catching, and sngl_arena_free
 * gives back an arena a work finished with. */
void sngl_stack_swap(void **arena, sngl_catch **catching);
void sngl_arena_free(void *arena);

/* Integer division and remainder, stopping the program on a zero divisor
 * (sngl_panic) as every target does, rather than C's undefined behavior: no
 * handler or boundary catches it. */
int64_t sngl_div(int64_t a, int64_t b);
int64_t sngl_mod(int64_t a, int64_t b);
uint64_t sngl_udiv(uint64_t a, uint64_t b);
uint64_t sngl_umod(uint64_t a, uint64_t b);

/* sngl_codec.c: what sngl:json, sngl:http's query and sngl:settings need,
 * read and written as Go's sngljson and snglsettings do, in the same words.
 *
 * A buffer of the turn's, its text NUL-terminated as it grows. */
typedef struct sngl_buf {
	char *data;
	size_t len, cap;
} sngl_buf;
void sngl_buf_put(sngl_buf *b, const char *s, size_t n);
void sngl_buf_str(sngl_buf *b, sngl_string s);
sngl_string sngl_buf_string(sngl_buf *b);

/* JSON text read into a tree of the turn's, which the program's decoders
 * walk: a number keeps its text, a string its value, an object its keys in
 * the order written, and every value its raw text. */
enum { SNGL_JSON_NULL, SNGL_JSON_BOOL, SNGL_JSON_NUMBER, SNGL_JSON_STRING, SNGL_JSON_ARRAY, SNGL_JSON_OBJECT };
typedef struct sngl_json {
	int kind;
	bool b;
	sngl_string text;
	struct sngl_json *items;
	sngl_string *keys;
	int64_t len;
	sngl_string raw;
} sngl_json;
/* sngl_json_parse is NULL for text that is not one JSON value. */
sngl_json *sngl_json_parse(sngl_string text);
/* sngl_json_field is the value under key, the last where it is written
 * twice, or NULL. */
const sngl_json *sngl_json_field(const sngl_json *obj, sngl_string key);
/* sngl_string_order is the index of each of the n keys, in the order
 * they sort, a key written twice in the order written. */
int64_t *sngl_string_order(const sngl_string *keys, int64_t n);
/* sngl_json_sorted hands back the index of each key of obj once, sorted,
 * and how many there are. */
int64_t sngl_json_sorted(const sngl_json *obj, int64_t **order);
/* Where a decoder is, for a failure: NULL is the root, `$`; index is an
 * element's, or -1 for key's. */
typedef struct sngl_json_path {
	const struct sngl_json_path *up;
	sngl_string key;
	int64_t index;
} sngl_json_path;
/* What failed to decode, which each decoder answers false after setting. */
extern sngl_string sngl_json_failure;
bool sngl_json_want(const sngl_json_path *p, const char *what);
bool sngl_json_missing(const sngl_json_path *p, sngl_string wire);
bool sngl_json_bool(const sngl_json *v, const sngl_json_path *p, bool *out);
bool sngl_json_int(const sngl_json *v, const sngl_json_path *p, int64_t lo, int64_t hi, int64_t *out);
bool sngl_json_float(const sngl_json *v, const sngl_json_path *p, double *out);
bool sngl_json_string(const sngl_json *v, const sngl_json_path *p, sngl_string *out);
bool sngl_json_date(const sngl_json *v, const sngl_json_path *p, sngl_string *out);
bool sngl_json_datetime(const sngl_json *v, const sngl_json_path *p, sngl_string *out);
void sngl_json_quote(sngl_buf *b, sngl_string s);
void sngl_json_int64(sngl_buf *b, int64_t v);
void sngl_json_uint64(sngl_buf *b, uint64_t v);
void sngl_json_number(sngl_buf *b, double v);
void sngl_json_datetime_put(sngl_buf *b, sngl_string t);

/* sngl_path_escape percent-encodes every byte but the unreserved ones;
 * sngl_query_put adds `wire=value`, both escaped so, and sngl_with_query
 * adds a query to a url after a `?`, or an `&` where it has one. */
sngl_string sngl_path_escape(sngl_string s);
void sngl_query_put(sngl_buf *b, sngl_string wire, sngl_string value);
sngl_string sngl_with_query(sngl_string url, sngl_string query);

/* Only a program's own main opens its settings' place, under app's name, so
 * a test keeps them in sngl:settings' memory. */
void sngl_settings_open(const char *app);
bool sngl_settings_persistent(void);
sngl_string sngl_settings_read(sngl_string scope, sngl_string name);
void sngl_settings_write(sngl_string scope, sngl_string name, sngl_string text);

#endif
