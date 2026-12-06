package checker

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// inferComponentFamilies settles the family of every declaration that named none,
// reading it off what the body renders. Two rounds, and the order is the
// point:
//
//  1. Settle whoever has complete evidence, repeatedly. A mixture is reported
//     here, where it is known to be the whole of the evidence rather than the
//     part that has arrived so far.
//  2. What is left is in a cycle, so waiting for it to settle is waiting
//     forever. Settle those from the evidence that did resolve.
func (c *checker) inferComponentFamilies() {
	pending := make(map[*ir.Component]bool, len(c.inferFamilies))
	for _, comp := range c.inferFamilies {
		pending[comp] = true
	}
	for _, partial := range []bool{false, true} {
		for progress := true; progress; {
			progress = false
			for _, comp := range c.inferFamilies {
				if !pending[comp] || !c.settleFamily(comp, pending, partial) {
					continue
				}
				delete(pending, comp)
				progress = true
			}
		}
	}
	for _, comp := range c.inferFamilies {
		if !pending[comp] {
			continue
		}
		// The wrapper is the shape this lands on most, and the mark is the
		// wrong answer for it: it renders its caller's nodes rather than none,
		// so what it wants is to be handed a family rather than to disclaim
		// one.
		if insertsSlot(comp.Stmts) {
			c.error(compDeclPos(comp),
				"component %s: the body renders only what a caller supplies, so name the family it belongs to in the return position -- or a type parameter, for a wrapper whose family is whatever it was handed",
				comp.Name)
			continue
		}
		c.error(compDeclPos(comp),
			"component %s: the body names no family, so name the family it belongs to in the return position, or return a type parameter, `<F any>(…) F`, to take the family it is placed in",
			comp.Name)
	}
	// A call site's specialization is a copy of the declaration, and one taken
	// before the fixed point ran holds the family the declaration had then.
	for spec, decl := range c.specOrigin {
		spec.Family = ir.RefTo(decl.Family.In(c.pkg))
	}
	c.inferFamilies, c.specOrigin = nil, nil
}

// settleFamily gives comp the family its body renders, and reports whether the
// question is now answered -- an ambiguous body is answered too, with a
// diagnostic and no family.
//
// partial says whether evidence that is still pending may be ignored. It may
// once every component that can settle on complete evidence has, since what is
// left then is a cycle, and waiting on a cycle is waiting forever.
func (c *checker) settleFamily(comp *ir.Component, pending map[*ir.Component]bool, partial bool) bool {
	found, unsettled := c.familyEvidence(comp.Stmts, pending, nil)
	if unsettled && !partial {
		return false
	}
	switch len(found) {
	case 0:
		return false
	case 1:
		comp.Family = ir.RefTo(found[0])
		c.declPkg().NoteFamilyKind(found[0])
		c.checkFamilyMember(comp)
		return true
	}
	c.error(compDeclPos(comp),
		"component %s: the body renders both %s and %s, so name the family it belongs to in the return position",
		comp.Name, found[0].Name, found[1].Name)
	return true
}

// familyEvidence is the distinct families the statements render, in the order
// they are written, and whether any node among them belongs to a declaration
// whose own family is still pending.
//
// A window is evidence like any node, read off the declaration the mark bound:
// a body of windows is a member of the family the package body accepts, which
// is what lets `component pages() { window … }` say what it does without
// naming `root`.
//
// A node marked #[tree.crosses] is no evidence either: it says it stands in a
// family it is not a member of.
//
// A slot insertion is no evidence: what a slot with no declared family accepts
// is the family of the component declaring it, so reading one would be reading
// the answer off the question. Its *fallback* is evidence, and the distinction
// is who wrote the nodes: the insertion stands for the caller's, the fallback
// is this component's own, rendered when the caller supplies none.
func (c *checker) familyEvidence(stmts []ir.Stmt, pending map[*ir.Component]bool, found []*ir.Component) ([]*ir.Component, bool) {
	var unsettled bool
	nested := func(blocks ...[]ir.Stmt) {
		for _, b := range blocks {
			var u bool
			found, u = c.familyEvidence(b, pending, found)
			unsettled = unsettled || u
		}
	}
	note := func(sd *ir.Component) {
		if sd != nil && !slices.Contains(found, sd) {
			found = append(found, sd)
		}
	}
	for _, st := range stmts {
		// An `if`, a `for`, a boundary and a context override put nothing in
		// the tree themselves, so the evidence is whatever is under them.
		if blocks, _, ok := familyTransparent(st); ok {
			nested(blocks...)
			continue
		}
		switch s := st.(type) {
		case *ir.SlotInst:
			nested(s.Children)
		case *ir.NodeInst:
			switch {
			// A node crossing into this body says it is not of the family the
			// body is, so it is no evidence of which that is.
			case s.Component.In(c.pkg) == nil, s.Crosses:
			case s.Component.In(c.pkg).Family.In(c.pkg) != nil:
				note(s.Component.In(c.pkg).Family.In(c.pkg))
			case pending[s.Component.In(c.pkg)]:
				unsettled = true
			}
		}
	}
	return found, unsettled
}

// insertsSlot reports whether the body renders a slot's content, which is the
// one thing treeEvidence deliberately does not read.
func insertsSlot(stmts []ir.Stmt) bool {
	for _, st := range stmts {
		if blocks, _, ok := familyTransparent(st); ok {
			if slices.ContainsFunc(blocks, insertsSlot) {
				return true
			}
			continue
		}
		if _, ok := st.(*ir.SlotInst); ok {
			return true
		}
	}
	return false
}

// deferFamilyCheck holds a membership check back until inferComponentTrees has
// settled every family. Run where it is written, a check whose subject is a
// declaration that has not been read yet would compare against no family and
// pass in silence -- which is the same nothing an unrestricted position
// reports, so the hole would be quiet.
func (c *checker) deferFamilyCheck(check func()) {
	c.treeChecks = append(c.treeChecks, check)
}

// runFamilyChecks drains them.
func (c *checker) runFamilyChecks() {
	checks := c.treeChecks
	c.treeChecks = nil
	for _, check := range checks {
		check()
	}
}
