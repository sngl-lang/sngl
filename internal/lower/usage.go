package lower

import (
	"fmt"

	"duckfam.us/sngl/ir"
)

// passStampUsage records package-wide feature usage onto the IR so codegen
// reads a flag instead of re-walking the whole package (once per platform, and
// in several near-identical copies before this pass existed). It is always on
// and runs last, so it observes the fully-lowered IR for the active target —
// the same shape codegen sees. In particular i18n detection must run after
// InlinePure (which can collapse the i18n wrapper into a direct intrinsic);
// final-pass placement guarantees that.
var passStampUsage = pass{
	name:    "StampUsage",
	enabled: func(Features) bool { return true },
	apply:   stampUsage,
}

func stampUsage(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	u := scanUsage(pkg)
	pkg.UsesI18n = u.i18n
	pkg.UsesAlert = u.alert
	pkg.UsesConfirm = u.confirm
	pkg.UsesErrorHandling = pkgUsesErrorHandling(pkg)
	return nil
}

// usage is what one expression walk of the package answers.
type usage struct {
	// i18n: an i18n entry-point call (ir.IsI18nCall), or a bare
	// i18n.<pluralKey> Select surviving in a plural-map literal.
	i18n bool
	// alert: a call that shows one of the Alert stdlib namespace's messages.
	alert bool
	// confirm: a call of Alert.confirm.
	confirm bool
}

func scanUsage(pkg *ir.Package) usage {
	var u usage
	_ = ir.WalkExprs(pkg, func(e ir.Expr) error {
		switch n := e.(type) {
		case *ir.Call:
			if ir.IsI18nCall(n) {
				u.i18n = true
			}
			if n.Func.In(pkg) != nil {
				switch {
				case n.Func.In(pkg).Intrinsic == ir.AlertConfirmID:
					u.confirm = true
				case n.Func.In(pkg).RecvName() == "Alert":
					u.alert = true
				}
			}
		case *ir.Ident:
			if ir.IsI18nPluralKey(n) {
				u.i18n = true
			}
		}
		if u.i18n && u.alert && u.confirm {
			return ir.SkipAll
		}
		return nil
	})
	return u
}

// pkgUsesErrorHandling reports whether the package contains any error-handling
// construct: a boundary's @error handler, a fallible-call handler, a raise, a
// catch block, or a func that can error.
func pkgUsesErrorHandling(pkg *ir.Package) bool {
	if stmtsUseErrorHandling(pkg.Body) {
		return true
	}
	for _, comp := range pkg.Components {
		if stmtsUseErrorHandling(comp.Stmts) {
			return true
		}
		for _, f := range comp.Funcs {
			if f.CanError || stmtsUseErrorHandling(f.Block) {
				return true
			}
		}
	}
	for _, f := range pkg.Funcs {
		if f.CanError || stmtsUseErrorHandling(f.Block) {
			return true
		}
	}
	// A catch block anywhere -- a lambda's included, which is where an
	// offloaded handler's goes -- recovers a raise by its payload. A window's
	// boundary catches whether or not a handler was written for it, so a
	// block with nothing to run still names the type.
	caught := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if x, ok := n.(*ir.If); ok && x.Catch != nil {
			caught = true
			return ir.SkipAll
		}
		return nil
	})
	return caught
}

func stmtsUseErrorHandling(stmts []ir.Stmt) bool {
	for _, s := range stmts {
		switch x := s.(type) {
		case *ir.ErrorBoundary:
			// Spliced away by now (passBoundaryPassthrough); one left is
			// counted by what it holds, never by what it was handed.
			if stmtsUseErrorHandling(x.Children) || stmtsUseErrorHandling(x.Failed) {
				return true
			}
		case *ir.NodeInst:
			for i := range x.Handlers {
				if x.Handlers[i].CanError {
					return true
				}
				if x.Handlers[i].Func != nil && stmtsUseErrorHandling(x.Handlers[i].Func.Block) {
					return true
				}
			}
			if stmtsUseErrorHandling(x.Children) {
				return true
			}
		case *ir.CallStmt:
			if x.Call != nil && x.Call.ErrorMode != ir.ErrorNone {
				return true
			}
		case *ir.If:
			if stmtsUseErrorHandling(x.Body) || stmtsUseErrorHandling(x.Else) {
				return true
			}
		case *ir.Match:
			for _, arm := range x.Arms {
				if stmtsUseErrorHandling(arm.Body) {
					return true
				}
			}
		case *ir.For:
			if stmtsUseErrorHandling(x.Body) || stmtsUseErrorHandling(x.Else) {
				return true
			}
		case *ir.SlotInst:
			if stmtsUseErrorHandling(x.Children) {
				return true
			}
		case *ir.ContextProvider:
			if stmtsUseErrorHandling(x.Children) {
				return true
			}
		case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.Emit, *ir.Toggle, *ir.CanvasRedrawStmt,
			*ir.Break, *ir.Continue:
			// No nested error sites.
		default:
			panic(fmt.Sprintf("stmtsUseErrorHandling: unhandled stmt %T", x))
		}
	}
	return false
}
