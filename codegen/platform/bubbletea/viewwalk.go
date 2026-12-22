package bubbletea

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/ir"
)

// viewWalk writes Go that walks a view body the way View renders it, loops'
// variables bound, handing visit each node it wants.
type viewWalk struct {
	b      *strings.Builder
	indent int
	wants  func(*ir.NodeInst) bool
	visit  func(w *viewWalk, n *ir.NodeInst, gc *golang.GoIRContext)
	// declared is the locals the walk has written, so a loop it starts at
	// still declares the counter that sits beside it in the view.
	declared map[string]bool
}

func (w *viewWalk) line(format string, args ...any) {
	fmt.Fprintf(w.b, "%s"+format+"\n", append([]any{strings.Repeat("\t", w.indent)}, args...)...)
}

func (w *viewWalk) holds(stmts []ir.Stmt) bool {
	found := false
	eachRenderedNode(stmts, func(n *ir.NodeInst) {
		if w.wants(n) {
			found = true
		}
	})
	return found
}

// viewTemp is where a walk wrote a statement computing one of its block's
// locals.
type viewTemp struct {
	start, end int
	name       string
}

// dropUnreadTemps takes back the temps nothing written after them names: the
// view read them for what the walk does not write.
func (w *viewWalk) dropUnreadTemps(temps []viewTemp) {
	text := w.b.String()
	kept := text
	for _, t := range slices.Backward(temps) {
		if !namesIdent(kept[t.end:], t.name) {
			kept = kept[:t.start] + kept[t.end:]
		}
	}
	if len(kept) != len(text) {
		w.b.Reset()
		w.b.WriteString(kept)
	}
}

func namesIdent(src, name string) bool {
	inIdent := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for {
		i := strings.Index(src, name)
		if i < 0 {
			return false
		}
		before, _ := utf8.DecodeLastRuneInString(src[:i])
		src = src[i+len(name):]
		after, _ := utf8.DecodeRuneInString(src)
		if !inIdent(before) && !inIdent(after) {
			return true
		}
	}
}

// writtenLocal is the one local a view's temp s writes, or "".
func writtenLocal(s ir.Stmt) string {
	names := map[string]bool{}
	_ = ir.Walk([]ir.Stmt{s}, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			names[x.Name] = true
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok {
				names[id.Name] = true
			} else {
				names[""] = true
			}
		}
		return nil
	})
	if len(names) != 1 {
		return ""
	}
	for name := range names {
		return name
	}
	return ""
}

func (w *viewWalk) stmts(stmts []ir.Stmt, gc *golang.GoIRContext) {
	var temps []viewTemp
	own := map[string]bool{}
	defer func() { w.dropUnreadTemps(temps) }()
	for _, st := range stmts {
		// A view's locals and its writes of them stay -- a ternary's temp a
		// condition reads, the counter passIndexedIter puts beside a loop --
		// each local read once, since what read it may be gone.
		if keepsTemps(st) {
			start := w.b.Len()
			for _, l := range gc.EvalStmt(st) {
				w.line("%s", l)
			}
			if lv, ok := st.(*ir.LocalVar); ok {
				w.declare(lv.Name)
				w.line("_ = %s", lv.Name)
				own[lv.Name] = true
			}
			if name := writtenLocal(st); own[name] {
				temps = append(temps, viewTemp{start: start, end: w.b.Len(), name: name})
			}
			continue
		}
		if !w.holds([]ir.Stmt{st}) {
			continue
		}
		switch n := st.(type) {
		case *ir.NodeInst:
			if w.wants(n) {
				w.visit(w, n, gc)
			}
			for _, s := range ir.SuppliedContent(n) {
				w.stmts(s.Body, gc)
			}
		case *ir.For:
			w.loop(n, gc)
		case *ir.If:
			w.line("%s", gc.IfHead(n, gc.EvalExpr(n.Cond)))
			w.indent++
			w.stmts(n.Body, gc)
			w.indent--
			if w.holds(n.Else) {
				w.line("%s", gc.ElseHead())
				w.indent++
				w.stmts(n.Else, gc)
				w.indent--
			}
			w.line("%s", gc.BlockEnd())
		case *ir.Match:
			w.line("%s", gc.SwitchHead(&n.MatchArms))
			for i, arm := range n.Arms {
				w.line("%s", gc.SwitchCase(&n.MatchArms, i))
				w.indent++
				w.stmts(arm.Body, gc)
				w.indent--
			}
			w.line("%s", gc.BlockEnd())
		case *ir.ErrorBoundary:
			w.stmts(n.Children, gc)
		}
	}
}

func (w *viewWalk) loop(f *ir.For, gc *golang.GoIRContext) {
	if c := loopCounter(gc.Ctx.Pkg, f); c != nil && !w.declared[c.Name] && w.holds(f.Body) {
		for _, l := range gc.EvalStmt(&ir.LocalVar{Name: c.Name, Type: ir.TypInt, Init: &ir.Unary{Op: ast.UnaryNeg, Operand: &ir.Literal{Type: ir.TypInt, Value: "1"}, Type: ir.TypInt}, Sym: c}) {
			w.line("%s", l)
		}
		w.line("_ = %s", c.Name)
		w.declare(c.Name)
	}
	iter := gc.EvalExpr(f.Iter)
	loopGC := gc
	if f.Key != "" && f.Key != "_" {
		loopGC = loopGC.WithLocal(f.Key)
	}
	if f.Value != "" && f.Value != "_" {
		loopGC = loopGC.WithLocal(f.Value)
	}
	if w.holds(f.Body) {
		w.line("%s", loopGC.ForHead(f, iter))
		w.indent++
		kept := golang.WithUnreadVarsDropped(f)
		if kept.Key != "" && kept.Key != "_" {
			w.line("_ = %s", kept.Key)
		}
		if kept.Value != "" && kept.Value != "_" {
			w.line("_ = %s", kept.Value)
		}
		w.stmts(f.Body, loopGC)
		w.indent--
		w.line("}")
	}
	if w.holds(f.Else) {
		w.line("if len(%s) == 0 {", iter)
		w.indent++
		w.stmts(f.Else, gc)
		w.indent--
		w.line("}")
	}
}

// collectLoopOverlays: a loop's Overlay is open when any copy of it is, which
// only a walk can say, since each copy's gate reads that copy's own state.
func collectLoopOverlays(pkg *ir.Package, f *ir.For, gate *ir.If, gc *golang.GoIRContext, out *[]overlayInfo) {
	gates := overlayGates(pkg, []ir.Stmt{f}, nil, map[*ir.NodeInst]*ir.If{})
	eachRenderedNode([]ir.Stmt{f}, func(n *ir.NodeInst) {
		if btIntrinsic(pkg, n) != "Overlay" {
			return
		}
		walk := func(visit func(w *viewWalk, gc *golang.GoIRContext)) string {
			var b strings.Builder
			w := &viewWalk{b: &b, indent: 1, wants: func(x *ir.NodeInst) bool { return x == n }}
			w.visit = func(w *viewWalk, _ *ir.NodeInst, gc *golang.GoIRContext) { visit(w, gc) }
			w.stmts([]ir.Stmt{f}, gc)
			return b.String()
		}
		open := "func() bool {\n" + walk(func(w *viewWalk, _ *golang.GoIRContext) { w.line("return true") }) + "\treturn false\n}()"
		if gate != nil && gate.Cond != nil {
			open = "(" + gc.EvalExpr(gate.Cond) + ") && " + open
		}
		oi := overlayInfo{openExpr: open}
		if clear := overlayClear(pkg, gates[n]); clear != nil {
			oi.closeCode = "func() {\n" + walk(func(w *viewWalk, gc *golang.GoIRContext) {
				for _, l := range gc.EvalStmt(clear) {
					w.line("%s", l)
				}
				w.line("return")
			}) + "}()"
		}
		*out = append(*out, oi)
	})
}

// overlayGates is the `if` each Overlay under stmts is written directly in.
func overlayGates(pkg *ir.Package, stmts []ir.Stmt, gate *ir.If, out map[*ir.NodeInst]*ir.If) map[*ir.NodeInst]*ir.If {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if btIntrinsic(pkg, n) == "Overlay" {
				out[n] = gate
			}
			overlayGates(pkg, n.Children, gate, out)
		case *ir.If:
			overlayGates(pkg, n.Body, n, out)
			overlayGates(pkg, n.Else, gate, out)
		case *ir.Match:
			for i, arm := range n.Arms {
				overlayGates(pkg, arm.Body, armGate(n, i), out)
			}
		case *ir.For:
			overlayGates(pkg, n.Body, gate, out)
			overlayGates(pkg, n.Else, gate, out)
		case *ir.ErrorBoundary:
			overlayGates(pkg, n.Children, gate, out)
		}
	}
	return out
}

// overlayClear is the write that closes an overlay whose gate reads one bool
// -- a var, or a per-copy cell read as `cell.get(key, init)` -- or nil.
func overlayClear(pkg *ir.Package, gate *ir.If) ir.Stmt {
	if gate == nil {
		return nil
	}
	off := &ir.Literal{Type: ir.TypBool, Value: "false"}
	switch c := gate.Cond.(type) {
	case *ir.Ident:
		if _, ok := c.Sym.In(pkg).(*ir.Var); ok {
			return &ir.Assign{Target: c, Op: ast.AssignSet, Value: off}
		}
	case *ir.Call:
		if c.Func.In(pkg) != nil && c.Func.In(pkg).Intrinsic == "map.get" && len(c.Args) == 3 {
			if cell, ok := c.Args[0].Value.(*ir.Ident); ok {
				return &ir.Assign{
					Target: &ir.Index{Type: ir.TypBool, Operand: cell, Idx: c.Args[1].Value},
					Op:     ast.AssignSet,
					Value:  off,
				}
			}
		}
	}
	return nil
}

// armGate is the gate an overlay directly in arm i of m is open under, which
// is the arm being the one taken: an `if` on ir.MatchArms.Taken.
func armGate(m *ir.Match, i int) *ir.If {
	return &ir.If{Cond: m.Taken(i), Body: m.Arms[i].Body}
}

// keepsTemps reports whether s computes a temp the view reads rather than
// rendering anything: a local, a write of one, or a ternary's `if` or a
// match expression's switch.
func keepsTemps(s ir.Stmt) bool {
	switch s.(type) {
	case *ir.LocalVar, *ir.Assign:
		return true
	}
	return ir.ComputesValue(s)
}

// loopTemps is, for each loop of a view, the view's locals and writes before
// it that it reads, and what those read in turn, in the order View makes
// them: a walk that starts at a loop makes them as View does, or reads a name
// it never declared -- a list an `if` extends is one, hoisted.
func loopTemps(stmts []ir.Stmt) map[*ir.For][]ir.Stmt {
	out := map[*ir.For][]ir.Stmt{}
	var walk func(stmts, temps []ir.Stmt)
	walk = func(stmts, temps []ir.Stmt) {
		temps = slices.Clip(temps)
		for _, s := range stmts {
			if keepsTemps(s) {
				temps = append(temps, s)
				continue
			}
			switch n := s.(type) {
			case *ir.NodeInst:
				for _, sc := range ir.SuppliedContent(n) {
					walk(sc.Body, temps)
				}
			case *ir.For:
				out[n] = tempsFor(n, temps)
				walk(n.Body, temps)
				walk(n.Else, temps)
			case *ir.If, *ir.Match, *ir.ErrorBoundary:
				for _, b := range ir.TransparentBlocks(n) {
					walk(*b, temps)
				}
			}
		}
	}
	walk(stmts, nil)
	return out
}

func tempsFor(f *ir.For, temps []ir.Stmt) []ir.Stmt {
	reads := map[string]bool{}
	read := func(root any) {
		ir.WalkExprs(root, func(e ir.Expr) error {
			if id, ok := e.(*ir.Ident); ok {
				reads[id.Name] = true
			}
			return nil
		})
	}
	read(f)
	keep := make([]bool, len(temps))
	for i := len(temps) - 1; i >= 0; i-- {
		for _, name := range tempWrites(temps[i]) {
			if reads[name] {
				keep[i] = true
			}
		}
		if keep[i] {
			read(temps[i])
		}
	}
	var out []ir.Stmt
	for i, t := range temps {
		if keep[i] {
			out = append(out, t)
		}
	}
	return out
}

func tempWrites(s ir.Stmt) []string {
	var out []string
	ir.WalkStmts(s, func(st ir.Stmt) error {
		switch x := st.(type) {
		case *ir.LocalVar:
			out = append(out, x.Name)
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok {
				out = append(out, id.Name)
			}
		}
		return nil
	})
	return out
}

func (w *viewWalk) declare(name string) {
	if w.declared == nil {
		w.declared = map[string]bool{}
	}
	w.declared[name] = true
}

// loopCounter is the counter passIndexedIter gave f, which its body opens by
// stepping, or nil.
func loopCounter(pkg *ir.Package, f *ir.For) *ir.Var {
	if len(f.Body) == 0 {
		return nil
	}
	step, ok := f.Body[0].(*ir.Assign)
	if !ok || step.Op != ast.AssignAdd {
		return nil
	}
	id, ok := step.Target.(*ir.Ident)
	if !ok {
		return nil
	}
	v, ok := id.Sym.In(pkg).(*ir.Var)
	if !ok || v == nil || !v.Synthesized {
		return nil
	}
	return v
}
