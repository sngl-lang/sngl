package codegen

import (
	"strconv"

	"duckfam.us/sngl/ir"
)

const confirmWrapper = `
func snglConfirm(message string) bool {
	answer := make(chan bool, 1)
	snglPost(func() {
		cgo.SnglAsk(message, func() { answer <- cgo.SnglAskAnswer() != 0 })
	})
	return <-answer
}
`

const confirmDirect = `
func snglConfirm(message string) bool {
	answer := make(chan bool, 1)
	snglPost(func() {
		m := C.CString(message)
		defer C.free(unsafe.Pointer(m))
		C.sngl_ask(m, (*[0]byte)(C.snglShimCall), snglShimContext(func() { answer <- C.sngl_ask_answer() != 0 }), (*[0]byte)(C.snglShimRelease))
	})
	return <-answer
}
`

const alertWrapper = `
func snglAlert(how int, severity, message string) { cgo.SnglAlert(how, severity, message) }
`

const alertDirect = `
func snglAlert(how int, severity, message string) {
	s, m := C.CString(severity), C.CString(message)
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(m))
	C.sngl_alert(C.int(how), s, m)
}
`

// DialogShim is the Go of what pkg calls of snglConfirm and snglAlert, for a
// platform whose C runtime declares sngl_ask and sngl_alert.
func DialogShim(pkg *ir.Package) string {
	confirm, alert := confirmWrapper, alertWrapper
	if pkg.CCalls == ir.CCallsDirect {
		confirm, alert = confirmDirect, alertDirect
	}
	text := ""
	if pkg.UsesConfirm {
		text += confirm
	}
	if pkg.UsesAlert {
		text += alert
	}
	return text
}

const (
	alertStderr = iota
	alertDialog
	alertToast
)

// RegisterShimDialogs answers sngl:dialog's Alert on such a platform.
func RegisterShimDialogs(platform string) {
	RegisterPlatformLangIntrinsic(platform, "go", ir.AlertConfirmID, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "snglConfirm(" + tr(args[0]) + ")", nil
	})
	RegisterPlatformLangIntrinsic(platform, "c", ir.AlertConfirmID, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "sngl_work_ask(sngl_ask, sngl_ask_answer, " + tr(args[0]) + ")", nil
	})
	for _, name := range []string{"toast", "info", "warn", "error"} {
		emit := func(call string, quote, text func(string) string) IntrinsicEmitter {
			return func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
				how, severity := alertDialog, quote(name)
				if name == "toast" {
					how, severity = alertToast, text(tr(args[1]))
				}
				if BuildsTests(pkg) {
					how = alertStderr
				}
				return call + "(" + strconv.Itoa(how) + ", " + severity + ", " + text(tr(args[0])) + ")", nil
			}
		}
		RegisterPlatformLangIntrinsic(platform, "go", "Alert."+name, emit("snglAlert", strconv.Quote, func(s string) string { return s }))
		RegisterPlatformLangIntrinsic(platform, "c", "Alert."+name, emit("sngl_alert", strconv.Quote, func(s string) string { return "(" + s + ").ptr" }))
	}
}
