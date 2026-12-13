package android

import (
	"slices"

	"duckfam.us/sngl/ir"
)

const internetPermission = "android.permission.INTERNET"

// permissions are what the app's manifest asks for: every
// #[android.permission] on a declaration the program reaches -- a function
// it calls, a component it renders -- and on this package's restatement of
// an intrinsic a call's id names, sorted. What was reached before anything
// folded or inlined (ir.ReachedMarks.Permissions) is among them: a class
// component's node is dropped by the lowering, and its marks went with it.
func permissions(pkg *ir.Package) []string {
	var out []string
	add := func(ps []string) {
		for _, p := range ps {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	add(pkg.Reached.Permissions)
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			if x.Func.In(pkg) != nil {
				add(x.Func.In(pkg).Permissions)
				if def := ir.LookupIntrinsic(x.Func.In(pkg).Intrinsic); def != nil {
					add(def.Permissions)
				}
			}
		case *ir.NodeInst:
			if x.Component.In(pkg) != nil {
				add(x.Component.In(pkg).Permissions)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out
}
