package codegen

import (
	"strings"

	"duckfam.us/sngl/ir"
)

// UsesSecret reports whether pkg reaches sngl:store/secret's store. Android
// emits its SnglSecret keystore object only for one that does; the desktop
// targets call the OS keyring inline and need no gate.
func UsesSecret(pkg *ir.Package) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && c.Func.In(pkg) != nil && strings.HasPrefix(c.Func.In(pkg).Intrinsic, "secret.") {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}
