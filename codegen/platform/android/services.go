package android

import (
	"cmp"
	"slices"

	"duckfam.us/sngl/ir"
)

// services is permissions for #[android.service]: a service is declared
// where the declaration needing it is reached, once per class, in the order
// of their classes. clash is a class two reached declarations declare
// differently, which no one manifest entry says.
func services(pkg *ir.Package) (out []ir.AndroidService, clash string) {
	add := func(ss []ir.AndroidService) {
		for _, s := range ss {
			i := slices.IndexFunc(out, func(have ir.AndroidService) bool { return have.Class == s.Class })
			switch {
			case i < 0:
				out = append(out, s)
			case out[i] != s && clash == "":
				clash = s.Class
			}
		}
	}
	add(pkg.Reached.Services)
	reachedDecls(pkg, func(d *ir.DeclInfo) { add(d.Services) })
	slices.SortFunc(out, func(a, b ir.AndroidService) int { return cmp.Compare(a.Class, b.Class) })
	return out, clash
}
