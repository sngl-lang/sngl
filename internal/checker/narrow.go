package checker

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// Flow narrowing for option[T]. A null test says, in the branch where it
// cannot be null, that the value is a T -- which is the only way to consume an
// option[T] as a T, since option declares no methods and every reader in the
// library is a total function taking a default.
//
// The judgment is not purely type-level: option[T] is a nullable
// representation on Kotlin (T?) and JavaScript (a value or null) but a pointer
// on Go (*T), so a narrowed read carries an ir.Conversion from option[T] to T
// and each language emits its own unwrap. Conversion rather than
// ir.Unary{UnaryDeref}: a deref means ref[T] to every phase that already
// reads one, and both passNoRef and the constant folder rewrite it on that
// assumption.

// narrowKey identifies what a null test narrows: a root symbol and the field
// path read off it. The root is the *symbol*, not its name, so a shadowed
// declaration is a different thing to narrow.
type narrowKey struct {
	root ir.Symbol
	// path is "" for the root itself and "next.value" for a field path. What
	// a reference refers to is a step of its own, "*": `*r` and `r` are
	// different things to narrow, and only the first is ever an option.
	path string
}

// narrowFact is what the test established about that path.
type narrowFact struct {
	typ  *ir.Type // the unwrapped type
	pos  ast.Pos  // where the test was written
	name string   // source spelling, for diagnostics
}

// narrowCheck defers the soundness question about one *used* narrowing to
// after the purity fixpoint, which is the first moment a call's transitive
// Writes set is complete. Recorded only when the narrowing was actually read
// through, so `if x != null { x = null }` -- which narrows nothing anyone
// used -- stays the legal program it is today.
type narrowCheck struct {
	key    narrowKey
	fact   narrowFact
	region []ir.Stmt
	expr   ir.Expr // an && right operand, which is a region of one expression
}

func (c *checker) narrowingActive() bool { return len(c.narrowed) > 0 && c.noNarrow == 0 }

// applyNarrowing rewrites a read of a narrowed path into the unwrap the
// backends emit. Called once, at the expression dispatch, so every reader of a
// narrowed value goes through it.
func (c *checker) applyNarrowing(e ir.Expr) ir.Expr {
	if e == nil || !c.narrowingActive() {
		return e
	}
	t := exprType(e)
	if t == nil || t.Kind != ir.TypeOption {
		return e
	}
	// An option is what was asked for here, so the value already fits. Without
	// this, passing a narrowed value to a parameter that takes an option[T]
	// would unwrap it and let the assignability rule wrap it straight back:
	// two conversions where the value needed none.
	if c.expected != nil && c.expected.Kind == ir.TypeOption {
		return e
	}
	key, ok := narrowKeyOf(e)
	if !ok {
		return e
	}
	fact, ok := c.narrowed[key]
	if !ok || fact.typ == nil {
		return e
	}
	c.narrowUsed[key] = true
	return &ir.Conversion{Type: fact.typ, Operand: e}
}

// narrowKeyOf peels a field path down to the symbol it is rooted at. Only a
// variable, parameter or loop variable roots one, and only field reads, a
// dereference and literal indexes extend it: two literals name two elements, while any other
// index could spell one a literal names, so a write through it has no key and
// invalidates everything under its root.
func narrowKeyOf(e ir.Expr) (narrowKey, bool) {
	var segs []string
	for {
		switch n := e.(type) {
		case *ir.Select:
			segs = append(segs, n.Field)
			e = n.Operand
		case *ir.Index:
			lit, ok := n.Idx.(*ir.Literal)
			if !ok {
				return narrowKey{}, false
			}
			segs = append(segs, fmt.Sprintf("[%v]", lit.Value))
			e = n.Operand
		case *ir.Conversion:
			// The unwrap applyNarrowing made of a narrowed prefix: `head.next`
			// read under a test on `head` is the path `next` off `head`.
			from := exprType(n.Operand)
			if from == nil || from.Kind != ir.TypeOption || len(from.Elems) != 1 || !from.Elems[0].Equal(n.Type) {
				return narrowKey{}, false
			}
			e = n.Operand
		case *ir.Unary:
			if n.Op != ast.UnaryDeref {
				return narrowKey{}, false
			}
			segs = append(segs, "*")
			e = n.Operand
		case *ir.Ident:
			switch n.Sym.Raw.(type) {
			case *ir.Var, *ir.Param, *ir.LoopVar:
				slices.Reverse(segs)
				return narrowKey{root: n.Sym.Raw, path: strings.Join(segs, ".")}, true
			}
			return narrowKey{}, false
		default:
			return narrowKey{}, false
		}
	}
}

// pathPrefixOf reports whether a is a is a prefix of b in path segments.
// A write to `head` invalidates a narrowing of `head.next`; a write to
// `head.next.value` does not, since it cannot make `head.next` null.
func pathPrefixOf(a, b string) bool {
	if a == "" {
		return true
	}
	return a == b || strings.HasPrefix(b, a+".")
}

// nullOperand reports whether an operand is the null placeholder.
func nullOperand(e ir.Expr) bool {
	for {
		conv, ok := e.(*ir.Conversion)
		if !ok {
			break
		}
		e = conv.Operand
	}
	t := exprType(e)
	return t != nil && t.Kind == ir.TypeNull
}

// narrowingsFrom collects what a condition establishes when it holds
// (positive) or when it fails. `&&` is the conjunction of what both operands
// establish; `||` is the same fact negated, since neither held. Every other
// form establishes nothing -- a plain non-narrowing, so the existing "cannot
// pass option[T] as T" stands rather than a wrong type reaching a backend.
func narrowingsFrom(cond ir.Expr, positive bool, out map[narrowKey]narrowFact) {
	switch n := cond.(type) {
	case *ir.Conversion:
		narrowingsFrom(n.Operand, positive, out)
	case *ir.Unary:
		if n.Op == ast.UnaryNot {
			narrowingsFrom(n.Operand, !positive, out)
		}
	case *ir.Binary:
		switch n.Op {
		case ast.BinNeq:
			if positive {
				addNullTest(n, out)
			}
		case ast.BinEq:
			if !positive {
				addNullTest(n, out)
			}
		case ast.BinAnd:
			if positive {
				narrowingsFrom(n.Left, true, out)
				narrowingsFrom(n.Right, true, out)
			}
		case ast.BinOr:
			if !positive {
				narrowingsFrom(n.Left, false, out)
				narrowingsFrom(n.Right, false, out)
			}
		}
	}
}

// narrowingsAfter is what s, a statement of a block, establishes for the
// rest of the block: an `if` one of whose branches always leaves narrows
// as the other branch does, since only it falls through. `if x == null {
// return }` narrows x after it, as `if x != null { … } else { return }`
// does.
func narrowingsAfter(s ir.Stmt) map[narrowKey]narrowFact {
	n, ok := s.(*ir.If)
	if !ok {
		return nil
	}
	thenLeaves, elseLeaves := blockLeaves(n.Body), blockLeaves(n.Else)
	if thenLeaves == elseLeaves {
		return nil
	}
	facts := map[narrowKey]narrowFact{}
	narrowingsFrom(n.Cond, elseLeaves, facts)
	return facts
}

// blockLeaves reports whether control never falls out of the end of
// stmts: its last statement returns, breaks or continues, or branches
// every way to one that does.
func blockLeaves(stmts []ir.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch n := stmts[len(stmts)-1].(type) {
	case *ir.Break, *ir.Continue:
		return true
	case *ir.If:
		return len(n.Else) > 0 && blockLeaves(n.Body) && blockLeaves(n.Else)
	case *ir.Match:
		for _, arm := range n.Arms {
			if !blockLeaves(arm.Body) {
				return false
			}
		}
		return len(n.Arms) > 0
	}
	return stmtAlwaysReturns(stmts[len(stmts)-1])
}

// assignsNarrowed reports whether a, a statement of a loop's body, assigns
// what the loop's head narrowed, which ends the narrowing there.
func assignsNarrowed(a *ir.Assign, facts map[narrowKey]narrowFact) bool {
	key, ok := narrowKeyOf(a.Target)
	if !ok {
		return false
	}
	for k := range facts {
		if key.root == k.root && pathPrefixOf(key.path, k.path) {
			return true
		}
	}
	return false
}

func addNullTest(n *ir.Binary, out map[narrowKey]narrowFact) {
	var subject ir.Expr
	switch {
	case nullOperand(n.Right):
		subject = n.Left
	case nullOperand(n.Left):
		subject = n.Right
	default:
		return
	}
	t := exprType(subject)
	if t == nil || t.Kind != ir.TypeOption || len(t.Elems) != 1 || t.Elems[0] == nil {
		return
	}
	key, ok := narrowKeyOf(subject)
	if !ok {
		return
	}
	pos := ast.Pos{}
	if n.AST != nil {
		pos = n.AST.Pos
	}
	out[key] = narrowFact{typ: t.Elems[0], pos: pos, name: narrowSpelling(key)}
}

func narrowSpelling(k narrowKey) string {
	name := ""
	if k.root != nil {
		name = k.root.SymName()
	}
	if p, ok := k.root.(*ir.Param); ok && p.TwoWay && k.path == "" {
		return "*" + name
	}
	switch k.path {
	case "":
		return name
	case "*":
		return "*" + name
	}
	// A field is read through a reference without the `*`.
	if field, ok := strings.CutPrefix(k.path, "*."); ok {
		return strings.ReplaceAll(name+"."+field, ".[", "[")
	}
	return strings.ReplaceAll(name+"."+k.path, ".[", "[")
}

// pushNarrowings makes a set of facts current and returns the restore. The
// restore records, for every fact this frame introduced that was read through,
// a deferred soundness check over the region.
func (c *checker) pushNarrowings(facts map[narrowKey]narrowFact, region *[]ir.Stmt, expr *ir.Expr) func() {
	if len(facts) == 0 {
		return func() {}
	}
	if c.narrowed == nil {
		c.narrowed = map[narrowKey]narrowFact{}
	}
	if c.narrowUsed == nil {
		c.narrowUsed = map[narrowKey]bool{}
	}
	type saved struct {
		fact narrowFact
		had  bool
		used bool
	}
	prev := make(map[narrowKey]saved, len(facts))
	for k, f := range facts {
		old, had := c.narrowed[k]
		prev[k] = saved{fact: old, had: had, used: c.narrowUsed[k]}
		c.narrowed[k] = f
		c.narrowUsed[k] = false
	}
	return func() {
		for k, f := range facts {
			if c.narrowUsed[k] {
				chk := narrowCheck{key: k, fact: f}
				if region != nil {
					chk.region = *region
				}
				if expr != nil {
					chk.expr = *expr
				}
				c.narrowChecks = append(c.narrowChecks, chk)
			}
			p := prev[k]
			if p.had {
				c.narrowed[k] = p.fact
			} else {
				delete(c.narrowed, k)
			}
			c.narrowUsed[k] = p.used
		}
	}
}

// suspendNarrowing turns narrowing off for the extent of the returned restore.
// An assignment target and an `&` operand are lvalues: wrapping one in the
// unwrap conversion would produce something with no storage behind it.
func (c *checker) suspendNarrowing() func() {
	c.noNarrow++
	return func() { c.noNarrow-- }
}

// clearNarrowings drops every fact for the extent of the returned restore. A
// lambda body runs later, or not at all, and by then the test that narrowed a
// value may no longer hold -- so no narrowing crosses an imperative-body
// boundary. enterFuncBody is the one place that boundary is named.
//
// A body starts with narrowing on, too, whatever suspended it outside: a
// lambda in an assignment's target is no lvalue, and a library loaded
// part-way through checking one -- `this.value = v` in a static method
// looks `this` up among the libraries for its hint -- checked
// `s.scope != null ? s.scope : ""` with nothing narrowed.
func (c *checker) clearNarrowings() func() {
	savedFacts, savedUsed, savedNo := c.narrowed, c.narrowUsed, c.noNarrow
	c.narrowed, c.narrowUsed, c.noNarrow = nil, nil, 0
	return func() { c.narrowed, c.narrowUsed, c.noNarrow = savedFacts, savedUsed, savedNo }
}

// validateNarrowings runs after the purity fixed point, which is the first
// moment a call's transitive Writes set is complete. A narrowing that a write
// could survive is reported where the write is, rather than silently letting a
// T-typed read reach a backend that would dereference a null.
func (c *checker) validateNarrowings(pkg *ir.Package, reactive map[*ir.Var]struct{}) {
	reach := newComponentReach(pkg)
	// A component's method body is checked more than once, and records its
	// tests each time; each is validated once.
	seen := map[narrowCheckID]bool{}
	for _, chk := range c.narrowChecks {
		id := narrowCheckID{chk.key, chk.fact.pos}
		if seen[id] {
			continue
		}
		seen[id] = true
		v := &narrowValidator{c: c, chk: chk, reactive: reactive, reach: reach}
		if chk.expr != nil {
			ir.Walk(chk.expr, v.visit)
		}
		for _, s := range chk.region {
			if v.done {
				break
			}
			ir.Walk(s, v.visit)
		}
	}
}

type narrowCheckID struct {
	key narrowKey
	pos ast.Pos
}

type narrowValidator struct {
	c        *checker
	chk      narrowCheck
	reactive map[*ir.Var]struct{}
	reach    *componentReach
	done     bool
	// later holds the statements of the handlers of the nodes the region
	// places: a handler runs when its event fires, by which time the view
	// has tested the branch again, so nothing it calls makes a read in the
	// branch absent. No narrowing reaches into one either (clearNarrowings).
	later map[ir.Stmt]bool
}

func (v *narrowValidator) report(pos ast.Pos, what string) {
	if v.done {
		return
	}
	v.done = true
	v.c.error(pos, "%s is %s, so the null test on it no longer holds; read it into a local first", v.chk.fact.name, what)
}

// invalidatedBy reports whether a write to target reaches the narrowed path.
// A precise field path invalidates only when it is a prefix of the narrowed
// one; any other shape rooted at the same symbol -- an index, a deref, a
// receiver -- is taken conservatively.
func (v *narrowValidator) invalidatedBy(target ir.Expr) bool {
	if key, ok := narrowKeyOf(target); ok && key.root == v.chk.key.root {
		return pathPrefixOf(key.path, v.chk.key.path)
	}
	root := rootSymbolOf(target)
	return root != nil && v.c.refRoot(root) == v.c.refRoot(v.chk.key.root)
}

// refRoot is the symbol whose storage sym names: the root of the list an `&`
// loop binds an element of, and otherwise sym itself. A write to the list, or
// through another loop's reference into it, may be a write to the element.
func (c *checker) refRoot(sym ir.Symbol) ir.Symbol {
	for {
		lv, ok := sym.(*ir.LoopVar)
		if !ok || c.refLoopList[lv] == nil {
			return sym
		}
		sym = c.refLoopList[lv]
	}
}

func rootSymbolOf(e ir.Expr) ir.Symbol {
	for {
		switch n := e.(type) {
		case *ir.Select:
			e = n.Operand
		case *ir.Index:
			e = n.Operand
		case *ir.Conversion:
			e = n.Operand
		case *ir.Unary:
			e = n.Operand
		case *ir.Ident:
			return n.Sym.Raw
		default:
			return nil
		}
	}
}

func (v *narrowValidator) visit(n ir.Node) error {
	if v.done {
		return ir.SkipDir
	}
	if s, ok := n.(ir.Stmt); ok && v.later[s] {
		return ir.SkipDir
	}
	switch x := n.(type) {
	case *ir.NodeInst:
		for _, h := range x.Handlers {
			if h.Func == nil {
				continue
			}
			if v.later == nil {
				v.later = map[ir.Stmt]bool{}
			}
			for _, s := range h.Func.Block {
				v.later[s] = true
			}
		}
	case *ir.Assign:
		if v.invalidatedBy(x.Target) {
			v.report(narrowStmtPos(x.AST), "assigned in this branch")
		}
	case *ir.Toggle:
		if v.invalidatedBy(x.Target) {
			v.report(narrowStmtPos(x.AST), "assigned in this branch")
		}
	case *ir.Unary:
		if x.Op == ast.UnaryAddr && v.invalidatedBy(x.Operand) {
			pos := v.chk.fact.pos
			if x.AST != nil {
				pos = x.AST.Pos
			}
			v.report(pos, "taken by reference in this branch")
		}
	case *ir.Call:
		v.visitCall(x)
	}
	return nil
}

func (v *narrowValidator) visitCall(x *ir.Call) {
	if x.Func.Raw == nil {
		return
	}
	// `l.push(x)` writes through its receiver, which the intrinsic names --
	// the same fact passReactivity and analyzeEffects both read.
	if x.Func.Raw.Intrinsic != "" && len(x.Args) > 0 {
		if def, ok := v.c.libs.builtins.IntrinsicByName(x.Func.Raw.Intrinsic); ok && def.MutatesReceiver {
			if v.invalidatedBy(x.Args[0].Value) {
				v.report(callPos(x, v.chk.fact.pos), "mutated by a method call in this branch")
				return
			}
		}
	}
	// A callee can only reach the narrowed value if it is reactive state -- a
	// package or component var. A local, parameter or loop variable is
	// unreachable from a callee unless it was passed by reference, which the
	// UnaryAddr case above already refuses, or is a reference handed on.
	//
	// The question asked of the callee is its transitive Purity rather than
	// its Writes set: the fixed point in checkBodies propagates purity and not
	// Writes, so a function that writes the var only through a callee has an
	// empty Writes of its own.
	for _, a := range x.Args {
		if id, ok := a.Value.(*ir.Ident); ok && id.Type != nil && id.Type.Kind == ir.TypeRef && v.invalidatedBy(id) {
			v.report(callPos(x, v.chk.fact.pos), "taken by reference in this branch")
			return
		}
	}
	root, ok := v.c.refRoot(v.chk.key.root).(*ir.Var)
	if !ok {
		return
	}
	if _, isReactive := v.reactive[root]; !isReactive {
		return
	}
	// A func handed to the callee runs as the callee says, so it reaches what
	// the call does: `later(forget)` calls a method as surely as `forget()`.
	for _, a := range x.Args {
		id, ok := a.Value.(*ir.Ident)
		if !ok {
			continue
		}
		if f, ok := id.Sym.Raw.(*ir.Func); ok && f.Purity >= ir.PurityMutates && (!v.reach.owned[root] || v.reach.reaches(f)) {
			v.report(callPos(x, v.chk.fact.pos), "reachable by a mutating call in this branch")
			return
		}
	}
	if x.Func.Raw.Purity < ir.PurityMutates {
		return
	}
	// A component's var is named by that component's own code alone, so a
	// call reaching none -- `lookupFailed(...)`, a package func writing a
	// package var -- leaves a test of one standing.
	if v.reach.owned[root] && x.Event == "" && !v.reach.reaches(x.Func.Raw) {
		return
	}
	v.report(callPos(x, v.chk.fact.pos), "reachable by a mutating call in this branch")
}

// componentReach answers whether a call can run a component's code, and so
// write a var of one: a component's method, an event, or a call through a
// func value, directly or through what the callee calls.
type componentReach struct {
	// owned is every var a component declares.
	owned   map[*ir.Var]bool
	methods map[*ir.Func]bool
	memo    map[*ir.Func]bool // reaches, asked of a func at the top
}

func newComponentReach(pkg *ir.Package) *componentReach {
	r := &componentReach{owned: map[*ir.Var]bool{}, methods: map[*ir.Func]bool{}, memo: map[*ir.Func]bool{}}
	for _, comp := range pkg.Components {
		for _, v := range comp.Vars {
			r.owned[v] = true
		}
		for _, f := range comp.Funcs {
			r.methods[f] = true
		}
	}
	return r
}

func (r *componentReach) reaches(fn *ir.Func) bool {
	if got, ok := r.memo[fn]; ok {
		return got
	}
	got := r.walk(fn, map[*ir.Func]bool{})
	r.memo[fn] = got
	return got
}

// walk is reaches without the memo, seen holding the funcs this question has
// already asked of, so a cycle answers no rather than recursing, and no answer
// found inside one is kept.
func (r *componentReach) walk(fn *ir.Func, seen map[*ir.Func]bool) bool {
	if fn == nil || r.methods[fn] {
		return true
	}
	if seen[fn] {
		return false
	}
	seen[fn] = true
	found := false
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		if found {
			return ir.SkipDir
		}
		switch x := n.(type) {
		case *ir.Call:
			if x.Event != "" || r.walk(x.Func.Raw, seen) {
				found = true
			}
		case *ir.CallStmt:
			if event, _ := ir.Raised(x); event != nil {
				found = true
			}
		}
		return nil
	})
	return found
}

func callPos(x *ir.Call, fallback ast.Pos) ast.Pos {
	if x.AST != nil {
		return x.AST.Pos
	}
	return fallback
}

func narrowStmtPos(s ast.Stmt) ast.Pos {
	if s != nil {
		if p := s.StmtPos(); p != nil {
			return *p
		}
	}
	return ast.Pos{}
}
