package codegen

import "duckfam.us/sngl/ir"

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

// ConfirmShim is the Go of snglConfirm for a platform whose C runtime declares
// sngl_ask, through cgo itself or the platform's wrapper package.
func ConfirmShim(direct bool) string {
	if direct {
		return confirmDirect
	}
	return confirmWrapper
}

// RegisterShimConfirm answers Alert.confirm on such a platform.
func RegisterShimConfirm(platform string) {
	RegisterPlatformLangIntrinsic(platform, "go", ir.AlertConfirmID, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "snglConfirm(" + tr(args[0]) + ")", nil
	})
	RegisterPlatformLangIntrinsic(platform, "c", ir.AlertConfirmID, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "sngl_work_ask(sngl_ask, sngl_ask_answer, " + tr(args[0]) + ")", nil
	})
}
