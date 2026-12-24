package bubbletea

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/internal/htmlutil"
	"duckfam.us/sngl/ir"
)

// irViewContext tracks state during IR-based View() code generation.
type irViewContext struct {
	gc          *golang.GoIRContext
	ctx         *codegen.CodegenCtx
	widgetCount int
	widgets     []widgetInfo
	// shows is whether the model declares __focusShown: a stop focus is on
	// is drawn focused only while it is shown.
	shows bool
	// unread is each local the view declares that nothing reads.
	unread      map[ir.Symbol]bool
	buf         *strings.Builder
	indent      int
	vertical    bool
	horizontal  bool
	inComponent bool

	// overlays accumulates modal/drawer Overlay primitives encountered while
	// rendering the body. They are NOT joined inline; instead each records the
	// Go variable holding its rendered box plus its placement/dim, and
	// emitIRView composites them over the joined content at the end.
	overlays []pendingOverlay

	focusPos  map[string]bool
	canvasSeq map[string]bool

	// availW and availH are Go ints holding the extent the node rendered next
	// is placed in, "" where nothing knows it; sizeTo is the share of a
	// Layout's free space it grows into.
	availW, availH string
	sizeTo         *growSize

	// scrolls is each scroll the view draws (collectScrolls), and hasFocus
	// whether the model declares focus, which a scroll asks where it is.
	scrolls  map[*ir.NodeInst]*scrollInfo
	hasFocus bool

	// joinGap and joinAt are the Layout being rendered's spacing and where it
	// puts its children across it, as Go: what a loop's copies and a branch's
	// nodes among its children are joined with, being its parts too.
	joinGap, joinAt string
	// cells is whether the Layout being rendered is a grid, whose every node
	// a loop's copy or a branch renders is a cell of its own, as each is a
	// child of the grid in CSS.
	cells bool
	// pictureLook names the look of the box a picture is shown in, whose size
	// the picture is fitted to; "" where it is in no box.
	pictureLook string
}

// pendingOverlay records one Overlay primitive deferred out of the inline join
// for post-content compositing. boxVar is the Go string var holding the
// rendered overlay box (empty when the overlay's `if open` gate is false).
// placementExpr is a Go expression yielding the placement string ("center" for
// modals; the drawer's `side` for drawers).
type pendingOverlay struct {
	boxVar string
	// placementExpr is the Go expression for the placement. placementLit is the
	// statically-known placement string when placement is a literal (modal:
	// "center"), or "" when dynamic (drawer side may be a runtime prop) — the
	// compositing emitter uses it to pick a single branch and avoid a constant
	// `if "center" == "center"` comparison.
	placementExpr string
	placementLit  string
	dim           bool
}

func (vc *irViewContext) line(format string, args ...any) {
	fmt.Fprintf(vc.buf, "%s"+format+"\n", append([]any{strings.Repeat("\t", vc.indent)}, args...)...)
}

// emitIRStmt renders an imperative IR statement (e.g. a NoTernary-hoisted
// `var __ltN` decl or its value-only If) to Go via the shared Go IR context,
// honoring the current indent.
func (vc *irViewContext) emitIRStmt(s ir.Stmt) {
	// A nested ternary's inner temp is declared inside the outer one's
	// branches, and an unbound enum-typed temp is spelled as the member of its
	// own name.
	_ = ir.WalkStmts(s, func(st ir.Stmt) error {
		if lv, ok := st.(*ir.LocalVar); ok {
			vc.gc = vc.gc.WithLocal(lv.Name)
		}
		return nil
	})
	for _, l := range vc.gc.EvalStmt(s) {
		vc.line("%s", l)
	}
	if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil && vc.unread[lv.Sym] {
		vc.line("_ = %s", lv.Name)
	}
}

// unreadLocals is each local declared under stmts that nothing reads: a
// ternary's temp hoisted out of a prop that then folded away -- a Layout's
// `boxed`, computed from a copy of its Style whose other fields it never
// read -- which Go refuses to declare.
func unreadLocals(pkg *ir.Package, stmts []ir.Stmt) map[ir.Symbol]bool {
	declared := map[ir.Symbol]bool{}
	read := map[ir.Symbol]bool{}
	written := map[ir.Expr]bool{}
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				declared[x.Sym] = true
			}
		case *ir.Assign:
			if x.Op == ast.AssignSet {
				written[x.Target] = true
			}
		case *ir.Ident:
			if !written[x] && x.Sym.In(pkg) != nil {
				read[x.Sym.In(pkg)] = true
			}
		}
		return nil
	})
	unread := map[ir.Symbol]bool{}
	for sym := range declared {
		if !read[sym] {
			unread[sym] = true
		}
	}
	return unread
}

// requireImport registers a Go import on the context's gc; nil-safe.
func (vc *irViewContext) requireImport(path string) {
	if vc.gc != nil {
		vc.gc.RequireImport(path)
	}
}

// text is e as a Go string.
func (vc *irViewContext) text(e ir.Expr) string {
	if e == nil {
		return `""`
	}
	out := vc.gc.EvalExpr(e)
	if t := e.ExprType(); t != nil && golang.IRTypeToGo(vc.gc.Ctx.Pkg, t) == "string" {
		return out
	}
	vc.requireImport("fmt")
	return "fmt.Sprint(" + out + ")"
}

func emitIRView(b *strings.Builder, info *irAnalysis, ctx *codegen.CodegenCtx, gc *golang.GoIRContext, cfg Config) {
	b.WriteString("func (m Model) View() tea.View {\n")

	bodyStmts := viewStmts(ctx)
	// No window, which only a package that is not a program has, draws
	// nothing; a harness's isolated component is drawn as the window.
	if len(bodyStmts) == 0 || info.screen == nil && ctx.Harness() == nil {
		b.WriteString("\treturn tea.NewView(\"\")\n")
		b.WriteString("}\n\n")
		return
	}

	vc := &irViewContext{
		gc:       gc,
		ctx:      ctx,
		shows:    info.shows,
		unread:   unreadLocals(ctx.Pkg, bodyStmts),
		widgets:  info.widgets,
		availW:   "tui.Avail(m.width)",
		availH:   "m.height",
		buf:      &strings.Builder{},
		indent:   1,
		scrolls:  info.scrolls,
		hasFocus: info.hasFocus,
	}

	if info.hasFocus {
		vc.line("m.%s.Reset()", clicksField)
	}
	if info.sleepers > 0 {
		vc.line("m.%s = [%d]bool{}", drawnField, info.sleepers)
	}
	emitScrollViewStart(vc, info)
	vc.renderBody(bodyStmts, "content")

	// Overlay (modal/drawer) box vars are assigned inside their `if open { ... }`
	// gate during the body render, but composited after content — so declare
	// them at view scope BEFORE the body so they're in scope and default "".
	for _, ov := range vc.overlays {
		fmt.Fprintf(b, "\tvar %s string\n", ov.boxVar)
	}
	b.WriteString(vc.buf.String())

	// Toast overlay
	if info.NeedsToast {
		b.WriteString("\tif len(m.toasts) > 0 {\n")
		b.WriteString("\t\tt := m.toasts[0]\n")
		b.WriteString("\t\tvar bg string\n")
		b.WriteString("\t\tswitch t.variant {\n")
		b.WriteString("\t\tcase \"success\": bg = \"#2e7d32\"\n")
		b.WriteString("\t\tcase \"error\": bg = \"#c62828\"\n")
		b.WriteString("\t\tcase \"warn\", \"warning\": bg = \"#f57f17\"\n")
		b.WriteString("\t\tdefault: bg = \"#1565c0\"\n")
		b.WriteString("\t\t}\n")
		b.WriteString("\t\ttoastStyle := lipgloss.NewStyle().Padding(0, 1).Background(lipgloss.Color(bg)).Foreground(lipgloss.Color(\"#ffffff\"))\n")
		b.WriteString("\t\tcontent = lipgloss.JoinVertical(lipgloss.Left, content, toastStyle.Render(t.message))\n")
		b.WriteString("\t}\n")
	}

	// Overlay compositing. Each modal/drawer box is composited over the joined
	// content here, AFTER the body and toast, so it overlays the whole display
	// rather than joining inline. A "center" placement centers (modal, dimming
	// the background); any other placement names a drawer side. The tui helpers
	// no-op when the box var is "" (overlay closed), so this stays correct
	// without threading the `open` expr — the `if open` gate leaves boxVar "".
	emitClickScan(b, vc.overlays, info)
	for _, ov := range vc.overlays {
		gc.RequireImport(tuiImportPath)
		dim := "false"
		if ov.dim {
			dim = "true"
		}
		switch ov.placementLit {
		case "center":
			fmt.Fprintf(b, "\tcontent = tui.OverlayCenter(content, %s, m.width, m.height, %s)\n", ov.boxVar, dim)
		case "":
			// Dynamic placement (drawer side may be a runtime value): branch at
			// runtime between center and side.
			fmt.Fprintf(b, "\tif %s == \"center\" {\n", ov.placementExpr)
			fmt.Fprintf(b, "\t\tcontent = tui.OverlayCenter(content, %s, m.width, m.height, %s)\n", ov.boxVar, dim)
			b.WriteString("\t} else {\n")
			fmt.Fprintf(b, "\t\tcontent = tui.OverlaySide(content, %s, %s, m.width, m.height)\n", ov.boxVar, ov.placementExpr)
			b.WriteString("\t}\n")
		default:
			// Known side literal (drawer left/right/top/bottom).
			fmt.Fprintf(b, "\tcontent = tui.OverlaySide(content, %s, %s, m.width, m.height)\n", ov.boxVar, ov.placementExpr)
		}
	}

	emitFloatsDraw(b, info)
	emitScrollViewEnd(b, info)
	if ctx.Pkg.UsesConfirm {
		fmt.Fprintf(b, "\tcontent = %s.Draw(content, m.width, m.height)\n", questionsVar)
	}
	b.WriteString("\tv := tea.NewView(content)\n")
	b.WriteString("\tv.AltScreen = true\n")
	if info.hasFocus {
		b.WriteString("\tv.MouseMode = tea.MouseModeCellMotion\n")
	}
	b.WriteString("\treturn v\n")
	b.WriteString("}\n\n")
}

// shows is whether the model declares __focusShown (irViewContext.shows).
func emitIRComponentMethod(b *strings.Builder, cc *codegen.ComponentCtx, ctx *codegen.CodegenCtx, gc *golang.GoIRContext, cfg Config, shows bool, info *irAnalysis) {
	methodName := golang.ComponentRenderMethod(cc.Component.Name)

	var params []string
	for _, p := range cc.Props {
		goType := golang.IRTypeToGo(ctx.Pkg, p.Type)
		params = append(params, bindName(p.Name)+" "+goType)
	}
	params = append(params, slotParams(ctx.Pkg, cc.Component)...)
	availW := ""
	if componentGrows(ctx.Pkg, cc.Component, nil) {
		availW = availParam
		params = append(params, availParam+" int")
	}

	fmt.Fprintf(b, "func (m Model) %s(%s) string {\n", methodName, strings.Join(params, ", "))

	compGC := gc.ForComponent(cc.Component)
	for _, p := range cc.Props {
		compGC = withBinding(compGC, p.Name)
	}

	vc := &irViewContext{
		gc:          compGC,
		ctx:         ctx,
		buf:         &strings.Builder{},
		indent:      1,
		inComponent: true,
		availW:      availW,
		shows:       shows,
		unread:      unreadLocals(ctx.Pkg, cc.Body),
		scrolls:     info.scrolls,
		hasFocus:    info.hasFocus,
	}

	vc.renderBody(cc.Body, "result")
	b.WriteString(vc.buf.String())
	b.WriteString("\treturn result\n")

	b.WriteString("}\n\n")
}

// --- IR view rendering ---

// renderChild renders one child of a joining container into its own part var,
// or emits it where it stands when it renders nothing to join.
func (vc *irViewContext) renderChild(child ir.Stmt, childVar, childrenVar string) {
	if !rendersPart(vc.gc.Ctx.Pkg, child) {
		vc.renderStmt(child, "")
		return
	}
	vc.line("var %s string", childVar)
	vc.stretchAcross(child)
	vc.renderStmt(child, childVar)
	vc.sizeTo = nil
	vc.appendPart(child, childVar, childrenVar)
}

// appendPart appends part, which child rendered, to list, leaving it out where
// it is empty and child may draw nothing: joining an empty string puts a blank
// line in the box.
func (vc *irViewContext) appendPart(child ir.Stmt, part, list string) {
	if vc.mayDrawNothing(child) {
		vc.line("if %s != \"\" {", part)
		vc.line("\t%s = append(%s, %s)", list, list, part)
		vc.line("}")
		return
	}
	vc.line("%s = append(%s, %s)", list, list, part)
}

// mayDrawNothing reports whether child may render an empty string: a branch
// not taken, a loop over nothing, a node its Style may display none, or a
// component rendered by a method of its own, whose root may be any of those.
// A body rendering no part at all, nil here, draws nothing.
func (vc *irViewContext) mayDrawNothing(child ir.Stmt) bool {
	switch n := child.(type) {
	case nil, *ir.If, *ir.Match, *ir.For:
		return true
	case *ir.NodeInst:
		return hides(vc.gc.Ctx.Pkg, n) || n.Component.In(vc.gc.Ctx.Pkg) != nil && vc.isUserComponent(n.Component.In(vc.gc.Ctx.Pkg))
	}
	return false
}

// hides reports whether n's fit may hide it: a literal setting `hidden`, or
// one the build cannot read.
func hides(pkg *ir.Package, n *ir.NodeInst) bool {
	f := codegen.NodeProp(pkg, n, "fit")
	lit, ok := f.(*ir.StructLit)
	if !ok {
		return f != nil
	}
	for _, fi := range lit.Fields {
		if zero, known := ir.ZeroKnown(fi.Value); fi.Spread || fi.Name == "hidden" && (!zero || !known) {
			return true
		}
	}
	return false
}

// renderBody emits a body as one value in `single`, or as a list of parts
// joined into it.
//
// The schedules are dropped first. A timer primitive stands in the tree where
// it was written -- which is what answers the branch and the component
// boundary around it, and what AnalyzeCommon reads to arm it from Init() --
// but it draws nothing, so a body is one widget or several by what it renders
// and not by how many schedules it also placed.
func (vc *irViewContext) renderBody(stmts []ir.Stmt, single string) {
	stmts = codegen.WithoutSchedules(vc.gc.Ctx.Pkg, stmts)
	if len(stmts) == 1 {
		vc.line("var %s string", single)
		vc.renderStmt(stmts[0], single)
		return
	}
	vc.line("var parts []string")
	for i, child := range stmts {
		vc.renderChild(child, fmt.Sprintf("part%d", i), "parts")
	}
	vc.line(`%s := lipgloss.JoinVertical(lipgloss.Left, parts...)`, single)
}

// rendersPart reports whether a view statement produces a string for its
// parent to join. The rest are emitted as imperative Go where they stand — a
// hoisted `var __ltN` and its value-only If, a synthesized counter — and
// joining an empty part for one puts a blank line in the rendered box.
func rendersPart(pkg *ir.Package, s ir.Stmt) bool {
	switch n := s.(type) {
	case *ir.NodeInst:
		// A schedule is not a widget. The timer primitive stays where it was
		// written so that the branch and the component boundary around it are
		// answered by the tree; what reads it is AnalyzeCommon, and Init()
		// arms what it found. Nothing is drawn for it here, and a part joined
		// for one is a blank line in the box.
		return !ir.IsTimerPrimitive(n.Component.In(pkg)) && btIntrinsic(pkg, n) != searchLineTag
	case *ir.LocalVar:
		return false
	case *ir.If, *ir.Match:
		return !ir.ComputesValue(n)
	case *ir.For:
		return !computesOnly(pkg, n)
	case *ir.Assign, *ir.CallStmt, *ir.Return, *ir.Toggle, *ir.CanvasRedrawStmt,
		*ir.Break, *ir.Continue:
		return false
	}
	return true
}

// computesOnly reports whether a view-body loop draws nothing -- the
// accumulator NoListLambdas hoists ahead of the widget reading `xs.map(f)`,
// which runs as statements rather than rendering.
func computesOnly(pkg *ir.Package, f *ir.For) bool {
	drawing := func(s ir.Stmt) bool { return draws(pkg, s) }
	return len(f.Body) > 0 && !slices.ContainsFunc(f.Body, drawing) && !slices.ContainsFunc(f.Else, drawing)
}

func draws(pkg *ir.Package, s ir.Stmt) bool {
	switch n := s.(type) {
	case *ir.If, *ir.Match:
		return !ir.ComputesValue(n) && slices.ContainsFunc(ir.TransparentBlocks(n), func(b *[]ir.Stmt) bool {
			return slices.ContainsFunc(*b, func(s ir.Stmt) bool { return draws(pkg, s) })
		})
	case *ir.For:
		return !computesOnly(pkg, n)
	case *ir.NodeInst:
		// A timer draws nothing either, but as a statement a loop of them is a
		// loop over nothing whose variable Go refuses as unused.
		return true
	}
	return rendersPart(pkg, s)
}

// renderScreen draws a window's content, under its title line where it was
// given a way back (screenGoesBack): the title in bold, `‹` before it while
// the window can go back.
//
// A searchable window's open search line is drawn over all of it.
func (vc *irViewContext) renderScreen(s *ir.NodeInst, resultVar string) {
	vc.renderScreenBody(s, resultVar)
	sl := searchLineIn(vc.gc.Ctx.Pkg, s.Children)
	if sl == nil {
		return
	}
	searching := "false"
	if e := codegen.NodeProp(vc.gc.Ctx.Pkg, sl, "searching"); e != nil {
		searching = vc.gc.EvalExpr(e)
	}
	vc.line("if %s {", searching)
	vc.line("	%s = lipgloss.JoinVertical(lipgloss.Left, m.%s.View(), %s)", resultVar, searchField, resultVar)
	vc.line("}")
}

// renderScreenBody is a window's content under its title line.
func (vc *irViewContext) renderScreenBody(s *ir.NodeInst, resultVar string) {
	can := screenGoesBack(vc.gc.Ctx.Pkg, s)
	if can == nil {
		vc.renderBranch(s.Children, resultVar)
		return
	}
	content := resultVar + "Content"
	vc.line("var %s string", content)
	vc.renderBranch(s.Children, content)
	title := `""`
	if t := codegen.NodeProp(vc.gc.Ctx.Pkg, s, "title"); t != nil {
		title = vc.gc.EvalExpr(t)
	}
	vc.line(`%sBack := "  "`, resultVar)
	vc.line("if %s {", vc.gc.EvalExpr(can))
	vc.line(`	%sBack = "‹ "`, resultVar)
	vc.line("}")
	vc.line(`%s = lipgloss.JoinVertical(lipgloss.Left, lipgloss.NewStyle().Bold(true).Render(%sBack+%s), %s)`, resultVar, resultVar, title, content)
}

// screenGoesBack is a Screen's `canGoBack`, or nil for one that never goes
// back: given none, or the literal `false`, so a window that says nothing of
// going back draws as it did.
func screenGoesBack(pkg *ir.Package, s *ir.NodeInst) ir.Expr {
	can := codegen.NodeProp(pkg, s, "canGoBack")
	if lit, ok := can.(*ir.Literal); can == nil || ok && lit.Value == "false" {
		return nil
	}
	return can
}

func (vc *irViewContext) renderStmt(stmt ir.Stmt, resultVar string) {
	switch s := stmt.(type) {
	case *ir.NodeInst:
		if ir.IsTimerPrimitive(s.Component.In(vc.gc.Ctx.Pkg)) || btIntrinsic(vc.gc.Ctx.Pkg, s) == searchLineTag {
			return // see rendersPart
		}
		if btIntrinsic(vc.gc.Ctx.Pkg, s) == "Screen" {
			// The window draws its content as the view, and no box of its own,
			// while it is visible; what it holds lives on while it is not.
			if v := codegen.NodeProp(vc.gc.Ctx.Pkg, s, "visible"); v != nil {
				vc.line("if %s {", vc.gc.EvalExpr(v))
				vc.indent++
				vc.renderScreen(s, resultVar)
				vc.indent--
				vc.line("}")
				return
			}
			vc.renderScreen(s, resultVar)
			return
		}
		vc.renderNode(s, resultVar)
		vc.countFocusPos(s)
	case *ir.If, *ir.Match:
		if ir.ComputesValue(s) {
			// NoTernary hoists `var __ltN` + this value-only If or Match
			// (Assign bodies, no NodeInst children) before the widget whose
			// prop reads __ltN. Emit it as imperative Go so the temp is
			// assigned in scope; the structural path would drop the Assign
			// bodies.
			vc.emitIRStmt(s)
			return
		}
		if m, ok := s.(*ir.Match); ok {
			vc.renderMatch(m, resultVar)
			return
		}
		vc.renderIf(s.(*ir.If), resultVar)
	case *ir.For:
		if computesOnly(vc.gc.Ctx.Pkg, s) {
			vc.emitIRStmt(s)
			return
		}
		vc.renderFor(s, resultVar)
	case *ir.SlotInst:
		vc.renderSlotInst(s, resultVar)
	case *ir.ErrorBoundary:
		vc.renderBranch(s.Children, resultVar)
	case *ir.LocalVar:
		// A LocalVar in the view body is the `var __ltN` decl NoTernary hoists
		// before the widget consuming it (its FromTernary If assigns it). Emit
		// so the temp is declared in the view scope.
		vc.emitIRStmt(s)
	case *ir.Assign:
		// A write of a local the lowering synthesized -- a step of the counter
		// passIndexedIter puts beside a loop -- which the view reads; any other
		// write has no visual rendering.
		if id, ok := s.Target.(*ir.Ident); ok {
			if v, ok := id.Sym.In(vc.gc.Ctx.Pkg).(*ir.Var); ok && v.Synthesized {
				vc.emitIRStmt(s)
			}
		}
	case *ir.CallStmt, *ir.Return, *ir.Toggle, *ir.CanvasRedrawStmt,
		*ir.Break, *ir.Continue:
		// Imperative stmts have no visual rendering — skipped.
	default:
		panic(fmt.Sprintf("bubbletea.renderStmt: unhandled ir.Stmt %T", s))
	}
}

func (vc *irViewContext) renderIf(s *ir.If, resultVar string) {
	// Defer the conditional syntax to the Go language driver.
	vc.line("%s", vc.gc.IfHead(s, vc.gc.EvalExpr(s.Cond)))
	vc.indent++
	vc.renderBranch(s.Body, resultVar)
	vc.indent--
	if len(s.Else) > 0 {
		vc.line("%s", vc.gc.ElseHead())
		vc.indent++
		vc.renderBranch(s.Else, resultVar)
		vc.indent--
	}
	vc.line("%s", vc.gc.BlockEnd())
}

// renderMatch is a switch in the view, each arm rendering what it holds, as
// renderIf is an if.
func (vc *irViewContext) renderMatch(s *ir.Match, resultVar string) {
	vc.line("%s", vc.gc.SwitchHead(&s.MatchArms))
	for i, arm := range s.Arms {
		vc.line("%s", vc.gc.SwitchCase(&s.MatchArms, i))
		vc.indent++
		vc.renderBranch(arm.Body, resultVar)
		vc.indent--
	}
	vc.line("%s", vc.gc.BlockEnd())
}

func (vc *irViewContext) renderBranch(stmts []ir.Stmt, resultVar string) {
	if countParts(vc.gc.Ctx.Pkg, stmts) <= 1 {
		for _, child := range stmts {
			vc.renderStmt(child, resultVar)
		}
		return
	}
	list := resultVar + "Parts"
	vc.line("var %s []string", list)
	vc.renderSiblings(stmts, resultVar+"Part", list)
	vc.join(resultVar, list)
}

// join writes the parts in list into resultVar as the Layout they are in
// joins its own: along its axis, its spacing apart, where it puts them
// across it, leaving out a part that draws nothing.
func (vc *irViewContext) join(resultVar, list string) {
	vc.requireImport(tuiImportPath)
	gap, at := vc.joinGap, vc.joinAt
	if gap == "" {
		gap = "0"
	}
	if at == "" {
		at = "lipgloss.Left"
		if vc.horizontal {
			at = "lipgloss.Top"
		}
	}
	vc.line(`%s = tui.Spaced(%t, %s, %s, %s...)`, resultVar, vc.horizontal, at, gap, list)
}

func (vc *irViewContext) renderFor(s *ir.For, resultVar string) {
	vc.declareLoopCounters(s)
	iterExpr := vc.gc.EvalExpr(s.Iter)

	// Defer the loop header to the Go language driver so loop semantics
	// (single/two-var ordering, &-bound element index loops) live in one place
	// rather than being re-implemented per platform.
	loopGC := vc.gc
	if s.Key != "" && s.Key != "_" {
		loopGC = loopGC.WithLocal(s.Key)
	}
	if s.Value != "" && s.Value != "_" {
		loopGC = loopGC.WithLocal(s.Value)
	}
	savedGC := vc.gc
	vc.gc = loopGC

	loopVar := resultVar + "Items"
	vc.line("var %s []string", loopVar)
	vc.line("%s", vc.gc.ForHead(s, iterExpr))
	vc.indent++
	// The view body may not reference the loop vars; suppress unused errors
	// for the ones the head declared.
	kept := golang.WithUnreadVarsDropped(s)
	if kept.Key != "" && kept.Key != "_" {
		vc.line("_ = %s", kept.Key)
	}
	if kept.Value != "" && kept.Value != "_" {
		vc.line("_ = %s", kept.Value)
	}

	innerVar := resultVar + "Item"
	vc.renderSiblings(s.Body, innerVar, loopVar)

	vc.indent--
	vc.line("}")
	vc.join(resultVar, loopVar)

	if len(s.Else) > 0 {
		vc.line("if len(%s) == 0 {", iterExpr)
		vc.indent++
		if countParts(loopGC.Ctx.Pkg, s.Else) > 1 {
			elseVar := resultVar + "Else"
			vc.line("var %s []string", elseVar)
			vc.renderSiblings(s.Else, resultVar+"Empty", elseVar)
			vc.join(resultVar, elseVar)
		} else {
			for _, child := range s.Else {
				vc.renderStmt(child, resultVar)
			}
		}
		vc.indent--
		vc.line("}")
	}

	vc.gc = savedGC
}

func countParts(pkg *ir.Package, stmts []ir.Stmt) int {
	n := 0
	for _, s := range codegen.WithoutSchedules(pkg, stmts) {
		if rendersPart(pkg, s) {
			n++
		}
	}
	return n
}

// renderSiblings appends what stmts render to list, each part its own entry,
// so a loop body of several nodes gives the container each of them to join.
func (vc *irViewContext) renderSiblings(stmts []ir.Stmt, partVar, list string) {
	if countParts(vc.gc.Ctx.Pkg, stmts) <= 1 {
		vc.line("var %s string", partVar)
		var drawn ir.Stmt
		for _, child := range stmts {
			vc.renderStmt(child, partVar)
			if rendersPart(vc.gc.Ctx.Pkg, child) {
				drawn = child
			}
		}
		vc.appendPart(drawn, partVar, list)
		return
	}
	for i, child := range codegen.WithoutSchedules(vc.gc.Ctx.Pkg, stmts) {
		vc.renderChild(child, fmt.Sprintf("%s_%d", partVar, i), list)
	}
}

func (vc *irViewContext) renderNode(n *ir.NodeInst, resultVar string) {
	// Canvas2D node — rasterize inline each frame into a terminal string.
	if c := vc.ctx.Canvases.ForNode(n); c != nil {
		vc.renderCanvas(n, c, resultVar)
		return
	}

	// User component — call render method
	if n.Component.In(vc.gc.Ctx.Pkg) != nil && vc.isUserComponent(n.Component.In(vc.gc.Ctx.Pkg)) {
		vc.renderUserComponent(n, resultVar)
		return
	}

	if btIntrinsic(vc.gc.Ctx.Pkg, n) == pictureIntrinsic {
		vc.renderPicture(n, resultVar)
		return
	}

	// Inlined blueprint primitive — render off its blueprint record. Every
	// stdlib wrapper inlines to one of these at lower time, and the #[intrinsic]
	// id on the declaration is what identifies one; see bubbletea.sngl +
	// blueprint.go.
	if btIntrinsic(vc.gc.Ctx.Pkg, n) != "" {
		vc.renderBlueprint(n, resultVar)
		return
	}

	if codegen.DeclinesNode(n.Component.In(vc.gc.Ctx.Pkg)) {
		vc.ctx.Fail(codegen.UnimplementedNode(n.Component.In(vc.gc.Ctx.Pkg), n.AST, n.Name, "bubbletea"))
		return
	}
	// A user component pruned from Pkg.Components for an empty body.
	vc.renderRawTerminal(n, resultVar)
}

func (vc *irViewContext) isUserComponent(comp *ir.Component) bool {
	return slices.Contains(vc.ctx.Pkg.Components, comp)
}

// tooltipFocusExpr finds the first focusable descendant within a tooltip's
// children and returns a Go boolean expression that is true when that node is
// focused (read off the __focused prop passFocusOrder injected). It returns ""
// when there is no focusable descendant, or when the descendant's focus
// expression is not statically available (a loop-body trigger), so the caller
// can skip emitting a tooltip reveal rather than produce invalid Go.
func tooltipFocusExpr(stmts []ir.Stmt, gc *golang.GoIRContext) string {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if codegen.NodeProp(gc.Ctx.Pkg, n, "__focused") != nil {
				if expr := nodeStaticFocusExpr(n, gc); expr != "" {
					return expr
				}
			}
			if expr := tooltipFocusExpr(n.Children, gc); expr != "" {
				return expr
			}
		case *ir.SlotInst:
			if expr := tooltipFocusExpr(n.Children, gc); expr != "" {
				return expr
			}
		case *ir.If, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				if expr := tooltipFocusExpr(*b, gc); expr != "" {
					return expr
				}
			}
		}
	}
	return ""
}

// renderBlueprint renders one inlined blueprint primitive (Layout, Styled, or
// Widget) off the blueprint record extracted from its props, rather than keying
// on a stdlib component name. The primitives are produced when a stdlib
// component's bubbletea override body is inlined (see bubbletea.sngl).
func (vc *irViewContext) renderBlueprint(n *ir.NodeInst, resultVar string) {
	bp := extractBlueprint(vc.gc.Ctx.Pkg, n)
	if g := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "grow"); g != nil && vc.sizeTo == nil {
		// Not a direct child of a Layout sharing its space, so the share is unread.
		vc.discard(g)
	}
	style := vc.look(n)

	switch bp.Kind {
	case bpFlow:
		vc.renderFlow(n, resultVar, style)

	case bpSpan:
		// A Span outside a Flow: the family's own membership rule makes that
		// impossible from source, so reaching here means one was rendered
		// without its flow. Render it as its own flow rather than dropping it.
		vc.line(`%s = ""`, resultVar)
		vc.renderSpan(n, resultVar, spanCascade{})

	case bpOverlay:
		// An Overlay (modal/drawer body) must NOT join inline into resultVar.
		// Render its children (joined vertically, then styled) into a private
		// box var and record a pending overlay; emitIRView composites it over
		// the whole content after the body is built. resultVar is left as the
		// caller initialized it ("") so the overlay contributes nothing inline.
		//
		// Because the Overlay sits under `if open { ... }`, this block only runs
		// when open — so boxVar stays "" when closed and the tui overlay helper
		// no-ops on an empty box. We declare boxVar at view scope (hoisted by
		// emitIRView) and assign it here.
		boxVar := fmt.Sprintf("overlay%d", len(vc.overlays))
		childrenVar := boxVar + "Children"
		vc.line("var %s []string", childrenVar)
		prevVertical, prevHorizontal := vc.vertical, vc.horizontal
		prevGap, prevAt := vc.joinGap, vc.joinAt
		vc.vertical, vc.horizontal = true, false
		vc.joinGap, vc.joinAt = "", ""
		savedW, savedH := vc.availW, vc.availH
		vc.availW, vc.availH = "", ""
		for i, child := range n.Children {
			vc.renderChild(child, fmt.Sprintf("%s_%d", boxVar, i), childrenVar)
		}
		vc.availW, vc.availH = savedW, savedH
		vc.vertical, vc.horizontal = prevVertical, prevHorizontal
		vc.joinGap, vc.joinAt = prevGap, prevAt
		vc.line(`%s = lipgloss.JoinVertical(lipgloss.Left, %s...)`, boxVar, childrenVar)
		if style != plainLook {
			vc.line(`%s = %s.Render(%s)`, boxVar, style, boxVar)
		}
		placementExpr := `"center"`
		placementLit := "center"
		if bp.Placement != nil {
			placementExpr = vc.gc.EvalExpr(bp.Placement)
			if lit, ok := codegen.IRLiteralString(bp.Placement); ok {
				placementLit = lit
			} else {
				placementLit = ""
			}
		}
		vc.overlays = append(vc.overlays, pendingOverlay{
			boxVar:        boxVar,
			placementExpr: placementExpr,
			placementLit:  placementLit,
			dim:           bp.Dim,
		})

	case bpLayout:
		vc.renderLayout(n, bp, resultVar, style)

	case bpStyled:
		// Render the content expression through lipgloss. A present `__focused`
		// prop (injected by passFocusOrder for focusable primitives) adds the
		// cursor prefix.
		text := vc.text(bp.Content)
		fp := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "__focused")
		if fp != nil {
			vc.line(`%sFocused := %s`, resultVar, vc.focusedExpr(fp))
			vc.line(`%sPrefix := " "`, resultVar)
			vc.line(`if %sFocused { %sPrefix = ">" }`, resultVar, resultVar)
			text = resultVar + `Prefix + " " + ` + text
			// The stop focus is on is drawn bold as well as marked.
			vc.requireImport(tuiImportPath)
			style = fmt.Sprintf("tui.Focused(%s, %sFocused)", style, resultVar)
		}
		// Text breaks its lines at the width of the box it is in.
		if vc.availW != "" {
			vc.requireImport(tuiImportPath)
			vc.line(`%sText := %s`, resultVar, text)
			text = resultVar + "Text"
			style = fmt.Sprintf("tui.Within(%s, %s, %s)", style, vc.availW, text)
		}
		vc.line(`%s = %s`, resultVar, vc.render(n, style, text))
		if fp != nil {
			vc.markStop(n, resultVar)
		}

	case bpWidget:
		// Render the bubbles model's view. The widget's field name + view method
		// come from the widgetInfo collected during analyzeIR; the view walk and
		// the analyze walk traverse the window body in the same order, so the
		// per-Widget counter stays in lockstep with the allocated field names.
		idx := vc.widgetCount
		vc.widgetCount++
		if idx >= len(vc.widgets) {
			// The analyze walk and this view walk traverse the window body in the
			// same order, so the per-Widget counter must stay in lockstep with the
			// allocated field names. Running past the end means the two walks
			// desynced — a codegen bug, not a recoverable state.
			panic(fmt.Sprintf("bubbletea: widget index %d out of range (%d widgets analyzed); view/analyze walk desync", idx, len(vc.widgets)))
		}
		w := vc.widgets[idx]
		if w.sleeper >= 0 {
			vc.line("m.%s()", drawnMethod(w))
		}
		view := "m." + w.fieldName + w.model.View
		if w.loop != nil {
			view = copyCall(w, vc.gc) + w.model.View
		}
		if style != plainLook || vc.fits(n) {
			view = vc.render(n, style, view)
		}
		vc.line(`%s = %s`, resultVar, view)
		if codegen.NodeProp(vc.gc.Ctx.Pkg, n, "__focused") != nil {
			vc.markStop(n, resultVar)
		}
	}
}

// plainLook is the look of a primitive whose override handed it none.
const plainLook = "lipgloss.NewStyle()"

// fits reports whether n's override handed it a tui.Fit that may say anything:
// one the build cannot read, or a literal setting a field. tui.Fit is the
// host's struct, which ir.ZeroKnown does not answer for, but its literal's
// fields left out are Go's zero.
func (vc *irViewContext) fits(n *ir.NodeInst) bool {
	lit, ok := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "fit").(*ir.StructLit)
	if !ok {
		return codegen.NodeProp(vc.gc.Ctx.Pkg, n, "fit") != nil
	}
	for _, f := range lit.Fields {
		if zero, known := ir.ZeroKnown(f.Value); f.Spread || !zero || !known {
			return true
		}
	}
	return false
}

// render is the Go rendering text, a Go string, in look as n's fit says:
// look's own Render where the fit says nothing.
func (vc *irViewContext) render(n *ir.NodeInst, look, text string) string {
	if !vc.fits(n) {
		if f := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "fit"); f != nil {
			vc.discard(f)
		}
		return look + ".Render(" + text + ")"
	}
	vc.requireImport(tuiImportPath)
	return fmt.Sprintf("tui.Render(%s, %s, %s)", look, vc.gc.EvalExpr(codegen.NodeProp(vc.gc.Ctx.Pkg, n, "fit")), text)
}

// paint is render for a box holding blocks styled already: its background
// goes on under each of them (tui.Paint).
func (vc *irViewContext) paint(n *ir.NodeInst, look, text string) string {
	if !vc.fits(n) {
		if f := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "fit"); f != nil {
			vc.discard(f)
		}
		vc.requireImport(tuiImportPath)
		return fmt.Sprintf("tui.Paint(%s, %s)", look, text)
	}
	return vc.render(n, look, text)
}

// look is the lipgloss style a primitive renders with: what its override built
// from the node's Style, sized to the share of its parent it grows into.
func (vc *irViewContext) look(n *ir.NodeInst) string {
	look := plainLook
	if v := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "look"); v != nil {
		look = vc.gc.EvalExpr(v)
		// A Layout whose look the build reads as drawing nothing renders the
		// block it joined as it stands.
		if b := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "boxed"); b != nil {
			if on, ok := codegen.IRLiteralBool(b); ok && !on {
				vc.discard(v)
				look = plainLook
			}
		}
	}
	if s := vc.sizeTo; s != nil {
		vc.sizeTo = nil
		if s.stretch {
			if look == plainLook {
				return look
			}
			return fmt.Sprintf("tui.Stretch(%s, %s)", look, s.cells)
		}
		look = fmt.Sprintf("tui.Sized(%s, %t, %s)", look, s.horizontal, s.cells)
		if s.across != "" {
			look = fmt.Sprintf("tui.Stretch(%s, %s)", look, s.across)
		}
	}
	return look
}

// growSize is the share of a Layout's free space the primitive rendered next
// grows into: the Go int holding it, and the axis it is along. One that
// stretches is a box across a column, which keeps a width of its own.
type growSize struct {
	horizontal bool
	cells      string
	stretch    bool
	// across is the width a share down a column stretches across, "" for
	// none.
	across string
}

// stretchAcross has the box child renders next stretch across the column
// it is in, as CSS stretches a flex item across a column whose items it
// does not align: a card's names were centered in their own width, at its
// left edge. A box with no look of its own is the size of what it joined.
func (vc *irViewContext) stretchAcross(child ir.Stmt) {
	n, ok := child.(*ir.NodeInst)
	if !ok || !vc.vertical || vc.availW == "" || vc.joinAt != "lipgloss.Left" || btIntrinsic(vc.gc.Ctx.Pkg, n) != "Layout" {
		return
	}
	vc.sizeTo = &growSize{horizontal: true, cells: vc.availW, stretch: true}
}

// grows reports whether n is a primitive its override handed a share of its
// parent's free space.
func grows(pkg *ir.Package, n *ir.NodeInst) bool {
	g := codegen.NodeProp(pkg, n, "grow")
	if g == nil || btIntrinsic(pkg, n) == "" {
		return false
	}
	if v, ok := ir.LiteralNumber(g); ok {
		return v > 0
	}
	return true
}

// gridded reports whether n is a grid, a Layout given a count of columns or
// told to flow.
func gridded(pkg *ir.Package, n *ir.NodeInst) bool {
	c := codegen.NodeProp(pkg, n, "columns")
	if c == nil || btIntrinsic(pkg, n) != "Layout" {
		return false
	}
	v, ok := ir.LiteralNumber(c)
	return !ok || v >= 0
}

// growsWithin reports whether s holds a node that sizes itself to the box
// it is in: one that grows, or a grid, whose rows are the box's width.
func growsWithin(pkg *ir.Package, s ir.Stmt) bool {
	found := false
	_ = ir.Walk([]ir.Stmt{s}, func(nd ir.Node) error {
		if n, ok := nd.(*ir.NodeInst); ok && (grows(pkg, n) || gridded(pkg, n) || componentGrows(pkg, n.Component.In(pkg), nil)) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// stretches reports whether s is a box a grid's column stretches to its
// width, as CSS's grid stretches each item: a card was as wide as its name,
// in a column padded around it.
func (vc *irViewContext) stretches(s ir.Stmt) bool {
	n, ok := s.(*ir.NodeInst)
	return ok && vc.cells && btIntrinsic(vc.gc.Ctx.Pkg, n) == "Layout"
}

// directlyGrows reports whether s is a child its Layout renders once the
// fixed ones are done.
func (vc *irViewContext) directlyGrows(s ir.Stmt) bool {
	n, ok := s.(*ir.NodeInst)
	return ok && grows(vc.gc.Ctx.Pkg, n)
}

// countAhead numbers the loop focus stops and canvas copies n renders where n
// stands, and returns each counter n's closure starts from, by the local
// holding its value here: tui.Join runs that closure after n's later siblings
// have counted theirs, which numbered n's after them.
func (vc *irViewContext) countAhead(n *ir.NodeInst, childVar string) map[string]string {
	_ = ir.Walk([]ir.Stmt{n}, func(nd ir.Node) error {
		if f, ok := nd.(*ir.For); ok {
			vc.declareLoopCounters(f)
		}
		return nil
	})
	counters := func(m *ir.NodeInst) (pos, seq string) {
		if lf, ok := nodeLoopFocus(vc.gc.Ctx.Pkg, m); ok {
			pos = lf.pos
		}
		if c := vc.ctx.Canvases.ForNode(m); c != nil && vc.canvasSeq[c.Name] {
			seq = canvasSeqVar(c)
		}
		return pos, seq
	}
	bases := map[string]string{}
	eachRenderedNode([]ir.Stmt{n}, func(m *ir.NodeInst) {
		pos, seq := counters(m)
		for _, c := range []string{pos, seq} {
			if c != "" && bases[c] == "" {
				bases[c] = childVar + c + "Base"
				vc.line("%s := %s", bases[c], c)
			}
		}
	})
	if len(bases) == 0 {
		return nil
	}
	vc.line("{")
	w := &viewWalk{b: vc.buf, indent: vc.indent + 1, wants: func(m *ir.NodeInst) bool {
		pos, seq := counters(m)
		return pos != "" || seq != ""
	}}
	w.visit = func(w *viewWalk, m *ir.NodeInst, gc *golang.GoIRContext) {
		pos, seq := counters(m)
		if seq != "" {
			w.line("%s++", seq)
		}
		if pos != "" {
			w.counted(m, gc, func() { w.line("%s++", pos) })
		}
	}
	w.stmts([]ir.Stmt{n}, vc.gc)
	vc.line("}")
	return bases
}

// growsAsPart reports whether s is, or holds, a child its Layout renders once
// the fixed ones are done: a node that grows, or an `if` or a `for` rendering
// one, whose nodes are each a part of the Layout, as CSS has them.
func (vc *irViewContext) growsAsPart(s ir.Stmt) bool {
	var blocks [][]ir.Stmt
	switch x := s.(type) {
	case *ir.If:
		if ir.ComputesValue(x) {
			return false
		}
		blocks = [][]ir.Stmt{x.Body, x.Else}
	case *ir.For:
		if computesOnly(vc.gc.Ctx.Pkg, x) {
			return false
		}
		blocks = [][]ir.Stmt{x.Body, x.Else}
	default:
		return vc.directlyGrows(s)
	}
	for _, b := range blocks {
		if slices.ContainsFunc(b, vc.growsAsPart) {
			return true
		}
	}
	return false
}

// renderLayout joins a Layout's children along its axis.
//
// A child that grows is rendered in a closure once the fixed ones have said
// how much of the Layout they leave, which needs the Layout's own extent: its
// look's, or what its parent gave it, the terminal's at the top. An `if` or a
// `for` holding one renders each of its nodes as a part of the Layout: joined
// as one part, the grower took only its own size.
func (vc *irViewContext) renderLayout(n *ir.NodeInst, bp blueprint, resultVar, style string) {
	horizontal := bp.Join != joinVertical
	savedW, savedH := vc.availW, vc.availH
	// A scroll's content is as long as it comes out down a scroll moving
	// along it, and cut to the extent it is given after (clipScroll). Across,
	// it is given the scroll's width, as CSS gives a block's: what grows
	// fills it, and what cannot shrink to it spills past it, which a scroll
	// moving across shows by scrolling.
	if axis, ok := scrollAxisOf(vc.gc.Ctx.Pkg, n); ok && axis != 1 {
		vc.availH = ""
	}
	inner := ""
	outer := vc.buf
	justify := "0"
	if v := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "justify"); v != nil {
		if c, ok := ir.LiteralNumber(v); !ok || c != 0 {
			justify = vc.gc.EvalExpr(v)
		}
	}
	// A grid's children are a row at a time, `columns` to one or flowing
	// where that is zero; a Layout given none joins them along its axis.
	columns := ""
	if gridded(vc.gc.Ctx.Pkg, n) {
		columns = vc.gc.EvalExpr(codegen.NodeProp(vc.gc.Ctx.Pkg, n, "columns"))
	}
	// A box placing its children along it needs its extent, as one whose
	// child grows does: what they leave of it is what it places them in. A
	// grid fits its rows to it.
	// A column whose look has a frame gives its children the width inside
	// it, which a text breaks its lines at.
	if columns != "" || justify != "0" || slices.ContainsFunc(n.Children, func(s ir.Stmt) bool { return growsWithin(vc.gc.Ctx.Pkg, s) }) || !horizontal && vc.availW != "" && style != plainLook {
		vc.requireImport(tuiImportPath)
		look := resultVar + "Look"
		vc.line("%s := %s", look, style)
		style = look
		inner = fmt.Sprintf("tui.Inner(%s, %s, %s)", look, extent(vc.availW), extent(vc.availH))
		vc.availW, vc.availH = resultVar+"W", resultVar+"H"
		// A child that does not grow has no extent along the axis, as in CSS:
		// what grows inside it takes its own size. renderPart gives a grower one.
		if horizontal {
			vc.availW = ""
		} else {
			vc.availH = ""
		}
		// Declared once the children say which of the two they read.
		vc.buf = &strings.Builder{}
	}
	// A picture is fitted to the box it is shown in, where that box's look
	// gives it a size.
	prevPicture := vc.pictureLook
	vc.pictureLook = ""
	if slices.ContainsFunc(n.Children, func(s ir.Stmt) bool { return isPicture(vc.gc.Ctx.Pkg, s) }) {
		if style == plainLook {
			vc.pictureLook = plainLook
		} else {
			if inner == "" {
				look := resultVar + "Look"
				vc.line("%s := %s", look, style)
				style = look
			}
			vc.pictureLook = style
		}
	}
	pressAt := vc.pressPosition(n, resultVar)
	pos := vc.position(n, horizontal)
	spacing := "0"
	if v := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "spacing"); v != nil {
		if c, ok := ir.LiteralNumber(v); !ok || c != 0 {
			spacing = vc.gc.EvalExpr(v)
		}
	}
	prevGap, prevAt := vc.joinGap, vc.joinAt
	vc.joinGap, vc.joinAt = spacing, pos
	// A grid's children are parts, each node in a loop or a branch one of
	// its own, and one that grows is its column's width.
	parts := columns != "" || justify != "0" || slices.ContainsFunc(n.Children, vc.growsAsPart)
	prevCells := vc.cells
	vc.cells = columns != ""
	childrenVar := resultVar + "Children"
	if parts {
		vc.line("var %s []tui.Part", childrenVar)
	} else {
		vc.line("var %s []string", childrenVar)
	}
	prevVertical, prevHorizontal := vc.vertical, vc.horizontal
	vc.vertical, vc.horizontal = !horizontal, horizontal
	for i, child := range n.Children {
		childVar := fmt.Sprintf("%s_%d", resultVar, i)
		if parts {
			vc.renderPart(child, childVar, childrenVar, horizontal)
		} else {
			vc.renderChild(child, childVar, childrenVar)
		}
	}
	vc.vertical, vc.horizontal = prevVertical, prevHorizontal
	vc.joinGap, vc.joinAt = prevGap, prevAt
	vc.cells = prevCells
	vc.pictureLook = prevPicture
	// tooltip: reveal the body text (dim) below the trigger while the wrapped
	// focusable descendant is focused. The `tooltip` prop carries the text;
	// the focus expression comes from the focusable descendant's injected
	// __focused prop. If no static focus expression is available (e.g. the
	// trigger sits inside a for-loop, whose key isn't in scope here), the
	// tooltip degrades to never showing rather than emitting invalid Go.
	if tip := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "tooltip"); tip != nil {
		if focusExpr := tooltipFocusExpr(n.Children, vc.gc); focusExpr != "" {
			text := fmt.Sprintf("lipgloss.NewStyle().Faint(true).Render(%s)", vc.text(tip))
			if parts {
				text = "tui.Fixed(" + text + ")"
			}
			vc.line(`if %s {`, focusExpr)
			vc.line(`%s = append(%s, %s)`, childrenVar, childrenVar, text)
			vc.line(`}`)
		} else {
			// Never shown, so a temp the text reads is read by nothing.
			vc.discard(tip)
		}
	}
	main := ""
	if inner != "" {
		main = resultVar + "H"
		if horizontal {
			main = resultVar + "W"
		}
	}
	switch {
	case columns != "":
		rowSpacing := "0"
		if v := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "rowSpacing"); v != nil {
			rowSpacing = vc.gc.EvalExpr(v)
		}
		vc.line(`%s = tui.Grid(%s, %s, %s, %s, %s, %s)`, resultVar, columns, pos, spacing, rowSpacing, extent(main), childrenVar)
	case parts:
		vc.line(`%s = tui.Join(%t, %s, %s, %s, %s, %s)`, resultVar, horizontal, pos, justify, spacing, extent(main), childrenVar)
	case spacing != "0":
		vc.requireImport(tuiImportPath)
		vc.line(`%s = tui.Spaced(%t, %s, %s, %s...)`, resultVar, horizontal, pos, spacing, childrenVar)
	case horizontal:
		vc.line(`%s = lipgloss.JoinHorizontal(%s, %s...)`, resultVar, pos, childrenVar)
	default:
		vc.line(`%s = lipgloss.JoinVertical(%s, %s...)`, resultVar, pos, childrenVar)
	}
	if inner != "" {
		body := vc.buf.String()
		vc.buf = outer
		w, h := resultVar+"W", resultVar+"H"
		if !readsName(body, w) {
			w = "_"
		}
		if !readsName(body, h) {
			h = "_"
		}
		if w != "_" || h != "_" {
			vc.line("%s, %s := %s", w, h, inner)
		}
		vc.buf.WriteString(body)
	}
	vc.availW, vc.availH = savedW, savedH
	// A box wider or taller than its children puts them where it joins them
	// across it: a card's names centered in its width, where they sat at its
	// left edge. A box with no look of its own is the size of what it joined.
	if style != plainLook && !strings.HasSuffix(pos, ".Left") && !strings.HasSuffix(pos, ".Top") {
		if horizontal {
			style += ".AlignVertical(" + pos + ")"
		} else {
			style += ".AlignHorizontal(" + pos + ")"
		}
	}
	vc.clipScroll(n, resultVar, style, savedW, savedH)
	if style != plainLook || vc.fits(n) {
		vc.line(`%s = %s`, resultVar, vc.paint(n, style, resultVar))
	}
	vc.markPress(n, resultVar, pressAt)
}

// pressedStop is the focus stop a Layout given `press` presses, its first,
// or nil where it presses none.
func pressedStop(pkg *ir.Package, n *ir.NodeInst) *ir.NodeInst {
	press := codegen.NodeProp(pkg, n, "press")
	if on, known := codegen.IRLiteralBool(press); press == nil || known && !on {
		return nil
	}
	return firstStop(pkg, n.Children)
}

// pressPosition holds, ahead of a pressing Layout's children, the copy of a
// loop its stop is: the loop's position moves past it as the stop is drawn,
// and the Layout is marked after. "" where the stop is in no loop.
func (vc *irViewContext) pressPosition(n *ir.NodeInst, resultVar string) string {
	stop := pressedStop(vc.gc.Ctx.Pkg, n)
	if stop == nil {
		return ""
	}
	lf, ok := nodeLoopFocus(vc.gc.Ctx.Pkg, stop)
	if !ok {
		return ""
	}
	at := resultVar + "PressAt"
	vc.line("%s := %s", at, lf.pos)
	return at
}

// markPress marks the whole of a Layout given `press` as its first focus
// stop, so a click on any of the box presses it: a clickable card's stop is
// the `›` before its face, which was the one cell a click found.
func (vc *irViewContext) markPress(n *ir.NodeInst, resultVar, at string) {
	press := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "press")
	stop := pressedStop(vc.gc.Ctx.Pkg, n)
	if stop == nil {
		if press != nil {
			vc.discard(press)
		}
		return
	}
	if on, known := codegen.IRLiteralBool(press); known && on {
		vc.markStopAt(stop, resultVar, at)
		return
	}
	vc.line(`if %s {`, vc.gc.EvalExpr(press))
	vc.markStopAt(stop, resultVar, at)
	vc.line(`}`)
}

// firstStop is the first focus stop stmts render, in a branch or a slot as
// well as among them.
func firstStop(pkg *ir.Package, stmts []ir.Stmt) *ir.NodeInst {
	var found *ir.NodeInst
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		if n, ok := s.(*ir.NodeInst); ok && codegen.NodeProp(pkg, n, "__focused") != nil {
			found = n
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// isPicture reports whether s is a picture a URL names.
func isPicture(pkg *ir.Package, s ir.Stmt) bool {
	n, ok := s.(*ir.NodeInst)
	return ok && btIntrinsic(pkg, n) == pictureIntrinsic
}

// availParam is a component's render method's parameter for the width it is
// placed in, which a growing child inside it is handed a share of.
const availParam = "__availW"

// componentGrows reports whether c's body has a child growing into its
// Layout's free space, or a grid, either of which needs the width c is
// placed in. seen holds the
// components already asked, for a recursive one.
func componentGrows(pkg *ir.Package, c *ir.Component, seen map[*ir.Component]bool) bool {
	if c == nil || seen[c] {
		return false
	}
	if seen == nil {
		seen = map[*ir.Component]bool{}
	}
	seen[c] = true
	found := false
	_ = ir.Walk(c.Body.Stmts, func(nd ir.Node) error {
		if n, ok := nd.(*ir.NodeInst); ok && (grows(pkg, n) || gridded(pkg, n) || componentGrows(pkg, n.Component.In(pkg), seen)) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// readsName reports whether the Go in body reads the local name: a selector
// of the same spelling, `m.contentW`, is not it.
func readsName(body, name string) bool {
	for i := strings.Index(body, name); i >= 0; {
		end := i + len(name)
		if (i == 0 || !isIdentByte(body[i-1]) && body[i-1] != '.') && (end == len(body) || !isIdentByte(body[end])) {
			return true
		}
		next := strings.Index(body[end:], name)
		if next < 0 {
			break
		}
		i = end + next
	}
	return false
}

func isIdentByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// renderPart is renderChild for a Layout one of whose children grows.
func (vc *irViewContext) renderPart(child ir.Stmt, childVar, partsVar string, horizontal bool) {
	switch x := child.(type) {
	case *ir.If:
		if vc.cells && !ir.ComputesValue(x) || vc.growsAsPart(x) {
			vc.renderIfParts(x, childVar, partsVar, horizontal)
			return
		}
	case *ir.For:
		if vc.cells && !computesOnly(vc.gc.Ctx.Pkg, x) || vc.growsAsPart(x) {
			vc.renderForParts(x, childVar, partsVar, horizontal)
			return
		}
	}
	if !vc.directlyGrows(child) && !vc.stretches(child) {
		if !rendersPart(vc.gc.Ctx.Pkg, child) {
			vc.renderStmt(child, "")
			return
		}
		vc.line("var %s string", childVar)
		vc.stretchAcross(child)
		vc.renderStmt(child, childVar)
		vc.sizeTo = nil
		if vc.mayDrawNothing(child) {
			vc.line("if %s != \"\" {", childVar)
			vc.line("\t%s = append(%s, tui.Fixed(%s))", partsVar, partsVar, childVar)
			vc.line("}")
		} else {
			vc.line("%s = append(%s, tui.Fixed(%s))", partsVar, partsVar, childVar)
		}
		return
	}
	n := child.(*ir.NodeInst)
	bases := vc.countAhead(n, childVar)
	cells := childVar + "Cells"
	share := "1.0"
	if vc.directlyGrows(child) {
		share = vc.gc.EvalExpr(codegen.NodeProp(vc.gc.Ctx.Pkg, n, "grow"))
	}
	vc.line("%s = append(%s, tui.Grow(%s, func(%s int) string {", partsVar, partsVar, share, cells)
	vc.indent++
	for _, c := range slices.Sorted(maps.Keys(bases)) {
		vc.line("%s := %s", c, bases[c])
		vc.line("_ = %s", c)
	}
	savedW, savedH := vc.availW, vc.availH
	if horizontal {
		vc.availW = cells
	} else {
		vc.availH = cells
	}
	vc.sizeTo = &growSize{horizontal: horizontal, cells: cells}
	if !horizontal && vc.availW != "" && vc.joinAt == "lipgloss.Left" && btIntrinsic(vc.gc.Ctx.Pkg, n) == "Layout" {
		vc.sizeTo.across = vc.availW
	}
	vc.line("var %s string", childVar)
	vc.renderStmt(child, childVar)
	vc.sizeTo = nil
	vc.availW, vc.availH = savedW, savedH
	vc.line("return %s", childVar)
	vc.indent--
	vc.line("}))")
}

// renderIfParts writes an `if` among a Layout's parts: each node the branch
// taken renders is a part of its own.
func (vc *irViewContext) renderIfParts(s *ir.If, childVar, partsVar string, horizontal bool) {
	vc.line("%s", vc.gc.IfHead(s, vc.gc.EvalExpr(s.Cond)))
	vc.indent++
	vc.renderParts(s.Body, childVar+"_t", partsVar, horizontal)
	vc.indent--
	if len(s.Else) > 0 {
		vc.line("%s", vc.gc.ElseHead())
		vc.indent++
		vc.renderParts(s.Else, childVar+"_e", partsVar, horizontal)
		vc.indent--
	}
	vc.line("%s", vc.gc.BlockEnd())
}

// renderForParts writes a `for` among a Layout's parts, as renderFor writes
// one: each node a copy renders is a part of its own.
func (vc *irViewContext) renderForParts(s *ir.For, childVar, partsVar string, horizontal bool) {
	vc.declareLoopCounters(s)
	iterExpr := vc.gc.EvalExpr(s.Iter)
	savedGC := vc.gc
	if s.Key != "" && s.Key != "_" {
		vc.gc = vc.gc.WithLocal(s.Key)
	}
	if s.Value != "" && s.Value != "_" {
		vc.gc = vc.gc.WithLocal(s.Value)
	}
	vc.line("%s", vc.gc.ForHead(s, iterExpr))
	vc.indent++
	kept := golang.WithUnreadVarsDropped(s)
	if kept.Key != "" && kept.Key != "_" {
		vc.line("_ = %s", kept.Key)
	}
	if kept.Value != "" && kept.Value != "_" {
		vc.line("_ = %s", kept.Value)
	}
	vc.renderParts(s.Body, childVar+"_b", partsVar, horizontal)
	vc.indent--
	vc.line("}")
	vc.gc = savedGC
	if len(s.Else) > 0 {
		vc.line("if len(%s) == 0 {", iterExpr)
		vc.indent++
		vc.renderParts(s.Else, childVar+"_e", partsVar, horizontal)
		vc.indent--
		vc.line("}")
	}
}

func (vc *irViewContext) renderParts(stmts []ir.Stmt, prefix, partsVar string, horizontal bool) {
	for i, c := range stmts {
		vc.renderPart(c, fmt.Sprintf("%s%d", prefix, i), partsVar, horizontal)
	}
}

// position is where a Layout's children sit across its axis.
func (vc *irViewContext) position(n *ir.NodeInst, horizontal bool) string {
	start, end := "lipgloss.Left", "lipgloss.Right"
	if horizontal {
		start, end = "lipgloss.Top", "lipgloss.Bottom"
	}
	a := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "align")
	if a == nil {
		return start
	}
	v, ok := ir.LiteralNumber(a)
	switch {
	case !ok:
		return "lipgloss.Position(" + vc.gc.EvalExpr(a) + ")"
	case v == 0:
		return start
	case v == 0.5:
		return "lipgloss.Center"
	case v == 1:
		return end
	}
	return fmt.Sprintf("lipgloss.Position(%v)", v)
}

// extent is a Go int holding a Layout's extent along one axis, 0 where nothing
// knows it.
func extent(v string) string {
	if v == "" {
		return "0"
	}
	return v
}

func (vc *irViewContext) renderUserComponent(n *ir.NodeInst, resultVar string) {
	methodName := golang.ComponentRenderMethod(n.Name)

	var args []string
	if n.Component.In(vc.gc.Ctx.Pkg) != nil {
		for p := range n.Component.In(vc.gc.Ctx.Pkg).ValueProps() {
			propVal := codegen.NodeProp(vc.gc.Ctx.Pkg, n, p.Name)
			if propVal != nil {
				args = append(args, vc.gc.EvalExpr(propVal))
			} else if p.Default != nil {
				args = append(args, golang.IRLiteralToGo(vc.gc.Ctx.Pkg, p.Default))
			} else {
				args = append(args, `""`)
			}
		}
	}

	if n.Component.In(vc.gc.Ctx.Pkg) != nil {
		args = append(args, vc.populationArgs(n, resultVar)...)
	}
	if componentGrows(vc.gc.Ctx.Pkg, n.Component.In(vc.gc.Ctx.Pkg), nil) {
		args = append(args, extent(vc.availW))
	}

	vc.line(`%s = m.%s(%s)`, resultVar, methodName, strings.Join(args, ", "))
}

func (vc *irViewContext) renderRawTerminal(n *ir.NodeInst, resultVar string) {
	// A component the build emptied has no override to translate its Style.
	vc.discardStyle(codegen.NodeStyleFields(vc.gc.Ctx.Pkg, n))
	style := vc.look(n)

	// Join layout
	if joinExpr := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "join"); joinExpr != nil {
		if s, ok := codegen.IRLiteralString(joinExpr); ok {
			childrenVar := resultVar + "Children"
			vc.line("var %s []string", childrenVar)
			prevVertical, prevHorizontal := vc.vertical, vc.horizontal
			prevGap, prevAt := vc.joinGap, vc.joinAt
			vc.vertical = s == "vertical"
			vc.horizontal = !vc.vertical
			vc.joinGap, vc.joinAt = "", ""
			for i, child := range n.Children {
				vc.renderChild(child, fmt.Sprintf("%s_%d", resultVar, i), childrenVar)
			}
			vc.vertical, vc.horizontal = prevVertical, prevHorizontal
			vc.joinGap, vc.joinAt = prevGap, prevAt
			if s == "vertical" {
				vc.line(`%s = lipgloss.JoinVertical(lipgloss.Left, %s...)`, resultVar, childrenVar)
			} else {
				vc.line(`%s = lipgloss.JoinHorizontal(lipgloss.Top, %s...)`, resultVar, childrenVar)
			}
			if style != "lipgloss.NewStyle()" {
				vc.line(`%s = %s.Render(%s)`, resultVar, style, resultVar)
			}
			return
		}
	}

	// Default: styled content
	content := vc.text(codegen.NodeProp(vc.gc.Ctx.Pkg, n, "content"))
	if fp := codegen.NodeProp(vc.gc.Ctx.Pkg, n, "__focused"); fp != nil {
		vc.line(`%sFocused := %s`, resultVar, vc.focusedExpr(fp))
		vc.line(`%sPrefix := " "`, resultVar)
		vc.line(`if %sFocused { %sPrefix = ">" }`, resultVar, resultVar)
		vc.line(`%s = %s.Render(%sPrefix + " " + %s)`, resultVar, style, resultVar, content)
		vc.markStop(n, resultVar)
	} else {
		vc.line(`%s = %s.Render(%s)`, resultVar, style, content)
	}
}

func (vc *irViewContext) discardStyle(styles []codegen.StyleField) {
	for _, sf := range styles {
		vc.discard(sf.Value)
	}
}

// discard marks a view-local temp read by a field this target does not draw.
// NoTernary hoists `fontSize = on ? 20px : 10px` into a `var __ltN` ahead of
// the node whether or not anything reads it, and Go refuses one nobody reads.
func (vc *irViewContext) discard(e ir.Expr) {
	seen := map[string]bool{}
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		id, ok := x.(*ir.Ident)
		if !ok || id.Member != "" || seen[id.Name] {
			return nil
		}
		if _, kind := vc.gc.Ctx.Resolve(id.Name); kind == codegen.NameLocal {
			seen[id.Name] = true
			vc.line("_ = %s", vc.gc.EvalExpr(id))
		}
		return nil
	})
}

// lipglossColor renders a color style value for `lipgloss.Color(...)`. A
// constant `#rrggbb` literal folds to its quoted CSS string at compile time.
// A non-constant color expression evaluates to a color.NRGBA, which lipgloss
// can't consume, so it is formatted as CSS. Anything
// else (a string literal or expression already yielding a CSS color) passes
// through unchanged.
func lipglossColor(expr ir.Expr, gc *golang.GoIRContext) string {
	if css, ok := htmlutil.ColorExprToCSS(expr); ok {
		// Constant fold — never evaluate expr, so a color struct-lit doesn't
		// side-effect an (unused) color import via gc.EvalExpr.
		return strconv.Quote(css)
	}
	val := gc.EvalExpr(expr)
	if expr != nil && ir.IsColorStruct(expr.ExprType()) {
		return gc.ColorString(val)
	}
	return val
}

// viewStmts is what View draws: the package body, which is the application's
// view and holds the Screen a window is on this platform -- or, for a harness
// that isolated a component, that component's body.
func viewStmts(ctx *codegen.CodegenCtx) []ir.Stmt {
	if h := ctx.Harness(); h != nil {
		return h.Body
	}
	if ctx.Pkg == nil {
		return nil
	}
	return ctx.Pkg.Body
}

// screenPos is where a window was written, for a diagnostic about it.
func screenPos(n *ir.NodeInst) string {
	if p := ir.NodePos(n); p.IsValid() {
		return p.String()
	}
	return "window"
}
