package android

import (
	"fmt"
	"slices"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/ir"
)

// reached is what a build's scaffold is told about the program: the facts
// its declarations carry, collected from the ones it reaches.
type reached struct {
	// Permissions are what the manifest asks for.
	Permissions []string
	// Dependencies are the Maven libraries the app is built with beside the
	// toolchain's, as group:artifact:version.
	Dependencies []string
	// Services are what the manifest declares, one per class.
	Services []ir.AndroidService
}

func reachedFacts(pkg *ir.Package) reached {
	svcs, _ := services(pkg)
	return reached{Permissions: permissions(pkg), Dependencies: dependencies(pkg), Services: svcs}
}

// dependencies is permissions for #[android.dependency]: a library is where
// the declaration needing it is reached, and nowhere else.
func dependencies(pkg *ir.Package) []string {
	out := slices.Clone(pkg.Reached.Dependencies)
	add := func(cs []string) {
		for _, c := range cs {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			if fn := x.Func.In(pkg); fn != nil {
				add(fn.Dependencies)
			}
		case *ir.NodeInst:
			if c := x.Component.In(pkg); c != nil {
				add(c.Dependencies)
			}
		}
		return nil
	})
	slices.Sort(out)
	return out
}

// ProjectLibraries are the Maven libraries a build of pkg, the lowered
// package of a target whose options are opts, reaches beyond its toolchain's,
// and the combo it builds with: what `sngl tool android-libs` resolves.
func ProjectLibraries(pkg *ir.Package, opts *ir.StructLit) (coords []string, combo androidtc.Combo, err error) {
	var cfg Config
	if err := codegen.ApplyOptions(&cfg, opts); err != nil {
		return nil, androidtc.Combo{}, fmt.Errorf("android: %w", err)
	}
	if pkg.Reached.UnreadLibrary {
		return nil, androidtc.Combo{}, fmt.Errorf("android: android.library: the coordinate is not a constant the build can read where the node is written; write it out, or name a const that does")
	}
	return dependencies(pkg), cfg.withDefaults().combo(), nil
}
