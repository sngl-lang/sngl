package checker

import (
	"maps"
	"slices"

	"duckfam.us/sngl/ir"
)

// reportBodylessComponents requires a component declared with no body to get
// one from somewhere the checker can name, the counterpart of the rule
// checkFuncBody applies to a bodyless func.
//
// Scoped to the program's own package: a library package is loaded by
// loadStdlibPackage, which runs pass1 alone, so no lib/ or sngl:platform/
// declaration is ever asked. That is why the diagnostic names only the
// override -- the two marks below cannot be written by a program, and the
// declarations that do carry them are not reached. A library declaration is
// asked by reportBodylessLibComponents instead, per target.
func (c *checker) reportBodylessComponents() {
	if c.pkg == nil {
		return
	}
	for _, comp := range c.pkg.Components {
		if comp.AST == nil || !comp.Bodyless || comp.IsFamily() || isTargetNode(comp) || c.renderSuppliedElsewhere(comp) {
			continue
		}
		c.error(comp.AST.Pos, "component %q has no body: give it one, or say where the render comes from with a per-target override", comp.Name)
	}
}

// reportBodylessLibComponents asks the same question of a library declaration,
// and asks it per target: the sweep above accepts one override for any target,
// because a program is checked without knowing which target a build picks,
// whereas here the build's targets are resolved and each one either has an
// implementation or does not.
//
// That difference is the point. A `lib/` shape with no override for the target
// being built renders nothing on it, silently, and asking per target is what
// turns that into a build failure -- so an implementation gap has to be
// answered rather than skipped in a switch.
//
// Runs at the end of CheckPackage because that is when every lib package is
// loaded and every target's overrides are merged: a package loads on import,
// or when mergeTargetExtensions resolves an override's base, and both can
// happen after newChecker.
func (c *checker) reportBodylessLibComponents() {
	// No resolved target is LSP, `sngl fmt`, or multi-target discovery: there
	// is nothing to be missing an implementation for.
	if len(c.targets) == 0 || c.libs == nil {
		return
	}
	used := c.reachedLibComponents()
	for _, path := range slices.Sorted(maps.Keys(c.libs.pkgs)) {
		pkg := c.libs.pkgs[path]
		if pkg == nil {
			continue
		}
		for _, comp := range pkg.Components {
			if comp == nil || comp.AST == nil || !comp.Bodyless {
				continue
			}
			if comp.Primitive() || comp.Builtin != ir.BuiltinNone || isTargetNode(comp) || ir.IsDataMember(comp) {
				continue
			}
			if !used[comp] {
				continue
			}
			for _, t := range c.targets {
				if !c.knowsTarget(t) || c.hasOverrideFor(comp, t) || c.rendersByName(comp, t) {
					continue
				}
				c.error(comp.AST.Pos, "component %q in sngl:%s has no body and no implementation for %s: every target it can be built for needs one",
					comp.Name, path, describeTarget(t))
			}
		}
	}
}

// hasOverrideFor mirrors ir.SpecializeForTarget's choice: the platform's
// override answers first, and the language's is the fallback.
func (c *checker) hasOverrideFor(comp *ir.Component, t ir.StaticTarget) bool {
	// A host of a family that emits is answered by the family's override: the
	// emitter consumes the host where it is written, so there is nothing of
	// the host's own left for a target to render.
	if f := c.emittedFamily(comp); f != nil && c.hasOverrideFor(f, t) {
		return true
	}
	ov := c.overridesOf(comp)
	if _, ok := ov.Platform[t.Platform]; ok && t.Platform != "" {
		return true
	}
	if _, ok := ov.Language[t.Language]; ok && t.Language != "" {
		return true
	}
	return false
}

// rendersByName reports whether a target package's codegen marker answers
// for comp on t (see libCache.rendersByName).
func (c *checker) rendersByName(comp *ir.Component, t ir.StaticTarget) bool {
	return (t.Platform != "" && c.libs.rendersByName["platform/"+t.Platform][comp]) ||
		(t.Language != "" && c.libs.rendersByName["language/"+t.Language][comp])
}

// knowsTarget reports whether every half of a target names a library package
// this check can load. One that does not is a misspelling, reported where the
// output block names it, or a target this check has no registry for; either
// way there is no package to hold an implementation, so asking it for one
// reports the same name a second time against every widget the program uses.
func (c *checker) knowsTarget(t ir.StaticTarget) bool {
	if t.Platform != "" && !c.hasLibPkg("platform/"+t.Platform) {
		return false
	}
	if t.Language != "" && !c.hasLibPkg("language/"+t.Language) {
		return false
	}
	return true
}

func describeTarget(t ir.StaticTarget) string {
	switch {
	case t.Platform != "" && t.Language != "":
		return "platform " + t.Platform + " with language " + t.Language
	case t.Platform != "":
		return "platform " + t.Platform
	default:
		return "language " + t.Language
	}
}

// renderSuppliedElsewhere reports whether a bodyless component's render comes
// from somewhere a declaration names. Runs after every route that populates
// the override maps -- mergeTargetExtensions in newChecker, collectUserOverrides
// and checkPendingExtensions before pass2.
func (c *checker) renderSuppliedElsewhere(comp *ir.Component) bool {
	if f := c.emittedFamily(comp); f != nil && c.renderSuppliedElsewhere(f) {
		return true
	}
	return comp.Primitive() || comp.Builtin != ir.BuiltinNone || ir.IsDataMember(comp) ||
		c.overridesOf(comp).Any()
}

// reachedLibComponents is the set of library components this program actually
// renders, which is what the rule above is asked about.
//
// A gap matters where it is reached. Importing a package is not reaching every
// declaration in it -- a program that imports sngl:ui/draw for `Point` and
// draws nothing needs no shape from its target, and a new platform should have
// to implement what its users write rather than the whole of lib/ before the
// first program builds. It is also what let a stub platform in an unrelated
// test be asked for seven shapes.
//
// Transitive, and by a fixed point rather than one pass: what a reached
// component renders is reached too, and the body to read for that is the one
// this target will build -- an override's, where it has one. A cycle settles
// because a component is walked once.
func (c *checker) reachedLibComponents() map[*ir.Component]bool {
	used := map[*ir.Component]bool{}
	var queue []*ir.Component

	reach := func(root any) {
		ir.Walk(root, func(n ir.Node) error { //nolint:errcheck // the visit never fails
			ni, ok := n.(*ir.NodeInst)
			if !ok || ni.Component.In(c.pkg) == nil || used[ni.Component.In(c.pkg)] {
				return nil
			}
			used[ni.Component.In(c.pkg)] = true
			queue = append(queue, ni.Component.In(c.pkg))
			return nil
		})
	}

	// The program's own roots. A user component is not in `used` -- the rule
	// only reads library declarations -- but what it renders is.
	if c.pkg != nil {
		for _, comp := range c.pkg.Components {
			reach(comp.Stmts)
		}
		reach(c.pkg.Body)
	}

	for len(queue) > 0 {
		comp := queue[0]
		queue = queue[1:]
		for _, b := range c.bodiesBuiltFor(comp, c.targets) {
			reach(b)
		}
	}
	return used
}

// bodiesBuiltFor is the statements a target will render for a component: its
// override's where one applies, and the declaration's own otherwise. It
// mirrors hasOverrideFor, which is the same choice asked as a yes or no.
//
// Every target, not the first: a build checks one pair, but c.targets may hold
// several, and a component reached only through one target's override is
// reached.
func (c *checker) bodiesBuiltFor(comp *ir.Component, targets []ir.StaticTarget) [][]ir.Stmt {
	ov := c.overridesOf(comp)
	var out [][]ir.Stmt
	if len(comp.Stmts) > 0 {
		out = append(out, comp.Stmts)
	}
	for _, t := range targets {
		if b, ok := ov.Platform[t.Platform]; ok {
			out = append(out, b.Stmts)
		}
		if b, ok := ov.Language[t.Language]; ok {
			out = append(out, b.Stmts)
		}
	}
	return out
}

// isTargetNode reports whether comp is a build-target node. What one renders
// is its generator's, so with no command to write it has no body to give --
// `{}` would say it renders nothing -- and is exempt as a family is.
func isTargetNode(comp *ir.Component) bool {
	return ir.TargetTier(comp.Family.Raw) != ""
}

// emittedFamily is ir.EmittedFamily asked during the check, when a program's
// override of a library family is in the overlay rather than on the family.
func (c *checker) emittedFamily(host *ir.Component) *ir.Component {
	if host == nil || !host.Bodyless {
		return nil
	}
	f := ir.RestSlotFamily(c.pkg, host)
	if f == nil || f == host || !c.overridesOf(f).Any() {
		return nil
	}
	return f
}
