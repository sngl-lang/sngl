package bubbletea

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// A bubbles model a loop renders -- a text input per row -- is one model per
// copy. The Model holds them in a map keyed as a cell of the copy is
// (lower.CopyKey) and builds each the first time View renders it; the copy's
// value lives in the per-copy cell its `:value` writes back to, which the copy
// is set from whenever the two differ. Update hands a message to the copy the
// loop slot's cursor names, found by walking the loop as View counts it, and
// runs that copy's write-back and handlers there, the loop's variables bound.
//
// It used to be one model field for every copy: every row showed and edited
// the same text, the write-back wrote whichever var the first handler
// assigned, and a handler reading the loop variable did not compile.

// loopWidget is what a widgetInfo under a loop carries.
type loopWidget struct {
	// loops are the loops around the node, outermost first: the copy key's
	// indices, and the first is the slot the walks run over.
	loops []*ir.For
	// temps are the view's locals the first loop reads (loopTemps), which a
	// walk starting at it makes as View does.
	temps []ir.Stmt
	lf    loopFocus
	// cell reads the copy's current value, off the write-back handler's read
	// or write of its per-copy cell; nil for a widget nothing binds.
	cell ir.Expr
	// bind is the write-back handler, named after the bound prop.
	bind *ir.EventHandler
}

// widgetLoops is the loops around each node of stmts, outermost first.
func widgetLoops(stmts []ir.Stmt) map[*ir.NodeInst][]*ir.For {
	out := map[*ir.NodeInst][]*ir.For{}
	var walk func(stmts []ir.Stmt, loops []*ir.For)
	walk = func(stmts []ir.Stmt, loops []*ir.For) {
		for _, st := range stmts {
			switch n := st.(type) {
			case *ir.NodeInst:
				if len(loops) > 0 {
					out[n] = loops
				}
				for _, s := range ir.SuppliedContent(n) {
					walk(s.Body, loops)
				}
			case *ir.For:
				inner := append(append([]*ir.For{}, loops...), n)
				walk(n.Body, inner)
				walk(n.Else, loops)
			case *ir.If, *ir.Match, *ir.ErrorBoundary:
				for _, b := range ir.TransparentBlocks(n) {
					walk(*b, loops)
				}
			}
		}
	}
	walk(stmts, nil)
	return out
}

// newLoopWidget is what a widget under loops carries, or nil for one a loop
// slot's focus does not reach, which there is no copy under the cursor of.
func newLoopWidget(pkg *ir.Package, n *ir.NodeInst, loops []*ir.For, bindProp string) *loopWidget {
	lf, ok := nodeLoopFocus(pkg, n)
	if !ok {
		return nil
	}
	lw := &loopWidget{loops: loops, lf: lf}
	// The key is fixed before any head is written: CopyKey gives a loop
	// binding only its element an index, and the walks write it as text.
	lower.CopyKey(loops)
	for _, l := range loops {
		l.KeyRead = true
	}
	if h := codegen.NodeHandler(n, bindProp); h != nil && h.Func != nil {
		lw.bind = h
		_ = ir.Walk(h.Func.Block, func(x ir.Node) error {
			switch s := x.(type) {
			case *ir.LocalVar:
				if s.Init != nil {
					lw.cell = s.Init
					return ir.SkipAll
				}
			case *ir.Assign:
				if at, ok := s.Target.(*ir.Index); ok && at.Operand.ExprType().Kind == ir.TypeMap {
					lw.cell = &ir.Call{
						Type: at.Type,
						Func: ir.RefTo(ir.IntrinsicMethod("get", "map.get", at.Operand.ExprType(), at.Type)),
						Args: []ir.CallArg{{Value: at.Operand}, {Value: at.Idx}, {Value: ir.ZeroExpr(at.Type)}},
					}
					return ir.SkipAll
				}
			}
			return nil
		})
		// A write-back that assigns one var every copy shares -- a select
		// whose label is the override's own state, not a cell per copy --
		// sets each copy from that var. Without it the copy was never set,
		// and the Pokédex's moves select drew no choice.
		if lw.cell == nil {
			for _, st := range h.Func.Block {
				if as, ok := st.(*ir.Assign); ok && as.Op == ast.AssignSet {
					if id, ok := as.Target.(*ir.Ident); ok {
						if _, isVar := id.Sym.In(pkg).(*ir.Var); isVar {
							lw.cell = id
							break
						}
					}
				}
			}
		}
	}
	return lw
}

// readOf reads a widget's value out of x, as bindReadBack does out of a field.
func readOf(x, get string) string {
	if strings.HasPrefix(get, "tui.") {
		return get + "(" + x + ")"
	}
	return x + get
}

func loopCopyMethod(w widgetInfo) string  { return w.fieldName + "Copy" }
func loopCountMethod(w widgetInfo) string { return w.fieldName + "Count" }
func loopFocusMethod(w widgetInfo) string { return w.fieldName + "FocusSync" }

// copyTakesValue reports whether w's copy accessor is handed the copy's cell
// to set the copy from: a widget a cell binds whose value the accessor knows
// how to set. A table's `selected` cell is no value a tui.Table is set from,
// and the call handing it anyway did not compile.
func copyTakesValue(w widgetInfo) bool {
	val, _, _ := widgetPayloadEvents(w)
	return w.loop.cell != nil && val.goType != ""
}

// copyCall is the copy of w the loop variables in gc name.
func copyCall(w widgetInfo, gc *golang.GoIRContext) string {
	key := gc.EvalExpr(lower.CopyIdentity(w.loop.loops))
	if !copyTakesValue(w) {
		return fmt.Sprintf("m.%s(%s)", loopCopyMethod(w), key)
	}
	return fmt.Sprintf("m.%s(%s, %s)", loopCopyMethod(w), key, gc.EvalExpr(w.loop.cell))
}

// emitLoopWidgetMethods writes the copy accessor, the copy count, and the
// focus sync of a widget under a loop.
func emitLoopWidgetMethods(pkg *ir.Package, b *strings.Builder, w widgetInfo, gc *golang.GoIRContext) {
	val, _, _ := widgetPayloadEvents(w)
	params := "key string"
	if copyTakesValue(w) {
		params += ", value " + val.goType
	}
	fmt.Fprintf(b, "// %s is the copy of %s the key names, built the first time it renders\n// and set from its cell whenever the two differ.\n", loopCopyMethod(w), w.fieldName)
	fmt.Fprintf(b, "func (m *Model) %s(%s) %s {\n", loopCopyMethod(w), params, w.model.Type)
	fmt.Fprintf(b, "\tw, ok := m.%s[key]\n", w.fieldName)
	b.WriteString("\tif !ok {\n")
	fmt.Fprintf(b, "\t\tw = %s\n", w.model.New)
	if w.placeholder != "" {
		fmt.Fprintf(b, "\t\tw.Placeholder = %q\n", w.placeholder)
	}
	if w.model.Resize != "" {
		fmt.Fprintf(b, "\t\tw%s\n", w.model.Resize)
	}
	b.WriteString("\t}\n")
	if copyTakesValue(w) {
		fmt.Fprintf(b, "\tif %s != value {\n\t\tw%s(value)\n\t}\n", readOf("w", val.get), val.set)
	}
	fmt.Fprintf(b, "\tm.%s[key] = w\n\treturn w\n}\n\n", w.fieldName)

	fmt.Fprintf(b, "// %s is how many copies of %s the loop renders.\n", loopCountMethod(w), w.fieldName)
	fmt.Fprintf(b, "func (m *Model) %s() int {\n\t__n := 0\n", loopCountMethod(w))
	walkCopies(b, w, gc, 1, func(vw *viewWalk, _ *golang.GoIRContext) { vw.line("__n++") })
	b.WriteString("\treturn __n\n}\n\n")

	if modelHasFocusMethods(w.model.Type) {
		fmt.Fprintf(b, "// %s focuses the copy of %s the cursor is on and blurs the rest.\n", loopFocusMethod(w), w.fieldName)
		fmt.Fprintf(b, "func (m *Model) %s() {\n\tfocused := \"\"\n", loopFocusMethod(w))
		fmt.Fprintf(b, "\tif m.__focusID == %d {\n\t\tfunc() {\n", w.loop.lf.slot)
		walkSlot(pkg, b, w, gc, 3, func(vw *viewWalk, gc *golang.GoIRContext) {
			vw.line("if m.%s == %s {", w.loop.lf.cursor, w.loop.lf.pos)
			vw.line("\tfocused = %s", gc.EvalExpr(lower.CopyIdentity(w.loop.loops)))
			vw.line("\treturn")
			vw.line("}")
		})
		b.WriteString("\t\t}()\n\t}\n")
		fmt.Fprintf(b, "\tfor key, w := range m.%s {\n\t\tif key == focused && m.__focusID == %d {\n\t\t\tw.Focus()\n\t\t} else {\n\t\t\tw.Blur()\n\t\t}\n\t\tm.%s[key] = w\n\t}\n}\n\n",
			w.fieldName, w.loop.lf.slot, w.fieldName)
	}
}

// walkSlot writes a walk of w's loop slot as View renders it, counting its
// focusable nodes in lf.pos and calling at on w's node with the loop
// variables bound and lf.pos its ordinal.
func walkSlot(pkg *ir.Package, b *strings.Builder, w widgetInfo, gc *golang.GoIRContext, indent int, at func(vw *viewWalk, gc *golang.GoIRContext)) {
	isLoopFocus := func(n *ir.NodeInst) bool {
		lf, ok := nodeLoopFocus(pkg, n)
		return ok && lf.slot == w.loop.lf.slot
	}
	vw := &viewWalk{b: b, indent: indent, wants: isLoopFocus}
	vw.visit = func(vw *viewWalk, n *ir.NodeInst, gc *golang.GoIRContext) {
		vw.counted(n, gc, func() {
			if n == w.node {
				at(vw, gc)
			}
			vw.line("%s++", w.loop.lf.pos)
		})
	}
	vw.line("%s := 0", w.loop.lf.pos)
	vw.line("_ = %s", w.loop.lf.pos)
	vw.stmts(append(slices.Clip(w.loop.temps), w.loop.loops[0]), gc)
}

// walkCopies writes a walk of w's loop calling at on each copy of w's node,
// in render order, the loop variables bound.
func walkCopies(b *strings.Builder, w widgetInfo, gc *golang.GoIRContext, indent int, at func(vw *viewWalk, gc *golang.GoIRContext)) {
	vw := &viewWalk{b: b, indent: indent, wants: func(n *ir.NodeInst) bool { return n == w.node }}
	vw.visit = func(vw *viewWalk, _ *ir.NodeInst, gc *golang.GoIRContext) { at(vw, gc) }
	vw.stmts(append(slices.Clip(w.loop.temps), w.loop.loops[0]), gc)
}

// emitCopyHandler writes the handler h of a copy, its parameter bound to the
// Go expression value.
func emitCopyHandler(vw *viewWalk, h *ir.EventHandler, value string, info *irAnalysis, gc *golang.GoIRContext) {
	if h == nil || h.Func == nil {
		return
	}
	hgc := gc
	if len(h.Func.Params) > 0 {
		name := h.Func.Params[0].Name
		vw.line("%s := %s", name, value)
		vw.line("_ = %s", name)
		hgc = gc.WithLocal(name)
	}
	for _, l := range handlerLines(hgc, h.Func.Block) {
		vw.line("%s", l)
	}
	var sync strings.Builder
	syncMutatedInputs(&sync, h.Func.Block, info)
	for l := range strings.SplitSeq(strings.TrimRight(sync.String(), "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			vw.line("%s", l)
		}
	}
}

// emitLoopWidgetForward writes Update's forwarding of a message to the copy
// of w the loop slot's cursor names: the write-back of a value the message
// changed, then @input, and @change on Enter -- or, in a select, on the
// cursor moving to another choice.
func emitLoopWidgetForward(pkg *ir.Package, b *strings.Builder, w widgetInfo, info *irAnalysis, gc *golang.GoIRContext, indent string) {
	val, hasInput, hasChange := widgetPayloadEvents(w)
	depth := strings.Count(indent, "\t")
	fmt.Fprintf(b, "%sif m.__focusID == %d {\n%s\tfunc() {\n", indent, w.loop.lf.slot, indent)
	walkSlot(pkg, b, w, gc, depth+2, func(vw *viewWalk, gc *golang.GoIRContext) {
		vw.line("if m.%s == %s {", w.loop.lf.cursor, w.loop.lf.pos)
		vw.indent++
		key := gc.EvalExpr(lower.CopyIdentity(w.loop.loops))
		vw.line("__key := %s", key)
		vw.line("w := %s", copyCall(w, gc))
		if modelHasFocusMethods(w.model.Type) {
			vw.line("w.Focus()")
		}
		if val.get != "" {
			vw.line("__prev := %s", readOf("w", val.get))
		}
		vw.line("w, cmd = w%s", w.model.Update)
		vw.line("cmds = append(cmds, cmd)")
		vw.line("m.%s[__key] = w", w.fieldName)
		if val.get != "" {
			vw.line("if __v := %s; __v != __prev {", readOf("w", val.get))
			vw.indent++
			emitCopyHandler(vw, w.loop.bind, "__v", info, gc)
			if hasInput {
				emitCopyHandler(vw, codegen.NodeHandler(w.node, "input"), "__v", info, gc)
			}
			if marksEdits(w) {
				vw.line("m.%s[__key] = true", editedField(w))
			}
			vw.indent--
			vw.line("}")
			switch {
			case hasChange && choosesOnMove(w):
				vw.line("if __v := %s; __v != __prev {", readOf("w", val.get))
				vw.indent++
				emitCopyHandler(vw, codegen.NodeHandler(w.node, "change"), "__v", info, gc)
				vw.indent--
				vw.line("}")
			case entersToCommit(w):
				vw.line("if __k, ok := msg.(tea.KeyPressMsg); ok && __k.Code == tea.KeyEnter {")
				vw.indent++
				emitCopyEnter(vw, w, info, gc)
				vw.indent--
				vw.line("}")
			case hasChange:
				vw.line("if __k, ok := msg.(tea.KeyPressMsg); ok && __k.Code == tea.KeyEnter {")
				vw.indent++
				if hasChange {
					emitCopyHandler(vw, codegen.NodeHandler(w.node, "change"), readOf("w", val.get), info, gc)
				}
				emitCopyHandler(vw, codegen.NodeHandler(w.node, "submit"), "", info, gc)
				vw.indent--
				vw.line("}")
			}
		}
		vw.line("return")
		vw.indent--
		vw.line("}")
	})
	fmt.Fprintf(b, "%s\t}()\n%s}\n", indent, indent)
}

// emitCopyEnter writes what Enter in a copy of a single-line field runs, the
// copy being w: the commit of an edit, then the @submit.
func emitCopyEnter(vw *viewWalk, w widgetInfo, info *irAnalysis, gc *golang.GoIRContext) {
	val, _, _ := widgetPayloadEvents(w)
	if marksEdits(w) {
		vw.line("if m.%s[__key] {", editedField(w))
		vw.indent++
		vw.line("delete(m.%s, __key)", editedField(w))
		emitCopyHandler(vw, codegen.NodeHandler(w.node, "change"), readOf("w", val.get), info, gc)
		vw.indent--
		vw.line("}")
	}
	if submits(w) {
		emitCopyHandler(vw, codegen.NodeHandler(w.node, "submit"), "", info, gc)
	}
}

// emitLoopWidgetInvokers writes a test's invokers for a widget under a loop
// with an `#id`: each puts a value in a copy and runs its write-back and
// handler, as Update does when the user types. The plain one drives the last
// copy, and the `At` one, for an id a test indexes, the copy with a key.
func emitLoopWidgetInvokers(b *strings.Builder, w widgetInfo, info *irAnalysis, gc *golang.GoIRContext) {
	if w.node.ID == "" || strings.HasPrefix(w.node.ID, "__n") || !info.tests {
		return
	}
	val, _, _ := widgetPayloadEvents(w)
	if val.get == "" {
		return
	}
	copyKey := w.node.Prop(ir.CopyProp)
	for _, ev := range []struct {
		name string
		want bool
	}{{"input", val.goType == "string" && !choosesOnMove(w)}, {"change", commits(w)}, {"submit", submits(w)}} {
		if !ev.want {
			continue
		}
		drive := func(method, lead, pre, match string, counted bool) {
			param := "v " + val.goType
			if ev.name == "submit" {
				param = ""
				lead = strings.TrimSuffix(lead, ", ")
			}
			fmt.Fprintf(b, "func (m *Model) %s(%s%s) {\n%s\tfunc() {\n", method, lead, param, pre)
			walkCopies(b, w, gc, 2, func(vw *viewWalk, gc *golang.GoIRContext) {
				cond := match
				if !counted {
					cond = gc.EvalExpr(copyKey) + " == key"
				}
				vw.line("if %s {", cond)
				vw.indent++
				vw.line("__key := %s", gc.EvalExpr(lower.CopyIdentity(w.loop.loops)))
				vw.line("w := %s", copyCall(w, gc))
				if ev.name == "submit" {
					emitCopyEnter(vw, w, info, gc)
					vw.line("return")
					vw.indent--
					vw.line("}")
					if counted {
						vw.line("__n++")
					}
					return
				}
				vw.line("w%s(v)", val.set)
				vw.line("m.%s[__key] = w", w.fieldName)
				emitCopyHandler(vw, w.loop.bind, "v", info, gc)
				switch {
				case ev.name == "input" && marksEdits(w):
					vw.line("m.%s[__key] = true", editedField(w))
				case ev.name == "change" && marksEdits(w):
					vw.line("delete(m.%s, __key)", editedField(w))
				}
				emitCopyHandler(vw, codegen.NodeHandler(w.node, ev.name), "v", info, gc)
				vw.line("return")
				vw.indent--
				vw.line("}")
				if counted {
					vw.line("__n++")
				}
			})
			b.WriteString("\t}()\n}\n\n")
		}
		name := w.node.ID + golang.ExportName(ev.name)
		fmt.Fprintf(b, "// %s types v into the last copy of #%s and runs its @%s; for tests.\n", name, w.node.ID, ev.name)
		drive(name, "", fmt.Sprintf("\tlast, __n := m.%s()-1, 0\n", loopCountMethod(w)), "__n == last", true)
		if copyKey == nil {
			continue
		}
		at := codegen.InvokerAt(name)
		fmt.Fprintf(b, "// %s types v into the copy of #%s with the key and runs its @%s; for\n// tests.\n", at, w.node.ID, ev.name)
		drive(at, "key string, ", "", "", false)
	}
	if submits(w) {
		emitLoopSubmitInvokers(b, w, info, gc)
	}
}

// emitLoopSubmitInvokers writes a test's Enter in a copy of a looped field:
// its commit, then its submit, in the last copy and, for an id a test
// indexes, the copy with a key.
func emitLoopSubmitInvokers(b *strings.Builder, w widgetInfo, info *irAnalysis, gc *golang.GoIRContext) {
	val, _, hasChange := widgetPayloadEvents(w)
	copyKey := w.node.Prop(ir.CopyProp)
	drive := func(method, params, pre, match string, counted bool) {
		fmt.Fprintf(b, "func (m *Model) %s(%s) {\n%s\tfunc() {\n", method, params, pre)
		walkCopies(b, w, gc, 2, func(vw *viewWalk, gc *golang.GoIRContext) {
			cond := match
			if !counted {
				cond = gc.EvalExpr(copyKey) + " == key"
			}
			vw.line("if %s {", cond)
			vw.indent++
			if hasChange {
				vw.line("w := %s", copyCall(w, gc))
				emitCopyHandler(vw, codegen.NodeHandler(w.node, "change"), readOf("w", val.get), info, gc)
			}
			emitCopyHandler(vw, codegen.NodeHandler(w.node, "submit"), "", info, gc)
			vw.line("return")
			vw.indent--
			vw.line("}")
			if counted {
				vw.line("__n++")
			}
		})
		b.WriteString("\t}()\n}\n\n")
	}
	name := w.node.ID + "Submit"
	fmt.Fprintf(b, "// %s presses Enter in the last copy of #%s; for tests.\n", name, w.node.ID)
	drive(name, "", fmt.Sprintf("\tlast, __n := m.%s()-1, 0\n", loopCountMethod(w)), "__n == last", true)
	if copyKey == nil {
		return
	}
	at := codegen.InvokerAt(name)
	fmt.Fprintf(b, "// %s presses Enter in the copy of #%s with the key; for tests.\n", at, w.node.ID)
	drive(at, "key string", "", "", false)
}
