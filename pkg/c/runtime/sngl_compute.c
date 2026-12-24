/* What async.compute runs is on a thread of its own (sngl.h, sngl_compute):
 * the runtime's state is each thread's, so the two share no arena and no
 * table of kept blocks. What it reads is the work's that waits for it, which
 * holds it until the answer is back. */
#include "sngl.h"

#include <stdlib.h>

#ifdef _WIN32
#include <windows.h>
#else
#include <pthread.h>
#endif

typedef struct sngl_computing {
	void (*fn)(void *ctx);
	void *ctx;
	void *work;
	sngl_thread_left left;
	bool done;
} sngl_computing;

static void sngl_compute_done(void *p) {
	sngl_computing *c = p;
	c->done = true;
	if (c->work != NULL) {
		sngl_work_wake(c->work);
	}
}

#ifdef _WIN32
static DWORD WINAPI sngl_compute_run(LPVOID p) {
#else
static void *sngl_compute_run(void *p) {
#endif
	sngl_computing *c = p;
	c->fn(c->ctx);
	sngl_thread_leave(&c->left);
	sngl_post(sngl_compute_done, c, NULL);
	return 0;
}

static bool sngl_compute_thread(sngl_computing *c) {
#ifdef _WIN32
	HANDLE t = CreateThread(NULL, 0, sngl_compute_run, c, 0, NULL);
	if (t == NULL) {
		return false;
	}
	CloseHandle(t);
	return true;
#else
	pthread_t t;
	if (pthread_create(&t, NULL, sngl_compute_run, c) != 0) {
		return false;
	}
	pthread_detach(t);
	return true;
#endif
}

void sngl_compute(void (*fn)(void *ctx), void *ctx) {
	sngl_computing c = {.fn = fn, .ctx = ctx, .work = sngl_work_self()};
	if (!sngl_compute_thread(&c)) {
		fn(ctx);
		return;
	}
	while (!c.done) {
		if (c.work != NULL) {
			sngl_work_wait();
		} else {
			sngl_loop_wait();
		}
	}
	sngl_thread_join(&c.left);
}
