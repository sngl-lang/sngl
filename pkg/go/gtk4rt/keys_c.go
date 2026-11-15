//go:build !js

package gtk4rt

/*
#cgo pkg-config: gtk4
#cgo CFLAGS: -I${SRCDIR}/../../../lib/platform/gtk4/rt

// A window's keys are C shipped with the platform, which a C program
// compiles too: what each key is called, the controllers that hear them,
// and where a key a test presses goes on to. Included here rather than in
// keys.go, whose //export has cgo compile its preamble twice.
#include "keys.c"
*/
import "C"

import "unsafe"

// textKey is key on the GtkText or GtkTextView w as a test presses it: what
// it types inserted at the cursor, Enter activating an entry.
func textKey(w unsafe.Pointer, key string, shift bool) {
	c := C.CString(key)
	defer C.free(unsafe.Pointer(c))
	C.sngl_text_key((*C.GtkWidget)(w), c, C.bool(shift))
}
