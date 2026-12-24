package lower

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passBuiltinMethods makes each library method of a builtin type that a call
// still names a function of the package: `n.format(16)` is
// `__int_format(n, 16)`, and `xs.format()` of a `list[int]` is
// `__list_format__int(xs)`, a copy at the receiver's types.
//
// No output can declare a method on an int, and passLibFuncs promotes plain
// helpers only, so such a method reaches a target by being inlined or not at
// all. The optimizer inlines every one the library writes for that -- each
// builtin format reads its parameters once, and an appendFormat is one call --
// so a build that optimizes first leaves nothing here. A pipeline that lowers
// without optimizing does, and emitted `d.format(10, 0, " ")` on a Go int
// (gtk4's TestIntegration_ComputedBodyImportCollected).
//
// A method on a generic builtin is copied at the types its call binds, with
// its `this` the copy's first parameter, rather than left to ReceiverParam
// and Monomorphize: its body may call `_format` or `_appendFormat`, which are
// a call of the bound type's own format only once there is one, and a target
// keeping generic functions whole would have no type to ask. The `_formatArgs`
// such a format takes is then the anonymous struct of the bound type's
// format's parameters (ir.FormatArgsFields).
//
// Early, so that each pass after it sees an ordinary function: an
// appendFormat's builder becomes a string under StringBuilders and its
// `ref[builder]` a value handed back under RefParams, and a format's defaults
// are written by CallDefaults.
var passBuiltinMethods = pass{
	name:    "BuiltinMethods",
	enabled: func(Features) bool { return true },
	apply:   lowerBuiltinMethods,
}

func lowerBuiltinMethods(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	b := newBuiltinMethods(pkg)
	// A generic function calling a constraint's function, or formatting a
	// value of its type parameter, is copied at each binding first: the call
	// is the bound type's own only once there is one.
	var reach ir.BoundReach
	monomorphizeFuncs(pkg, func(fn *ir.Func) bool {
		return reach.Reaches(fn) && genericBuiltinReceiver(fn) == nil
	}, false)
	for _, fn := range pkg.Funcs {
		b.names[fn.Name] = true
	}
	// A function this makes the package's -- a promoted method, a copy -- is
	// rewritten in turn: `__int_appendFormat` calls the int's format.
	if err := b.visit(pkg); err != nil {
		return err
	}
	for len(b.pending) > 0 {
		fn := b.pending[0]
		b.pending = b.pending[1:]
		if err := b.visit(fn); err != nil {
			return err
		}
	}
	b.packTypes()
	return nil
}

type builtinMethods struct {
	pkg       *ir.Package
	scope     *ir.Scope
	names     map[string]bool
	instances []builtinInstance
	promoted  map[*ir.Func]bool
	pending   []*ir.Func
	packs     map[*ir.Type]*ir.Type
	// frozen inlines a frozen library's method as well, which a build
	// otherwise leaves to the optimizer that runs ahead of lowering: set
	// for a body passLibFuncs promotes, which that optimizer never saw.
	frozen bool
}

func newBuiltinMethods(pkg *ir.Package) *builtinMethods {
	b := &builtinMethods{pkg: pkg, names: map[string]bool{}, promoted: map[*ir.Func]bool{}}
	if pkg.Symbols != nil {
		b.scope = pkg.Symbols.Root
	}
	return b
}

// lowerPromoted rewrites root, the body of a library function passLibFuncs
// makes the package's after this pass has run, as the pass rewrote the
// program's own, and answers each function the rewrite made the package's.
//
// The optimizer ahead of lowering inlines a builtin method in the program's
// bodies, and the helpers the inlined body calls are promoted with them. A
// library body promoted later met only the optimizer after lowering, which
// inlined `r.format(16, 2, "0")` as `_fill(_baseText(r, 16), 2, "0")` once
// nothing was left to declare either helper: gtk4's `_rtSpanStyle`, which a
// placed node's protocol calls, emitted an undefined `_fill` in Go and in C.
func (b *builtinMethods) lowerPromoted(root any) ([]*ir.Func, error) {
	if len(b.names) == 0 {
		for _, fn := range b.pkg.Funcs {
			b.names[fn.Name] = true
		}
	}
	if err := b.visit(root); err != nil {
		return nil, err
	}
	var made []*ir.Func
	for len(b.pending) > 0 {
		fn := b.pending[0]
		b.pending = b.pending[1:]
		if err := b.visit(fn); err != nil {
			return nil, err
		}
		made = append(made, fn)
	}
	return made, nil
}

// visit rewrites root's calls (rewrite) and makes each builtin method one of
// them still names a function of the package.
func (b *builtinMethods) visit(root any) error {
	if err := ir.RewriteExprs(root, b.rewrite); err != nil {
		return err
	}
	return ir.Walk(root, func(n ir.Node) error {
		call, ok := n.(*ir.Call)
		if !ok {
			return nil
		}
		// The call may name the checked function -- a body spliced from the
		// library does -- and what is renamed and listed is the build's.
		call.Func = ir.RefTo(ir.Of(b.pkg, call.Func.In(b.pkg)))
		if !promotableBuiltinMethod(b.pkg, call.Func.In(b.pkg)) || b.promoted[call.Func.In(b.pkg)] {
			return nil
		}
		fn := call.Func.In(b.pkg)
		b.promoted[fn] = true
		fn.Name = "__" + fn.RecvName() + "_" + fn.Name
		fn.Receiver = nil
		b.pkg.Funcs = append(b.pkg.Funcs, fn)
		b.pending = append(b.pending, fn)
		return nil
	})
}

type builtinInstance struct {
	fn   *ir.Func
	recv *ir.Type
	copy *ir.Func
}

// rewrite is e with a `_format` at a bound type that type's format, a
// builtin method the optimizer would have inlined inlined, and a generic
// builtin's method called through its copy at the call's types.
func (b *builtinMethods) rewrite(e ir.Expr) (ir.Expr, error) {
	call, ok := e.(*ir.Call)
	if !ok {
		return e, nil
	}
	// A call made from a name the scope answered -- BoundCall's, below --
	// names the checked function; the build's is what is inlined or listed.
	call.Func = ir.RefTo(ir.Of(b.pkg, call.Func.In(b.pkg)))
	if formatted, ok := ir.BoundCall(b.pkg, b.scope, call); ok {
		return b.rewrite(formatted)
	}
	// An enum's or a unit's format the compiler declared is declared by no
	// output either, and is the text the target writes for the value.
	if ir.IsDefaultFormat(call.Func.In(b.pkg)) && len(call.Args) == 1 {
		return &ir.Conversion{Type: call.Type, Operand: call.Args[0].Value}, nil
	}
	if promotableBuiltinMethod(b.pkg, call.Func.In(b.pkg)) || b.frozen && inlinableBuiltinMethod(b.pkg, call.Func.In(b.pkg)) {
		if inlined := inlineSettled(b.pkg, call, 0); inlined != nil {
			return inlined, nil
		}
	}
	if cp := b.instance(call); cp != nil {
		call.Func = ir.RefTo(cp)
		call.ReceiverArg = false
	}
	return e, nil
}

// genericBuiltinReceiver is the receiver parameter of fn, a method declared
// on a generic type with its receiver's parameters in brackets -- the first
// parameter it names, `func list[T].format(this list[T], …)`, or one held
// outside the parameters -- and nil for any other function.
func genericBuiltinReceiver(fn *ir.Func) *ir.Param {
	if fn == nil || len(fn.RecvTypeParams) == 0 {
		return nil
	}
	if ir.ReceiverOutsideParams(fn) {
		return fn.RecvParam
	}
	// A component's method carries its instance as a synthesized first
	// parameter too, and is the component's to splice, never a copy's.
	if len(fn.Params) > 0 && fn.Params[0].Receiver && !fn.OnComponent() {
		return fn.Params[0]
	}
	return nil
}

// instance is the copy of call's method on a generic builtin at the types its
// receiver binds, made the first time one is asked for; nil for any other
// call, and for one whose receiver is still generic.
func (b *builtinMethods) instance(call *ir.Call) *ir.Func {
	fn := call.Func.In(b.pkg)
	recvParam := genericBuiltinReceiver(fn)
	if recvParam == nil || len(fn.TypeParams) > 0 ||
		fn.PkgPath() == "" || fn.Intrinsic != "" || fn.Foreign.Path != "" || len(fn.Block) == 0 ||
		len(call.Args) == 0 || fn.RecvParam != nil && !call.ReceiverArg {
		return nil
	}
	recv := call.Args[0].Value.ExprType()
	if recv == nil || recv.HasTypeParam() {
		return nil
	}
	for _, in := range b.instances {
		if in.fn == fn && in.recv.Equal(recv) {
			return in.copy
		}
	}
	bind := map[string]*ir.Type{}
	ir.BindTypeParams(recvParam.Type, recv, bind)
	cp := ir.InstantiateFunc(fn, bind)
	if cp.RecvParam != nil {
		cp.Params = append([]*ir.Param{cp.RecvParam}, cp.Params...)
		cp.RecvParam = nil
	}
	cp.Receiver = nil
	// The program's, from here: every pass after this one writes it.
	cp.Frozen = false
	cp.Name = freshName(b.names, "__"+fn.RecvName()+"_"+fn.Name+"__"+typeKey(recv))
	b.instances = append(b.instances, builtinInstance{fn, recv, cp})
	b.pkg.Funcs = append(b.pkg.Funcs, cp)
	b.pending = append(b.pending, cp)
	return cp
}

// packTypes makes every `_formatArgs[X]` left the anonymous struct of X's
// format's parameters, for passAnonStructs to declare.
func (b *builtinMethods) packTypes() {
	b.packs = map[*ir.Type]*ir.Type{}
	ir.RewriteTypes(b.pkg, b.packType)
	_ = ir.Walk(b.pkg, func(n ir.Node) error {
		if lit, ok := n.(*ir.StructLit); ok {
			b.nameLit(lit)
		}
		return nil
	})
}

// nameLit has lit, a literal of a type packType made, name the type's
// declaration: a literal names its declaration as well as its type.
func (b *builtinMethods) nameLit(lit *ir.StructLit) {
	if def := lit.Def.In(b.pkg); def == nil || def.Builtin == ir.BuiltinFormatArgs {
		if sd := ir.AnonStructDef(b.pkg, lit.Type); sd != nil {
			lit.Def = ir.RefTo(sd)
		}
	}
}

func (b *builtinMethods) packType(t *ir.Type) *ir.Type {
	if t == nil {
		return nil
	}
	if !ir.IsFormatArgs(t) {
		if !t.Any(ir.IsFormatArgs) {
			return t
		}
		return t.MapChildren(b.packType)
	}
	if out, ok := b.packs[t]; ok {
		return out
	}
	x := t.Elems[0]
	fields, ok := ir.FormatArgsFields(b.pkg, b.scope, x)
	if !ok || x.HasTypeParam() {
		return t
	}
	for i, f := range fields {
		g := *f
		g.Type = b.packType(f.Type)
		g.Default = nil
		g.DefaultWritten = false
		fields[i] = &g
	}
	out := &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(&ir.StructDef{Anon: true, Fields: fields})}
	b.packs[t] = out
	return out
}

// inlineSettled is call, of a library function whose body returns one
// expression, as that expression with the arguments in place of its
// parameters and each conditional they settle taken -- `n.format()` is
// `_text(n)`, as the optimizer would have made it -- or nil where an argument
// that is not a path or a literal would be read other than once. A library
// helper it calls in turn is inlined the same way, or left for passLibFuncs.
func inlineSettled(pkg *ir.Package, call *ir.Call, depth int) ir.Expr {
	fn := call.Func.In(pkg)
	// The body as it was checked, which the conditionals below are settled
	// in: whether the build has folded its own by now, a helper spliced into
	// it, is the program's.
	if fn != nil && !slices.Contains(pkg.Overridden, ir.Symbol(fn)) {
		fn = ir.Checked(pkg, fn)
	}
	if depth > 8 || fn == nil || fn.PkgPath() == "" || fn.Intrinsic != "" || fn.Foreign.Path != "" ||
		len(fn.TypeParams) > 0 || len(fn.RecvTypeParams) > 0 || fn.RecvParam != nil || len(fn.Block) != 1 {
		return nil
	}
	ret, ok := fn.Block[0].(*ir.Return)
	if !ok || ret.Value == nil {
		return nil
	}
	// The arguments are in parameter order, a named one for its own
	// parameter, and CallDefaults has not yet written the rest.
	args := map[*ir.Param]ir.Expr{}
	next := 0
	for _, p := range fn.Params {
		// Keyed as a read of the parameter resolves it under the build.
		key := ir.RefTo(p).In(pkg)
		switch {
		case next < len(call.Args) && (call.Args[next].Name == "" || call.Args[next].Name == p.Name):
			args[key] = call.Args[next].Value
			next++
		case p.Default != nil:
			args[key] = p.Default
		default:
			return nil
		}
	}
	if next != len(call.Args) {
		return nil
	}
	consts := map[*ir.Param]ir.Expr{}
	for p, a := range args {
		if _, ok := constValue(a); ok {
			consts[p] = a
		}
	}
	body := settle(substitute(pkg, ir.CloneExprSharingDecls(ret.Value), consts))
	reads := map[*ir.Param]int{}
	_ = ir.WalkExprs(body, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			if p, ok := id.Sym.In(pkg).(*ir.Param); ok {
				reads[p]++
			}
		}
		return nil
	})
	for p, n := range reads {
		if n > 1 && !copyable(args[p]) {
			return nil
		}
	}
	return rewriteExpr(substitute(pkg, body, args), func(e ir.Expr) (ir.Expr, error) {
		if c, ok := e.(*ir.Call); ok && c != call && c.Func.In(pkg) != nil && !c.Func.In(pkg).IsMethod() {
			if inlined := inlineSettled(pkg, c, depth+1); inlined != nil {
				return inlined, nil
			}
		}
		return e, nil
	})
}

// substitute is e with each parameter subs binds read as its argument.
func substitute(pkg *ir.Package, e ir.Expr, subs map[*ir.Param]ir.Expr) ir.Expr {
	return rewriteExpr(e, func(x ir.Expr) (ir.Expr, error) {
		if id, ok := x.(*ir.Ident); ok {
			if p, ok := id.Sym.In(pkg).(*ir.Param); ok && subs[p] != nil {
				return ir.CloneExprSharingDecls(subs[p]), ir.SkipDir
			}
		}
		return x, nil
	})
}

// rewriteExpr is e rewritten by f, e itself included.
func rewriteExpr(e ir.Expr, f func(ir.Expr) (ir.Expr, error)) ir.Expr {
	holder := &ir.Return{Value: e}
	_ = ir.RewriteExprs(holder, f)
	return holder.Value
}

// settle is e with each conditional whose condition is a constant replaced
// by the branch it takes.
func settle(e ir.Expr) ir.Expr {
	t, ok := e.(*ir.Ternary)
	if !ok {
		return e
	}
	if v, ok := constValue(t.Cond); ok {
		if b, isBool := v.(bool); isBool {
			if b {
				return settle(t.Then)
			}
			return settle(t.Else)
		}
	}
	return e
}

// copyable reports whether e may be evaluated as many times as it is read.
func copyable(e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Literal:
		return true
	case *ir.Ident:
		return true
	case *ir.Select:
		return copyable(x.Operand)
	}
	_, ok := constValue(e)
	return ok
}

// constValue is e's value where e is a literal number, string or bool, a
// negated number, or a comparison or a logical operator over those.
func constValue(e ir.Expr) (any, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type == nil {
			return nil, false
		}
		switch x.Type.Kind {
		case ir.TypeBool:
			return x.Value == "true", true
		case ir.TypeInt, ir.TypeFloat:
			f, err := strconv.ParseFloat(x.Value, 64)
			return f, err == nil
		case ir.TypeString:
			return x.Value, true
		}
	case *ir.Unary:
		if x.Op == ast.UnaryNeg {
			if v, ok := constValue(x.Operand); ok {
				if f, isNum := v.(float64); isNum {
					return -f, true
				}
			}
		}
	case *ir.Binary:
		l, lok := constValue(x.Left)
		r, rok := constValue(x.Right)
		if !lok || !rok {
			return nil, false
		}
		if lb, ok := l.(bool); ok {
			rb, ok := r.(bool)
			if !ok {
				return nil, false
			}
			switch x.Op {
			case ast.BinAnd:
				return lb && rb, true
			case ast.BinOr:
				return lb || rb, true
			case ast.BinEq:
				return lb == rb, true
			case ast.BinNeq:
				return lb != rb, true
			}
			return nil, false
		}
		if lf, ok := l.(float64); ok {
			rf, ok := r.(float64)
			if !ok {
				return nil, false
			}
			switch x.Op {
			case ast.BinEq:
				return lf == rf, true
			case ast.BinNeq:
				return lf != rf, true
			case ast.BinLt:
				return lf < rf, true
			case ast.BinLte:
				return lf <= rf, true
			case ast.BinGt:
				return lf > rf, true
			case ast.BinGte:
				return lf >= rf, true
			}
			return nil, false
		}
		if ls, ok := l.(string); ok {
			rs, ok := r.(string)
			if !ok {
				return nil, false
			}
			switch x.Op {
			case ast.BinEq:
				return ls == rs, true
			case ast.BinNeq:
				return ls != rs, true
			}
		}
	}
	return nil, false
}

// promotableBuiltinMethod reports whether fn is a method a library wrote, with
// a body, for a builtin type that takes no type parameters, in a package this
// build copied.
func promotableBuiltinMethod(pkg *ir.Package, fn *ir.Func) bool {
	return fn != nil && !fn.Frozen && inlinableBuiltinMethod(pkg, fn)
}

// inlinableBuiltinMethod is promotableBuiltinMethod in any package, the
// library's frozen one included: inlining copies the body and writes none.
func inlinableBuiltinMethod(pkg *ir.Package, fn *ir.Func) bool {
	if fn == nil || fn.PkgPath() == "" || fn.Intrinsic != "" || len(fn.Block) == 0 ||
		len(fn.RecvTypeParams) > 0 || len(fn.TypeParams) > 0 || fn.RecvParam != nil {
		return false
	}
	sd, ok := fn.RecvDecl(pkg).(*ir.StructDef)
	return ok && (sd.Builtin != "" || sd.Intrinsic != "") && len(sd.TypeParams) == 0
}
