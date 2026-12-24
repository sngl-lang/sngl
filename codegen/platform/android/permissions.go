package android

import (
	"slices"

	"duckfam.us/sngl/ir"
)

const internetPermission = "android.permission.INTERNET"

// reachedDecls calls visit with every declaration the program reaches: each
// function it calls and each component it renders, as often as it does.
func reachedDecls(pkg *ir.Package, visit func(*ir.DeclInfo)) {
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			if fn := x.Func.In(pkg); fn != nil {
				visit(&fn.DeclInfo)
			}
		case *ir.NodeInst:
			if c := x.Component.In(pkg); c != nil {
				visit(&c.DeclInfo)
			}
		}
		return nil
	})
}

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
	reachedDecls(pkg, func(d *ir.DeclInfo) {
		add(d.Permissions)
		if def := ir.LookupIntrinsic(d.Intrinsic); def != nil {
			add(def.Permissions)
		}
	})
	slices.Sort(out)
	return out
}

// markedEntries is permissions for what else a declaration's marks say the app
// holds: the manifest's entries (#[android.feature], #[android.queries]) and
// the files (#[android.resource], #[android.asset], #[android.nativeLib]). One
// noted before anything folded is there twice, which merging makes one.
func markedEntries(pkg *ir.Package) (entries, files []ir.ManifestElement) {
	seen := map[*ir.DeclInfo]bool{}
	reachedDecls(pkg, func(d *ir.DeclInfo) {
		if len(d.Manifest) == 0 || seen[d] {
			return
		}
		seen[d] = true
		for _, e := range d.MarkedManifest(pkg) {
			if e.File() {
				files = append(files, e)
			} else {
				entries = append(entries, e)
			}
		}
	})
	return entries, files
}
