package android

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// sngl:ui/nav on android, which declares `navigation` and so is handed the
// three nodes and the go, back and current calls as passNavigationValues left
// them: a page named by its record, the stack by its handle.
//
// A stack is a NavHost over a NavController of its owner composable's, and
// each page a destination with a typed route of its own: a @Serializable
// class, holding the params where the page has any, whose default is the
// params the page's call site wrote. It is a class even with nothing to hold,
// so a navigation is `Route()` whatever the page, and a `go` -- which names
// its page by the record alone -- need not know which kind it names. The route is the history entry, so the params travel with it and
// `back` restores them; and Compose composes only the destination showing,
// so a page not showing is not mounted.
//
//	val pages__nav = rememberNavController()
//	val pages__entry by pages__nav.currentBackStackEntryAsState()
//	val pages__current = _page__valueOf(pages__entry) ?: _page__value(id = 1, …)
//	NavHost(navController = pages__nav, startDestination = _page__valueRoute1()) {
//	    composable<_page__valueRoute2> { __entry ->
//	        val p = __entry.toRoute<_page__valueRoute2>().params
//	        …
//	    }
//	}
//
// `current` is read off the back stack, mapped to the page family's record by
// one function per record type, which is what the record's id and a route
// class's name share. Routes are named by the record and the id rather than
// by the stack's and the page's ids, because a `go` names its page by the
// record alone.

// navFadeMillis is how long a page fades in and the last one out.
const navFadeMillis = 120

func init() {
	codegen.RegisterPlatformIntrinsic("android", ir.NavGoID, emitNavGo)
	codegen.RegisterPlatformIntrinsic("android", ir.NavBackID, emitNavBack)
	codegen.RegisterPlatformIntrinsic("android", ir.NavCanGoBackID, emitNavCanGoBack)
	codegen.RegisterPlatformIntrinsic("android", "nav.current", emitNavCurrent)
}

// androidNav is what the stacks a program renders need declared.
type androidNav struct {
	stacks []*navStackK
	// serializable is every struct a route reaches: a page's params, and what
	// those reach.
	serializable map[*ir.StructDef]bool
	// records is each record type a stack's pages are values of, in the order
	// first met, and the pages of each by id.
	records []*ir.StructDef
	pages   map[*ir.StructDef][]*navPageK
}

type navStackK struct {
	node  *ir.NodeInst
	name  string // the owner composable's local names are prefixed with it
	pages []*navPageK
	start *navPageK
	// startRecord is the record of the page the stack starts at, and
	// startCopy the copy of it, where that is a copy of a page under loops:
	// passNavigationValues searches for it (NodeInst.Start) and the fold after
	// lowering answers the search.
	startRecord *ir.StructLit
	startCopy   []string
	// startSearch is the search for the start where the build did not answer
	// it, run when the stack is composed.
	startSearch ir.Expr
	// entryInState says a member of the state class -- a computed or a func
	// hoisted there -- reads canGoBack of the stack, which reads the entry
	// showing (emitNavCanGoBack): the state keeps it, which the controller's
	// destination listener sets as the stack moves (emitNavState).
	entryInState bool
}

type navPageK struct {
	node   *ir.NodeInst
	record *ir.StructLit
	id     int
	params *ir.Type // nil for the empty struct
	// loops are the `for`s the page is written under, outermost first: one
	// destination for every copy, its route holding which copy it is.
	loops []*ir.For
}

func (pg *navPageK) looped() bool { return len(pg.loops) > 0 }

// titled is pg's record showing params: its title what its `titleOf` gives
// them, where it gives one, and as declared otherwise.
func (pg *navPageK) titled(params ir.Expr) ir.Expr {
	of := lower.PageTitleOf(pg.node)
	if of == nil || params == nil {
		return pg.record
	}
	lit := ir.CloneExprSharingDecls(pg.record).(*ir.StructLit)
	for i, f := range lit.Fields {
		if f.Name == "title" {
			lit.Fields[i].Value = lower.TitleCall(of, params)
		}
	}
	return lit
}

func (pg *navPageK) route(pkg *ir.Package) string {
	return routeName(pg.record.Def.In(pkg), pg.id)
}

func routeName(def *ir.StructDef, id int) string {
	return exportName(def.Name) + "Route" + strconv.Itoa(id)
}

func recordFunc(def *ir.StructDef) string {
	return exportName(def.Name) + "Of"
}

// navName is the prefix a stack's locals carry in its owner composable: its
// handle's name, which is what a call naming the stack reads.
func navName(n *ir.NodeInst, seq int) string {
	if n.Handle != nil && n.Handle.Name != "" {
		return n.Handle.Name
	}
	if n.ID != "" {
		return n.ID
	}
	return "__stack" + strconv.Itoa(seq)
}

// collectAndroidNav finds the stacks, and refuses what a route cannot carry:
// params of a type with no serializer, and a record or a start that is not a
// constant, since both are written in a declaration rather than where the
// page is.
func collectAndroidNav(ctx *codegen.CodegenCtx) (*androidNav, error) {
	nav := &androidNav{serializable: map[*ir.StructDef]bool{}, pages: map[*ir.StructDef][]*navPageK{}}
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	_ = ir.Walk(ctx.Pkg, func(n ir.Node) error {
		ni, ok := n.(*ir.NodeInst)
		if !ok || ni.Component.In(ctx.Pkg) == nil || ni.Component.In(ctx.Pkg).Builtin != ir.BuiltinNavStack {
			return nil
		}
		st := &navStackK{node: ni, name: navName(ni, len(nav.stacks))}
		var add func(stmts []ir.Stmt, loops []*ir.For)
		add = func(stmts []ir.Stmt, loops []*ir.For) {
			for _, s := range stmts {
				switch n := s.(type) {
				case *ir.For:
					add(n.Body, append(loops[:len(loops):len(loops)], n))
					continue
				case *ir.If, *ir.Match:
					for _, b := range ir.TransparentBlocks(n) {
						add(*b, loops)
					}
					continue
				}
				p, ok := s.(*ir.NodeInst)
				if !ok || p.Component.In(ctx.Pkg) == nil || p.Component.In(ctx.Pkg).Builtin != ir.BuiltinNavPage {
					continue
				}
				lit, ok := p.Record.(*ir.StructLit)
				if !ok || lit.Def.In(ctx.Pkg) == nil {
					continue
				}
				pg := &navPageK{node: p, record: lit, id: recordID(lit), loops: loops}
				if e := p.Prop(ir.NavPageParams); e != nil {
					if t := e.ExprType(); t != nil && !emptyStruct(ctx.Pkg, t) {
						pg.params = t
					}
				}
				if err := checkConstRecord(ctx.Pkg, p, lit, loops); err != nil {
					fail(err)
				}
				if pg.params != nil {
					if bad, where := unserializable(ctx.Pkg, pg.params, nav.serializable, map[*ir.StructDef]bool{}); bad != nil {
						fail(ir.Decline("android", "%s: android carries a page's params in its route, and %s is a %s, which has no serializer: give the page params of strings, numbers, bools, enums and structs, lists, maps and options of them", nodeAt(p), where, bad))
					}
					if !constUnder(ctx.Pkg, p.Prop(ir.NavPageParams), loops) {
						fail(ir.Decline("android", "%s: android starts a page's params in its route's declaration, so the params a page is written with are a constant", nodeAt(p)))
					}
				}
				st.pages = append(st.pages, pg)
				if _, seen := nav.pages[lit.Def.In(ctx.Pkg)]; !seen {
					nav.records = append(nav.records, lit.Def.In(ctx.Pkg))
				}
				nav.pages[lit.Def.In(ctx.Pkg)] = append(nav.pages[lit.Def.In(ctx.Pkg)], pg)
			}
		}
		add(ni.Children, nil)
		if ni.Start != nil {
			lit, ok := ni.Start.(*ir.StructLit)
			if !ok {
				// Not folded: the search runs when the stack is composed.
				st.startSearch = ni.Start
			} else {
				st.startRecord = lit
				for _, f := range lit.Fields {
					if f.Name != "copy" {
						continue
					}
					if l, ok := f.Value.(*ir.ListLit); ok {
						for _, e := range l.Elems {
							if v, ok := e.(*ir.Literal); ok {
								st.startCopy = append(st.startCopy, v.Value)
							}
						}
					}
				}
				id := recordID(lit)
				for _, pg := range st.pages {
					if pg.id == id {
						st.start = pg
						break
					}
				}
			}
		}
		if len(st.pages) > 0 && st.start == nil {
			st.start = st.pages[0]
			for _, pg := range st.pages {
				if l, ok := pg.node.Prop(ir.NavPageHref).(*ir.Literal); ok && l.Value == "/" {
					st.start = pg
					break
				}
			}
		}
		nav.stacks = append(nav.stacks, st)
		return nil
	})
	for _, def := range nav.records {
		sort.SliceStable(nav.pages[def], func(i, j int) bool { return nav.pages[def][i].id < nav.pages[def][j].id })
	}
	return nav, firstErr
}

func nodeAt(n *ir.NodeInst) string {
	if p := ir.NodePos(n); p.IsValid() {
		return p.String()
	}
	return n.Name
}

func recordID(lit *ir.StructLit) int {
	for _, f := range lit.Fields {
		if f.Name == "id" {
			if l, ok := f.Value.(*ir.Literal); ok {
				n, _ := strconv.Atoi(l.Value)
				return n
			}
		}
	}
	return 0
}

func emptyStruct(pkg *ir.Package, t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeStruct {
		return false
	}
	f, ok := t.Decl.In(pkg).(ir.Fielded)
	return t.Decl.In(pkg) == nil || ok && len(f.FieldList()) == 0
}

func checkConstRecord(pkg *ir.Package, p *ir.NodeInst, lit *ir.StructLit, loops []*ir.For) error {
	for _, f := range lit.Fields {
		if !constUnder(pkg, f.Value, loops) {
			return ir.Decline("android", "%s: android reads a page's %s off its route's declaration, so it is a constant", nodeAt(p), f.Name)
		}
	}
	return nil
}

// unserializable is the first type t reaches that kotlinx.serialization has no
// serializer for, and the field that reaches it; nil when there is none. Each
// struct reached is recorded in ok, to be declared @Serializable.
func unserializable(pkg *ir.Package, t *ir.Type, ok map[*ir.StructDef]bool, seen map[*ir.StructDef]bool) (*ir.Type, string) {
	if t == nil {
		return nil, ""
	}
	switch t.Kind {
	case ir.TypeString, ir.TypeInt, ir.TypeFloat, ir.TypeBool, ir.TypeEnum:
		return nil, ""
	case ir.TypeList, ir.TypeMap, ir.TypeOption:
		for _, e := range t.Elems {
			if bad, where := unserializable(pkg, e, ok, seen); bad != nil {
				return bad, where
			}
		}
		return nil, ""
	case ir.TypeStruct:
		sd, isDef := t.Decl.In(pkg).(*ir.StructDef)
		if !isDef || sd.Builtin != ir.BuiltinNone || len(sd.TypeParams) > 0 {
			return t, t.String()
		}
		if seen[sd] {
			return nil, ""
		}
		seen[sd] = true
		for _, f := range sd.Fields {
			if bad, where := unserializable(pkg, f.Type, ok, seen); bad != nil {
				if where == bad.String() {
					where = sd.Name + "." + f.Name
				}
				return bad, where
			}
		}
		ok[sd] = true
		return nil, ""
	}
	return t, t.String()
}

// emitNavDecls writes each page's route class and each record type's mapping
// from a back-stack entry to the record.
func (nav *androidNav) emitNavDecls(b *strings.Builder, kc *kotlin.KtIRContext) {
	if nav == nil || len(nav.stacks) == 0 {
		return
	}
	if nav.hasParams() {
		decl := navNames(kc).Replace(navTypeDecl)
		b.WriteString(decl)
		if nav.hasLoopedParams() {
			b.WriteString(strings.Replace(strings.Replace(decl, "snglNavType", "snglNullableNavType", 1), "isNullableAllowed = false", "isNullableAllowed = true", 1))
		}
		// One per type, and declared once: a graph is compared with the one
		// it replaces on every composition, and a NavType made afresh each
		// time is a different graph each time -- which Compose never stops
		// recomposing.
		seen := map[string]bool{}
		for _, st := range nav.stacks {
			for _, pg := range st.pages {
				if pg.params == nil {
					continue
				}
				t := kotlin.IRTypeToKt(kc.Ctx.Pkg, pg.params)
				if pg.looped() {
					// A copy's route holds its params only where they were
					// handed; none is the copy's own, read where its loops
					// are bound.
					t += "?"
				}
				if seen[t] {
					continue
				}
				seen[t] = true
				fn := "snglNavType"
				if pg.looped() {
					fn = "snglNullableNavType"
				}
				fmt.Fprintf(b, "val %s = %s<%s>()\n\n", navTypeVal(t), fn, t)
			}
		}
	}
	serializable := kc.Name("kotlinx.serialization.Serializable")
	for _, def := range nav.records {
		for _, pg := range nav.pages[def] {
			fmt.Fprintf(b, "@%s\n", serializable)
			switch {
			case pg.looped() && pg.params == nil:
				fmt.Fprintf(b, "data class %s(val copy: String = \"\")\n\n", pg.route(kc.Ctx.Pkg))
			case pg.looped():
				fmt.Fprintf(b, "data class %s(val copy: String = \"\", val params: %s? = null)\n\n", pg.route(kc.Ctx.Pkg), kotlin.IRTypeToKt(kc.Ctx.Pkg, pg.params))
			case pg.params == nil:
				fmt.Fprintf(b, "class %s\n\n", pg.route(kc.Ctx.Pkg))
			default:
				fmt.Fprintf(b, "data class %s(val params: %s = %s)\n\n", pg.route(kc.Ctx.Pkg), kotlin.IRTypeToKt(kc.Ctx.Pkg, pg.params), kc.EvalExpr(pg.node.Prop(ir.NavPageParams)))
			}
		}
		rec := exportName(def.Name)
		hasRoute, toRoute := kc.Name(ktNav+"NavDestination.Companion.hasRoute"), kc.Name(ktNav+"toRoute")
		fmt.Fprintf(b, "fun %s(entry: %s?): %s? {\n", recordFunc(def), kc.Name(ktNav+"NavBackStackEntry"), rec)
		b.WriteString("    val destination = entry?.destination ?: return null\n")
		b.WriteString("    return when {\n")
		for _, pg := range nav.pages[def] {
			if !pg.looped() && lower.PageTitleOf(pg.node) != nil && pg.params != nil {
				// Titled by what it shows: the params its route carries.
				fmt.Fprintf(b, "        destination.%s<%s>() -> run {\n", hasRoute, pg.route(kc.Ctx.Pkg))
				fmt.Fprintf(b, "            val __p = entry.%s<%s>().params\n", toRoute, pg.route(kc.Ctx.Pkg))
				shown := &ir.Ident{Name: "__p", Type: pg.params}
				fmt.Fprintf(b, "            %s\n", kc.WithLocal("__p").EvalExpr(pg.titled(shown)))
				b.WriteString("        }\n")
				continue
			}
			if !pg.looped() {
				fmt.Fprintf(b, "        destination.%s<%s>() -> %s\n", hasRoute, pg.route(kc.Ctx.Pkg), kc.EvalExpr(pg.titled(pg.node.Prop(ir.NavPageParams))))
				continue
			}
			fmt.Fprintf(b, "        destination.%s<%s>() -> run {\n", hasRoute, pg.route(kc.Ctx.Pkg))
			fmt.Fprintf(b, "            val __r = entry.%s<%s>()\n", toRoute, pg.route(kc.Ctx.Pkg))
			bkc := pg.bindCopy("__r", kc, func(l string) { fmt.Fprintf(b, "            %s\n", l) })
			fmt.Fprintf(b, "            %s\n", bkc.EvalExpr(pg.record))
			b.WriteString("        }\n")
		}
		b.WriteString("        else -> null\n")
		b.WriteString("    }\n")
		b.WriteString("}\n\n")
	}
}

// navTypeDecl is the NavType a route's params travel as: a class of the
// program's is no type Navigation knows how to put in a back-stack entry, so
// each destination holding one names this for it in its typeMap, and it
// carries the params as their JSON.
const navTypeDecl = `inline fun <reified T> snglNavType(): {NavType}<T> = object : {NavType}<T>(isNullableAllowed = false) {
    override fun get(bundle: {Bundle}, key: String): T? = bundle.getString(key)?.let { {Json}.decodeFromString<T>(it) }
    override fun parseValue(value: String): T = {Json}.decodeFromString<T>({Uri}.decode(value))
    override fun serializeAsValue(value: T): String = {Uri}.encode({Json}.{encodeToString}(value))
    override fun put(bundle: {Bundle}, key: String, value: T) {
        bundle.putString(key, {Json}.{encodeToString}(value))
    }
}

`

func (nav *androidNav) hasLoopedParams() bool {
	for _, st := range nav.stacks {
		for _, pg := range st.pages {
			if pg.params != nil && pg.looped() {
				return true
			}
		}
	}
	return false
}

func (nav *androidNav) hasParams() bool {
	for _, st := range nav.stacks {
		for _, pg := range st.pages {
			if pg.params != nil {
				return true
			}
		}
	}
	return false
}

// navNames replaces each {Name} in Kotlin written as text with what the file
// calls that name: navTypeDecl is one such text.
func navNames(kc *kotlin.KtIRContext) *strings.Replacer {
	return strings.NewReplacer(
		"{NavType}", kc.Name(ktNav+"NavType"),
		"{Bundle}", kc.Name("android.os.Bundle"),
		"{Uri}", kc.Name("android.net.Uri"),
		"{Json}", kc.Name("kotlinx.serialization.json.Json"),
		"{encodeToString}", kc.Name("kotlinx.serialization.encodeToString"),
	)
}

// stacksIn is the stacks a composable's view renders itself.
func (nav *androidNav) stacksIn(stmts []ir.Stmt) []*navStackK {
	if nav == nil || len(nav.stacks) == 0 {
		return nil
	}
	byNode := map[*ir.NodeInst]*navStackK{}
	for _, st := range nav.stacks {
		byNode[st.node] = st
	}
	var out []*navStackK
	var walk func([]ir.Stmt)
	walk = func(stmts []ir.Stmt) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.NodeInst:
				if st := byNode[n]; st != nil {
					out = append(out, st)
					for _, pg := range st.pages {
						walk(pageContent(pg.node))
					}
					continue
				}
				walk(n.Children)
				for _, name := range ir.SlotNames(n.Slots) {
					walk(n.Slots[name].Body)
				}
			case *ir.If, *ir.For, *ir.Match:
				for _, b := range ir.TransparentBlocks(n) {
					walk(*b)
				}
			case *ir.ErrorBoundary:
				walk(n.Children)
				walk(n.Failed)
			case *ir.ContextProvider:
				walk(n.Children)
			}
		}
	}
	walk(stmts)
	return out
}

// emitNavState declares a composable's stacks: the controller, the entry
// showing, and that entry as its record. MainScreen's controller is also
// handed to the state class (toState), whose funcs go to a page through it and
// which reads `current` off it; a component's composable holds its own.
func emitNavState(pkg *ir.Package, b *strings.Builder, stacks []*navStackK, kc *kotlin.KtIRContext, toState bool) {
	for _, st := range stacks {
		fmt.Fprintf(b, "    val %s__nav = %s()\n", st.name, kc.Name(ktNav+"compose.rememberNavController"))
		stateDelegate(kc)
		fmt.Fprintf(b, "    val %s__entry by %s__nav.%s()\n", st.name, st.name, kc.Name(ktNav+"compose.currentBackStackEntryAsState"))
		if st.startSearch != nil {
			fmt.Fprintf(b, "    val %s__start = %s\n", st.name, kc.EvalExpr(st.startSearch))
		}
		if st.start != nil {
			fmt.Fprintf(b, "    val %s__current = %s(%s__entry) ?: %s\n", st.name, recordFunc(st.start.record.Def.In(pkg)), st.name, st.startValueKt(kc))
		}
		if toState {
			fmt.Fprintf(b, "    state.%s__nav = %s__nav\n", st.name, st.name)
			if st.entryInState {
				// Handed over where the stack moves, never written while
				// composing: the controller's listener sets the state's entry
				// (and fires as it is added), and the composition leaving
				// takes it back where its controller is still the state's, so
				// a second live composition of the screen neither fights this
				// one nor finds its dead entry.
				fmt.Fprintf(b, "    %s(%s__nav) {\n", kc.Name(ktDisposableEffect), st.name)
				fmt.Fprintf(b, "        val %s__onEntry = %s.OnDestinationChangedListener { c, _, _ -> state.%s__entry = c.currentBackStackEntry }\n", st.name, kc.Name(ktNav+"NavController"), st.name)
				fmt.Fprintf(b, "        %s__nav.addOnDestinationChangedListener(%s__onEntry)\n", st.name, st.name)
				b.WriteString("        onDispose {\n")
				fmt.Fprintf(b, "            %s__nav.removeOnDestinationChangedListener(%s__onEntry)\n", st.name, st.name)
				fmt.Fprintf(b, "            if (state.%s__nav === %s__nav) state.%s__entry = null\n", st.name, st.name, st.name)
				b.WriteString("        }\n")
				b.WriteString("    }\n")
			}
		}
	}
	if len(stacks) > 0 {
		b.WriteString("\n")
	}
}

// emitNavStateMembers is the state class's half: the controller a
// composition hands it, and `current` read off it. The controller is
// `lateinit` rather than nullable, since a func of the class that goes to a
// page calls it as MainScreen's own does
// (cmd/sngl/testdata/nav_page_named_above_runs.txt); only `current` is read
// before the composition hands it over.
func emitNavStateMembers(pkg *ir.Package, b *strings.Builder, stacks []*navStackK, kc *kotlin.KtIRContext) {
	for _, st := range stacks {
		fmt.Fprintf(b, "    lateinit var %s__nav: androidx.navigation.NavHostController\n", st.name)
		if st.entryInState {
			stateDelegate(kc)
			fmt.Fprintf(b, "    var %s__entry: %s? by %s(null)\n", st.name, kc.Name(ktNav+"NavBackStackEntry"), kc.Name(ktMutableStateOf))
		}
		if st.start != nil {
			rec := exportName(st.start.record.Def.In(pkg).Name)
			fmt.Fprintf(b, "    val %s__current: %s get() = %s(if (::%s__nav.isInitialized) %s__nav.currentBackStackEntry else null) ?: %s\n", st.name, rec, recordFunc(st.start.record.Def.In(pkg)), st.name, st.name, st.startValueKt(kc))
		}
	}
}

// markEntriesInState notes each of stacks whose canGoBack one of fns, the
// state class's members, reads (navStackK.entryInState). A member is written
// outside the composable that declares the stack's entry, so the state keeps
// one of its own, and the read there is of that.
func markEntriesInState(pkg *ir.Package, stacks []*navStackK, fns []*ir.Func) {
	if len(stacks) == 0 {
		return
	}
	for _, fn := range fns {
		_ = ir.Walk(fn, func(n ir.Node) error {
			c, ok := n.(*ir.Call)
			if !ok {
				return nil
			}
			if f := c.Func.In(pkg); f == nil || f.Intrinsic != ir.NavCanGoBackID {
				return nil
			}
			// The stack, as EmitIntrinsicCall hands it on: the receiver, or
			// the first argument.
			stack := c.Receiver
			if stack == nil && len(c.Args) > 0 {
				stack = c.Args[0].Value
			}
			id, ok := stack.(*ir.Ident)
			if !ok {
				return nil
			}
			for _, st := range stacks {
				if st.name == id.Name {
					st.entryInState = true
				}
			}
			return nil
		})
	}
}

// pageContent is what a page renders: its content population, or the content
// it was written with bare.
func pageContent(n *ir.NodeInst) []ir.Stmt {
	if sc := n.RestPopulation(); sc != nil {
		return sc.Body
	}
	return n.Children
}

// renderNavStack draws a stack as its NavHost, one destination per page.
func (cc *irComposeContext) renderNavStack(n *ir.NodeInst) {
	st := cc.nav.stackFor(n)
	if st == nil || st.start == nil {
		return
	}
	startRoute := st.start.route(cc.kc.Ctx.Pkg) + "()"
	switch {
	case st.startSearch != nil:
		// The route of whichever page the search found.
		var arms []string
		for _, pg := range st.pages {
			route := pg.route(cc.kc.Ctx.Pkg) + "()"
			if pg.looped() {
				route = fmt.Sprintf("%s(copy = %s__start.copy.joinToString(\".\"))", pg.route(cc.kc.Ctx.Pkg), st.name)
			}
			arms = append(arms, fmt.Sprintf("%d -> %s", pg.id, route))
		}
		arms = append(arms, "else -> "+st.start.route(cc.kc.Ctx.Pkg)+"()")
		startRoute = fmt.Sprintf("when (%s__start.id) { %s }", st.name, strings.Join(arms, "; "))
	case st.start.looped() && st.startRecord != nil:
		startRoute = fmt.Sprintf("%s(copy = %q)", st.start.route(cc.kc.Ctx.Pkg), strings.Join(st.startCopy, "."))
	}
	host := cc.kc.Name(ktNav + "compose.NavHost")
	// Navigation's default is a 700 ms fade, long enough to read as waiting
	// for the page; a short one still shows that the page changed.
	fadeIn, tween, fadeOut := cc.kc.Name("androidx.compose.animation.fadeIn"), cc.kc.Name("androidx.compose.animation.core.tween"), cc.kc.Name("androidx.compose.animation.fadeOut")
	cc.line("%s(navController = %s__nav, startDestination = %s, modifier = %s, enterTransition = { %s(%s(%d)) }, exitTransition = { %s(%s(%d)) }) {",
		host, st.name, startRoute, cc.nodeModifier(n, nil, ""), fadeIn, tween, navFadeMillis, fadeOut, tween, navFadeMillis)
	cc.indent++
	composable := cc.kc.Name(ktNav + "compose.composable")
	for _, pg := range st.pages {
		sc := pg.node.RestPopulation()
		var param *ir.Param
		if sc != nil && len(sc.Params) > 0 {
			param = sc.Params[0]
		}
		switch {
		case pg.params == nil && !pg.looped():
			cc.line("%s<%s> {", composable, pg.route(cc.kc.Ctx.Pkg))
		case pg.params == nil:
			cc.line("%s<%s> { __entry ->", composable, pg.route(cc.kc.Ctx.Pkg))
		case param == nil && !pg.looped():
			cc.line("%s<%s>(typeMap = %s) {", composable, pg.route(cc.kc.Ctx.Pkg), typeMapFor(cc.kc, pg))
		default:
			cc.line("%s<%s>(typeMap = %s) { __entry ->", composable, pg.route(cc.kc.Ctx.Pkg), typeMapFor(cc.kc, pg))
		}
		cc.indent++
		saved := cc.kc
		if pg.looped() {
			// The copy this destination shows: each loop's variables, read
			// back from the route by index into the loop's iterable.
			cc.line("val __r = __entry.%s<%s>()", cc.kc.Name(ktNav+"toRoute"), pg.route(cc.kc.Ctx.Pkg))
			cc.kc = pg.bindCopy("__r", cc.kc, func(l string) { cc.line("%s", l) })
			if param != nil {
				if pg.params == nil {
					cc.line("val %s = %s", param.Name, kotlin.KtZeroFor(saved.Ctx.Pkg, param.Type))
				} else {
					cc.line("val %s = __r.params ?: %s", param.Name, cc.kc.EvalExpr(pg.node.Prop(ir.NavPageParams)))
				}
				cc.kc = cc.kc.WithLocal(param.Name)
			}
		} else if param != nil {
			if pg.params == nil {
				cc.line("val %s = %s", param.Name, kotlin.KtZeroFor(saved.Ctx.Pkg, param.Type))
			} else {
				cc.line("val %s = __entry.%s<%s>().params", param.Name, cc.kc.Name(ktNav+"toRoute"), pg.route(cc.kc.Ctx.Pkg))
			}
			cc.kc = cc.kc.WithLocal(param.Name)
		}
		outerRoot := cc.atRoot
		cc.atRoot = false
		if body := pageContent(pg.node); len(body) > 1 {
			cc.writtenColumn("", body)
		} else {
			for _, s := range body {
				cc.renderStmt(s)
			}
		}
		cc.atRoot = outerRoot
		cc.kc = saved
		cc.indent--
		cc.line("}")
	}
	cc.indent--
	cc.line("}")
}

// typeMapFor is the destination's typeMap: its params' type, as the NavType
// that carries it.
func typeMapFor(kc *kotlin.KtIRContext, pg *navPageK) string {
	t := kotlin.IRTypeToKt(kc.Ctx.Pkg, pg.params)
	if pg.looped() {
		t += "?"
	}
	return fmt.Sprintf("mapOf(%s<%s>() to %s)", kc.Name("kotlin.reflect.typeOf"), t, navTypeVal(t))
}

// navTypeVal names the NavType declared for a params type.
func navTypeVal(t string) string {
	var b strings.Builder
	for _, r := range t {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return "__navType_" + b.String()
}

func (nav *androidNav) stackFor(n *ir.NodeInst) *navStackK {
	if nav == nil {
		return nil
	}
	for _, st := range nav.stacks {
		if st.node == n {
			return st
		}
	}
	return nil
}

// pageFor is the page a record names, and the stack holding it.
func (nav *androidNav) pageFor(pkg *ir.Package, e ir.Expr) (*navStackK, *navPageK) {
	lit, ok := e.(*ir.StructLit)
	if nav == nil || !ok || lit.Def.IsNil() {
		return nil, nil
	}
	id := recordID(lit)
	for _, st := range nav.stacks {
		for _, pg := range st.pages {
			if pg.record.Def.In(pkg) == lit.Def.In(pkg) && pg.id == id {
				return st, pg
			}
		}
	}
	return nil, nil
}

// renderNavLink draws this platform's Link, which sngl:ui/nav's link is here,
// as a button showing its text, whose click runs the link's own `@click` and
// then navigates the controller of the stack its page is in.
func (cc *irComposeContext) renderNavLink(n *ir.NodeInst) {
	st, pg := cc.nav.pageFor(cc.kc.Ctx.Pkg, n.Prop(ir.NavLinkTo))
	cc.line("%s(onClick = {", cc.kc.Name(ktButton))
	cc.indent++
	if h := codegen.NodeHandler(n, ir.NavLinkClick); h != nil && h.Func != nil {
		for _, stmt := range h.Func.Block {
			for _, l := range cc.kc.EvalStmt(stmt) {
				cc.line("%s", l)
			}
		}
	}
	if st != nil {
		params := n.Prop(ir.NavLinkParams)
		if lit, ok := params.(*ir.Literal); ok && lit.Type != nil && lit.Type.Kind == ir.TypeNull {
			params = nil
		}
		cc.line("%s", navigateTo(cc.kc.Ctx.Pkg, st.name+"__nav", pg, params, cc.kc.EvalExpr))
	}
	cc.indent--
	args := []string{"modifier = " + cc.nodeModifier(n, codegen.NodeProp(cc.kc.Ctx.Pkg, n, "modifier"), "")}
	for _, p := range []string{"colors", "shape"} {
		if v := codegen.NodeProp(cc.kc.Ctx.Pkg, n, p); v != nil {
			args = append(args, p+" = "+cc.kc.EvalExpr(v))
		}
	}
	cc.line("}, %s) {", strings.Join(args, ", "))
	cc.indent++
	text := `""`
	if t := n.Prop(ir.NavLinkText); t != nil {
		text = cc.kc.EvalExpr(t)
	}
	cc.line("%s(text = %s)", cc.kc.Name(ktText), text)
	cc.indent--
	cc.line("}")
}

// navigateTo is the navigation to pg, handed params or, where they are
// absent, the page's own -- which is its route's default.
func navigateTo(pkg *ir.Package, nav string, pg *navPageK, params ir.Expr, tr func(ir.Expr) string) string {
	var args []string
	if c := recordCopy(pg.record); len(c) > 0 {
		parts := make([]string, len(c))
		for i, e := range c {
			parts[i] = tr(e)
		}
		args = append(args, fmt.Sprintf("copy = listOf(%s).joinToString(\".\")", strings.Join(parts, ", ")))
	}
	if v := handedParams(params); v != nil {
		args = append(args, "params = "+tr(v))
	}
	return fmt.Sprintf("%s.navigate(%s(%s))", nav, pg.route(pkg), strings.Join(args, ", "))
}

// recordCopy is the indices a record literal's copy holds, none for a page
// written once.
func recordCopy(lit *ir.StructLit) []ir.Expr {
	if lit == nil {
		return nil
	}
	for _, f := range lit.Fields {
		if f.Name == "copy" {
			if l, ok := f.Value.(*ir.ListLit); ok {
				return l.Elems
			}
		}
	}
	return nil
}

// bindCopy writes the lines that bind each of the page's loops' variables
// from the route route names, and is the context they are bound in.
func (pg *navPageK) bindCopy(route string, kc *kotlin.KtIRContext, line func(string)) *kotlin.KtIRContext {
	line(fmt.Sprintf("val __c = %s.copy.split(\".\").map { it.toInt() }", route))
	for k, fs := range pg.loops {
		if fs.KeySym != nil {
			line(fmt.Sprintf("val %s = __c[%d]", fs.KeySym.Name, k))
			kc = kc.WithLocal(fs.KeySym.Name)
		}
		if fs.ValueSym != nil && fs.KeySym != nil {
			line(fmt.Sprintf("val %s = (%s).elementAt(%s)", fs.ValueSym.Name, kc.EvalExpr(fs.Iter), fs.KeySym.Name))
			kc = kc.WithLocal(fs.ValueSym.Name)
		}
	}
	return kc
}

// startValueKt is startValue spelled in Kotlin, or the search's result where
// it runs when the stack is composed.
func (st *navStackK) startValueKt(kc *kotlin.KtIRContext) string {
	if st.startSearch != nil {
		return st.name + "__start"
	}
	return kc.EvalExpr(st.startValue())
}

// startValue is the record of the page the stack starts at: the one the
// search found where it starts at a copy, or the page's own.
func (st *navStackK) startValue() ir.Expr {
	if st.startRecord != nil {
		return st.startRecord
	}
	return st.start.titled(st.start.node.Prop(ir.NavPageParams))
}

// handedParams is the params a `go` or a link passed, nil where it passed
// none: the absent argument is `null`, and a written one the promotion of a
// value into the option.
func handedParams(e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	if t := e.ExprType(); t != nil && t.Kind == ir.TypeNull {
		return nil
	}
	if conv, ok := e.(*ir.Conversion); ok && conv.Type != nil && conv.Type.Kind == ir.TypeOption {
		if t := conv.Operand.ExprType(); t != nil && t.Kind == ir.TypeNull {
			return nil
		}
		return conv.Operand
	}
	return e
}

// stackRef is the name a call reaches a stack's locals by, and the spelling
// of the receiver they hang off: bare inside the composable, and through the
// instance a test holds when the handle was reached through it (`c.pages`).
func stackRef(e ir.Expr, suffix string, t *ir.Type, tr func(ir.Expr) string) string {
	switch x := e.(type) {
	case *ir.Ident:
		return tr(&ir.Ident{Name: x.Name + suffix, Type: t})
	case *ir.Select:
		return tr(x.Operand) + "." + x.Field + suffix
	}
	return ""
}

// emitNavGo is `pages.go(page, params)`: a navigation to the page's route.
func emitNavGo(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
	if len(args) < 2 {
		return "", nil
	}
	lit, ok := args[1].(*ir.StructLit)
	if !ok || lit.Def.IsNil() {
		return "", nil
	}
	pg := &navPageK{record: lit, id: recordID(lit)}
	var params ir.Expr
	if len(args) > 2 {
		params = args[2]
	}
	nav := stackRef(args[0], "__nav", ir.NativeNamed("NavHostController"), tr)
	if nav == "" {
		return "", nil
	}
	return navigateTo(pkg, nav, pg, params, tr), nil
}

// emitNavBack is `pages.back()`: a pop, and nothing at the bottom, where the
// system back is the window's.
func emitNavBack(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
	if len(args) < 1 {
		return "", nil
	}
	nav := stackRef(args[0], "__nav", ir.NativeNamed("NavHostController"), tr)
	if nav == "" {
		return "", nil
	}
	return fmt.Sprintf("run { if (%s.previousBackStackEntry != null) %s.popBackStack() }", nav, nav), nil
}

// emitNavCanGoBack is `pages.canGoBack()`: whether the controller holds an
// entry under the one showing. A composable reads the entry state as well, so
// a navigation recomposes what reads it; a test asks the controller the state
// class holds.
func emitNavCanGoBack(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
	if len(args) < 1 {
		return "", nil
	}
	nav := stackRef(args[0], "__nav", ir.NativeNamed("NavHostController"), tr)
	if nav == "" {
		return "", nil
	}
	below := nav + ".previousBackStackEntry != null"
	if _, ok := args[0].(*ir.Ident); ok {
		entry := stackRef(args[0], "__entry", ir.NativeNamed("NavBackStackEntry"), tr)
		return fmt.Sprintf("(%s != null && %s)", entry, below), nil
	}
	return "(" + below + ")", nil
}

// emitNavCurrent is `pages.current`: the record of the entry showing.
func emitNavCurrent(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
	if len(args) < 1 {
		return "", nil
	}
	if ref := stackRef(args[0], "__current", currentType(pkg, args[0]), tr); ref != "" {
		return ref, nil
	}
	return "", nil
}

// constUnder reports whether e is a constant once the variables of the loops
// around it are bound: a copy's record and params are read back from its
// route, where those variables are rebound by index.
func constUnder(pkg *ir.Package, e ir.Expr, loops []*ir.For) bool {
	if e == nil {
		return false
	}
	bound := map[ir.Symbol]bool{}
	for _, fs := range loops {
		if fs.KeySym != nil {
			bound[fs.KeySym] = true
		}
		if fs.ValueSym != nil {
			bound[fs.ValueSym] = true
		}
	}
	holder := &ir.Return{Value: ir.CloneExprSharingDecls(e)}
	_ = ir.RewriteExprs(holder, func(x ir.Expr) (ir.Expr, error) {
		if id, ok := x.(*ir.Ident); ok && bound[id.Sym.In(pkg)] {
			return &ir.Literal{Type: id.Type, Value: "0"}, ir.SkipDir
		}
		return x, nil
	})
	return ir.IsConst(holder.Value)
}

// currentType is what a stack's `current` reads: a value of the page family,
// at the type its handle binds.
func currentType(pkg *ir.Package, stack ir.Expr) *ir.Type {
	t := stack.ExprType()
	comp, _ := t.Decl.In(pkg).(*ir.Component)
	fn := comp.MethodByIntrinsic("nav.current")
	if fn == nil || fn.Return == nil {
		return nil
	}
	bindings := map[string]*ir.Type{}
	for i, tp := range comp.TypeParams {
		if i < len(t.Elems) {
			bindings[tp.Name] = t.Elems[i]
		}
	}
	return fn.Return.Substitute(bindings)
}
