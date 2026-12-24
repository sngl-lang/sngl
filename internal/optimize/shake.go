package optimize

import (
	"log/slog"
	"path"
	"slices"
	"strings"
	"unicode"

	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// shakeUnused removes consts, vars, functions, structs, and enums that are
// not reachable from roots (components, windows, timers, outputs, tests).
//
// documents says the target writes each window out one document at a time
// (Documents), unrolling its view loops against the consts they walk. A const
// only such a loop reads is then a value the build needs and the output does
// not, and it moves to pkg.BuildConsts: kept as a declaration, it held the
// struct it was a list of alive with it, and every page wrote a constructor
// for a type nothing built.
func shakeUnused(pkg *ir.Package, documents bool) error {
	used, build := collectUsedSymbols(pkg, documents, nil)

	var consts, buildConsts []*ir.Var
	for _, c := range slices.Concat(pkg.Consts, pkg.BuildConsts) {
		switch {
		case used[c]:
			consts = append(consts, c)
		case build[c]:
			buildConsts = append(buildConsts, c)
		default:
			slog.Debug("shaken: var", "name", c.Name, "const", true)
		}
	}
	pkg.Consts, pkg.BuildConsts = consts, buildConsts
	pkg.Vars = filterVars(pkg.Vars, used)
	pkg.Funcs = filterFuncs(pkg.Funcs, used)
	dropDetachedHandlers(pkg)
	lower.DropUnreadMerges(pkg)
	pkg.Structs = filterStructs(pkg.Structs, used)
	pkg.Enums = filterEnums(pkg.Enums, used)
	return promoteForeignStructs(pkg)
}

// dropDetachedHandlers removes each handler passDeclarative promoted to a
// func whose node a later fold removed: the AttachHandler naming it went with
// the branch, so nothing attaches it, and emitted it names a widget no build
// creates. A branch decided only once components are inlined is how that
// happens -- `sngl:ui/markup`'s listItem renders its checkbox under
// `if task == Task.none`, whose operands meet as constants after the splice.
//
// Asked of the package's funcs and every component's, because a root
// component keeps its own, and only of promoted handlers: every other
// synthesized func is reached through scaffolding this walk cannot read.
func dropDetachedHandlers(pkg *ir.Package) {
	handler := func(f *ir.Func) bool { return f != nil && f.Lowered.Node != "" }
	if !slices.ContainsFunc(pkg.Funcs, handler) && !slices.ContainsFunc(pkg.Components, func(c *ir.Component) bool {
		return c != nil && slices.ContainsFunc(c.Funcs, handler)
	}) {
		return
	}
	named := map[*ir.Func]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			if f, ok := id.Sym.In(pkg).(*ir.Func); ok {
				named[f] = true
			}
		}
		return nil
	})
	keep := func(fs []*ir.Func) []*ir.Func {
		return slices.DeleteFunc(fs, func(f *ir.Func) bool {
			return handler(f) && !named[f]
		})
	}
	pkg.Funcs = keep(pkg.Funcs)
	for _, c := range pkg.Components {
		if c != nil {
			c.Funcs = keep(c.Funcs)
		}
	}
}

// bodyTypes is each type the bodies of a build name with no declaration
// beside them saying so.
type bodyTypes struct{ iters, records, held []*ir.Type }

func spelledTypes(pkg *ir.Package) bodyTypes {
	var out bodyTypes
	// A data component's record (Component.Data) is built at each call site,
	// where nothing else may name its type, and a literal spells it -- the
	// record's, or a list's of none: a table given no rows lowers them to an
	// empty `[]TableRow__record{}` and a lambda mapping each, which named a
	// record nothing declared.
	record := func(t *ir.Type) {
		if t.Any(func(t *ir.Type) bool {
			sd, ok := t.Decl.In(pkg).(*ir.StructDef)
			return ok && sd != nil && sd.RecordOf.In(pkg) != nil
		}) {
			out.records = append(out.records, t)
		}
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.For:
			if x.Iter != nil && !namesBuiltinStruct(pkg, x.Iter.ExprType()) {
				out.iters = append(out.iters, x.Iter.ExprType())
			}
		case *ir.StructLit:
			// SettleNames names only a struct the package lists, so an
			// anonymous one a library declares joins them.
			if def := x.Def.In(pkg); def != nil && (def.RecordOf.In(pkg) != nil || def.Anon && def.Name != "") {
				out.records = append(out.records, &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(def)})
			}
		case *ir.ListLit:
			record(x.Type)
		case *ir.Lambda:
			record(x.Type)
		case *ir.Call:
			// A C function answering a held value is read back as the struct
			// it held, which a Go program asserts by name, though the value
			// is only compared with null: gtk4's `_imageSourceOf(child) ==
			// null`, inlined into the box's append, left
			// `h.(_ImageSourceState)` in a program with no image and nothing
			// else naming it.
			if fn := x.Func.In(pkg); fn != nil && fn.ReturnCAlias.IsCHeld() && !namesBuiltinStruct(pkg, fn.Return) {
				out.held = append(out.held, fn.Return)
			}
		}
		return nil
	})
	return out
}

// promoteForeignStructs adds a library package's struct to this package's list
// when a surviving function's signature names it, or a value the program
// stores is one (storedStructTypes).
//
// Every backend emits its type declarations from pkg.Structs, which holds the
// program's own -- so a struct another package declares has no declaration in
// the output, and `shapes.Point` in a promoted helper's signature arrived in
// the generated Go as the undefined type `Point`.
//
// Here rather than in the lowering that promotes the functions, because only
// after the filters above is it known which of them survive: a helper that was
// inlined into its caller and then shaken leaves a signature nobody writes,
// and promoting its types added a declaration nothing referenced.
//
// Not every literal. A struct a body merely *builds* needs no declaration in a
// language whose literals carry none, and reaching every literal pulled in
// `ui.Style` -- named by every program -- which html then emitted a
// constructor for.
//
// A foreign struct is skipped: it *is* a host type, and a declaration for it
// would shadow the thing it names.
func promoteForeignStructs(pkg *ir.Package) error {
	have := map[*ir.StructDef]bool{}
	haveDecl := map[string]bool{}
	byName := map[string]*ir.StructDef{}
	for _, sd := range pkg.Structs {
		have[sd] = true
		// A directory package's struct is among the program's own already,
		// and one named like the program's was written into one Go file
		// beside it, twice.
		// The merge leaves both with no path, so the declarations are told
		// apart by what was written. A body's own type is renamed for its
		// body later, and two bodies may each declare one.
		if other, clash := byName[sd.Name]; clash && other.AST != nil && sd.AST != nil && other.AST != sd.AST && sd.Foreign.Name == "" && other.Foreign.Name == "" && sd.BodyOwner == "" && other.BodyOwner == "" {
			return ir.Decline("", "%s: struct %q is declared again at %s, and this build declares both in one file -- rename one of them",
				sd.AST.Pos, sd.Name, other.AST.Pos)
		}
		byName[sd.Name] = sd
		if sd.PkgPath() != "" {
			haveDecl[declKey(sd)] = true
		}
	}
	var added []*ir.StructDef
	haveEnum := map[*ir.EnumDef]bool{}
	for _, ed := range pkg.Enums {
		haveEnum[ed] = true
	}
	var addedEnums []*ir.EnumDef
	haveUnit := map[*ir.UnitDef]bool{}
	for _, ud := range pkg.Units {
		haveUnit[ud] = true
	}
	var addedUnits []*ir.UnitDef
	var want func(t *ir.Type)
	// A payload enum's declaration names what each member carries, as a
	// struct's names its fields: `async.Result[http.Response]` is a Go
	// struct of a `Response` and a `Failure`, which nothing else declared
	// where nothing held either.
	wantPayloads := func(ed *ir.EnumDef) {
		for _, m := range ed.Members {
			if m.Payload != nil && !namesBuiltinStruct(pkg, m.Payload) {
				want(m.Payload)
			}
		}
	}
	want = func(t *ir.Type) {
		// A list, option or map of a library struct names the struct as much
		// as a parameter of it does.
		if t != nil && (t.Kind == ir.TypeList || t.Kind == ir.TypeOption || t.Kind == ir.TypeMap || t.Kind == ir.TypeIter) {
			for _, el := range t.Elems {
				want(el)
			}
			return
		}
		// And so does a function's: sngl:http's answer is a
		// `func(r Request) option[Response]`, which a test hands in.
		if t != nil && t.Kind == ir.TypeFunc && t.Sig != nil {
			for _, p := range t.Sig.Params {
				if p != nil && !namesBuiltinStruct(pkg, p.Type) {
					want(p.Type)
				}
			}
			if !namesBuiltinStruct(pkg, t.Sig.Return) {
				want(t.Sig.Return)
			}
			return
		}
		// A unit is a type of its own on a target that declares one, as
		// Go's `Measurement` is, which a ui.Style's fields name.
		if t != nil && t.Kind == ir.TypeUnit {
			if ud, ok := t.Decl.In(pkg).(*ir.UnitDef); ok && ud != nil && !haveUnit[ud] && ud.PkgPath() != "" && ud.Builtin == "" {
				haveUnit[ud] = true
				addedUnits = append(addedUnits, ud)
			}
			return
		}
		if t != nil && t.Kind == ir.TypeEnum {
			// Kotlin emits an enum as a class of its own, so a helper taking
			// `markup.Token` named a type the file never declared.
			if ed, ok := t.Decl.In(pkg).(*ir.EnumDef); ok && ed != nil && !haveEnum[ed] && ed.PkgPath() != "" && ed.Foreign.Name == "" {
				haveEnum[ed] = true
				addedEnums = append(addedEnums, ed)
				wantPayloads(ed)
			}
			return
		}
		if t == nil || t.Kind != ir.TypeStruct {
			return
		}
		sd, ok := t.Decl.In(pkg).(*ir.StructDef)
		if !ok || sd == nil || have[sd] || sd.PkgPath() == "" || sd.Foreign.Name != "" {
			return
		}
		have[sd] = true
		// A declaration is its package and name (sameDecl): a copy of one
		// reached through another path is the same struct, declared once.
		if haveDecl[declKey(sd)] {
			return
		}
		haveDecl[declKey(sd)] = true
		added = append(added, sd)
		// A promoted struct's declaration names its fields' types, which
		// have to be declared beside it: `_Item` holds `list[_Block]`. A
		// builtin kind's (`color`) is each backend's own to spell.
		for _, f := range sd.Fields {
			if !namesBuiltinStruct(pkg, f.Type) {
				want(f.Type)
			}
		}
	}
	// A loop a target runs holds its iterable as a value, and a Go literal
	// spells its type: `for b := range []_Block{…}` is md.document's on
	// bubbletea. It used to be declared only because a helper's signature
	// happened to name it.
	// After lowering such a loop may stand in a render slot's func rather than
	// a view, so every loop is asked.
	bodies := spelledTypes(pkg)
	for _, t := range bodies.iters {
		want(t)
	}
	// A component built at run time takes what its body read as props, and its
	// constructor spells each one's type as a signature does.
	for _, c := range pkg.Components {
		if c != nil && ir.RuntimeInstance(pkg, c) {
			for p := range c.ValueProps() {
				if !namesBuiltinStruct(pkg, p.Holds()) {
					want(p.Holds())
				}
			}
		}
	}
	for _, ctx := range pkg.Contexts {
		if ctx != nil && !namesBuiltinStruct(pkg, ctx.Typ) {
			want(ctx.Typ)
		}
	}
	for _, fn := range pkg.Funcs {
		if fn == nil {
			continue
		}
		for _, p := range fn.Params {
			if !namesBuiltinStruct(pkg, p.Type) {
				want(p.Type)
			}
		}
		if !namesBuiltinStruct(pkg, fn.Return) {
			want(fn.Return)
		}
	}
	for _, t := range bodies.records {
		want(t)
	}
	for _, t := range storedStructTypes(pkg) {
		want(t)
	}
	for _, t := range bodies.held {
		want(t)
	}
	for _, ed := range pkg.Enums {
		if ed != nil && ed.Foreign.Name == "" {
			wantPayloads(ed)
		}
	}
	for _, t := range handlerPayloadTypes(pkg) {
		// sngl:builtin's `error`, an @error handler's, is each backend's own
		// to spell.
		if sd, ok := t.Decl.In(pkg).(*ir.StructDef); ok && sd != nil && sd.Builtin == ir.BuiltinNone && sd.PkgPath() != "sngl:builtin" {
			want(t)
		}
	}
	// Promotion is keyed by declaration and every backend emits by name, so a
	// promoted library type whose name the program also declares would be a
	// second `type Point struct` in one file -- Go refuses it, and JS takes
	// whichever came last. The library's is renamed on the build's copy,
	// taking its package's last segment (gtk4's Look is Look__gtk4 beside the
	// program's), since nothing outside the build names it. The program's own,
	// or a directory's, keeps its name: it is the author's, and the one a test
	// or a host reads it by. Of two library types the later package's is
	// renamed (draw.Style is Style__draw beside ui.Style), so the pair is the
	// same whichever was promoted first. Structs, enums and units are one
	// namespace: a program's `unit measurement` beside sngl:ui's had Go
	// declare `Measurement` twice.
	taken := map[string]*ir.DeclInfo{}
	for _, sd := range pkg.Structs {
		taken[sd.Name] = &sd.DeclInfo
	}
	for _, ed := range pkg.Enums {
		taken[ed.Name] = &ed.DeclInfo
	}
	for _, ud := range pkg.Units {
		taken[ud.Name] = &ud.DeclInfo
	}
	claim := func(d *ir.DeclInfo, kind string) (bool, error) {
		other, clash := taken[d.Name]
		if !clash {
			taken[d.Name] = d
			return false, nil
		}
		later, kept := d, other
		if fromLibrary(other) && (!fromLibrary(d) || other.PkgPath() > d.PkgPath()) {
			later, kept = other, d
		}
		if !fromLibrary(later) {
			return false, ir.Decline("", "%s declares %s %q and so does %s, which this build has to declare and cannot rename -- rename the local one",
				pkgLabel(other.PkgPath()), kind, d.Name, pkgLabel(d.PkgPath()))
		}
		_, rest, _ := strings.Cut(later.PkgPath(), ":")
		name := d.Name + "__" + strings.Map(identRune, path.Base(rest))
		if _, clash := taken[name]; clash {
			return false, ir.Decline("", "%s declares %s %q and so does %s, which this build has to declare as %q, a name %s takes too -- rename the local one",
				pkgLabel(other.PkgPath()), kind, d.Name, pkgLabel(d.PkgPath()), name, pkgLabel(taken[name].PkgPath()))
		}
		taken[d.Name], taken[name] = kept, later
		later.Name = name
		return true, nil
	}
	canon := map[string]*ir.StructDef{}
	for _, sd := range added {
		canon[declKey(sd)] = sd
	}
	renamed := false
	for _, sd := range added {
		r, err := claim(&sd.DeclInfo, "struct")
		if err != nil {
			return err
		}
		renamed = renamed || r
	}
	// Either of two that clash may be the one renamed, so each enum and unit
	// takes its copy before any name is claimed.
	spelled := map[string]int{}
	for name := range taken {
		spelled[name]++
	}
	for _, ed := range addedEnums {
		spelled[ed.Name]++
	}
	for _, ud := range addedUnits {
		spelled[ud.Name]++
	}
	for i, ed := range addedEnums {
		if spelled[ed.Name] > 1 {
			addedEnums[i] = ir.Of(pkg, ed)
		}
	}
	for i, ud := range addedUnits {
		if spelled[ud.Name] > 1 {
			addedUnits[i] = ir.Of(pkg, ud)
		}
	}
	for _, ed := range addedEnums {
		if _, err := claim(&ed.DeclInfo, "enum"); err != nil {
			return err
		}
	}
	for _, ud := range addedUnits {
		if _, err := claim(&ud.DeclInfo, "unit"); err != nil {
			return err
		}
	}
	pkg.Structs = append(pkg.Structs, added...)
	pkg.Enums = append(pkg.Enums, addedEnums...)
	pkg.Units = append(pkg.Units, addedUnits...)
	if renamed {
		canonicalStructs(pkg, canon)
	}
	return nil
}

// canonicalStructs points every type in pkg naming a copy of a promoted
// library struct at the copy the build declares, canon's, keyed by the
// declaration's package and its name before any rename. A declaration is
// reached through more than one copy -- a library function the build did not
// clone holds the frozen original -- and a rename reaches only the one it
// writes: gtk4's `_LookState` held the frozen `Look`, so C kept a `Look` beside
// `Look__gtk4` and Go compared one with the other. A canon that is the frozen
// original is first swapped for a copy the build owns, since its fields are
// what the rewrite has to reach.
func canonicalStructs(pkg *ir.Package, canon map[string]*ir.StructDef) {
	for i, sd := range pkg.Structs {
		key := declKey(sd)
		if !sd.Frozen || canon[key] != sd {
			continue
		}
		cp := *sd
		cp.Frozen = false
		cp.Fields = make([]*ir.StructField, len(sd.Fields))
		for j, f := range sd.Fields {
			fc := *f
			fc.Default = ir.CloneExprSharingDecls(f.Default)
			cp.Fields[j] = &fc
		}
		canon[key], pkg.Structs[i] = &cp, &cp
	}
	var swap func(t *ir.Type) *ir.Type
	swap = func(t *ir.Type) *ir.Type {
		if t == nil {
			return nil
		}
		t = t.MapChildren(swap)
		sd, ok := t.Decl.In(pkg).(*ir.StructDef)
		if !ok || sd == nil || t.Kind != ir.TypeStruct || sd.PkgPath() == "" {
			return t
		}
		if c := canon[declKey(sd)]; c != nil && c != sd {
			cp := *t
			cp.Decl = ir.SymRef(c)
			return &cp
		}
		return t
	}
	ir.RewriteTypes(pkg, swap)
}

// namesBuiltinStruct reports whether t is, or holds, a struct of a builtin
// kind -- `color`, `date` -- which each backend spells itself.
func namesBuiltinStruct(pkg *ir.Package, t *ir.Type) bool {
	for t != nil {
		switch t.Kind {
		case ir.TypeList, ir.TypeOption, ir.TypeIter:
			if len(t.Elems) == 0 {
				return false
			}
			t = t.Elems[0]
			continue
		case ir.TypeMap:
			if len(t.Elems) < 2 {
				return false
			}
			t = t.Elems[1]
			continue
		case ir.TypeStruct:
			sd, ok := t.Decl.In(pkg).(*ir.StructDef)
			return ok && sd != nil && sd.Builtin != ir.BuiltinNone
		}
		return false
	}
	return false
}

// storedStructTypes is every library struct a value the program holds is
// declared by: the type of each var and local -- the temp NoTernary makes of a
// ternary is one -- with the structs its fields and elements hold. A literal alone needs no declaration, since each target consumes it
// where it is written. sngl:builtin's structs and the builtin kinds are each
// backend's own to spell, and an enum is left out because Kotlin names
// Compose's own FontWeight and TextAlign where SNGL's would collide.
func storedStructTypes(pkg *ir.Package) []*ir.Type {
	var out []*ir.Type
	seen := map[*ir.StructDef]bool{}
	var add func(t *ir.Type)
	add = func(t *ir.Type) {
		if t == nil {
			return
		}
		for _, e := range t.Elems {
			add(e)
		}
		sd, ok := t.Decl.In(pkg).(*ir.StructDef)
		if t.Kind != ir.TypeStruct || !ok || sd == nil || sd.PkgPath() == "" || sd.PkgPath() == "sngl:builtin" || sd.Builtin != ir.BuiltinNone || seen[sd] {
			return
		}
		seen[sd] = true
		out = append(out, t)
		for _, f := range sd.Fields {
			add(f.Type)
		}
	}
	visit := func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok {
			add(lv.Type)
		}
		return nil
	}
	for _, v := range pkg.Vars {
		add(v.Type)
	}
	for _, o := range ir.Owners(pkg) {
		for _, v := range o.Vars {
			add(v.Type)
		}
		_ = ir.Walk(*o.Body, visit)
		for _, f := range o.Funcs {
			_ = ir.Walk(f.Block, visit)
		}
	}
	return out
}

// handlerPayloadTypes is the type of every parameter of an event handler the
// program writes and of every argument a test hands an event trigger. A
// backend that keeps the handler's parameter declares it by that type, and a
// test's trigger constructs one -- a boundary's `@error(e error)` is the
// library struct a handler is handed.
func handlerPayloadTypes(pkg *ir.Package) []*ir.Type {
	var out []*ir.Type
	visit := func(n ir.Node) error {
		switch v := n.(type) {
		case *ir.NodeInst:
			// A node a `#id` names gets a test invoker per event it
			// declares, whether or not the program subscribes. The emitters
			// prune what nothing reads.
			if v.Component.In(pkg) != nil && v.Handle != nil {
				for e := range v.Component.In(pkg).Events() {
					for _, p := range e.Params() {
						out = append(out, p.Type)
					}
				}
			}
			for h := range v.Handlers() {
				if !h.Func().Synthesized {
					for _, p := range h.Func().Params {
						out = append(out, p.Type)
					}
				}
			}
		case *ir.Lambda:
			// A closure's parameter is in its signature, which a Go func
			// type spells: a handler lifted out of a component built at run
			// time travels in as one.
			if v.Func != nil {
				for _, p := range v.Func.Params {
					out = append(out, p.Type)
				}
			}
		case *ir.Call:
			if v.Event != "" {
				for _, a := range v.Args {
					out = append(out, a.Value.ExprType())
				}
			}
			// A test picking a record -- a window's menu entry -- on a
			// target that draws nothing for it runs the record's own
			// handler, off records the test builds.
			if field, ok := v.Callee.(*ir.Select); ok {
				if t := field.Operand.ExprType(); t != nil && t.Kind == ir.TypeStruct {
					if sd, ok := t.Decl.In(pkg).(*ir.StructDef); ok && sd.RecordOf.In(pkg) != nil {
						out = append(out, t)
					}
				}
			}
		}
		return nil
	}
	for _, o := range ir.Owners(pkg) {
		_ = ir.Walk(*o.Body, visit)
	}
	// And an event a component the package holds declares, since an
	// instance record's constructor and setters name its type.
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		for e := range c.Events() {
			for _, p := range e.Params() {
				out = append(out, p.Type)
			}
		}
	}
	for _, fn := range pkg.Funcs {
		if fn != nil && fn.IsTest {
			_ = ir.Walk(fn.Block, visit)
		}
	}
	return out
}

// pkgLabel names a package in a diagnostic. `StructDef.Pkg` already carries
// the `sngl:` prefix for a library declaration and is empty for the program's
// own.
func pkgLabel(pkg string) string {
	if pkg == "" {
		return "this program"
	}
	return pkg
}

func filterVars(vars []*ir.Var, used map[ir.Symbol]bool) []*ir.Var {
	var out []*ir.Var
	for _, v := range vars {
		if used[v] {
			out = append(out, v)
		} else {
			slog.Debug("shaken: var", "name", v.Name, "const", v.IsConst)
		}
	}
	return out
}

func filterFuncs(funcs []*ir.Func, used map[ir.Symbol]bool) []*ir.Func {
	var out []*ir.Func
	for _, f := range funcs {
		// A synthesized func is the lowering's, and what calls it is usually
		// the platform's own scaffolding rather than IR this walk can read --
		// a focus helper called from the Model's key handling, a slot render
		// called from a factory. It used to be rooted by sitting in a window's
		// Funcs; the window owns nothing now, so the flag is what says it.
		if used[f] || f.IsTest || f.Synthesized || f.KtOverride != "" {
			out = append(out, f)
		} else {
			slog.Debug("shaken: func", "name", f.Name)
		}
	}
	return out
}

func filterStructs(structs []*ir.StructDef, used map[ir.Symbol]bool) []*ir.StructDef {
	var out []*ir.StructDef
	for _, s := range structs {
		if used[s] {
			out = append(out, s)
		} else {
			slog.Debug("shaken: struct", "name", s.Name)
		}
	}
	return out
}

func filterEnums(enums []*ir.EnumDef, used map[ir.Symbol]bool) []*ir.EnumDef {
	var out []*ir.EnumDef
	for _, e := range enums {
		if used[e] {
			out = append(out, e)
		} else {
			slog.Debug("shaken: enum", "name", e.Name)
		}
	}
	return out
}

// collectUsedSymbols finds all symbols transitively reachable from roots, and
// with documents the consts and structs reachable only from a view loop's
// head or a view `if`'s condition, which Documents folds away. With held, a
// function reaches only what it can run while the types held knows of are the
// only ones C holds.
func collectUsedSymbols(pkg *ir.Package, documents bool, held *heldTypes) (used, build map[ir.Symbol]bool) {
	used = make(map[ir.Symbol]bool)
	build = make(map[ir.Symbol]bool)
	var walk, buildWalk func(ir.Symbol)
	view := func(stmts []ir.Stmt) {
		walkStmts(pkg, stmts, used, walk)
	}
	if documents {
		view = func(stmts []ir.Stmt) {
			walkViewStmts(pkg, stmts, walk, buildWalk)
		}
	}
	// Only a const and the types it is built of: a func or a var a loop head
	// names may still be called when the loop is not one Documents can fold,
	// and lowering turns a loop over state into a render func that reads it.
	buildWalk = func(sym ir.Symbol) {
		if sym == nil || used[sym] || build[sym] {
			return
		}
		switch s := sym.(type) {
		case *ir.Var:
			if !s.IsConst {
				walk(sym)
				return
			}
			build[sym] = true
			walkType(pkg, s.Type, used, buildWalk)
			walkExpr(pkg, s.Init, used, buildWalk)
		case *ir.StructDef:
			build[sym] = true
			for _, f := range s.Fields {
				walkType(pkg, f.Type, used, buildWalk)
				walkExpr(pkg, f.Default, used, buildWalk)
			}
		default:
			walk(sym)
		}
	}

	visit := nameVisitor(pkg, func(sym ir.Symbol) { walk(sym) })
	expr := func(e ir.Expr) {
		if e != nil {
			_ = ir.Walk(e, visit)
		}
	}
	ran := nameVisitor(pkg, func(sym ir.Symbol) {
		if c, ok := sym.(calledFunc); ok {
			sym = ranFunc{c.Func.In(pkg)}
		}
		walk(sym)
	})

	walk = func(sym ir.Symbol) {
		switch s := sym.(type) {
		case calledFunc:
			if held != nil {
				held.called(held.outside, s.Call)
			}
			sym = s.Func.In(pkg)
		case ranFunc:
			sym = s.Func
		case *ir.Func:
			if held != nil {
				held.release(s)
			}
		}
		if sym == nil || used[sym] {
			return
		}
		used[sym] = true

		switch s := sym.(type) {
		case *ir.Var:
			// Walk the declared type: a struct/enum referenced only as a
			// type (e.g. `var x option[User] = null`) must stay reachable,
			// or the shaker prunes its definition while codegen still emits
			// the type reference → "undefined: User".
			walkType(pkg, s.Type, used, walk)
			expr(s.Init)
		case *ir.Func:
			if held != nil {
				held.live(s, ran)
			} else {
				_ = ir.Walk(s.Block, visit)
			}
			for _, p := range s.Params {
				walkType(pkg, p.Type, used, walk)
				if p.Default != nil {
					expr(p.Default)
				}
			}
			walkType(pkg, s.Return, used, walk)
		case *ir.StructDef:
			for _, f := range s.Fields {
				walkType(pkg, f.Type, used, walk)
				if f.Default != nil {
					expr(f.Default)
				}
			}
			// Lowering calls it wherever a value of the struct is let go of,
			// and nothing before that names it.
			if s.Release != nil {
				walk(s.Release)
			}
			if s.Retain != nil {
				walk(s.Retain)
			}
		case *ir.EnumDef:
			for _, m := range s.Members {
				// A payload enum's declaration names what each member
				// carries: Go's `Result__Response` holds a `Response`
				// and a `Failure`, which nothing else may name.
				walkType(pkg, m.Payload, used, walk)
				if m.Value != nil {
					expr(m.Value)
				}
			}
		case *ir.Context:
			// A read of the context is a read of its default wherever nothing
			// provides one, and the lowering writes the default there after
			// this walk has run: unwalked, `component var t = initial` left `initial`
			// shaken and every Go target and android naming it undeclared.
			walkType(pkg, s.Typ, used, walk)
			expr(s.Default)
		case componentType:
			for _, p := range s.Props {
				walkType(pkg, p.Type, used, walk)
			}
		case *ir.Component:
			for p := range s.ValueProps() {
				walkType(pkg, p.Type, used, walk)
				if p.Default != nil {
					expr(p.Default)
				}
			}
			for _, v := range s.Vars {
				walk(v)
			}
			for _, f := range s.Funcs {
				walk(f)
			}
			if s.Name == pkg.RootComponent {
				view(s.Stmts)
			} else {
				_ = ir.Walk(s.Stmts, visit)
			}
		}
	}

	// Roots: the package body, components, windows, timers, outputs, test
	// functions. The package body is a root like a window's: it is rendered,
	// so what it reads is used. Left out, a top-level `var` looked unread and
	// was shaken away while the body kept referring to it.
	view(pkg.Body)
	for _, comp := range pkg.Components {
		walk(comp)
	}
	// Test functions are roots, and so is every synthesized func, which
	// filterFuncs keeps whether or not anything names it: kept and not
	// walked, a focus helper outlived the __focusID it reads.
	// So is a func a host method runs (`#[kt.override]`): the platform
	// writes the call from its scaffolding, and nothing in the IR makes it.
	for _, f := range pkg.Funcs {
		if f.IsTest || f.Synthesized || f.KtOverride != "" {
			walk(f)
		}
	}
	// And a class component's self var (`#[kt.self]`), which is how a
	// platform finds the class to declare: a reached class component is the
	// class the manifest names whether or not anything reads its self -- an
	// activity whose self nothing but its own `host(self)` reads, a service
	// whose self nothing reads at all -- and shaken, the build declared none.
	for _, v := range pkg.Vars {
		if v.SelfOf != nil {
			walk(v)
		}
	}
	// The entry points the lowering left for a platform to call. Nothing in
	// the IR calls any of them -- each platform emits the call from its own
	// scaffolding, off these same fields -- so the reference the package
	// holds is the only one there is, and walking it is what keeps what the
	// body calls alive too: the per-effect `__effectN_teardown`, the updaters
	// a settle re-runs.
	//
	// They reach this walk at all only because Optimize runs a second time
	// after Lower, which is where they are synthesized; before that they
	// survived by sitting in a window's Funcs, and in pkg.Funcs they are
	// filtered like anything else nothing names. Teardown was rooted on its
	// own and the others were not, so a settle handler was shaken while a
	// platform's subscription still named it.
	//
	// Guarded rather than handed straight to walk: a nil *ir.Func in an
	// ir.Symbol is not a nil interface, so the `sym == nil` gate at the top
	// lets it through to the *ir.Func arm and the field read panics.
	for _, fn := range pkg.EntryPoints() {
		walk(fn)
	}

	return used, build
}

func walkFunc(pkg *ir.Package, f *ir.Func, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	if f == nil {
		return
	}
	walkStmts(pkg, f.Block, used, walk)
}

func walkStmts(pkg *ir.Package, stmts []ir.Stmt, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	walkNames(pkg, stmts, walk)
}

func walkStmt(pkg *ir.Package, s ir.Stmt, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	if s == nil {
		return
	}
	walkNames(pkg, s, walk)
}

func walkExpr(pkg *ir.Package, e ir.Expr, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	if e == nil {
		return
	}
	walkNames(pkg, e, walk)
}

// walkNames hands walk every declaration root names. ir.Walk reaches every
// statement and expression below it -- a call's callee and @error, a lambda's
// body, a node's key, ref and nav record -- and the visit adds what the walk
// does not follow because root refers to it rather than owning it: a call's
// declaration, an ident's symbol, a literal's struct, a closure's body, a
// catch block's handler, a node's component, and the types a local or a
// node's route parameters name. A hand-written descent here missed a node's
// record and start, which a stack's lowering leaves the page's values in.
//
// A record an intrinsic reads by field name (ir.RecordArg) names no
// declaration: every language spells it as its runtime's map, from the
// literal's fields.
func walkNames(pkg *ir.Package, root any, walk func(ir.Symbol)) {
	_ = ir.Walk(root, nameVisitor(pkg, walk))
}

func nameVisitor(pkg *ir.Package, walk func(ir.Symbol)) func(ir.Node) error {
	var records map[*ir.StructLit]bool
	return func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Sym.In(pkg) != nil {
				walk(x.Sym.In(pkg))
			}
		case *ir.Call:
			if x.Func.In(pkg) != nil {
				walk(calledFunc{x})
			}
			if i := ir.RecordArg(x.Func.In(pkg)); i >= 0 && i < len(x.Args) {
				if lit, ok := x.Args[i].Value.(*ir.StructLit); ok {
					if records == nil {
						records = map[*ir.StructLit]bool{}
					}
					records[lit] = true
				}
			}
		case *ir.StructLit:
			if x.Def.In(pkg) != nil && !records[x] {
				walk(x.Def.In(pkg))
			}
		case *ir.ContextRead:
			if x.Ref.In(pkg) != nil {
				walk(x.Ref.In(pkg))
			}
		case *ir.Closure:
			// The lifted function is the program's, emitted beside it: the
			// closure is what names it.
			walk(x.Func.In(pkg))
		case *ir.LocalVar:
			walkType(pkg, x.Type, nil, walk)
		case *ir.ListLit:
			// An empty one spells its element type and names nothing else.
			walkType(pkg, x.Type, nil, walk)
		case *ir.MapLitIR:
			walkType(pkg, x.Type, nil, walk)
		case *ir.If:
			// A catch block renders its handler where it stands, so what the
			// handler names is used here whether or not its owner survived.
			if x.Catch != nil {
				walkStmts(pkg, x.Catch.Block, nil, walk)
			}
		case *ir.NodeInst:
			walkNodeRefs(pkg, x, walk)
		}
		return nil
	}
}

// calledFunc is a function named by a call of it, and ranFunc one by a call
// whose arguments are read already. Each holds one pointer, which an interface
// holds without allocating.
type (
	calledFunc struct{ *ir.Call }
	ranFunc    struct{ *ir.Func }
)

func (c calledFunc) SymName() string   { return c.QualifiedName() }
func (c calledFunc) SymType() *ir.Type { return c.Type }

// componentType is a component named as a type -- a node handle's, a
// parameter's -- which uses its props and not its body: what instantiates the
// component walks that.
type componentType struct{ *ir.Component }

func walkType(pkg *ir.Package, t *ir.Type, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	if t == nil {
		return
	}
	switch d := t.Decl.In(pkg).(type) {
	case nil:
	case *ir.Component:
		walk(componentType{d})
	default:
		walk(d)
	}
	for _, elem := range t.Elems {
		walkType(pkg, elem, used, walk)
	}
	if t.Sig != nil {
		for _, p := range t.Sig.Params {
			walkType(pkg, p.Type, used, walk)
		}
		walkType(pkg, t.Sig.Return, used, walk)
	}
}

// walkViewStmts is walkStmts over a view Documents will unroll: a loop's head
// and a condition are folded against the loop variables there, so the consts
// they read are the build's rather than the page's.
func walkViewStmts(pkg *ir.Package, stmts []ir.Stmt, walk, buildWalk func(ir.Symbol)) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			walkNode(pkg, n, nil, walk)
			walkViewStmts(pkg, n.Children, walk, buildWalk)
			walkSlots(pkg, n.Slots, nil, walk)
		case *ir.If:
			walkExpr(pkg, n.Cond, nil, buildWalk)
			walkViewStmts(pkg, n.Body, walk, buildWalk)
			walkViewStmts(pkg, n.Else, walk, buildWalk)
		case *ir.Match:
			walkExpr(pkg, n.Subject, nil, buildWalk)
			for _, arm := range n.Arms {
				for _, p := range arm.Patterns {
					walkExpr(pkg, p, nil, buildWalk)
				}
				walkViewStmts(pkg, arm.Body, walk, buildWalk)
			}
		case *ir.For:
			walkExpr(pkg, n.Iter, nil, buildWalk)
			walkViewStmts(pkg, n.Body, walk, buildWalk)
			walkViewStmts(pkg, n.Else, walk, buildWalk)
		case *ir.SlotInst:
			// What an insertion hands its population, as walkStmt reads it.
			for _, a := range n.Args {
				walkExpr(pkg, a, nil, walk)
			}
			walkViewStmts(pkg, n.Children, walk, buildWalk)
			walkSlots(pkg, n.Slots, nil, walk)
		case *ir.ContextProvider:
			walkExpr(pkg, n.Value, nil, walk)
			walkViewStmts(pkg, n.Children, walk, buildWalk)
		case *ir.ErrorBoundary:
			if n.Handler != nil {
				walkFunc(pkg, n.Handler, nil, walk)
			}
			walkViewStmts(pkg, n.Children, walk, buildWalk)
			walkViewStmts(pkg, n.Failed, walk, buildWalk)
		default:
			walkStmt(pkg, s, nil, walk)
		}
	}
}

func walkSlots(pkg *ir.Package, slots map[string]*ir.SlotContent, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	for _, name := range ir.SlotNames(slots) {
		walkStmts(pkg, slots[name].Body, used, walk)
	}
}

// walkNode walks what a node names itself and not its children, which a view
// walk reads on its own terms: its props, handlers, key, ref and nav record,
// and walkNodeRefs.
func walkNode(pkg *ir.Package, n *ir.NodeInst, used map[ir.Symbol]bool, walk func(ir.Symbol)) {
	walkNodeRefs(pkg, n, walk)
	for p := range n.ValueProps() {
		walkExpr(pkg, p.Value, used, walk)
	}
	for h := range n.Handlers() {
		walkFunc(pkg, h.Func(), used, walk)
	}
	walkExpr(pkg, n.Key, used, walk)
	walkExpr(pkg, n.Ref, used, walk)
	walkExpr(pkg, n.Record, used, walk)
	walkExpr(pkg, n.Start, used, walk)
}

// walkNodeRefs walks what a node refers to rather than holds: its component,
// and the type of its route parameters. A window's route parameters name a
// struct the program may declare and never construct: the request fills the
// cell, and a target with no request renders its zero. Nothing else reaches
// that declaration, so without this the page read `v.pkg` off a type no file
// declared.
func walkNodeRefs(pkg *ir.Package, n *ir.NodeInst, walk func(ir.Symbol)) {
	if n.Component.In(pkg) != nil {
		walk(n.Component.In(pkg))
	}
	if n.Params != nil {
		walkType(pkg, n.Params.Type, nil, walk)
	}
}

func identRune(r rune) rune {
	if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
		return r
	}
	return '_'
}

func fromLibrary(d *ir.DeclInfo) bool {
	return strings.HasPrefix(d.PkgPath(), "sngl:") && !d.Frozen
}

// declKey is a library struct's identity, its package and name.
func declKey(sd *ir.StructDef) string { return sd.PkgPath() + "." + sd.Name }
