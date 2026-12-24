package checker

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
	"maps"
	"slices"
)

// exprType extracts the resolved type from an ir.Expr, returning TypInvalid for nil.
//
// Neither arm may become a panic. lspcore.Analyze type-checks a document that
// failed to parse, and a partial parse really does hand the checker an
// expression with a nil operand -- `[...]`, `[...()]`, `true ? : 2` and
// `const(())` all reach the nil arm today.
func exprType(e ir.Expr) *ir.Type {
	if e == nil {
		return TypInvalid
	}
	if t := e.ExprType(); t != nil {
		return t
	}
	return TypInvalid
}

// requireValueType errors if t is TypeVoid, covering the case where a call to
// a void function is used where a value is expected. Returns true when an
// error was emitted so callers can skip further checks against a meaningless
// type.
func (c *checker) requireValueType(t *ir.Type, pos ast.Pos) bool {
	if t != nil && t.Kind == ir.TypeVoid {
		c.error(pos, "expression yields no value")
		return true
	}
	return false
}

func (c *checker) checkExpr(e ast.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	if c.nativeValues {
		// An encoded enum member arrives as the literal it erased to, so it
		// has to be claimed before inference reads it as a plain float or
		// string. Nested values reach here too, which is why this sits at the
		// dispatch rather than in CheckNativeValue.
		if ed := expectedEnumDef(c.expected); ed != nil {
			if x, ok := c.nativeEnumMember(e, ed); ok {
				return x
			}
		}
	}
	// A null test narrows what it tested for the branch where it holds, and
	// this is the one place every read of a value passes through.
	return c.applyNarrowing(c.inferExpr(e))
}

// checkExprExpecting checks an expression with an expected type hint.
// When the expected type is an enum, bare member names resolve automatically.
func (c *checker) checkExprExpecting(e ast.Expr, expected *ir.Type) ir.Expr {
	saved := c.expected
	c.expected = expected
	t := c.checkExpr(e)
	c.expected = saved
	return t
}

// isAddressableListExpr reports whether e denotes a mutable, addressable list:
// a (non-const) var or parameter, a component field, or a field/element path
// rooted at one.
// Computed lists (filter/map/method results) and const lists are not
// addressable, so an &-bound loop variable can't write through them.
func isAddressableListExpr(e ir.Expr) bool {
	switch n := e.(type) {
	case *ir.Ident:
		switch sym := n.Sym.Raw.(type) {
		case *ir.Var:
			return !sym.IsConst
		case *ir.Component:
			return true // component self; fields on it are mutable state
		case *ir.Param:
			// A parameter is the function's own copy, or through a `ref` the
			// caller's, whatever it is called, as `&` takes it.
			return !sym.Const
		case *ir.LoopVar:
			return true // element of an outer &-bound loop (nested addressable)
		}
		return false
	case *ir.Select:
		return isAddressableListExpr(n.Operand)
	case *ir.Index:
		return isAddressableListExpr(n.Operand)
	case *ir.Conversion:
		return isAddressableListExpr(n.Operand)
	case *ir.Unary:
		// Deref of a ref (e.g. an outer &t) — follow through.
		return isAddressableListExpr(n.Operand)
	}
	return false
}

func (c *checker) inferExpr(e ast.Expr) ir.Expr {
	// A type written where a value goes: what a bracket after a value holds,
	// `xs[func(int) bool]`, or a func literal with no body.
	if t, ok := e.(ast.TypeExpr); ok {
		c.error(*t.ExprPos(), "%s is a type, not a value", parser.FormatType(t))
		return &ir.Literal{Type: TypInvalid}
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		return c.inferLiteral(x)
	case *ast.UnitLiteral:
		return c.inferUnitLiteral(x, "")
	case *ast.IdentExpr:
		return c.inferIdent(x)
	case *ast.BinaryExpr:
		return c.inferBinary(x)
	case *ast.UnaryExpr:
		return c.inferUnary(x)
	case *ast.TernaryExpr:
		return c.inferTernary(x)
	case *ast.MatchExpr:
		return c.inferMatch(x)
	case *ast.CallExpr:
		return c.inferCall(x)
	case *ast.SelectExpr:
		return c.inferSelect(x)
	case *ast.IndexExpr:
		return c.inferIndex(x)
	case *ast.StructExpr:
		return c.inferStructLit(x)
	case *ast.ListExpr:
		return c.inferListLit(x)
	case *ast.MapLit:
		return c.inferMapLit(x)
	case *ast.InterpolationExpr:
		return c.inferInterpolation(x)
	case *ast.I18nInterpExpr:
		return c.inferI18nInterp(x)
	case *ast.LambdaExpr:
		return c.inferLambda(x)
	case *ast.SpreadExpr:
		// A list literal and an argument list each read their own spreads, so
		// one arriving here stands where a single value is taken.
		c.error(x.Pos, "a spread's fields are named arguments, and this position takes one value")
		return c.checkExpr(x.Operand)
	case *ast.ParenExpr:
		return c.checkExpr(x.Inner)
	case *ast.ConstExpr:
		return c.inferConstExpr(x)
	default:
		// Every ast.Expr the parser builds in a value position has a rule
		// above; a new node type without one is a compiler bug.
		panic(fmt.Sprintf("sngl: no type rule for expression %T", x))
	}
}

// inferConstExpr checks the operand of a const(expr) assertion. The operand
// must be a constant-foldable expression; the wrapper is erased after the
// assertion so downstream phases see the operand directly. The const-ness
// check is deferred to after purity analysis, since whether a call is
// foldable depends on the callee's purity.
func (c *checker) inferConstExpr(x *ast.ConstExpr) ir.Expr {
	operand := c.checkExpr(x.Operand)
	if operand == nil {
		return nil
	}
	c.constAsserts = append(c.constAsserts, constAssertion{pos: x.Pos, operand: operand})
	return operand
}

func (c *checker) inferLiteral(x *ast.LiteralExpr) ir.Expr {
	var typ *ir.Type
	switch x.Kind {
	case ast.LiteralInt:
		// A leading '-' is a separate UnaryExpr, so Raw is the unsigned
		// magnitude here. The expected type steers a bare literal toward a
		// sized width (range-checked); otherwise it stays plain int.
		typ = c.typeIntLiteral(x.Pos, x.Raw, false, c.expected)
	case ast.LiteralFloat:
		typ = c.typeFloatLiteral(c.expected)
	case ast.LiteralStringQuoted, ast.LiteralStringBackticked, ast.LiteralStringTrippleQuoted:
		// The AST carries the source spelling; the IR carries what it stands for.
		v, _ := x.StringValue()
		return &ir.Literal{AST: x, Type: TypString, Value: v}
	case ast.LiteralBool:
		typ = TypBool
	case ast.LiteralNull:
		typ = TypNull
	case ast.LiteralColor:
		return c.lowerHexLiteral(x)
	default:
		// LiteralUnit is the ninth kind and never reaches here: the parser
		// wraps it in an *ast.UnitLiteral, which inferExpr dispatches away.
		panic(fmt.Sprintf("sngl: no type for literal kind %v", x.Kind))
	}
	return &ir.Literal{AST: x, Type: typ, Value: x.Raw}
}

// lowerHexLiteral converts a hex color literal like #ff8040 to a
// *ir.StructLit{Def:colorStructDef, Fields:[r,g,b,a]} so downstream
// code sees the same shape as color{r=,g=,b=,a=} struct literals.
// Falls back to a Literal form if the color struct isn't yet in scope
// (early checker phases, e.g. when checking the stdlib itself).
func (c *checker) lowerHexLiteral(x *ast.LiteralExpr) ir.Expr {
	r, g, b, a, ok := parseHexChannels(x.Raw)
	if !ok {
		c.error(x.Pos, "invalid color literal %q", x.Raw)
		return &ir.Literal{AST: x, Type: TypString, Value: x.Raw}
	}
	sym, ok := c.scope.Lookup("color")
	if !ok {
		// Stdlib not yet registered. Carry the raw hex as a string literal;
		// callers in this state are bootstrap paths that don't propagate.
		return &ir.Literal{AST: x, Type: TypString, Value: x.Raw}
	}
	sd, ok := sym.(*ir.StructDef)
	if !ok {
		return &ir.Literal{AST: x, Type: TypString, Value: x.Raw}
	}
	intLit := func(n int) *ir.Literal {
		return &ir.Literal{Type: TypInt, Value: strconv.Itoa(n)}
	}
	return &ir.StructLit{
		AST:  &ast.StructExpr{Pos: x.Pos, Name: "color"},
		Type: sd.SymType(),
		Def:  ir.RefTo(sd),
		Fields: []ir.FieldInit{
			{Name: "r", Value: intLit(r)},
			{Name: "g", Value: intLit(g)},
			{Name: "b", Value: intLit(b)},
			{Name: "a", Value: intLit(a)},
		},
	}
}

// parseHexChannels parses #rgb, #rgba, #rrggbb, or #rrggbbaa to 0..255
// channels. The 3- and 4-digit short forms double each nibble (CSS-style, so
// #fff is #ffffff and #f00a is #ff0000aa). Alpha defaults to 255 for the
// 3- and 6-digit forms.
func parseHexChannels(raw string) (r, g, b, a int, ok bool) {
	if len(raw) == 0 || raw[0] != '#' {
		return 0, 0, 0, 0, false
	}
	hex := raw[1:]
	nibble := func(c byte) (int, bool) {
		switch {
		case c >= '0' && c <= '9':
			return int(c - '0'), true
		case c >= 'a' && c <= 'f':
			return int(c-'a') + 10, true
		case c >= 'A' && c <= 'F':
			return int(c-'A') + 10, true
		}
		return 0, false
	}
	byteOf := func(hi, lo byte) (int, bool) {
		h, ok1 := nibble(hi)
		l, ok2 := nibble(lo)
		if !(ok1 && ok2) {
			return 0, false
		}
		return h*16 + l, true
	}
	switch len(hex) {
	case 3:
		rv, ok1 := nibble(hex[0])
		gv, ok2 := nibble(hex[1])
		bv, ok3 := nibble(hex[2])
		if !(ok1 && ok2 && ok3) {
			return 0, 0, 0, 0, false
		}
		return rv*16 + rv, gv*16 + gv, bv*16 + bv, 255, true
	case 4:
		rv, ok1 := nibble(hex[0])
		gv, ok2 := nibble(hex[1])
		bv, ok3 := nibble(hex[2])
		av, ok4 := nibble(hex[3])
		if !(ok1 && ok2 && ok3 && ok4) {
			return 0, 0, 0, 0, false
		}
		return rv*16 + rv, gv*16 + gv, bv*16 + bv, av*16 + av, true
	case 6:
		rv, ok1 := byteOf(hex[0], hex[1])
		gv, ok2 := byteOf(hex[2], hex[3])
		bv, ok3 := byteOf(hex[4], hex[5])
		if !(ok1 && ok2 && ok3) {
			return 0, 0, 0, 0, false
		}
		return rv, gv, bv, 255, true
	case 8:
		rv, ok1 := byteOf(hex[0], hex[1])
		gv, ok2 := byteOf(hex[2], hex[3])
		bv, ok3 := byteOf(hex[4], hex[5])
		av, ok4 := byteOf(hex[6], hex[7])
		if !(ok1 && ok2 && ok3 && ok4) {
			return 0, 0, 0, 0, false
		}
		return rv, gv, bv, av, true
	}
	return 0, 0, 0, 0, false
}

// inferUnitLiteral resolves `20ms` against the type the position expects.
//
// A suffix belongs to the unit that declares it, and nothing else says which
// unit a literal means -- so the expected type is what resolves it, and a
// position with no expected type has no answer. `ms` is `duration`'s only
// because `duration` declares it; two units may each declare `m`, and under a
// registry keyed by suffix alone one of them silently won.
func (c *checker) inferUnitLiteral(x *ast.UnitLiteral, sign string) ir.Expr {
	// Value is the number and Suffix is the unit, the same split ir.Literal
	// makes for every other kind: Raw is the spelling, Value is what it stands
	// for. Carrying the spelling here instead left the suffix in both halves,
	// so every consumer that wanted the magnitude trimmed it back off and
	// every one that wanted the spelling risked writing it twice.
	num := sign + strings.TrimSuffix(x.Raw, x.Suffix)
	bad := func(format string, args ...any) ir.Expr {
		c.error(x.Pos, format, args...)
		return &ir.Literal{AST: &x.LiteralExpr, Type: TypInvalid, Value: num, Suffix: x.Suffix}
	}
	// An option of a unit takes the unit's own value, which the option then
	// wraps as it wraps any value of its element type: `padding=16px` is
	// written to an option[measurement].
	expected := c.expected
	if expected != nil && expected.Kind == ir.TypeOption && len(expected.Elems) == 1 {
		expected = expected.Elems[0]
	}
	ud := ir.UnitDeclOf(c.pkg, expected)
	if ud == nil {
		return bad("%s needs a unit type here: a suffix belongs to the unit that declares it, and nothing in this position says which", x.Raw)
	}
	suffix := ud.SuffixByName(x.Suffix)
	if suffix == nil {
		// Naming the unit that *does* declare it is what makes a shadowed
		// library unit legible: two declarations called `duration` are two
		// types, and the suffix is the thing that says which one was meant.
		if other := c.unitDeclaring(ud, x.Suffix); other != nil {
			want, got := ir.Contrast(expected, other.SymType())
			return bad("cannot initialize %s with %s: %q is a suffix of the second", want, got, x.Suffix)
		}
		return bad("unit %s has no suffix %q", ud.Name, x.Suffix)
	}
	t := suffix.CountType()
	switch _, err := ir.UnitCount(num, suffix.Factor, t); err {
	case ir.ErrUnitNotWhole:
		return bad("%s is not a whole number of %s, which counts in %s", num+x.Suffix, suffix.BaseName, t)
	case ir.ErrUnitTooLarge:
		if strings.HasPrefix(num, "-") {
			return bad("%s is less %s than %s", num+x.Suffix, suffix.BaseName, countLimit(t))
		}
		return bad("%s is more %s than %s", num+x.Suffix, suffix.BaseName, countLimit(t))
	}
	return &ir.Literal{AST: &x.LiteralExpr, Type: expected, Value: num, Suffix: x.Suffix}
}

// scaledUnit is x, a unit scaled by a number, on its two operands. The number
// has the type each base counts in, as two operands of one operator have, and a
// literal takes it; a base counting in a float also takes any integer, and one
// of plain float any number.
func (c *checker) scaledUnit(x *ast.BinaryExpr, left, right ir.Expr) (ir.Expr, ir.Expr, *ir.Type) {
	unit, scalar := exprType(left), &right
	if unit.Kind != ir.TypeUnit {
		unit, scalar = exprType(right), &left
	}
	fail := func(why string, args ...any) (ir.Expr, ir.Expr, *ir.Type) {
		c.error(x.Pos, "operator %s not defined for %s and %s: "+why, append([]any{x.Op, exprType(left), exprType(right)}, args...)...)
		return left, right, unit
	}
	bases := ir.UnitDeclOf(c.pkg, unit).Bases()
	var strict *ir.UnitSuffix
	differ := false
	for _, b := range bases {
		switch t := b.CountType(); {
		case t.Kind != ir.TypeInt:
			differ = differ || !t.Equal(bases[0].CountType())
			if strict == nil && t.IsSized() {
				strict = b
			}
		case strict != nil && strict.Integer() && !t.Equal(strict.CountType()):
			return fail("%s counts in %s and %s in %s, so no one number scales both", strict.Name, strict.CountType(), b.Name, t)
		default:
			strict = b
		}
	}
	if strict == nil {
		return left, right, unit
	}
	if isUntypedNumericConst(*scalar) {
		if !strict.Integer() && differ {
			return left, right, unit
		}
		if !strict.Integer() || exprType(*scalar).Kind == ir.TypeInt {
			*scalar = c.adaptNumericOperand(*scalar, strict.CountType(), x.Pos)
		}
	}
	by := exprType(*scalar)
	for _, b := range bases {
		t := b.CountType()
		if t.Kind == ir.TypeFloat && (by.Kind == ir.TypeInt || !t.IsSized()) || by.Equal(t) {
			continue
		}
		return fail("%s counts in %s, so convert the %s", b.Name, t, by)
	}
	return left, right, unit
}

// unitDeclaring finds a unit other than want that declares suffix, for a
// diagnostic only -- resolution is the expected type's job, and this is what
// tells a reader which other declaration they were thinking of.
func (c *checker) unitDeclaring(want *ir.UnitDef, suffix string) *ir.UnitDef {
	consider := func(units []*ir.UnitDef) *ir.UnitDef {
		for _, u := range units {
			if u != want && u.SuffixByName(suffix) != nil {
				return u
			}
		}
		return nil
	}
	if u := consider(c.declPkg().Units); u != nil {
		return u
	}
	for _, imp := range c.pkg.Imports {
		if imp == nil || imp.Pkg == nil {
			continue
		}
		if u := consider(imp.Pkg.Units); u != nil {
			return u
		}
	}
	return nil
}

// eventAsFunc resolves a bare event name in a position that expects a
// function, by building the lambda that emits it.
//
// An event is not a value: `tick` alone names nothing, and `tick()` is an emit
// recognized in call position. So handing one to a function that takes a
// callback had to be written `func() { tick() }`, which says the same thing
// twice -- and says it in a form the reader has to decode before seeing that
// the callback *is* the event. html's timer override, whose whole body is
// `setInterval(func() { tick() }, d)`, is the case that asked for this.
//
// The lambda is exactly what the author would have written, so nothing
// downstream changes: passInlinePure's substituteEvents replaces the emit with
// the caller's handler block, and where the component survives as an instance
// passInstanceEvents rewrites it to a call of the event's prop. Both of those
// look for an ir.Raise, and this produces one.
//
// The parameters have to line up, and what lines up is defined by what an
// author could write by hand: the callback passes what it is given as the
// emit's arguments, so it takes exactly the event's, each assignable to the one at
// its position. Anything else is reported against the event, because by then
// the name has resolved and "undefined" would be the wrong thing to say.
func (c *checker) eventAsFunc(x *ast.IdentExpr) ir.Expr {
	// An optional callback takes one as readily: the slot wraps it.
	want := optionElem(c.expected)
	if want == nil || want.Kind != ir.TypeFunc || want.Sig == nil || c.currentComponent == nil {
		return nil
	}
	evt := c.currentComponent.EventNamed(x.Name)
	if evt == nil {
		return nil
	}
	// Past this point the name *is* the event, so a shape that does not fit is
	// reported as that rather than left to the undefined-name error, which
	// would say the event does not exist.
	fail := func(why string) ir.Expr {
		c.error(x.Pos, "event %q cannot be used as %s: %s", evt.Name, want, why)
		return &ir.Lambda{Type: want, Func: &ir.Func{Return: want.Sig.Return, Purity: ir.PurityMutates}}
	}
	if want.Sig.Return != nil && want.Sig.Return.Kind != ir.TypeVoid {
		return fail("an event answers nothing")
	}
	// The return is copied rather than set to void, so the lambda's type is
	// the expected one exactly: a `func()` written with no return annotation
	// carries a nil Return, and `func() void` is not assignable to it.
	fn := &ir.Func{Return: want.Sig.Return, Purity: ir.PurityMutates}
	if len(want.Sig.Params) != len(evt.Params()) {
		if len(evt.Params()) == 0 {
			return fail("it carries no value to pass")
		}
		return fail("it passes " + countOf(len(evt.Params()), "parameter"))
	}
	var args []ir.CallArg
	for i, wp := range want.Sig.Params {
		et := evt.Params()[i].Type
		if wp.Type == nil || et == nil || !wp.Type.IsAssignableTo(et) {
			return fail(fmt.Sprintf("%s is %s", eventParamLabel(evt, i), et))
		}
		p := &ir.Param{Name: fmt.Sprintf("__e%d", i), Type: wp.Type}
		fn.Params = append(fn.Params, p)
		args = append(args, ir.CallArg{Value: &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}})
	}
	fn.Block = []ir.Stmt{ir.Raise(propParam(evt), args...)}
	return &ir.Lambda{Type: &ir.Type{Kind: ir.TypeFunc, Sig: fn.FuncSig()}, Func: fn}
}

// lookupValue is the scope's binding of name, passing over the handle of the
// node whose props are being checked, which they cannot read; recursive
// reports that it did, so a name nothing else answers says why.
func (c *checker) lookupValue(name string) (sym ir.Symbol, ok, recursive bool) {
	if name != c.ownArgsID {
		sym, ok = c.scope.Lookup(name)
		return sym, ok, false
	}
	for sc := c.scope; sc != nil; sc = sc.Parent {
		s, found := sc.Symbols[name]
		if !found {
			continue
		}
		if v, isVar := s.(*ir.Var); isVar && v.NodeHandle {
			recursive = true
			continue
		}
		return s, true, recursive
	}
	return nil, false, recursive
}

// shadowsExpectedMember reports, and says so, a bare name that is a member
// of the enum expected there but resolves to a declaration of another type:
// the declaration wins, as every name in scope does, and the error names it
// rather than the type mismatch it causes.
func (c *checker) shadowsExpectedMember(x *ast.IdentExpr, sym ir.Symbol) bool {
	want := optionElem(c.expected)
	ed := expectedEnumDef(want)
	if ed == nil || ed.Member(x.Name) == nil {
		return false
	}
	if t := sym.SymType(); t != nil && (t.Kind == ir.TypeInvalid || t.Kind == ir.TypeEnum && t.Decl == want.Decl) {
		return false
	}
	c.error(x.Pos, "%s names the %s declared in scope, which hides %s.%s: write %s.%s for the member", x.Name, symbolKind(sym), ed.Name, x.Name, ed.Name, x.Name)
	return true
}

// checkTypeOperand checks e where a type is as good as a value: a callee,
// `P(…)`, or a select's operand, `Color.red`.
func (c *checker) checkTypeOperand(e ast.Expr, expected *ir.Type) ir.Expr {
	switch e.(type) {
	case *ast.IdentExpr, *ast.SelectExpr:
		c.typeOperand = true
	}
	defer func() { c.typeOperand = false }()
	return c.checkExprExpecting(e, expected)
}

func (c *checker) inferIdent(x *ast.IdentExpr) ir.Expr {
	typeOperand := c.typeOperand
	c.typeOperand = false
	sym, ok, recursive := c.lookupValue(x.Name)
	// A method written in a component's body is declared there, so it
	// shadows what the package declares by its name, as a var written there
	// would.
	if ok && c.currentComponent != nil && !c.boundUnderPackage(x.Name) {
		if _, has := c.lookupBodyMethod(x.Name); has {
			ok = false
		}
	}
	if ok && c.shadowsExpectedMember(x, sym) {
		return &ir.Literal{Type: TypInvalid}
	}
	if !ok {
		// When expected type is an enum, resolve bare member names. An
		// option of one wants a member as readily: the slot wraps it.
		if want := optionElem(c.expected); want != nil {
			if ed := expectedEnumDef(want); ed != nil && c.enumMember(x.Pos, ed, x.Name) {
				if m := ed.Member(x.Name); m.Payload != nil {
					c.error(x.Pos, "member %s carries a payload: write {%s=…}", m.Name, m.Name)
					return &ir.Literal{Type: TypInvalid}
				}
				return &ir.Ident{AST: x, Type: want, Name: x.Name, Member: x.Name}
			}
		}
		// And an event where a function is expected.
		if lam := c.eventAsFunc(x); lam != nil {
			return lam
		}
	}
	if !ok {
		// `this`-elision: bare name resolves to `this.<name>` inside a method
		// body when the receiver's type has a field/member/var by that name.
		// Method names (sibling calls) handled in inferCall.
		if sel := c.elideThis(x); sel != nil {
			return c.inferSelect(sel)
		}
		// Component-body bare reference: inside a component body (no `this`),
		// a bare name like `remaining` may refer to a nested method on the
		// current component. Resolve it as if it were a getter — return the
		// method's return type (the surrounding interpolation / assignment
		// will treat it as a value the same way it did pre-T7, when these
		// were closures registered on scope).
		if c.currentComponent != nil {
			if fn, ok := c.lookupBodyMethod(x.Name); ok {
				// Bare reference to a sibling component-method. Expose a func
				// type with the synthetic `this` stripped, so implicit-call
				// paths (interpolation, prop binding) and explicit `name()`
				// calls both see a callable shape consistent with the source
				// declaration.
				sig := fn.FuncSig()
				if len(sig.Params) > 0 && sig.Params[0].Receiver {
					sig = &ir.FuncSig{
						Params:     sig.Params[1:],
						Return:     sig.Return,
						TypeParams: sig.TypeParams,
						Purity:     sig.Purity,
					}
				}
				funcType := &ir.Type{Kind: ir.TypeFunc, Sig: sig}
				return &ir.Ident{AST: x, Type: funcType, Name: x.Name, Sym: ir.SymRef(fn)}
			}
		}
		if recursive {
			c.error(x.Pos, "#%s names the node this argument list declares, so its arguments cannot read it (recursive declaration)", x.Name)
			return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
		}
		if c.currentComponent != nil && c.currentComponent.EventNamed(x.Name) != nil {
			c.error(x.Pos, "%s is an event, which is not a value: call it, or give it where a function is taken", x.Name)
			return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
		}
		c.error(x.Pos, "undefined: %s%s%s%s", x.Name, c.captureHint(x.Name), c.stdlibHint(x.Name), c.staticThisHint(x.Name))
		return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
	}
	// The export rule only governs cross-package access: an unexported
	// (`_`-prefixed) name is freely referenceable within the package that
	// declares it. A bare identifier that resolves inside the current package
	// (rather than the stdlib/prelude scopes above it) is therefore never an
	// export violation — this is also what lets `#id`-tagged node handles,
	// including synthesized `__nN` ids, resolve by bare name.
	if !c.resolvedInPackage(x.Name) {
		c.rejectUnexported(x.Pos, sym)
	}
	c.reportUnusable(x.Pos, x.Name, sym)
	// An alias of a type names the declaration it aliases: `Alias.member`
	// is the enum's member. A constraint's is no value.
	if a, ok := sym.(*ir.Alias); ok {
		if sym = c.aliasedDecl(a); sym == ir.Symbol(a) {
			c.error(x.Pos, "%s names a constraint, which is not a value", x.Name)
			return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
		}
	}
	// A family is a type with values -- each a handle to one of its members
	// -- and is not one of them itself.
	if f, ok := sym.(*ir.Component); ok && f.IsFamily() {
		c.error(x.Pos, "%s names a family, which is not a value: a value of it is a handle to one of its members", f.Name)
		return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
	}
	// An import names a package, and a package is not a value: a member of
	// it is named through it, `math.pi`, which inferSelect reads.
	if _, ok := sym.(*ir.Namespace); ok {
		c.error(x.Pos, "%s names a package, which is not a value: name one of its members, %s.<name>", x.Name, x.Name)
		return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
	}
	if isTypeSym(sym) && !typeOperand {
		c.error(x.Pos, "%s is a type, not a value", x.Name)
		return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
	}
	// A component's name is its own record inside its body, and nothing a
	// value can hold outside it: `var ks = [shown]` was handed the model.
	if comp, ok := sym.(*ir.Component); ok && !typeOperand && comp != c.currentComponent {
		c.error(x.Pos, "%s is a component, not a value: render it as a node, %s(…)", x.Name, x.Name)
		return &ir.Ident{AST: x, Type: TypInvalid, Name: x.Name}
	}
	if ctx, ok := sym.(*ir.Context); ok {
		typ := ctx.Typ
		if typ == nil {
			// registerRootContextDecl leaves Typ nil only on its three
			// bad-default paths, each of which reported first.
			typ = ir.TypInvalid
		}
		return &ir.ContextRead{AST: x, Ref: ir.RefTo(ctx), Typ: typ}
	}
	t := c.symType(sym)
	if t == nil {
		t = TypInvalid
	}
	c.reportCountedHandleRead(x, sym, t)
	ident := &ir.Ident{AST: x, Type: t, Name: x.Name, Sym: ir.RefTo(sym)}
	if p, ok := sym.(*ir.Param); ok && p.TwoWay {
		return refToProp(ident)
	}
	return ident
}

// reportCountedHandleRead reports a node handle read from outside the scope it
// was rendered in. declareNodeIDsIn hoists such an id wrapped in that scope's
// count -- `option` through an `if`, `list` through a `for` -- and neither is a
// handle any target can act on: every backend emitted the bare name, html
// declaring it inside the slot render and reading it outside, bubbletea
// emitting the read as the only occurrence of the name in the file.
//
// It is reported at the read rather than as the select's unknown member,
// because the read is the line that has to move.
//
// Only a node handle is asked. A `for` over windows binds a real list[window]
// that the unroll fills in (collectForLoopWindowIDs), and that var carries no
// NodeHandle.
func (c *checker) reportCountedHandleRead(x *ast.IdentExpr, sym ir.Symbol, t *ir.Type) {
	v, ok := sym.(*ir.Var)
	if !ok || !v.NodeHandle || t == nil {
		return
	}
	switch t.Kind {
	case ir.TypeOption, ir.TypeList:
	default:
		return
	}
	k := c.handleCount[v]
	c.error(x.Pos, "%s is rendered inside %s, so out here it is %s rather than one node; %s",
		x.Name, k.scopeNoun(), t, k.scopeAdvice())
}

// exported reports whether a looked-up symbol is exported. Symbols that
// don't implement the Exported interface (namespaces, type parameters,
// etc.) are treated as exported.
func exported(sym ir.Symbol) bool {
	type exportable interface{ IsExported() bool }
	if e, ok := sym.(exportable); ok {
		return e.IsExported()
	}
	return true
}

// rejectUnexported emits an error if sym is an unexported declaration.
// Returns true when it emitted an error, so callers can fall through to
// a diagnostic-friendly default.
func (c *checker) rejectUnexported(pos ast.Pos, sym ir.Symbol) bool {
	if exported(sym) {
		return false
	}
	c.error(pos, "cannot refer to unexported identifier %q", sym.SymName())
	return true
}

// resolvedInPackage reports whether name resolves to a symbol declared within
// the current package — anywhere from the active scope up to and including the
// package root, but not in the stdlib/prelude scopes above it. The package
// root's parent is the boundary: scopes at or beyond it belong to another
// package (the stdlib prelude or an import), where the export rule applies.
func (c *checker) resolvedInPackage(name string) bool {
	boundary := c.symtab.Root.Parent
	for s := c.scope; s != nil && s != boundary; s = s.Parent {
		if _, ok := s.LookupLocal(name); ok {
			return true
		}
	}
	return false
}

// boundUnderPackage reports whether name is bound in a scope the package's
// own encloses: a body's, a block's or a func's, not the package's or above.
func (c *checker) boundUnderPackage(name string) bool {
	for s := c.scope; s != nil && s != c.symtab.Root; s = s.Parent {
		if _, ok := s.LookupLocal(name); ok {
			return true
		}
	}
	return false
}

// reportUnusable emits a diagnostic if sym is a scheme-imported declaration
// that cannot be modeled precisely in SNGL.
func (c *checker) reportUnusable(pos ast.Pos, name string, sym ir.Symbol) {
	if reason := unusableReason(sym); reason != "" {
		c.error(pos, "%s cannot be used: %s", name, reason)
	}
}

// unusableReason is why a host declaration cannot be used (Foreign.Unusable),
// or "" for one that can, and for anything not a host function or value.
func unusableReason(sym ir.Symbol) string {
	switch s := sym.(type) {
	case *ir.Func:
		return s.Foreign.Unusable
	case *ir.Var:
		return s.Foreign.Unusable
	}
	return ""
}

// optionElem unwraps a well-formed option[T] to T; other types (including a
// malformed option with no element) pass through unchanged, so callers can
// treat `T` and `option[T]` uniformly.
func optionElem(t *ir.Type) *ir.Type {
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		return t.Elems[0]
	}
	return t
}

// comparableEq reports whether two operand types can be compared with == / !=.
// Strict "like types" rule: same kind, numeric-to-numeric, one side is null, or
// an option[T] against T / option[T].
func comparableEq(left, right *ir.Type) bool {
	if left == nil || right == nil {
		return true
	}
	if left.Kind == ir.TypeInvalid || right.Kind == ir.TypeInvalid {
		return true
	}
	if left.Kind == ir.TypeNull || right.Kind == ir.TypeNull {
		return true
	}
	// An option[T] compares against another option[T], a bare T, or null
	// (handled above). Unwrap the option(s) and compare the element types, so
	// `opt == value` means "present and equal" and `option[int] ==
	// option[string]` is still rejected.
	if left.Kind == ir.TypeOption || right.Kind == ir.TypeOption {
		return comparableEq(optionElem(left), optionElem(right))
	}
	if left.IsNumeric() && right.IsNumeric() {
		// Numerics compare only at the same width and signedness; a mixed
		// pair needs an explicit conversion (untyped literals are already
		// adapted to the other operand's type before this check).
		return left.Equal(right)
	}
	// A handle read as a value is its node, and two nodes compare only as
	// instances of one declaration -- an `a` is never a `b` -- or as a family
	// value and a member of that family, which compare by identity:
	// `pages.current == about`.
	if left.Kind == ir.TypeComponent && right.Kind == ir.TypeComponent &&
		left.Decl.Raw != nil && right.Decl.Raw != nil && left.Decl.Raw != right.Decl.Raw {
		return left.IsAssignableTo(right) || right.IsAssignableTo(left)
	}
	if left.Kind == ir.TypeTypeParam && right.Kind == ir.TypeTypeParam {
		return left.Equal(right)
	}
	return left.Kind == right.Kind
}

// refuseCompare reports `==` between values it does not compare: two holding
// what has no equality every target agrees on (incomparable), or one that may
// not be asked about null. A null written for a function is a function that
// does nothing, which no target can tell from another, and a type parameter
// may be bound to a function. An option against null asks only whether there
// is a value, whatever it holds.
func (c *checker) refuseCompare(pos ast.Pos, op ast.BinaryOp, left, right *ir.Type) {
	if left.Kind == ir.TypeNull {
		left, right = right, left
	}
	if right.Kind == ir.TypeNull {
		switch left.Kind {
		case ir.TypeFunc:
			c.error(pos, "a function is not compared with null, which stands for one that does nothing: declare it option[%s] to ask whether there is one", left)
		case ir.TypeTypeParam:
			c.error(pos, "a %s is not compared with null, which it may have no way to be: declare it option[%s] to ask whether there is one", left, left)
		}
		return
	}
	for _, t := range []*ir.Type{left, right} {
		if why := c.incomparable(t); why != "" {
			c.error(pos, "operator %s not defined for %s and %s: %s", op, left, right, why)
			return
		}
	}
}

// refuseUnwritableReceiver reports a call handing recv to p, a `ref`
// receiver, where recv is no place: the call hands it as `&recv` would, and
// `&` takes no const or call result, whose write would land nowhere.
func (c *checker) refuseUnwritableReceiver(pos ast.Pos, fn *ir.Func, p *ir.Param, recv ir.Expr) {
	if p.Type == nil || p.Type.Kind != ir.TypeRef || exprType(recv).Kind == ir.TypeInvalid {
		return
	}
	if writablePlace(recv) || c.isAddressable(recv) && !rootIsConst(recv) {
		return
	}
	c.error(pos, "%s writes its receiver, which is %s, so call it on a var or a field of one", fn.Name, p.Type)
}

// writablePlace reports whether e is a place rooted in what a `ref`
// dereferences: the element `for var &t` binds.
func writablePlace(e ir.Expr) bool {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Unary:
			return x.Op == ast.UnaryDeref
		default:
			return false
		}
	}
}

// rootIsConst reports whether the place e names is in a const.
func rootIsConst(e ir.Expr) bool {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Ident:
			v, ok := x.Sym.Raw.(*ir.Var)
			return ok && v.IsConst
		default:
			return false
		}
	}
}

// receivesOperand reports whether a method's first parameter is the operand
// it was called on: one the declaration marked as its receiver, or one the
// operand's type fits. A component method's synthesized `this` names the
// declaration bare, which a handle carrying its call site's type arguments
// does not equal, and is the receiver all the same.
//
// A parameter typed by a bare type parameter is the receiver only where it is
// marked so: every operand fits one, so fitting says nothing, and
// `Test.setContext[V any](ctx V, value V)` took `t` as its context.
func receivesOperand(receiver *ir.Type, p *ir.Param) bool {
	if p.Receiver {
		return true
	}
	return !bareTypeParam(p) && receiver.IsAssignableTo(p.Type)
}

// bareTypeParam reports whether p's type is a type parameter and nothing
// else, which any operand fits.
func bareTypeParam(p *ir.Param) bool {
	return p.Type != nil && p.Type.Kind == ir.TypeTypeParam
}

func (c *checker) inferBinary(x *ast.BinaryExpr) ir.Expr {
	if (x.Op == ast.BinEq || x.Op == ast.BinNeq) && c.bareMember(x.Left) && !c.bareMember(x.Right) {
		rightExpr := c.checkExpr(x.Right)
		leftExpected := c.expected
		if rt := comparedEnum(exprType(rightExpr)); rt != nil {
			leftExpected = rt
		}
		return c.finishBinary(x, c.checkExprExpecting(x.Left, leftExpected), rightExpr)
	}
	// An operator other than a comparison of equality takes no option, so an
	// option the result is wanted as is its element to the operands: wanting
	// the option, `count = n + 1` left a narrowed `n` an option.
	operandExpected := c.expected
	if operandExpected != nil && operandExpected.Kind == ir.TypeOption && x.Op != ast.BinEq && x.Op != ast.BinNeq {
		operandExpected = optionElem(operandExpected)
	}
	leftExpr := c.checkExprExpecting(x.Left, operandExpected)
	// `a && b` evaluates b only where a held, so a null test in a narrows what
	// follows it; `a || b` evaluates b only where a failed, which is the same
	// fact negated.
	restoreNarrow := func() {}
	if x.Op == ast.BinAnd || x.Op == ast.BinOr {
		facts := map[narrowKey]narrowFact{}
		narrowingsFrom(leftExpr, x.Op == ast.BinAnd, facts)
		var right ir.Expr
		restoreNarrow = c.pushNarrowings(facts, nil, &right)
		defer func() { restoreNarrow() }()
		restorePrelude := c.noPrelude()
		rightExpr := c.checkExpr(x.Right)
		restorePrelude()
		right = rightExpr
		return c.finishBinary(x, leftExpr, rightExpr)
	}
	// A unit on the left is what the right is expected to be: a suffix resolves
	// against an expected type, and the only thing `a == 1000ms` offers the
	// literal is the type of what it is being compared with. Only a unit,
	// because `2 * 3px` would otherwise expect the int the left is.
	rightExpected := operandExpected
	if lt := exprType(leftExpr); ir.UnitDeclOf(c.pkg, lt) != nil {
		rightExpected = lt
	}
	// An enum is what the other side of a comparison is expected to be, so
	// a bare member resolves on either side of `==`: `x == bold`, and
	// `bold == x`, where the member is checked once the right is known. An
	// inline enum has no name to qualify a member with, so this is the
	// only way to compare one against a member.
	if x.Op == ast.BinEq || x.Op == ast.BinNeq {
		lt := exprType(leftExpr)
		if en := comparedEnum(lt); en != nil {
			rightExpected = en
		} else if st := optionElem(lt); unnamedStruct(x.Right) && st != nil && st.Kind == ir.TypeStruct {
			rightExpected = st
		}
	}
	rightExpr := c.checkExprExpecting(x.Right, rightExpected)
	return c.finishBinary(x, leftExpr, rightExpr)
}

// unnamedStruct reports whether e is a struct literal naming no type.
func unnamedStruct(e ast.Expr) bool {
	s, ok := e.(*ast.StructExpr)
	return ok && s.Name == "" && s.Anon == nil && s.Native == nil
}

// comparedEnum is the enum a comparison operand of type t holds -- t itself,
// or the element of an option of one -- or nil.
func comparedEnum(t *ir.Type) *ir.Type {
	if t = optionElem(t); expectedEnumDef(t) != nil {
		return t
	}
	return nil
}

// bareMember reports whether e is a name nothing in scope binds, which a
// comparison checks after its other operand so that it may be a member of
// that operand's enum.
func (c *checker) bareMember(e ast.Expr) bool {
	id, ok := e.(*ast.IdentExpr)
	if !ok {
		return false
	}
	_, bound := c.scope.Lookup(id.Name)
	return !bound
}

func (c *checker) finishBinary(x *ast.BinaryExpr, leftExpr, rightExpr ir.Expr) ir.Expr {
	left := exprType(leftExpr)
	right := exprType(rightExpr)

	// Implicit call: a bare zero-arg computed used as a binary operand is
	// called, comparing/combining its return value. The opposite operand's
	// type drives the expected return (e.g. `count > 0` calls count() → int).
	if wrapped, ret := c.implicitCall(x.Left, left, right); wrapped != nil {
		x.Left = wrapped
		leftExpr = c.checkExpr(x.Left)
		left = ret
	}
	if wrapped, ret := c.implicitCall(x.Right, right, left); wrapped != nil {
		x.Right = wrapped
		rightExpr = c.checkExpr(x.Right)
		right = ret
	}

	// Unify numeric operands: an untyped numeric literal adapts to the other
	// operand's concrete type so arithmetic and comparison run at one width.
	// Two concrete-but-different numeric types are left as-is and rejected by
	// the per-operator checks below (the user must add an explicit cast).
	if left.IsNumeric() && right.IsNumeric() && !left.Equal(right) {
		leftExpr, rightExpr = c.unifyNumericOperands(leftExpr, rightExpr, x.Pos)
		left = exprType(leftExpr)
		right = exprType(rightExpr)
	}
	// Compared with an option of one, a literal takes the option's sized
	// element: `pages == 264` against an option[int64].
	if x.Op == ast.BinEq || x.Op == ast.BinNeq {
		if numericWanted(left) != left && isUntypedNumericConst(rightExpr) {
			rightExpr = c.adaptNumericOperand(rightExpr, left, x.Pos)
			right = exprType(rightExpr)
		} else if numericWanted(right) != right && isUntypedNumericConst(leftExpr) {
			leftExpr = c.adaptNumericOperand(leftExpr, right, x.Pos)
			left = exprType(leftExpr)
		}
	}

	for _, side := range []struct {
		written ast.Expr
		t       *ir.Type
	}{{x.Left, left}, {x.Right, right}} {
		if side.t.Kind == ir.TypeRef && left.Kind != ir.TypeInvalid && right.Kind != ir.TypeInvalid {
			c.error(x.Pos, "operator %s not defined for %s and %s%s", x.Op, left, right, derefHint(side.written, side.t))
			return &ir.Binary{AST: x, Type: TypInvalid, Op: x.Op, Left: leftExpr, Right: rightExpr}
		}
	}

	skip := left.Kind == ir.TypeInvalid || right.Kind == ir.TypeInvalid

	var typ *ir.Type
	switch x.Op {
	case ast.BinAnd, ast.BinOr:
		if !skip && (left.Kind != ir.TypeBool || right.Kind != ir.TypeBool) {
			c.error(x.Pos, "operator %s not defined for %s and %s", x.Op, left, right)
		}
		typ = TypBool
	case ast.BinEq, ast.BinNeq:
		if skip {
			// already reported
		} else if !comparableEq(left, right) {
			c.error(x.Pos, "operator %s not defined for %s and %s", x.Op, left, right)
		} else {
			c.refuseCompare(x.Pos, x.Op, left, right)
		}
		typ = TypBool
	case ast.BinLt, ast.BinLte, ast.BinGt, ast.BinGte:
		if !skip {
			switch {
			case left.IsNumeric() && right.IsNumeric():
				// Numeric comparisons require the same width and signedness.
				if !left.Equal(right) {
					c.error(x.Pos, "operator %s not defined for %s and %s (add an explicit conversion)", x.Op, left, right)
				}
			case left.Kind == ir.TypeString && right.Kind == ir.TypeString:
				// string comparisons OK
			case left.SameUnitType(right) && left.IsSingleBaseUnit():
				// single-base unit comparisons OK (e.g. duration)
			case left.Kind == ir.TypeTypeParam && left.Equal(right) && ordered(left):
				// a parameter `ordered` constrains, bound to one of the above
			default:
				c.error(x.Pos, "operator %s not defined for %s and %s", x.Op, left, right)
			}
		}
		typ = TypBool
	case ast.BinAdd, ast.BinSub:
		if left.Kind == ir.TypeString || right.Kind == ir.TypeString {
			if x.Op == ast.BinAdd {
				if !skip && (left.Kind != ir.TypeString || right.Kind != ir.TypeString) {
					c.error(x.Pos, "operator + not defined for %s and %s", left, right)
				}
				typ = TypString
			} else {
				if !skip {
					c.error(x.Pos, "operator - not defined for %s and %s", left, right)
				}
				typ = TypInvalid
			}
		} else if left.Kind == ir.TypeUnit || right.Kind == ir.TypeUnit {
			// unit +/- unit: both must be same unit type
			if !skip && !left.SameUnitType(right) {
				c.error(x.Pos, "operator %s not defined for %s and %s", x.Op, left, right)
			}
			typ = left
			if typ.Kind != ir.TypeUnit {
				typ = right
			}
		} else if !skip && x.Op == ast.BinAdd && left.Kind == ir.TypeList && right.Kind == ir.TypeList {
			c.error(x.Pos, "operator + not defined for %s and %s: write [...a, ...b] to join two lists", left, right)
			typ = TypInvalid
		} else if !skip && (!left.IsNumeric() || !right.IsNumeric()) {
			// Reported once: unifyNumeric would say it again, of the same pair.
			c.error(x.Pos, "operator %s not defined for %s and %s", x.Op, left, right)
			typ = TypInvalid
		} else {
			typ = c.unifyNumeric(left, right, x.Pos, x.Op)
		}
	case ast.BinMul:
		if !skip {
			switch {
			case left.IsNumeric() && right.IsNumeric():
				typ = c.unifyNumeric(left, right, x.Pos, x.Op)
			case left.Kind == ir.TypeUnit && right.IsNumeric():
				leftExpr, rightExpr, typ = c.scaledUnit(x, leftExpr, rightExpr)
			case left.IsNumeric() && right.Kind == ir.TypeUnit:
				leftExpr, rightExpr, typ = c.scaledUnit(x, leftExpr, rightExpr)
			default:
				c.error(x.Pos, "operator * not defined for %s and %s", left, right)
				typ = TypInvalid
			}
		} else {
			typ = c.unifyNumeric(left, right, x.Pos, x.Op)
		}
	case ast.BinDiv:
		if !skip && writtenZero(rightExpr) {
			c.error(x.Pos, "division by zero")
		}
		if !skip {
			switch {
			case left.IsNumeric() && right.IsNumeric():
				typ = c.unifyNumeric(left, right, x.Pos, x.Op)
			case left.Kind == ir.TypeUnit && right.IsNumeric():
				leftExpr, rightExpr, typ = c.scaledUnit(x, leftExpr, rightExpr)
			case left.SameUnitType(right):
				typ = TypFloat // unit / unit → dimensionless ratio
			default:
				c.error(x.Pos, "operator / not defined for %s and %s", left, right)
				typ = TypInvalid
			}
		} else {
			typ = c.unifyNumeric(left, right, x.Pos, x.Op)
		}
	case ast.BinMod:
		if !skip && writtenZero(rightExpr) {
			c.error(x.Pos, "modulo by zero")
		}
		if !skip {
			switch {
			case left.IsNumeric() && right.IsNumeric():
				typ = c.unifyNumeric(left, right, x.Pos, x.Op)
			case left.Kind == ir.TypeUnit && right.IsNumeric():
				leftExpr, rightExpr, typ = c.scaledUnit(x, leftExpr, rightExpr)
			default:
				c.error(x.Pos, "operator %% not defined for %s and %s", left, right)
				typ = TypInvalid
			}
		} else {
			typ = c.unifyNumeric(left, right, x.Pos, x.Op)
		}
	default:
		panic(fmt.Sprintf("sngl: no type rule for binary operator %v", x.Op))
	}
	return &ir.Binary{AST: x, Type: typ, Op: x.Op, Left: leftExpr, Right: rightExpr}
}

// unifyNumeric returns the common type of two numeric binary operands. Operands
// must already share a width and signedness (untyped literals are adapted to
// the other operand up front); a mismatch is an error requiring an explicit
// conversion. An invalid operand on either side, already reported, flows
// through without a second error.
func (c *checker) unifyNumeric(left, right *ir.Type, pos ast.Pos, op ast.BinaryOp) *ir.Type {
	if left.Kind == ir.TypeInvalid {
		return right
	}
	if right.Kind == ir.TypeInvalid {
		return left
	}
	if left.Equal(right) {
		return left
	}
	// Unit operands keep their prior lenient behavior: a unit combined with a
	// bare scalar yields the unit type (unit * / % scalar is handled by the
	// caller's dedicated branches; this path only sees the fallthrough).
	if left.Kind == ir.TypeUnit {
		return left
	}
	if right.Kind == ir.TypeUnit {
		return right
	}
	c.error(pos, "operator %s not defined for %s and %s (add an explicit conversion)", op, left, right)
	return left
}

func (c *checker) inferUnary(x *ast.UnaryExpr) ir.Expr {
	// Negation of a bare numeric literal in a sized-numeric context folds into
	// a single signed literal so the width's range check sees the true value
	// (e.g. `int8 = -128` is in range even though +128 is not) and codegen
	// emits a valid typed constant rather than -(int8(128)).
	if x.Op == ast.UnaryNeg && c.expected.IsSized() {
		if lit, ok := x.Operand.(*ast.LiteralExpr); ok {
			switch lit.Kind {
			case ast.LiteralInt:
				typ := c.typeIntLiteral(x.Pos, lit.Raw, true, c.expected)
				return &ir.Literal{AST: lit, Type: typ, Value: "-" + lit.Raw}
			case ast.LiteralFloat:
				typ := c.typeFloatLiteral(c.expected)
				return &ir.Literal{AST: lit, Type: typ, Value: "-" + lit.Raw}
			}
		}
	}
	if lit, ok := x.Operand.(*ast.UnitLiteral); ok && x.Op == ast.UnaryNeg {
		return c.inferUnitLiteral(lit, "-")
	}
	// `&x` names storage, not a value, so the unwrap a narrowing would wrap
	// the read in has nothing to be the address of.
	if x.Op == ast.UnaryAddr {
		defer c.suspendNarrowing()()
	}
	operandExpr := c.checkExpr(x.Operand)
	operand := exprType(operandExpr)
	skip := operand.Kind == ir.TypeInvalid
	var typ *ir.Type
	switch x.Op {
	case ast.UnaryNot:
		// Implicit call: zero-arg func returning bool.
		if wrapped, ret := c.implicitCall(x.Operand, operand, TypBool); wrapped != nil {
			x.Operand = wrapped
			operandExpr = c.checkExpr(x.Operand)
			operand = ret
			skip = false
		}
		if !skip && operand.Kind != ir.TypeBool {
			c.error(x.Pos, "operator ! not defined for %s%s", operand, derefHint(x.Operand, operand))
		}
		typ = TypBool
	case ast.UnaryNeg:
		if operand.Kind == ir.TypeUnit {
			return negatedUnit(ir.UnitDeclOf(c.pkg, operand), operandExpr)
		}
		if !skip && !operand.IsNumeric() {
			c.error(x.Pos, "operator - not defined for %s%s", operand, derefHint(x.Operand, operand))
			skip = operand.Kind == ir.TypeRef
		}
		typ = operand
		if skip {
			typ = TypInvalid
		}
	case ast.UnaryAddr:
		if !skip && !c.isAddressable(operandExpr) {
			c.error(x.Pos, "cannot take address of non-lvalue expression")
		}
		typ = ir.RefOf(operand)
	case ast.UnaryDeref:
		if skip {
			typ = TypInvalid
		} else if operand.Kind != ir.TypeRef {
			c.error(x.Pos, "cannot dereference non-ref type %s", operand)
			typ = TypInvalid
		} else {
			return derefExpr(operandExpr, operand.Elems[0], x)
		}
	default:
		panic(fmt.Sprintf("sngl: no type rule for unary operator %v", x.Op))
	}
	return &ir.Unary{AST: x, Type: typ, Op: x.Op, Operand: operandExpr}
}

// negatedUnit is -e, a value of ud, as the difference every target already
// writes base by base.
func negatedUnit(ud *ir.UnitDef, e ir.Expr) ir.Expr {
	t := exprType(e)
	zero := &ir.Literal{Type: t, Value: "0", Suffix: ud.Bases()[0].Name}
	return &ir.Binary{Op: ast.BinSub, Type: t, Left: zero, Right: e}
}

// isAddressable reports whether e is an lvalue suitable as the operand of `&`.
// Per the NoLambda spec: Idents resolving to *Var or *Param, Selects bottoming
// out at one of those or at what a reference refers to, and Index against an
// addressable list operand.
func (c *checker) isAddressable(e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Ident:
		switch x.Sym.In(c.pkg).(type) {
		case *ir.Var, *ir.Param:
			return true
		}
		return false
	case *ir.Select:
		return c.isAddressable(x.Operand)
	case *ir.Index:
		return c.isAddressable(x.Operand)
	case *ir.Unary:
		return x.Op == ast.UnaryDeref
	}
	return false
}

func (c *checker) inferTernary(x *ast.TernaryExpr) ir.Expr {
	// The condition is a bool whatever the ternary is expected to be: read
	// expecting the float `g = n != 0 ? 1.0 : 0.0` assigns, its 0 was a float
	// beside the int n.
	condExpr := c.checkExprExpecting(x.Cond, ir.TypBool)
	// A function taking nothing and returning a bool is called, as an if's
	// condition is.
	if t := exprType(condExpr); t != nil {
		if call, _ := c.implicitCall(x.Cond, t, TypBool); call != nil {
			condExpr = c.checkExprExpecting(call, ir.TypBool)
		}
	}
	// Expecting a bool says what an untyped condition is; it does not refuse
	// another type, which reached Go as `if n {`.
	if t := exprType(condExpr); t != nil && t.Kind != ir.TypeInvalid && t.Kind != ir.TypeBool {
		c.error(x.Pos, "ternary condition must be bool, got %s%s", t, derefHint(x.Cond, t))
	}
	// The arms of a ternary are the two branches of an if, so a null test in
	// the condition narrows them the same way.
	restorePrelude := c.noPrelude()
	defer restorePrelude()
	arm := func(e ast.Expr, positive bool, expected *ir.Type) ir.Expr {
		facts := map[narrowKey]narrowFact{}
		narrowingsFrom(condExpr, positive, facts)
		var region ir.Expr
		restore := c.pushNarrowings(facts, nil, &region)
		got := c.checkExprExpecting(e, expected)
		region = got
		restore()
		return got
	}
	// An empty literal arm has no type of its own, so where nothing is
	// expected it takes the other arm's: `n != null ? [n] : []`.
	var thenExpr, elseExpr ir.Expr
	if c.expected == nil && emptyLiteral(x.Then) && !emptyLiteral(x.Else) {
		elseExpr = arm(x.Else, false, nil)
		thenExpr = arm(x.Then, true, exprType(elseExpr))
	} else {
		thenExpr = arm(x.Then, true, c.expected)
		expected := c.expected
		if expected == nil && emptyLiteral(x.Else) {
			expected = exprType(thenExpr)
		}
		elseExpr = arm(x.Else, false, expected)
	}
	// Checked expecting an option, an arm reading a narrowed option is that
	// option, while a bare arm beside it is its element: `f(o == null ? 1.0
	// : o)` for an option[float] parameter. The ternary is the option, the
	// bare arm promoted into it; typed as the bare arm, it held an option a
	// target spelled where a float was declared (`var __lt float64 =
	// snglSome(2.0)`).
	thenExpr, elseExpr = c.optionArms(thenExpr, elseExpr, x.Pos)
	typ := exprType(thenExpr)
	// `on ? null : x` is the option the else arm was promoted into.
	if typ != nil && typ.Kind == ir.TypeNull {
		if et := exprType(elseExpr); et != nil && et.Kind == ir.TypeOption {
			typ = et
		}
	}
	thenExpr, elseExpr = armOfOption(thenExpr, typ), armOfOption(elseExpr, typ)
	// Both ternary arms must share a numeric type. An untyped literal arm
	// adapts to the other arm's concrete type; two concrete-but-different
	// numeric arms need an explicit conversion (no implicit promotion).
	tt, et := exprType(thenExpr), exprType(elseExpr)
	if tt != nil && et != nil && tt.IsNumeric() && et.IsNumeric() && !tt.Equal(et) {
		thenExpr, elseExpr = c.unifyNumericOperands(thenExpr, elseExpr, x.Pos)
		typ = exprType(thenExpr)
		if tt2, et2 := exprType(thenExpr), exprType(elseExpr); !tt2.Equal(et2) {
			c.error(x.Pos, "ternary branches have mismatched types %s and %s (add an explicit conversion)", tt2, et2)
		}
	} else if stringReprBesideString(tt, et) && et.IsAssignableTo(tt) {
		// The else arm is assigned into the ternary's type, which is the
		// then arm's: a date beside a string held both as they were written,
		// and the temporary a target declares for it took only one.
		elseExpr = c.coerce(x.Else, elseExpr, tt, initSlot(*x.Else.ExprPos()))
	} else if armsDisagree(tt, et) {
		// A bare name an arm meant as a member of the enum the other arm is
		// reads whatever the scope binds under it, a component of the same
		// name, and the ternary took the first arm's type whatever the
		// second's was.
		w, g := ir.Contrast(tt, et)
		c.error(x.Pos, "ternary branches have mismatched types %s and %s", w, g)
	}
	return &ir.Ternary{AST: x, Type: typ, Cond: condExpr, Then: thenExpr, Else: elseExpr}
}

// armOfOption is an arm's value as the option typ the arms join to: a bare
// value promoted into it, and null converted to it, since the null of one
// option is not always spelled as another's is.
func armOfOption(arm ir.Expr, typ *ir.Type) ir.Expr {
	if typ == nil || typ.Kind != ir.TypeOption {
		return arm
	}
	if t := exprType(arm); t != nil && t.Kind == ir.TypeNull {
		return wrapIfNeeded(arm, typ)
	}
	return wrapOptionIfNeeded(arm, typ)
}

// stringReprBesideString reports whether one of a and b is a string and the
// other a struct with a string form: a date, a time, a datetime.
func stringReprBesideString(a, b *ir.Type) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Kind == ir.TypeString && ir.StringReprStruct(b) || ir.StringReprStruct(a) && b.Kind == ir.TypeString
}

// emptyLiteral reports whether e is an empty list or map literal, `[]`,
// which has no type until something says what it holds.
func emptyLiteral(e ast.Expr) bool {
	switch n := e.(type) {
	case *ast.ListExpr:
		return len(n.Elements) == 0
	case *ast.MapLit:
		return len(n.Entries) == 0
	case *ast.ParenExpr:
		return emptyLiteral(n.Inner)
	}
	return false
}

// armsDisagree reports whether a ternary's arms are of two types neither of
// which the other is assignable to. A `null` arm is the absence the ternary's
// slot holds, as a `null` written there would be.
func armsDisagree(then, els *ir.Type) bool {
	if then == nil || els == nil {
		return false
	}
	for _, t := range []*ir.Type{then, els} {
		if t.Kind == ir.TypeInvalid || t.Kind == ir.TypeNull {
			return false
		}
	}
	return !els.IsAssignableTo(then) && !then.IsAssignableTo(els)
}

// optionArms promotes the bare arm of a ternary whose other arm is an option
// of its type into that option, an untyped number adapting to the option's
// number first, and leaves any other pair as it is.
func (c *checker) optionArms(then, els ir.Expr, pos ast.Pos) (ir.Expr, ir.Expr) {
	if opt := c.optionFor(then, els, pos); opt != nil {
		return opt, els
	}
	if opt := c.optionBesideNull(then, els); opt != nil {
		return opt, els
	}
	if opt := c.optionBesideNull(els, then); opt != nil {
		return then, opt
	}
	if opt := c.optionFor(els, then, pos); opt != nil {
		return then, opt
	}
	return then, els
}

// optionBesideNull is bare promoted into an option of its type where the other
// arm is `null`: `on ? #ff0000 : null` is an option[color], the option the
// ternary is expected to be where its element is bare's. Typed as the bare
// arm, a Go target declared the temporary the ternary lowers to as a color and
// assigned it nil. A type null is already a value of -- a function -- is left
// as it is, since there `null` is that type's own value and no option's none.
func (c *checker) optionBesideNull(bare, other ir.Expr) ir.Expr {
	bt, ot := exprType(bare), exprType(other)
	if bt == nil || ot == nil || ot.Kind != ir.TypeNull {
		return nil
	}
	switch bt.Kind {
	case ir.TypeOption, ir.TypeNull, ir.TypeInvalid:
		return nil
	}
	if ot.IsAssignableTo(bt) {
		return nil
	}
	opt := ir.OptionOf(bt)
	if e := c.expected; e != nil && e.Kind == ir.TypeOption && len(e.Elems) == 1 && bt.Equal(e.Elems[0]) {
		opt = e
	}
	return wrapOptionIfNeeded(bare, opt)
}

// optionFor is bare promoted into the option other is, or nil where bare is
// no value of its element.
func (c *checker) optionFor(bare, other ir.Expr, pos ast.Pos) ir.Expr {
	bt, ot := exprType(bare), exprType(other)
	if bt == nil || ot == nil || ot.Kind != ir.TypeOption || len(ot.Elems) != 1 || ot.Elems[0] == nil {
		return nil
	}
	switch bt.Kind {
	case ir.TypeOption, ir.TypeNull, ir.TypeInvalid:
		return nil
	}
	el := ot.Elems[0]
	if !el.Equal(bt) {
		if !el.IsNumeric() || !bt.IsNumeric() || !isUntypedNumericConst(bare) {
			return nil
		}
		bare = c.adaptNumericOperand(bare, el, pos)
	}
	return wrapOptionIfNeeded(bare, ot)
}

func (c *checker) inferCall(x *ast.CallExpr) (out ir.Expr) {
	// What a call to one of these intrinsics is handed is held to rules its
	// signature cannot state.
	defer func() {
		out = c.textConversion(x, out)
		c.refuseSetContextName(out)
		c.checkI18nCall(x, out)
		c.checkCodecCall(x, out)
	}()
	stmtCall := c.stmtCall
	c.stmtCall = nil
	if x != stmtCall {
		c.refuseExprErrorHandler(x)
	}
	if out, ok := c.instantiatedCall(x); ok {
		return out
	}
	if sel, ok := x.Func.(*ast.SelectExpr); ok {
		return c.inferMethodCall(sel, x)
	}

	// Check if it's a builtin conversion. Only primitive→primitive conversions
	// are permitted, except to string: `string(x)` is `x.format()`.
	if ident, ok := x.Func.(*ast.IdentExpr); ok {
		// A scalar cast and a struct-backed one (color/date/time) are both
		// found through scope, so a program's own declaration of the name is
		// no cast.
		if sym, ok := c.scope.Lookup(ident.Name); ok {
			sym = c.aliasedDecl(sym)
			if typ, kind, ok := scalarOf(sym); ok && kind.IsConvertibleScalar() {
				return c.inferBuiltinConversion(x, typ, ident.Name)
			}
			if target, ok := stringReprCast(sym); ok {
				return c.inferBuiltinConversion(x, target, ident.Name)
			}
		}
	}

	// `this`-elision for bare sibling-method calls: inside a method body,
	// `foo()` resolves to `this.foo()` when the receiver type has a method
	// `foo` and `foo` is not otherwise in scope.
	if ident, ok := x.Func.(*ast.IdentExpr); ok {
		if _, inScope := c.scope.Lookup(ident.Name); !inScope {
			if recv := c.currentRecvType(); recv != nil {
				if name := recvTypeName(recv); name != "" {
					if _, ok := c.lookupMethod(name, ident.Name); ok {
						// Component sibling-method calls fall through to the
						// regular path below: inferIdent resolves the bare name
						// via the currentComponent path to a receiver-stripped
						// func, and the call is built WITHOUT an explicit `this`
						// arg (Pattern A) — identical to a bare `name` reference.
						// passNoImplicitRecv / codegen then supply the
						// per-instance receiver (`m`/`state`). Building
						// `this.name()` here instead leaks the receiver *param*
						// into Args[0], which codegen emits as a literal `this`
						// (undefined in Go → compile error; wrong receiver in JS
						// → runtime error). Struct/enum receivers still need the
						// explicit `this` selector — their `this` is a real
						// emitted parameter.
						if _, isComp := recv.Decl.In(c.pkg).(*ir.Component); !isComp {
							sel := &ast.SelectExpr{
								Pos:     ident.Pos,
								Operand: &ast.IdentExpr{Pos: ident.Pos, Name: ir.ReceiverParam},
								Field:   ident.Name,
							}
							return c.inferMethodCall(sel, x)
						}
					}
				}
			}
		}
	}

	calleeExpr := c.checkTypeOperand(x.Func, nil)
	calleeType := exprType(calleeExpr)

	// A node already made -- `text("a")("b")`, a var holding one -- is a value
	// of its component's type, not the component's name, and calling it would
	// make another node from the second argument list alone.
	if calleeType.Kind == ir.TypeComponent && !namesComponent(calleeExpr) {
		c.error(x.Pos, "a %s node is not a function: only the component's name makes one", calleeType)
		return &ir.Call{AST: x, Type: TypInvalid, Args: c.checkCallArgs(x.Args, nil)}
	}
	// Component instantiation in expression position: text(value="hi")
	if calleeType.Kind == ir.TypeComponent {
		if comp, ok := calleeType.Decl.In(c.pkg).(*ir.Component); ok {
			c.takeCallTypeArgs(x, comp.TypeParams)
			args := c.checkComponentCallArgs(x, comp)
			return &ir.Call{AST: x, Type: calleeType, Args: args}
		}
		return &ir.Call{AST: x, Type: calleeType, Args: c.checkCallArgs(x.Args, nil)}
	}

	var sig *ir.FuncSig
	if calleeType.Kind == ir.TypeFunc && calleeType.Sig != nil {
		sig = calleeType.Sig
	}

	// Anything still not func-typed here is not callable: the conversion
	// (cast) forms above have already claimed the castable types, and
	// components were handled as instantiation. Reaching this point with a
	// type name means a cast to a type that has no cast, and with a value
	// means calling a non-function.
	//
	// An invalid callee was reported where it went wrong, so a call on it
	// reports nothing more.
	if calleeType.Kind == ir.TypeUnit {
		return c.inferUnitConversion(x, calleeType)
	}
	if calleeType.Kind != ir.TypeFunc && calleeType.Kind != ir.TypeInvalid {
		c.errorNotCallable(x, calleeExpr, calleeType)
		return &ir.Call{AST: x, Type: TypInvalid, Args: c.checkCallArgs(x.Args, nil)}
	}

	var written map[string]*ir.Type
	if sig != nil {
		written = c.takeCallTypeArgs(x, sig.TypeParams)
	}
	if sig != nil && len(sig.TypeParams) > 0 {
		sig = c.inferTypeParams(x.Pos, sig, x.Args, written)
	}

	args := c.checkCallArgs(x.Args, sig)

	var resolvedFunc *ir.Func
	if ident, ok := x.Func.(*ast.IdentExpr); ok {
		if sym, ok := c.scope.Lookup(ident.Name); ok {
			if f, ok := sym.(*ir.Func); ok {
				resolvedFunc = f
			}
		}
		// Bare component-method ref doesn't appear in regular scope (only
		// receiver-less funcs are declared). Recover the binding from the
		// already-checked callee ident's Sym so downstream passes (computed
		// inlining, codegen) see Func instead of just Callee.
		if resolvedFunc == nil {
			if id, ok := calleeExpr.(*ir.Ident); ok {
				if f, ok := id.Sym.In(c.pkg).(*ir.Func); ok {
					resolvedFunc = f
				}
			}
		}
	}

	retType := callRetType(sig)
	call := &ir.Call{AST: x, Type: retType, Func: ir.RefTo(resolvedFunc), Args: args}
	if resolvedFunc == nil {
		call.Callee = calleeExpr
	}
	return call
}

// inferUnitConversion type-checks `duration(1m)`: a cast that exists to name
// the unit, so a literal written where nothing else expects one can still say
// which unit it means. `t.assert(duration(1m) == 60s)` is the shape -- the
// leading operand of a bare expression, which no annotation reaches.
//
// It converts nothing. A unit value is already a magnitude in its base, so the
// operand has to *be* of the unit rather than be turned into it: this supplies
// the expected type and then checks that what came back agrees. Casting a
// number to a unit is still refused, and the message errorNotCallable gave for
// every unit cast is what says so.
func (c *checker) inferUnitConversion(x *ast.CallExpr, target *ir.Type) ir.Expr {
	if len(x.Args.Args) != 1 {
		c.error(x.Pos, "%s(): expected 1 argument, got %d", target, len(x.Args.Args))
		return &ir.Conversion{AST: x, Type: target}
	}
	arg, _ := x.Args.Args[0].(ast.Arg)
	if arg.Value == nil {
		return &ir.Conversion{AST: x, Type: target}
	}
	argExpr := c.checkExprExpecting(arg.Value, target)
	if from := exprType(argExpr); from != nil && from.Kind != ir.TypeInvalid && !from.Equal(target) {
		c.error(x.Pos, "cannot cast %s to unit %s (a unit value is written as a literal, e.g. 5%s)", from, target, target)
	}
	return argExpr
}

// textConversion is out, a call of sngl:builtin's `_text`, as the
// conversion it stands for: the target's own text for a value of a type it
// has one for, which is what each builtin format is written over. Any other
// call is out.
func (c *checker) textConversion(x *ast.CallExpr, out ir.Expr) ir.Expr {
	call, ok := out.(*ir.Call)
	if !ok || call.Func.In(c.pkg) == nil || call.Func.In(c.pkg).Builtin != ir.BuiltinText || len(call.Args) != 1 {
		return out
	}
	operand := call.Args[0].Value
	if from := exprType(operand); from != nil && !from.Equal(TypString) && !primitiveConvertible(from, TypString) {
		c.error(x.Pos, "%s has no text of the target's: declare a format and call it", from)
	}
	return &ir.Conversion{AST: x, Type: TypString, Operand: operand}
}

// stringReprCast reports the cast target when sym is one of the string-repr
// structs — color, date, time, datetime — which are stdlib StructDef-backed
// rather than scalar primitives, so LookupBuiltinScalar does not answer for
// them.
//
// The #[builtin] mark on the resolved declaration is what answers, never the
// name written at the call site: `date(…)` and `time.date(…)` reach one
// StructDef and must build the one ir.Conversion.
func stringReprCast(sym ir.Symbol) (*ir.Type, bool) {
	sd, ok := sym.(*ir.StructDef)
	if !ok || !sd.Builtin.IsStringRepr() {
		return nil, false
	}
	t := sd.SymType()
	if t == nil {
		return nil, false
	}
	return t, true
}

// inferBuiltinConversion type-checks `T(x)` where T is a builtin primitive
// target (int/float/string/bool). The operand must be a primitive whose kind
// appears in the allow-list for the target; other types surface a diagnostic.
func (c *checker) inferBuiltinConversion(x *ast.CallExpr, target *ir.Type, name string) ir.Expr {
	if len(x.Args.Args) != 1 {
		args := c.checkCallArgs(x.Args, nil)
		var operand ir.Expr
		if len(args) > 0 {
			operand = args[0].Value
		}
		c.error(x.Pos, "%s(): expected 1 argument, got %d", name, len(x.Args.Args))
		return &ir.Conversion{AST: x, Type: target, Operand: operand}
	}
	arg, _ := x.Args.Args[0].(ast.Arg)
	// `string(x)` is the field `"{x}"`: x's format, a zero-arg function
	// called first.
	if target.Kind == ir.TypeString && arg.Value != nil && arg.Name == "" {
		return c.interpolateFormat(arg.Value)
	}
	// Implicit func() T collapse: `int(fn)` where fn: func() T becomes
	// `int(fn())` so zero-arg funcs can flow into a cast like any other
	// value.
	if arg.Value != nil {
		argExpr := c.checkExprExpecting(arg.Value, nil)
		from := exprType(argExpr)
		if from != nil && from.Kind == ir.TypeFunc && from.Sig != nil &&
			len(from.Sig.Params) == 0 && from.Sig.Return != nil {
			call := &ast.CallExpr{Pos: *arg.Value.ExprPos(), Func: arg.Value}
			x.Args.Args[0] = ast.Arg{Name: arg.Name, Value: call}
			argExpr = c.checkExprExpecting(call, nil)
		}
		argExpr = c.adaptNumericOperand(argExpr, target, *arg.Value.ExprPos())
		from = exprType(argExpr)
		// primitiveConvertible takes the types themselves: color, date, time
		// and datetime are all TypeStruct, so the kinds alone cannot say which
		// one, and an identity cast has to be told apart from a cast between
		// two different string-repr types.
		if ud := multiBaseUnitCast(from, target); ud != nil {
			c.error(x.Pos, "%s(): %s carries a magnitude per base, so it has no single number; read one with %s",
				name, from, baseNameList(ud))
		} else if from != nil && from.Kind == ir.TypeString && target.Kind != ir.TypeString && !ir.StringReprStruct(target) {
			c.error(x.Pos, "%s(): a string is parsed, not converted: %s", name, stringParse(target))
		} else if from != nil && !from.Equal(target) && !primitiveConvertible(from, target) {
			c.error(x.Pos, "%s(): cannot convert %s", name, from)
		}
		return &ir.Conversion{AST: x, Type: target, Operand: argExpr}
	}
	return &ir.Conversion{AST: x, Type: target}
}

// stringParse is what reads a string as target: a number's parse, which
// answers null where the string writes none, and a bool's comparison.
func stringParse(target *ir.Type) string {
	switch target.Kind {
	case ir.TypeInt:
		return "int.parse(s), or int.parse(s).or(0) for a default"
	case ir.TypeFloat:
		return "float.parse(s), or float.parse(s).or(0.0) for a default"
	case ir.TypeBool:
		return `compare it, s == "true"`
	}
	return "it has no conversion from string"
}

// staticReceiverSym is the declaration a method call's operand names, when it
// names one rather than being a value.
//
// Both spellings, because a type reached through a package is the same type:
// `Point.polar(…)` under a dot import, and `draw.Point.polar(…)` under an
// alias. Only the first was recognized, so the second was evaluated as a
// *value* and every argument bound one parameter late -- `Point.polar(c, r, a)`
// reported "cannot pass Point as float", which names the symptom and not the
// cause.
func (c *checker) staticReceiverSym(operand ast.Expr) ir.Symbol {
	switch op := operand.(type) {
	case *ast.IdentExpr:
		if sym, ok := c.scope.Lookup(op.Name); ok {
			return c.aliasedDecl(sym)
		}
	case *ast.SelectExpr:
		ident, ok := op.Operand.(*ast.IdentExpr)
		if !ok {
			return nil
		}
		sym, ok := c.scope.Lookup(ident.Name)
		if !ok {
			return nil
		}
		ns, ok := sym.(*ir.Namespace)
		if !ok || ns.Pkg == nil {
			return nil
		}
		if member, ok := ns.Pkg.Symbols.LookupMember(op.Field); ok {
			return c.aliasedDecl(member)
		}
	}
	return nil
}

// isTypeSym reports whether sym is a declaration that names a type, which is
// what makes a method call on it static.
func isTypeSym(sym ir.Symbol) bool {
	switch sym.(type) {
	case *ir.TypeSym, *ir.StructDef, *ir.EnumDef, *ir.UnitDef:
		return true
	}
	return false
}

// inferQualifiedCall is a call of another package's member named through
// the import, `math.sqrt(x)` or `ui.vbox(…)`: the call is qualified by the
// import, which is not a value and so is no receiver.
func (c *checker) inferQualifiedCall(sel *ast.SelectExpr, call *ast.CallExpr, ns *ir.Namespace, ident *ast.IdentExpr) ir.Expr {
	// An import that resolved to no package -- a check with no resolver --
	// has no members to call, and the import is where that is the problem.
	if ns.Pkg == nil {
		return &ir.Call{AST: call, Type: TypInvalid, Qualifier: ns, Args: c.checkCallArgs(call.Args, nil)}
	}
	if ns.Pkg != nil {
		if fsym, ok := ns.Pkg.Symbols.LookupMember(sel.Field); ok {
			if c.rejectUnexported(sel.Pos, fsym) {
				return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
			}
			// A host declaration whose types SNGL cannot spell is no more
			// callable through its package than it is read through it
			// (inferQualified): unreported, `api.f()` checked as a call of
			// an invalid type and the build failed on it.
			if reason := unusableReason(fsym); reason != "" {
				c.reportUnusable(sel.Pos, ident.Name+"."+sel.Field, fsym)
				return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
			}
			// Component in namespace — validate visibility and props.
			if comp, ok := fsym.(*ir.Component); ok {
				// Private component filter: only for imported user
				// packages. Identity, not name — the stdlib is
				// bound under whatever alias the file chose.
				if ns.Pkg != c.stdlibPkg && len(sel.Field) > 0 && sel.Field[0] >= 'a' && sel.Field[0] <= 'z' {
					c.error(sel.Pos, "unknown component %q in package %s", sel.Field, ident.Name)
					return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
				}
				c.takeCallTypeArgs(call, comp.TypeParams)
				args := c.checkComponentCallArgs(call, comp)
				c.validateCallStmtComponentArgs(call, comp)
				return &ir.Call{AST: call, Type: comp.SymType(), Qualifier: ns, Args: args}
			}
			// A qualified unit names a type, and naming one is the
			// point of the cast: `time.duration(1m)` is the same
			// expected-type provider the bare `duration(1m)` is.
			if ud, ok := fsym.(*ir.UnitDef); ok {
				return c.inferUnitConversion(call, ud.SymType())
			}
			// An ir.Call is not what the optimizer folds.
			if target, ok := stringReprCast(fsym); ok {
				return c.inferBuiltinConversion(call, target, ident.Name+"."+sel.Field)
			}
			// An alias of a scalar converts as the bare name does:
			// `api.UINT(n)` is `UINT(n)`.
			if typ, kind, ok := scalarOf(c.aliasedDecl(fsym)); ok && kind.IsConvertibleScalar() {
				return c.inferBuiltinConversion(call, typ, ident.Name+"."+sel.Field)
			}
			if fn, ok := fsym.(*ir.Func); ok && fn.Builtin == ir.BuiltinHeard {
				return c.heardCall(call, fn, ns)
			}
			t := c.symType(fsym)
			// What is neither a function nor a value holding one is no
			// call, as a bare name is none: a struct named through its
			// package had been a call of nothing every backend refused.
			if _, isVar := fsym.(*ir.Var); !isVar && t != nil && t.Kind != ir.TypeFunc && t.Kind != ir.TypeInvalid {
				c.errorNotCallable(call, &ir.Ident{Type: t, Name: sel.Field, Sym: ir.RefTo(fsym)}, t)
				return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
			}
			var sig *ir.FuncSig
			if t != nil && t.Kind == ir.TypeFunc && t.Sig != nil {
				sig = t.Sig
			}
			// Infer generic type params from arguments (e.g. the
			// html.frontend[T]/html.backend[T] placement directives),
			// mirroring the bare-call path above.
			var written map[string]*ir.Type
			if sig != nil {
				written = c.takeCallTypeArgs(call, sig.TypeParams)
			}
			if sig != nil && len(sig.TypeParams) > 0 {
				sig = c.inferTypeParams(call.Pos, sig, call.Args, written)
			}
			args := c.checkCallArgs(call.Args, sig)
			var resolvedFunc *ir.Func
			if f, ok := fsym.(*ir.Func); ok {
				resolvedFunc = f
			}
			var retType *ir.Type
			if sig != nil {
				retType = callRetType(sig)
			} else {
				retType = t
			}
			// A func value the package holds is called through what it
			// holds: the callee is the qualified read of it.
			if v, ok := fsym.(*ir.Var); ok && resolvedFunc == nil {
				callee := &ir.Ident{Type: t, Name: v.Name, Sym: ir.SymRef(v), Qualifier: ns, SelAST: sel}
				return &ir.Call{AST: call, Type: retType, Callee: callee, Args: args}
			}
			return &ir.Call{AST: call, Type: retType, Func: ir.RefTo(resolvedFunc), Qualifier: ns, Args: args}
		}
	}
	// A name the package does not declare (e.g. html.code).
	if resolved := c.nsMember(sel.Pos, ns, sel.Field); resolved != nil {
		t := resolved.SymType()
		if t == nil {
			t = TypInvalid
		}
		args := c.checkCallArgs(call.Args, nil)
		return &ir.Call{AST: call, Type: t, Qualifier: ns, Args: args}
	}
	c.error(sel.Pos, "unknown component %q in package %s", sel.Field, ident.Name)
	return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
}

// heardCall is a call of `events.heard`, whose argument names an event of the
// component being checked rather than giving a value.
func (c *checker) heardCall(call *ast.CallExpr, fn *ir.Func, ns *ir.Namespace) ir.Expr {
	out := &ir.Call{AST: call, Type: ir.TypBool, Func: ir.RefTo(fn), Qualifier: ns}
	if len(call.Args.Args) == 1 && c.currentComponent != nil {
		if arg, ok := call.Args.Args[0].(ast.Arg); ok {
			if id, ok := arg.Value.(*ast.IdentExpr); ok {
				if evt := c.currentComponent.EventNamed(id.Name); evt != nil {
					p := propParam(evt)
					out.Args = []ir.CallArg{{Value: &ir.Ident{AST: id, Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}}}
					return out
				}
			}
		}
	}
	c.error(call.Pos, "%s takes an event of the component that asks", fn.Name)
	out.Type = TypInvalid
	return out
}

func (c *checker) inferMethodCall(sel *ast.SelectExpr, call *ast.CallExpr) ir.Expr {
	if ns, ident := c.namespaceOperand(sel.Operand); ns != nil {
		return c.inferQualifiedCall(sel, call, ns, ident)
	}
	// A generic type written with its arguments, `queue[int].new()`, names
	// the type at them: the method is static, and its receiver's
	// parameters are bound by the brackets rather than inferred.
	if ix, ok := sel.Operand.(*ast.IndexExpr); ok {
		if sym := c.staticReceiverSym(ix.Operand); isTypeSym(sym) {
			if te, ok := ast.TypeFromExpr(ix); ok {
				t := c.resolveType(te)
				return c.inferMethodCallOn(sel, call, &ir.Ident{Name: sym.SymName(), Sym: ir.RefTo(sym), Type: t}, true)
			}
		}
	}
	// Determine if operand is a type name (static call) vs a value (instance call).
	isStatic := isTypeSym(c.staticReceiverSym(sel.Operand))
	return c.inferMethodCallOn(sel, call, c.checkTypeOperand(sel.Operand, nil), isStatic)
}

// inferMethodCallOn is inferMethodCall with its operand already checked as
// receiverExpr: sel names the method and call carries its arguments.
func (c *checker) inferMethodCallOn(sel *ast.SelectExpr, call *ast.CallExpr, receiverExpr ir.Expr, isStatic bool) ir.Expr {
	receiver := exprType(receiverExpr)

	if c.rejectVoidReceiver(receiver, sel.Operand) {
		return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
	}

	receiverExpr, receiver = callComputedOperand(receiverExpr, receiver)
	// A method of what a reference refers to is called through it, as a
	// field of it is read: `s.add(7)` with s a `ref[Stack]` is (*s).add(7).
	if _, isRef := refElem(receiver); isRef {
		receiverExpr = c.derefOf(receiverExpr)
		receiver = exprType(receiverExpr)
	}

	typeName := receiver.String()
	if receiver.Decl.In(c.pkg) != nil {
		if owner, isSym := receiver.Decl.In(c.pkg).(ir.Symbol); isSym &&
			c.rejectForeignUnexported(sel.Pos, owner, typeName, sel.Field) {
			return &ir.Call{AST: call, Type: TypInvalid, Args: c.checkCallArgs(call.Args, nil)}
		}
	}
	fn, recv, ok := c.resolveMethod(receiver, sel.Field)
	if ok && recv != receiver {
		receiver = recv
		typeName = receiver.String()
	}
	if ok {
		sig := fn.FuncSig()
		// The written type arguments are the method's own, after its
		// receiver's, which the receiver binds.
		written := c.takeCallTypeArgs(call, sig.TypeParams)
		// recvParamStyle tracks whether the receiver is passed as the first
		// explicit param (receiver-as-first-param convention) vs. a new-style
		// RecvTypeParams method where the receiver is implicit (not a param).
		// A constraint's function takes its receiver implicitly as well.
		recvParamStyle := len(sig.RecvTypeParams) == 0 && !ir.ReceiverOutsideParams(fn)

		// If the method was declared with receiver-level type params
		// (e.g. func list[T].filter(...)), bind them from the receiver's concrete
		// type arguments before any other type-param work.
		if !recvParamStyle && !isStatic {
			bindings := make(map[string]*ir.Type, len(sig.RecvTypeParams))
			if len(receiver.Elems) == len(sig.RecvTypeParams) {
				for i, tp := range sig.RecvTypeParams {
					bindings[tp.Name] = receiver.Elems[i]
				}
			} else {
				// Receiver kind matches but no concrete elems (e.g. bare "list" in
				// stdlib lookup). Fall back to binding against Params[0] if present.
				if len(sig.Params) > 0 {
					ir.BindTypeParams(sig.Params[0].Type, receiver, bindings)
				}
			}
			c.checkNarrowedReceiver(call, fn, sig.RecvTypeParams, bindings)
			if len(bindings) > 0 {
				// Substitute the recv bindings and clear RecvTypeParams so the
				// shifted-sig path below doesn't re-examine them.
				substituted := sig.Substitute(bindings)
				sig = &ir.FuncSig{
					Params:     substituted.Params,
					Return:     substituted.Return,
					TypeParams: substituted.TypeParams,
					// RecvTypeParams intentionally omitted: consumed by substitution.
					Purity:    substituted.Purity,
					Color:     substituted.Color,
					PolyParam: substituted.PolyParam,
				}
			}
			// Desugared nested methods on generic types carry both
			// RecvTypeParams AND an explicit first `this` param. After the
			// RecvTypeParams are consumed by substitution, the receiver is the
			// first explicit param — switch to recvParamStyle so the call-arg
			// dispatch shifts past it.
			if len(sig.Params) > 0 && sig.Params[0].Receiver {
				recvParamStyle = true
			}
		}
		// A static call names the receiver as its first argument, so the
		// receiver's type params are inferable from the arguments like any
		// other. Handing them to the same inference is what makes
		// `Box.same(b)` mean what `b.same()` means.
		if isStatic && len(sig.RecvTypeParams) > 0 && len(receiver.Elems) == len(sig.RecvTypeParams) {
			bindings := make(map[string]*ir.Type, len(sig.RecvTypeParams))
			for i, tp := range sig.RecvTypeParams {
				bindings[tp.Name] = receiver.Elems[i]
			}
			c.checkNarrowedReceiver(call, fn, sig.RecvTypeParams, bindings)
			substituted := sig.Substitute(bindings)
			sig = &ir.FuncSig{
				Params:     substituted.Params,
				Return:     substituted.Return,
				TypeParams: substituted.TypeParams,
				Purity:     substituted.Purity,
				Color:      substituted.Color,
				PolyParam:  substituted.PolyParam,
			}
		}
		if isStatic && len(sig.RecvTypeParams) > 0 {
			merged := *sig
			merged.TypeParams = append(append([]ir.TypeParam(nil), sig.RecvTypeParams...), sig.TypeParams...)
			merged.RecvTypeParams = nil
			sig = &merged
		}
		if len(sig.TypeParams) > 0 {
			// For instance calls using the old-style receiver-as-param convention,
			// bind receiver to param[0] before inferring from explicit args so
			// that e.g. list[int].length() binds T=int.
			if recvParamStyle && !isStatic && len(sig.Params) > 0 && (sig.Params[0].Receiver || !bareTypeParam(sig.Params[0])) {
				bindings := make(map[string]*ir.Type)
				ir.BindTypeParams(sig.Params[0].Type, receiver, bindings)
				if len(bindings) > 0 {
					sig = sig.Substitute(bindings)
				}
			}
			// Infer the rest against the parameters the call actually fills.
			// For an instance call in the receiver-as-param form the receiver
			// occupies param 0 and is not in call.Args, so inferring against
			// the unshifted list matches argument 0 against the receiver's
			// parameter and a method-level type param never binds.
			// Only where the receiver is that parameter, though: a `sngl:`
			// method takes its receiver through Call.Receiver, so its first
			// parameter is an ordinary one -- the test the argument check
			// below makes, and `stack.go(to page[T], …)` bound nothing from
			// `to` without it.
			inferSig := sig
			if recvParamStyle && !isStatic && len(sig.Params) > 0 && receivesOperand(receiver, sig.Params[0]) {
				shifted := *sig
				shifted.Params = sig.Params[1:]
				inferSig = &shifted
			}
			inferred := c.inferTypeParams(call.Pos, inferSig, call.Args, written)
			if inferSig != sig {
				merged := *sig
				merged.Params = append([]*ir.Param{sig.Params[0]}, inferred.Params...)
				merged.Return = inferred.Return
				sig = &merged
			} else {
				sig = inferred
			}
		}
		var args []ir.CallArg
		receiverArg := false
		if isStatic {
			// Static call: Type.method(args...) — all args explicit.
			// Type ident is only a namespace marker; drop it.
			args = c.checkCallArgs(call.Args, sig)
		} else if recvParamStyle && len(sig.Params) > 0 && receivesOperand(receiver, sig.Params[0]) {
			// Old-style instance call: receiver is the implicit first arg.
			// Validate remaining args against the shifted sig, then prepend the
			// receiver so the IR matches the static call shape.
			shifted := &ir.FuncSig{
				Params:     sig.Params[1:],
				Return:     sig.Return,
				TypeParams: sig.TypeParams,
			}
			rest := c.checkCallArgs(call.Args, shifted)
			c.refuseUnwritableReceiver(sel.Pos, fn, sig.Params[0], receiverExpr)
			args = append([]ir.CallArg{{Value: receiverExpr}}, rest...)
			// `this.add(1)` in a component's own body is `add(1)`: the
			// instance is the one the call is made in, which a call of a
			// component method leaves implicit for every target to supply.
			if comp, ok := fn.RecvDecl(c.pkg).(*ir.Component); ok && isOwnReceiver(receiverExpr, comp) {
				args = rest
			}
		} else if !recvParamStyle && (ir.ReceiverOutsideParams(fn) || fn.OnComponent()) {
			// A receiver outside the parameters -- a component's method, a
			// constraint's function: the receiver is NOT a param. A method
			// declared with its receiver's parameters in brackets and no
			// receiver parameter is static, as one on a concrete type is.
			// Check all call args against the full (substituted) sig.
			// Prepend receiver so IR shape is consistent with static call convention.
			rest := c.checkCallArgs(call.Args, sig)
			args = append([]ir.CallArg{{Value: receiverExpr}}, rest...)
			receiverArg = true
		} else {
			// The receiver-as-param form with no parameter the receiver fits:
			// the method is static in its type's namespace (`S.helper(5)`),
			// and a value has nothing to hand it.
			//
			// Pkg is empty for every declaration a program writes, an imported
			// sibling directory's included, so what the gate excludes is a
			// `sngl:` method: one takes its receiver through Call.Receiver, so
			// the same shape there is the ordinary instance form.
			//
			// A native is excluded because it *is* a host identifier: its
			// parameters are the host's, and the receiver arrives before the
			// dot under `method` and as argument zero without it.
			argSig := sig
			if fn.PkgPath() == "" && (fn.Foreign.Name == "" || fn.Foreign.Marked) {
				// The call is wrong as a whole, so its arguments are checked
				// for what they are and not against parameters the value
				// before the dot was meant to fill.
				argSig = nil
				if len(sig.Params) == 0 {
					c.error(sel.Pos, "%s.%s is static: it declares no parameters, so call it as %s.%s()",
						fn.RecvName(), fn.Name, fn.RecvName(), fn.Name)
				} else {
					c.error(sel.Pos, "%s.%s is static: its first parameter is not %s, so call it as %s.%s(…)",
						fn.RecvName(), fn.Name, fn.RecvName(), fn.RecvName(), fn.Name)
				}
			}
			rest := c.checkCallArgs(call.Args, argSig)
			args = append([]ir.CallArg{{Value: receiverExpr}}, rest...)
			receiverArg = true
		}
		retType := callRetType(sig)
		return &ir.Call{AST: call, Type: retType, Func: ir.RefTo(fn), Args: args, ReceiverArg: receiverArg}
	}

	// Struct field funcvar call: h.run() where h is a struct and run is a
	// func-typed field. Set Callee to the *ir.Select so the funcvar call path
	// in the JS codegen (translateIRFuncvarCall) and points-to analysis can
	// identify it as a SlotField slot.
	if receiver.Kind == ir.TypeStruct {
		if sd, ok := receiver.Decl.In(c.pkg).(*ir.StructDef); ok {
			if sf := c.structField(sel.Pos, sd, sel.Field); sf != nil {
				if sf.Type != nil && sf.Type.Kind == ir.TypeFunc {
					var sig *ir.FuncSig
					if sf.Type.Sig != nil {
						sig = sf.Type.Sig
					}
					args := c.checkCallArgs(call.Args, sig)
					callee := &ir.Select{
						AST:     sel,
						Type:    sf.Type,
						Operand: receiverExpr,
						Field:   sel.Field,
					}
					retType := callRetType(sig)
					return &ir.Call{AST: call, Type: retType, Callee: callee, Args: args}
				}
			}
		}
	}

	// A func prop of an instance: `c.a.done(5)` calls the function its call
	// site gave, as a call of the struct's field above does.
	if receiver.Kind == ir.TypeComponent {
		if comp, ok := receiver.Decl.In(c.pkg).(*ir.Component); ok {
			if p := comp.PropNamed(sel.Field); p != nil && p.Type != nil && p.Type.Kind == ir.TypeFunc && p.Type.Sig != nil {
				typ := p.Type
				if b := componentArgBindings(receiver, comp); b != nil {
					typ = typ.Substitute(b)
				}
				callee := &ir.Select{AST: sel, Type: typ, Operand: receiverExpr, Field: sel.Field}
				return &ir.Call{AST: call, Type: callRetType(typ.Sig), Callee: callee, Args: c.checkCallArgs(call.Args, typ.Sig)}
			}
		}
	}

	// Element-ref event invocation: `c.<id>.<event>(args)`. When the field
	// names a declared event on the addressed component, tag the call as an
	// event trigger and bind its arguments as an emit's are: one per declared
	// parameter, by position or by name -- `c.box.change(true)`,
	// `c.f.input(value="x")`. A test fires the event as the program would.
	var argSig *ir.FuncSig
	event := ""
	if evt := c.elementEvent(receiverExpr, sel.Field); evt != nil {
		event = evt.Name
		// A generic component's event takes what its handle's type
		// arguments bind: `c.pick.change(Method.egg)` for a select of Methods.
		params := evt.Params()
		if t := exprType(receiverExpr); t != nil {
			if comp, ok := t.Decl.In(c.pkg).(*ir.Component); ok && len(comp.TypeParams) > 0 {
				params = substituteParams(params, componentArgBindings(t, comp))
			}
		}
		argSig = &ir.FuncSig{Params: params}
	}
	args := c.checkCallArgs(call.Args, argSig)
	// A trigger fires the event and yields nothing. Anything else names no
	// method the receiver has, which is said here rather than left for a
	// later phase to find unresolved.
	typ := TypVoid
	if event == "" {
		if receiver.Kind != ir.TypeInvalid {
			c.error(sel.Pos, "no method %q on type %s", sel.Field, receiver)
		}
		typ = TypInvalid
	}
	// Fired through a local holding the node, the trigger reads the node
	// where the local's initializer did: every target's invoker finds the
	// node by the path the read takes, and a local is no path.
	if event != "" {
		receiverExpr = c.throughHandleLocal(receiverExpr)
	}
	return &ir.Call{
		AST:      call,
		Type:     typ,
		Receiver: receiverExpr,
		Args:     args,
		Event:    event,
	}
}

// resolveMethod is the method named field a value of receiver has, and the
// type that declares it: receiver itself, or the struct an `option[Struct]`
// holds.
func (c *checker) resolveMethod(receiver *ir.Type, field string) (*ir.Func, *ir.Type, bool) {
	fn, recv, ok := ir.ResolveMethod(c.pkg, c.scope, receiver, field)
	if ok {
		// The caller reads fn.Return, which an expression body has none of
		// until it is checked (see lookupMethod).
		c.ensureReturnType(fn)
	}
	return fn, recv, ok
}

// elementEvent returns the event named event declared on the component recv
// reads by `#id` -- `c.inc`, `c.lbl[0]`, or an option of one narrowed to its
// node -- or nil. This is how a sigil-free `c.inc.click()` is recognized as an
// event trigger rather than an ordinary method call.
func (c *checker) elementEvent(recv ir.Expr, event string) *ir.Prop {
	if !isElementRefRead(recv) && !c.readsHandleLocal(recv) {
		return nil
	}
	t := exprType(recv)
	if t == nil || t.Kind != ir.TypeComponent {
		return nil
	}
	comp, ok := t.Decl.In(c.pkg).(*ir.Component)
	if !ok {
		return nil
	}
	return comp.EventNamed(event)
}

// noteHandleLocal records that the local sym holds a node read by `#id`,
// where its initializer is one.
func (c *checker) noteHandleLocal(sym *ir.Var, init ir.Expr) {
	if init == nil || !isElementRefRead(init) {
		return
	}
	if c.handleLocals == nil {
		c.handleLocals = map[*ir.Var]ir.Expr{}
	}
	c.handleLocals[sym] = init
}

// describeHandleRead spells the read a handle local was initialized from,
// `c.one`.
func describeHandleRead(e ir.Expr) string {
	if r := refSelect(e); r != nil {
		if op, ok := r.Operand.(*ir.Ident); ok {
			return op.Name + "." + r.Field
		}
		return r.Field
	}
	return "it was given"
}

// throughHandleLocal is e with a read of a handle local replaced by a copy of
// the read that initialized it, narrowed as e was.
func (c *checker) throughHandleLocal(e ir.Expr) ir.Expr {
	if !c.readsHandleLocal(e) {
		return e
	}
	if conv, ok := e.(*ir.Conversion); ok {
		id := conv.Operand.(*ir.Ident)
		out := *conv
		out.Operand = ir.CloneExprSharingDecls(c.handleLocals[id.Sym.In(c.pkg).(*ir.Var)])
		return &out
	}
	return ir.CloneExprSharingDecls(c.handleLocals[e.(*ir.Ident).Sym.In(c.pkg).(*ir.Var)])
}

// readsHandleLocal reports whether e reads a local holding a node read by
// `#id` -- `var b = c.b`, narrowed by `if b != null` -- whose events a test
// fires as it fires the node's: `b.click()` as `c.b.click()`.
func (c *checker) readsHandleLocal(e ir.Expr) bool {
	if conv, ok := e.(*ir.Conversion); ok {
		e = conv.Operand
	}
	id, ok := e.(*ir.Ident)
	if !ok {
		return false
	}
	v, ok := id.Sym.In(c.pkg).(*ir.Var)
	return ok && c.handleLocals[v] != nil
}

// findNodeAST is the node in stmts whose `#id` is id, through `if`s, `for`s
// and nodes' children but not into a population, whose ids are its own.
func findNodeAST(stmts []ast.Stmt, id string) *ast.VisualNode {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ast.VisualNode:
			if n.ID == id {
				return n
			}
			if found := findNodeAST(n.Block.Stmts, id); found != nil {
				return found
			}
		default:
			for _, b := range ast.BranchBlocks(n) {
				if found := findNodeAST(b.Stmts, id); found != nil {
					return found
				}
			}
		}
	}
	return nil
}

// methodNamed reports whether the type declares a method of this name, which
// is what a field read of a type with no fields usually is: the call left off.
func (c *checker) methodNamed(t *ir.Type, name string) bool {
	if t == nil {
		return false
	}
	decl, ok := t.Decl.In(c.pkg).(*ir.StructDef)
	if !ok {
		return false
	}
	_, found := ir.MethodOn(c.scope, decl, name)
	return found
}

// selectDeclaredMember resolves x.Field against a declaration's own member
// table -- fields first, then methods -- and reports a name in neither. Struct
// and unit share it because they share the question, which is the same reason
// ir.methodTable serves four kinds: a declaration's members are looked up on
// the declaration.
//
// bindings substitutes a generic struct's type arguments into the field type,
// and is nil for a declaration that has none.
func (c *checker) selectDeclaredMember(x *ast.SelectExpr, operandExpr ir.Expr, decl ir.Fielded, noun string, bindings map[string]*ir.Type) ir.Expr {
	name := decl.SymName()
	for _, f := range decl.FieldList() {
		if f.Name != x.Field {
			continue
		}
		if f.Foreign.Unusable != "" {
			c.error(x.Pos, "field %s.%s cannot be used: %s", name, f.Name, f.Foreign.Unusable)
		}
		fieldType := f.Type
		if bindings != nil {
			fieldType = fieldType.Substitute(bindings)
		}
		return &ir.Select{AST: x, Type: fieldType, Operand: operandExpr, Field: x.Field}
	}
	if _, isMethod := ir.MethodOn(c.scope, decl, x.Field); isMethod {
		c.error(x.Pos, "%s.%s is a method; write %s() to call it", name, x.Field, x.Field)
	} else {
		c.error(x.Pos, "no field %q on %s %s", x.Field, noun, name)
	}
	return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
}

// callRetType returns the expression type a call through sig should produce.
// A sig with a nil Return represents a void function; calling one does not
// yield a usable value, so we tag the call expression TypVoid. Consumer sites
// that treat the call as an expression surface a normal assignability error
// against TypVoid, so a missing return annotation cannot leak a value of no
// type. A nil sig (unknown function) stays TypInvalid so the
// surrounding lookup error isn't doubled up.
func callRetType(sig *ir.FuncSig) *ir.Type {
	if sig == nil {
		return ir.TypInvalid
	}
	if sig.Return == nil {
		return TypVoid
	}
	return sig.Return
}

// rejectVoidReceiver reports a field or method named on an expression that
// produces no value. Nothing can be selected through one, and left
// unreported the select would accept any field and any method name at all,
// `nothing().nosuchmethod()` included. The position is the
// receiver's rather than the select's: what is wrong is the thing on the left.
func (c *checker) rejectVoidReceiver(t *ir.Type, operand ast.Expr) bool {
	if t == nil || t.Kind != ir.TypeVoid {
		return false
	}
	pos := ast.Pos{}
	if p := operand.ExprPos(); p != nil {
		pos = *p
	}
	c.error(pos, "expression yields no value")
	return true
}

// namespaceOperand is the import an operand names, when it is a bare name
// bound to one. A namespace is not a value, so a select or call through one
// is read here rather than by checking the operand.
func (c *checker) namespaceOperand(e ast.Expr) (*ir.Namespace, *ast.IdentExpr) {
	ident, ok := e.(*ast.IdentExpr)
	if !ok {
		return nil, nil
	}
	sym, ok := c.scope.Lookup(ident.Name)
	if !ok {
		return nil, nil
	}
	ns, ok := sym.(*ir.Namespace)
	if !ok {
		return nil, nil
	}
	return ns, ident
}

// inferQualified is a member of another package read through the import
// it was named by, `math.pi`: the member's Ident, qualified by the import.
func (c *checker) inferQualified(x *ast.SelectExpr, ns *ir.Namespace, ident *ast.IdentExpr, typeOperand bool) ir.Expr {
	bad := func() ir.Expr {
		return &ir.Ident{Type: TypInvalid, Name: x.Field, Qualifier: ns, SelAST: x}
	}
	// An import that resolved to no package -- a check with no resolver --
	// has no members to read, and the import is where that is the problem.
	if ns.Pkg == nil {
		return bad()
	}
	if ns.Pkg != nil {
		if fsym, ok := ns.Pkg.Symbols.LookupMember(x.Field); ok {
			if c.rejectUnexported(x.Pos, fsym) {
				return bad()
			}
			c.reportUnusable(x.Pos, ident.Name+"."+x.Field, fsym)
			// A family reached through its package is no more a value than
			// it is in scope.
			if f, isComp := fsym.(*ir.Component); isComp && f.IsFamily() {
				c.error(x.Pos, "%s.%s names a family, which is not a value: a value of it is a handle to one of its members", ident.Name, x.Field)
				return bad()
			}
			// A context reached through its package is the same context:
			// `i18n.locale` reads what `locale` reads where the name is in
			// scope unqualified.
			if ctx, isCtx := fsym.(*ir.Context); isCtx {
				typ := ctx.Typ
				if typ == nil {
					typ = ir.TypInvalid // already reported, as in inferIdent
				}
				return &ir.ContextRead{Ref: ir.RefTo(ctx), Typ: typ}
			}
			if _, isNS := fsym.(*ir.Namespace); isNS {
				c.error(x.Pos, "%s.%s names a package, which is not a value", ident.Name, x.Field)
				return bad()
			}
			if isTypeSym(c.aliasedDecl(fsym)) && !typeOperand {
				c.error(x.Pos, "%s.%s is a type, not a value", ident.Name, x.Field)
				return bad()
			}
			t := c.symType(fsym)
			if t == nil {
				t = TypInvalid
			}
			// A host value reached through its package is the host
			// identifier it is unqualified: a backend spells it from the
			// declaration, and the import names nothing the host declares.
			if v, ok := fsym.(*ir.Var); ok && ir.IsHostValue(v) {
				return &ir.Ident{Type: t, Name: v.Name, Sym: ir.SymRef(v)}
			}
			return &ir.Ident{Type: t, Name: x.Field, Sym: ir.RefTo(fsym), Qualifier: ns, SelAST: x}
		}
	}
	// A name the package does not declare. A wildcard may still answer to
	// it -- html's element set is open, so `html.div` is a name nobody
	// declared and still resolves.
	if resolved := c.nsMember(x.Pos, ns, x.Field); resolved != nil {
		t := resolved.SymType()
		if t == nil {
			t = TypInvalid
		}
		return &ir.Ident{Type: t, Name: x.Field, Sym: ir.RefTo(resolved), Qualifier: ns, SelAST: x}
	}
	// Nothing declares it and no wildcard covers it. A package's members
	// are a closed set unless it says otherwise.
	if isExportedMemberName(x.Field) {
		c.error(x.Pos, "undefined: %s.%s", ident.Name, x.Field)
	}
	return bad()
}

// bodyMemberRead is `this.value` in a method written in a component body --
// an event's override among them -- read as the bare `value` the body
// reads: the prop or var itself, which every instance's lowering rewrites
// where the instance holds it. As a select off the receiver it reached fyne
// as `this.Value = to`. Nil for anything else, a member an event's parameter
// of the same name shadows included: `this` is how the body names the prop.
func (c *checker) bodyMemberRead(x *ast.SelectExpr, operand ir.Expr) ir.Expr {
	comp, fn := c.currentComponent, c.currentFunc
	id, ok := operand.(*ir.Ident)
	if !ok || comp == nil || c.componentScope == nil || fn == nil {
		return nil
	}
	if recv, ok := id.Sym.In(c.pkg).(*ir.Param); !ok || !recv.Receiver || (recv != fn.RecvParam && !slices.Contains(fn.Params, recv)) {
		return nil
	}
	sym, ok := c.componentScope.Lookup(x.Field)
	if !ok {
		return nil
	}
	own := false
	switch s := sym.(type) {
	case *ir.Param:
		own = slices.ContainsFunc(comp.Props, func(p *ir.Prop) bool { return p.Sym == s })
	case *ir.Var:
		own = slices.Contains(comp.Vars, s)
	}
	if !own {
		return nil
	}
	saved := c.scope
	c.scope = c.componentScope
	defer func() { c.scope = saved }()
	return c.inferIdent(&ast.IdentExpr{Pos: x.Pos, Name: x.Field})
}

func (c *checker) inferSelect(x *ast.SelectExpr) ir.Expr {
	typeOperand := c.typeOperand
	c.typeOperand = false
	if ns, ident := c.namespaceOperand(x.Operand); ns != nil {
		return c.inferQualified(x, ns, ident, typeOperand)
	}
	if e := c.inferSlotEmpty(x); e != nil {
		return e
	}
	// What the select is expected to be says nothing of what it reads off:
	// an option expected of `node.left` is no reason to leave `node` wrapped.
	operandExpr := c.checkTypeOperand(x.Operand, nil)
	operand := exprType(operandExpr)

	if c.rejectVoidReceiver(operand, x.Operand) {
		return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
	}

	// Auto-deref through Select: if the operand is `ref[T]`, treat the field
	// access as if the operand were dereferenced first. The IR carries an
	// explicit Unary{Deref} so downstream passes never need a special case.
	if _, isRef := refElem(operand); isRef {
		operandExpr = c.derefOf(operandExpr)
		operand = exprType(operandExpr)
	}

	// A field read through `option[Struct]` reads off a value that may not be
	// there: a null test narrows it first (narrow.go), and the read is then
	// of the struct. Unnarrowed it is refused, rather than resolved against
	// the struct as Go's pointer read would and Kotlin's nullable refuses.
	if operand != nil && operand.Kind == ir.TypeOption && len(operand.Elems) == 1 &&
		operand.Elems[0] != nil && operand.Elems[0].Kind == ir.TypeStruct {
		c.error(x.Pos, "%s may be null: test it against null before reading .%s", operand, x.Field)
		operand = operand.Elems[0]
	}

	// Placed beside the ref auto-deref because it answers the same question:
	// what value is the field actually being read off. A namespace, a type name
	// or an enum never has a func type, so nothing below is disturbed.
	operandExpr, operand = callComputedOperand(operandExpr, operand)

	{
		// Enum member access: EnumType.member. Normalize to the same IR shape
		// as a bare enum member reference so codegen never sees a dangling
		// EnumType.member select that the target language doesn't define.
		if operand.Kind == ir.TypeEnum && operand.Decl.In(c.pkg) != nil {
			if ed, ok := operand.Decl.In(c.pkg).(*ir.EnumDef); ok {
				// Off a value, a member is read: what the value holds.
				if !namesEnumType(operandExpr, ed) {
					return c.enumMemberRead(x, operandExpr, operand, ed)
				}
				if c.enumMember(x.Pos, ed, x.Field) {
					if m := ed.Member(x.Field); m.Payload != nil {
						c.error(x.Pos, "member %s carries a payload: write %s{%s=…}", m.Name, ed.Name, m.Name)
						return &ir.Literal{Type: TypInvalid}
					}
					// A generic enum's member takes its arguments from where
					// it is wanted.
					typ := operand
					if want := optionElem(c.expected); want != nil && want.Kind == ir.TypeEnum && want.Decl.In(c.pkg) == ed {
						typ = want
					}
					return &ir.Ident{Type: typ, Name: x.Field, Member: x.Field, Sym: ir.SymRef(ed), SelAST: x}
				}
				if isExportedMemberName(x.Field) {
					c.error(x.Pos, "no member %q on enum %s", x.Field, ed.Name)
				}
			}
		}

		// A T a constraint gives fields has those, typed from
		// it, and nothing else a generic body can name.
		if fields, con, ok := paramFields(operand); ok {
			if f := ir.FieldNamed(fields, x.Field); f != nil {
				return &ir.Select{AST: x, Type: f.Type, Operand: operandExpr, Field: x.Field}
			}
			c.error(x.Pos, "no field %q on %s, whose constraint is %s", x.Field, operand, con)
			return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
		}

		if operand.Kind == ir.TypeStruct && operand.Decl.In(c.pkg) != nil {
			if sd, ok := operand.Decl.In(c.pkg).(*ir.StructDef); ok {
				// Build type-arg substitution bindings if the struct is generic and
				// the operand carries concrete type arguments (e.g. Box[int].value).
				var typeArgBindings map[string]*ir.Type
				if len(sd.TypeParams) > 0 && len(operand.Elems) == len(sd.TypeParams) {
					typeArgBindings = make(map[string]*ir.Type, len(sd.TypeParams))
					for i, tp := range sd.TypeParams {
						typeArgBindings[tp.Name] = operand.Elems[i]
					}
				}
				if c.rejectForeignUnexported(x.Pos, sd, sd.Name, x.Field) {
					return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
				}
				return c.selectDeclaredMember(x, operandExpr, sd, "struct", typeArgBindings)
			}
		}

		// A unit answers the same question off the same table: its fields are
		// its bases (ir.UnitFields), so `m.px` is a float and anything else is
		// the ordinary unknown-member error.
		if operand.Kind == ir.TypeUnit && operand.Decl.In(c.pkg) != nil {
			if ud, ok := operand.Decl.In(c.pkg).(*ir.UnitDef); ok {
				return c.selectDeclaredMember(x, operandExpr, ud, "unit", nil)
			}
		}

		// Component-instance member access: resolve the field against the
		// component's vars, props, methods, and element refs (its own body and,
		// as list[host], its descendant components), fully typed. Applies to any
		// component-typed operand — `this.<name>` inside a method and `c.<name>`
		// on a component-typed param/var in ordinary code or a test alike — so
		// the feature is orthogonal to context. A name matching none of these is
		// a hard error.
		if operand.Kind == ir.TypeComponent && operand.Decl.In(c.pkg) != nil {
			if comp, ok := operand.Decl.In(c.pkg).(*ir.Component); ok && comp.IsFamily() {
				// A value of a family is a record of the props it declares,
				// whichever member it holds: nothing a member declares beyond
				// them is reachable through it.
				if p := comp.PropNamed(x.Field); p != nil {
					typ := p.Holds()
					if len(operand.Elems) > 0 && typ != nil {
						typ = typ.Substitute(familyBindings(comp, operand.Elems))
					}
					return &ir.Select{AST: x, Type: typ, Operand: operandExpr, Field: x.Field}
				}
				c.error(x.Pos, "%s is a family, and a value of one reaches only the props its members share: it declares no %q", comp.Name, x.Field)
				return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
			}
			if read := c.bodyMemberRead(x, operandExpr); read != nil {
				return read
			}
			if comp, ok := operand.Decl.In(c.pkg).(*ir.Component); ok {
				// What the operand's type arguments bound: `pkg.params` off a
				// `page[Pkg]` is a Pkg.
				bindings := componentArgBindings(operand, comp)
				for _, v := range comp.Vars {
					if v.Name == x.Field {
						return &ir.Select{AST: x, Type: v.Type, Operand: operandExpr, Field: x.Field}
					}
				}
				if p := comp.PropNamed(x.Field); p != nil {
					typ := p.Holds()
					if bindings != nil {
						typ = typ.Substitute(bindings)
					}
					read := &ir.Select{AST: x, Type: typ, Operand: operandExpr, Field: x.Field}
					if p.TwoWay() {
						return refToProp(read)
					}
					return read
				}
				// Nested component methods live in the symtab method table keyed
				// by component name (not comp.Funcs). A zero-user-arg computed
				// (`c.total`) reads as its return value — the Select IR is what
				// interp/codegen already evaluate as a computed read, so type it
				// with the return type directly rather than routing through the
				// implicit-call machinery (whose result type would be lost when
				// the method's return is not yet inferred). A method that takes
				// arguments, referenced bare, is a method value (func type with
				// the synthetic receiver stripped); `c.foo(...)` calls resolve
				// via inferMethodCall.
				fn, ok := c.lookupMethod(comp.Name, x.Field)
				if !ok {
					// A component another package declares is not in scope by
					// its bare name: `pages.current` off a sngl:ui/nav stack.
					// Its own table holds its methods.
					if fn, ok = ir.MethodOn(c.scope, comp, x.Field); ok {
						c.ensureReturnType(fn)
					}
				}
				if ok {
					params := fn.Params
					if len(params) > 0 && params[0].Receiver {
						params = params[1:]
					}
					if len(params) == 0 {
						// A void method referenced bare types void, the same as
						// calling it -- callRetType's rule applied here too.
						// ensureReturnType runs first so an expression body whose
						// return is not inferred yet does not read as void.
						c.ensureReturnType(fn)
						typ := callRetType(fn.FuncSig())
						if b := componentArgBindings(operand, comp); b != nil && typ != nil {
							typ = typ.Substitute(b)
						}
						return &ir.Select{AST: x, Type: typ, Operand: operandExpr, Field: x.Field}
					}
					funcType := &ir.Type{Kind: ir.TypeFunc, Sig: &ir.FuncSig{
						Params:     params,
						Return:     fn.Return,
						TypeParams: fn.TypeParams,
						Purity:     fn.Purity,
					}}
					return &ir.Select{AST: x, Type: funcType, Operand: operandExpr, Field: x.Field}
				}
				// Element-ref id declared in the component body (e.g. `c.btn`
				// for a `c.btn.click()` event trigger, or `c.m.it` chained):
				// its value type is the host element's component type. Resolve
				// against the operand's already-known component type so inline
				// chains work, not just bare-ident operands.
				if host, k := c.elementRef(comp, x.Field); host != nil {
					c.refuseAmbiguousReach(x, comp, x.Field)
					typ := host.SymType()
					if args, ok := c.handleArgs[handleKey{comp, x.Field}]; ok {
						typ = withComponentArgs(typ, host, args)
					}
					return &ir.Select{AST: x, Type: k.Wrap(typ, c.listOf), Operand: operandExpr, Field: x.Field, Ref: k}
				}
				// Not the instance's own: a node a population written at the
				// instance's call site declares. `c.card.title` is the node
				// `title` in what `c`'s body handed `card #card`, read through
				// that one `card`, and counted by how often card inserts the slot.
				if sel := refSelect(operandExpr); sel != nil {
					if owner := handleOwner(sel.Operand); owner != nil && owner.AST != nil {
						restoreOwner := c.fileOf(compDeclPos(owner))
						ph, k := c.populationRef(owner, findNodeAST(owner.AST.Body.Stmts, sel.Field), x.Field)
						restoreOwner()
						if ph != nil {
							c.refuseAmbiguousReach(x, owner, x.Field)
							// A boundary is no instance: the compiler places its
							// fallback in the body that wrote it, so the nodes are
							// that body's own, and one boundary of it is all a read
							// can name without the copy an index picked.
							if comp.Builtin == ir.BuiltinErrorBoundary {
								if strings.IndexByte(string(sel.Ref), ir.RefList) >= 0 {
									c.error(x.Pos, "%q is in the fallback of a boundary a loop repeats: read it inside the loop", x.Field)
								}
								return &ir.Select{AST: x, Type: k.Wrap(ph.SymType(), c.listOf), Operand: sel.Operand, Field: x.Field, Ref: k, Via: operandExpr}
							}
							return &ir.Select{AST: x, Type: k.Wrap(ph.SymType(), c.listOf), Operand: sel.Operand, Field: x.Field, Ref: k, Populated: true, Via: operandExpr}
						}
					}
				}
				c.error(x.Pos, "no member %q on component %s", x.Field, comp.Name)
			}
		}

		if x.Field == "length" && (operand.Kind == ir.TypeList || operand.Kind == ir.TypeMap || operand.Kind == ir.TypeString) {
			return &ir.Select{AST: x, Type: TypInt, Operand: operandExpr, Field: x.Field}
		}
		// A ref naming any number of nodes, or maybe none, is not one of them,
		// and a member read through it would reach whichever a target found.
		if isElementRefRead(operandExpr) && (operand.Kind == ir.TypeList || operand.Kind == ir.TypeOption) && !c.methodNamed(operand, x.Field) {
			if operand.Kind == ir.TypeList {
				c.error(x.Pos, "%q is read through %s, which names one node per copy: index it to pick the copy", x.Field, operand)
			} else {
				c.error(x.Pos, "%q is read through %s, which may name no node: test it against null first", x.Field, operand)
			}
			return &ir.Select{AST: x, Type: TypInvalid, Operand: operandExpr, Field: x.Field}
		}
		if operand.Kind != ir.TypeInvalid {
			if c.methodNamed(operand, x.Field) {
				c.error(x.Pos, "%s.%s is a method; write %s() to call it", operand, x.Field, x.Field)
			} else {
				c.error(x.Pos, "no field %q on type %s", x.Field, operand)
			}
		}
	}

	return &ir.Select{
		AST:     x,
		Type:    TypInvalid,
		Operand: operandExpr,
		Field:   x.Field,
	}
}

func (c *checker) inferIndex(x *ast.IndexExpr) ir.Expr {
	// A bracket on a declaration rather than a value is its type arguments,
	// which are written where it is called or built, and nowhere else yet.
	if name, ok := c.namesDeclaration(x.Operand); ok {
		c.resolveTypeArgs(x.Indices)
		c.error(x.Pos, "type arguments are written where %s is called: %s[…](…)", name, name)
		return &ir.Literal{Type: TypInvalid}
	}
	operandExpr := c.checkExpr(x.Operand)
	if len(x.Indices) != 1 {
		c.error(x.Pos, "an index takes one value")
	}
	operand := exprType(operandExpr)
	operandExpr, operand = callComputedOperand(operandExpr, operand)
	// The index is expected to be what the operand is indexed by, not what
	// the indexing is expected to be: `return xs[0]` in a func returning a
	// float typed its 0 a float.
	var want *ir.Type
	switch {
	case operand != nil && operand.Kind == ir.TypeList:
		want = TypInt
	case operand != nil && operand.Kind == ir.TypeMap && len(operand.Elems) == 2:
		want = operand.Elems[0]
	}
	// The index is a value read even where the indexing is storage, an
	// assignment's target or `&`'s operand, which suspend narrowing for
	// what they name: `nodes[k].seen = true` under `if k != null` read k as
	// the option.
	var indexExpr ir.Expr = &ir.Literal{Type: TypInvalid}
	if len(x.Indices) > 0 {
		suspended := c.noNarrow
		c.noNarrow = 0
		indexExpr = c.checkExprExpecting(x.Indices[0], want)
		c.noNarrow = suspended
	}

	// An index on nothing: `xs.push(v)[0]` reaches here with a void operand,
	// and the fallback below would hand it back as invalid, which assigns to
	// anything without a word. Reported here so the message names the line it was written on.
	if c.requireValueType(operand, x.Pos) {
		return &ir.Index{AST: x, Type: TypInvalid, Operand: operandExpr, Idx: indexExpr}
	}

	if operand.Kind == ir.TypeMap {
		if len(operand.Elems) != 2 {
			// ir.MapOf is the only constructor and substitution preserves the
			// length, so a map type with any other arity is a compiler bug.
			panic(fmt.Sprintf("sngl: map type %s carries %d element types, want 2", operand, len(operand.Elems)))
		}
		keyT, valT := operand.Elems[0], operand.Elems[1]
		if !keyT.Equal(exprType(indexExpr)) {
			c.error(x.Pos, "map index type %s does not match key type %s", exprType(indexExpr), keyT)
		}
		return &ir.Index{AST: x, Type: valT, Operand: operandExpr, Idx: indexExpr}
	}
	if operand.Kind == ir.TypeList && len(operand.Elems) > 0 {
		if it := exprType(indexExpr); it != nil && it.Kind != ir.TypeInt && it.Kind != ir.TypeInvalid {
			c.error(x.Pos, "a list is indexed by an int, not %s", it)
		}
		t := operand.Elems[0]
		return &ir.Index{AST: x, Type: t, Operand: operandExpr, Idx: indexExpr}
	}
	if operand.Kind != ir.TypeInvalid {
		c.error(x.Pos, "cannot index %s", operand)
	}
	return &ir.Index{
		AST:     x,
		Type:    TypInvalid,
		Operand: operandExpr,
		Idx:     indexExpr,
	}
}

func (c *checker) inferStructLit(x *ast.StructExpr) ir.Expr {
	// `Box[int]{…}` states its type, arguments and all, which wins over
	// whatever was expected, as `struct { … }{ … }` does.
	if len(x.TypeArgs) > 0 {
		nt := &ast.NamedType{Pos: x.Pos, Package: x.Package, Name: x.Name}
		bad := false
		for _, a := range x.TypeArgs {
			te, ok := ast.TypeFromExpr(a)
			if !ok {
				c.error(*a.ExprPos(), "a type argument is a type: write a name, such as int or option[User]")
				bad = true
				continue
			}
			nt.TypeArgs = append(nt.TypeArgs, te)
		}
		saved := c.expected
		c.expected = TypInvalid
		if !bad {
			c.expected = c.resolveType(nt)
		}
		defer func() { c.expected = saved }()
	}
	// `Alias{…}` builds a value of the type the alias names, as a literal
	// with no name does of the type expected where it stands.
	if t := c.literalAlias(x); t != nil {
		saved := c.expected
		defer func() { c.expected = saved }()
		c.expected = t
		bare := *x
		bare.Package, bare.Name, bare.TypeArgs = "", "", nil
		x = &bare
	}
	if ed := c.literalEnum(x); ed != nil {
		return c.inferEnumLit(x, ed)
	}
	var sd *ir.StructDef
	if c.nativeValues {
		// The declaration is the one the importer built: named by the value
		// itself where its runtime could say which type it was, and otherwise
		// reached through the expected type.
		sd = expectedStructDef(c.expected)
		if x.Native != nil {
			var bad bool
			if bad, sd = c.nativeStructDef(x, sd); bad {
				return &ir.Literal{Type: TypInvalid}
			}
		} else if sd != nil && x.Name != "" && x.Name != sd.Name {
			c.error(x.Pos, "encoded value is a %s, but a %s was expected", x.Name, sd.Name)
			return &ir.Literal{Type: TypInvalid}
		}
	} else if x.Anon != nil {
		// `struct { a int }{a = 1}` spells its own type, which wins over
		// whatever was expected.
		if t := c.resolveAnonStruct(x.Anon); t.Kind == ir.TypeStruct {
			sd, _ = t.Decl.In(c.pkg).(*ir.StructDef)
		}
	} else if x.Package != "" {
		// Qualified: pkg.Struct{...}
		if sym, ok := c.scope.Lookup(x.Package); ok {
			if ns, ok := sym.(*ir.Namespace); ok && ns.Pkg != nil {
				if tsym, ok := ns.Pkg.Symbols.LookupMemberType(x.Name); ok {
					if c.rejectUnexported(x.Pos, tsym) {
						return &ir.Literal{Type: TypInvalid}
					}
					if s, ok := tsym.(*ir.StructDef); ok {
						sd = s
					}
				}
			}
		}
		// A name that resolved to nothing used to fall through to the
		// anonymous-struct path, and an anonymous struct is *structurally*
		// assignable -- so `pkg.Point{x = 1.0, y = 2.0}` reaching a
		// `pkg.Point` parameter checked clean while carrying a different
		// declaration, and type identity here is per-declaration. Reported
		// instead, because a silent stand-in is the one outcome that cannot
		// be right.
		if sd == nil {
			c.error(x.Pos, "undefined: %s.%s", x.Package, x.Name)
			return &ir.Literal{Type: TypInvalid}
		}
	} else if x.Name != "" {
		if sym, ok := c.scope.Lookup(x.Name); ok {
			if s, ok := sym.(*ir.StructDef); ok {
				sd = s
			}
			// `T{}` is the zero of whatever T is bound to, which only a call
			// knows: it stays typed T, and the call writes the zero out.
			if tp, ok := sym.(*ir.TypeParamSym); ok {
				if len(x.Fields) > 0 {
					c.error(x.Pos, "%s is a type parameter: its literal is its zero value, %s{}, and takes no fields", tp.Name, tp.Name)
				}
				return &ir.StructLit{AST: x, Type: tp.SymType()}
			}
		} else {
			c.error(x.Pos, "undefined: %s%s", x.Name, c.stdlibHint(x.Name))
		}
	} else if c.expected != nil && c.expected.Kind == ir.TypeMap {
		// Anonymous struct literal (all-ident keys) with expected map type:
		// reinterpret as a map literal. Only string-keyed maps are supported
		// for ident keys (the ident name becomes the string key).
		return c.reinterpretStructAsMap(x, c.expected)
	} else if c.expected != nil && c.expected.Kind == ir.TypeStruct && c.expected.Decl.In(c.pkg) != nil {
		// Anonymous struct literal with expected struct type: infer the type.
		if s, ok := c.expected.Decl.In(c.pkg).(*ir.StructDef); ok {
			sd = s
		}
	}

	var fields []ir.FieldInit
	named := map[string]bool{}
	for _, f := range x.Fields {
		if f.Spread {
			val := c.checkExpr(f.Value)
			// Spread source must be the same struct type as the literal target,
			// otherwise the field merge is meaningless and would mis-shape the
			// resulting value at codegen time.
			if sd != nil {
				srcType := exprType(val)
				if srcType != nil && srcType.Kind != ir.TypeInvalid {
					// An anonymous struct is its fields, not its declaration: each
					// `struct { v T }` written, and each substitution of one, is a
					// declaration of its own.
					srcDecl, _ := srcType.Decl.In(c.pkg).(*ir.StructDef)
					same := srcDecl == sd || sd.Anon && srcType.Equal(sd.SymType())
					if srcType.Kind != ir.TypeStruct || !same {
						c.error(x.Pos, "cannot spread %s into %s", srcType, structLabel(sd))
					}
				}
			}
			fields = append(fields, ir.FieldInit{Value: val, Spread: true})
			continue
		}
		var expected *ir.Type
		name := f.Name
		field := c.structField(f.NamePos, sd, f.Name)
		if field != nil {
			expected = c.boundFieldType(field, sd)
			// Identical to f.Name for SNGL source, where the field was found
			// by that name; under nativeValues it is the SNGL name of a field
			// written with its foreign one.
			name = field.Name
		}
		val := c.checkExprExpecting(f.Value, expected)
		if field != nil {
			val = c.checkFieldValue(f.Value, val, field, sd)
		}
		// Validate field exists on struct. An unexported field of another
		// package is already reported by structField.
		if sd != nil && field == nil && (isExportedMemberName(f.Name) || !c.foreign[sd]) {
			c.error(x.Pos, "unknown field %q on %s", f.Name, structLabel(sd))
		}
		// A spread carries no name, so `{...base, x = 2}` is an override
		// rather than a duplicate; only two written fields are one.
		if named[name] {
			c.error(f.NamePos, "duplicate field %q in struct literal", f.Name)
		}
		named[name] = true
		fields = append(fields, ir.FieldInit{Name: name, NamePos: f.NamePos, Value: val})
	}

	if sd != nil {
		// A host type spelled as a pointer has no composite literal: `*api.Entry{…}`
		// does not parse in Go. The zero the checker synthesizes for `var e Entry`
		// is fine -- that is nil -- so only a populated one is refused, and here,
		// where the literal has a position. The Go emitter used to meet this as a
		// panic with a stack trace through the build.
		if len(fields) > 0 && strings.HasPrefix(sd.Foreign.Name, "*") {
			c.error(x.Pos, "%s is the host type %s, which a program can name but not build: a pointer has no composite literal", sd.Name, sd.Foreign.Name)
		}
		typ := sd.SymType()
		// For generic structs initialized via anonymous literal against a
		// known expected type (e.g. `var b box[int] = {v=42}`), inherit the
		// expected type's parameter bindings so downstream method calls
		// resolve T correctly.
		if c.expected != nil && c.expected.Kind == ir.TypeStruct && c.expected.Decl.In(c.pkg) == sd {
			typ = c.expected
		} else if len(sd.TypeParams) > 0 && len(x.TypeArgs) == 0 {
			if t := c.inferStructArgs(x.Pos, sd, fields); t != nil {
				typ = t
			}
		}
		return &ir.StructLit{AST: x, Type: typ, Def: ir.RefTo(sd), Fields: fields}
	}
	// Nothing named a type, so the literal's own values do.
	anonFields, ok := c.anonFieldsFromInits(fields)
	if !ok {
		// A spread names no field set of the literal's own: which of the
		// operand's fields it writes is decided by their values. Unreported,
		// `var x = {...{}}` checked as a value of no type at all, and the
		// build met it as one.
		if slices.ContainsFunc(fields, func(f ir.FieldInit) bool { return f.Spread }) {
			c.error(x.Pos, "a struct literal with a spread takes its type from where it is written, and nothing here gives one: name the type, T{...}")
		}
		return &ir.StructLit{AST: x, Type: TypInvalid, Fields: fields}
	}
	typ := c.anonStructType(anonFields)
	return &ir.StructLit{AST: x, Type: typ, Def: ir.RefTo(typ.Decl.In(c.pkg).(*ir.StructDef)), Fields: fields}
}

// inferStructArgs is a generic struct's type at the arguments its literal's
// fields say, `pair{k=1, v="x"}` a pair[int, string], as a generic
// function's arguments say its own: each parameter a field's value binds,
// or its default. Nil where one is neither, which leaves the literal its
// declaration's type. A literal no one typed was a bare `pair`, so a method
// taking its V bound nothing.
func (c *checker) inferStructArgs(pos ast.Pos, sd *ir.StructDef, fields []ir.FieldInit) *ir.Type {
	bindings := map[string]*ir.Type{}
	for _, f := range fields {
		if f.Spread || f.Name == "" {
			continue
		}
		field := ir.FieldNamed(sd.Fields, f.Name)
		vt := exprType(f.Value)
		if field == nil || vt == nil || vt.Kind == ir.TypeInvalid {
			continue
		}
		ir.BindTypeParams(field.Type, vt, bindings)
	}
	elems := make([]*ir.Type, len(sd.TypeParams))
	params := make([]ir.TypeParam, len(sd.TypeParams))
	for i, tp := range sd.TypeParams {
		params[i] = tp
		params[i].Constraint = c.typeParamConstraint(sd, i)
		switch b := bindings[tp.Name]; {
		case b != nil && !b.HasTypeParam() && b.Kind != ir.TypeNull:
			elems[i] = b
		case c.typeParamDefault(sd, i) != nil:
			elems[i] = c.typeParamDefault(sd, i)
		default:
			return nil
		}
	}
	all := make(map[string]*ir.Type, len(params))
	for i, tp := range params {
		all[tp.Name] = elems[i]
	}
	for i := range params {
		c.checkConstraint(pos, params[i], elems[i], all)
	}
	return &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(sd), Elems: elems}
}

// checkFieldValue holds a struct literal's field value to the rule every
// slot is held to. The field keeps the shape it was written in but for the
// option promotion: `TreeNode{left = leaf1}` against `left option[TreeNode]`
// reached codegen as a bare TreeNode, and Go's option is *T.
func (c *checker) checkFieldValue(written ast.Expr, val ir.Expr, field *ir.StructField, sd *ir.StructDef) ir.Expr {
	return c.coerce(written, val, c.boundFieldType(field, sd), slot{
		later:     true,
		keepShape: true,
		// A Go nil slice or map encodes as null, and is the empty collection.
		accept: func(_ ir.Expr, got *ir.Type) bool {
			want := field.Type
			return c.nativeValues && got.Kind == ir.TypeNull && (want.Kind == ir.TypeList || want.Kind == ir.TypeMap)
		},
		mismatch: func(want, got string) string {
			return fmt.Sprintf("cannot use %s as %s for field %q of %s", got, want, field.Name, structSpelling(sd))
		},
	})
}

// structSpelling is how a diagnostic names sd: its name, or for an anonymous
// struct the fields it was written with, never the name the compiler gave it.
func structSpelling(sd *ir.StructDef) string {
	if sd.Anon {
		return sd.SymType().String()
	}
	return sd.Name
}

// structLabel is structSpelling with the word a named struct reads with.
func structLabel(sd *ir.StructDef) string {
	if sd.Anon {
		return structSpelling(sd)
	}
	return "struct " + sd.Name
}

// boundFieldType is the field's type with the literal's type arguments
// substituted, which only an expected type supplies; a field still naming a
// parameter is left for the literal's inference.
func (c *checker) boundFieldType(field *ir.StructField, sd *ir.StructDef) *ir.Type {
	if sd == nil || len(sd.TypeParams) == 0 || c.expected == nil || c.expected.Decl.In(c.pkg) != sd || len(c.expected.Elems) != len(sd.TypeParams) {
		return field.Type
	}
	bindings := make(map[string]*ir.Type, len(sd.TypeParams))
	for i, tp := range sd.TypeParams {
		bindings[tp.Name] = c.expected.Elems[i]
	}
	return field.Type.Substitute(bindings)
}

// reinterpretStructAsMap converts an all-ident-key StructExpr into a MapLitIR
// when the expected type is map[K,V]. Only map[string,V] is supported; ident
// names become string literal keys. For any other K, a check error is emitted.
func (c *checker) reinterpretStructAsMap(x *ast.StructExpr, mapType *ir.Type) ir.Expr {
	if len(mapType.Elems) != 2 {
		c.error(x.Pos, "internal: map type missing key/value elements")
		return &ir.MapLitIR{Type: mapType, Entries: nil}
	}
	keyT := mapType.Elems[0]
	valT := mapType.Elems[1]
	// An empty `{}` is a valid empty map of any key type — there are no ident
	// keys to (mis)interpret as strings.
	if len(x.Fields) == 0 {
		return &ir.MapLitIR{Type: mapType, Entries: nil}
	}
	var entries []ir.MapEntry
	written := map[string]bool{}
	for _, f := range x.Fields {
		if f.Spread {
			c.error(x.Pos, "spread not supported in map literal")
			continue
		}
		if written[f.Name] {
			c.error(f.NamePos, "duplicate key %q in map literal", f.Name)
		}
		written[f.Name] = true
		var keyIR ir.Expr
		if keyT.Kind == ir.TypeString {
			keyLit := ast.NewStringLiteral(f.Name)
			keyIR = &ir.Literal{AST: keyLit, Type: TypString, Value: f.Name}
		} else {
			// A non-string key type means the name is not a name: it is an
			// expression written where a field name would go, and it has to
			// resolve to the key type. `{true = "yes"}` for a
			// map[bool, string] is the case that matters, now that true is a
			// declaration rather than something the parser recognizes.
			key := c.checkExprExpecting(&ast.IdentExpr{Pos: x.Pos, Name: f.Name}, keyT)
			if kt := exprType(key); !kt.IsAssignableTo(keyT) {
				c.error(x.Pos, "map key %q is %s, not the key type %s", f.Name, kt, keyT)
				continue
			}
			keyIR = key
		}
		val := c.checkExprExpecting(f.Value, valT)
		entries = append(entries, ir.MapEntry{Key: keyIR, Value: val})
	}
	return &ir.MapLitIR{Type: mapType, Entries: entries}
}

func (c *checker) inferListLit(x *ast.ListExpr) ir.Expr {
	if len(x.Elements) == 0 {
		if c.expected != nil && c.expected.Kind == ir.TypeList {
			return &ir.ListLit{AST: x, Type: c.expected, Elems: nil}
		}
		// An annotation that did not resolve has been reported already.
		if c.expected == nil || c.expected.Kind != ir.TypeInvalid {
			c.error(x.Pos, "cannot infer element type of empty list literal; add a type annotation")
		}
		return &ir.ListLit{AST: x, Type: c.listOf(TypInvalid)}
	}
	var elemExpected *ir.Type
	if c.expected != nil && c.expected.Kind == ir.TypeList && len(c.expected.Elems) > 0 {
		elemExpected = c.expected.Elems[0]
	}
	elems := make([]ir.Expr, len(x.Elements))
	var elemT *ir.Type
	for i, e := range x.Elements {
		pos := *e.ExprPos()
		expect := elemExpected
		if expect == nil && elemT != nil && elemT.Kind != ir.TypeNull {
			expect = elemT
		}
		var got *ir.Type
		if sp, ok := e.(*ast.SpreadExpr); ok {
			var spread *ir.Spread
			spread, got = c.checkListSpread(sp, expect)
			elems[i] = spread
		} else {
			elems[i] = c.checkExprExpecting(e, expect)
			got = exprType(elems[i])
			// A void element would make the literal a `list[void]`, which
			// only an annotated target refuses.
			c.requireValueType(got, pos)
		}
		elemT = c.unifyListElem(elemT, got, elemExpected, pos)
	}
	for i, el := range elems {
		if sp, ok := el.(*ir.Spread); ok {
			sp.Operand = wrapIfNeeded(sp.Operand, c.listOf(elemT))
			sp.Type = exprType(sp.Operand)
		} else {
			elems[i] = wrapIfNeeded(el, elemT)
		}
	}
	return &ir.ListLit{AST: x, Type: c.listOf(elemT), Elems: elems}
}

// checkListSpread checks `...operand` written as a list element, returning
// the spread and the element type it contributes. Only a list may be spread:
// an iter[T] is a pull sequence that a literal would have to drain.
func (c *checker) checkListSpread(sp *ast.SpreadExpr, elemExpected *ir.Type) (*ir.Spread, *ir.Type) {
	var want *ir.Type
	if elemExpected != nil {
		want = c.listOf(elemExpected)
	}
	operand := c.checkExprExpecting(sp.Operand, want)
	t := exprType(operand)
	out := &ir.Spread{AST: sp, Type: t, Operand: operand}
	switch {
	case t.Kind == ir.TypeInvalid:
		return out, t
	case t.Kind == ir.TypeList && len(t.Elems) == 1:
		return out, t.Elems[0]
	}
	c.error(sp.Pos, "cannot spread %s into a list literal: the operand must be a list", t)
	return out, TypInvalid
}

// unifyListElem folds one element's type into the literal's element type so
// far. The first element decides, widened when a later one is the wider
// number, and a null beside a T makes it option[T]. Two that only agree as
// the expected element type (two members' handles for a list of their family)
// make the literal a list of that.
func (c *checker) unifyListElem(have, got, expected *ir.Type, pos ast.Pos) *ir.Type {
	switch {
	case have == nil:
		return got
	case got.Kind == ir.TypeInvalid || have.Kind == ir.TypeInvalid || got.IsAssignableTo(have):
		return have
	case have.IsAssignableTo(got):
		return got
	case have.Kind == ir.TypeNull:
		return OptionOf(got)
	case got.Kind == ir.TypeNull:
		return OptionOf(have)
	case expected != nil && got.IsAssignableTo(expected) && have.IsAssignableTo(expected):
		return expected
	}
	want, gotS := ir.Contrast(have, got)
	c.error(pos, "list element type %s does not match earlier %s", gotS, want)
	return have
}

func (c *checker) inferMapLit(x *ast.MapLit) ir.Expr {
	// MapLit (non-ident keys) requires either a map expected type or inference
	// from its own entries. A struct expected type is always wrong.
	if c.expected != nil && c.expected.Kind == ir.TypeStruct {
		c.error(x.Pos, "map literal cannot be used where a struct is expected")
		return &ir.MapLitIR{AST: x, Type: c.mapOf(TypInvalid, TypInvalid), Entries: nil}
	}
	if c.expected == nil || c.expected.Kind != ir.TypeMap {
		c.error(x.Pos, "anonymous map literal requires an expected type from context")
		return &ir.MapLitIR{AST: x, Type: c.mapOf(TypInvalid, TypInvalid), Entries: nil}
	}
	if len(x.Entries) == 0 {
		return &ir.MapLitIR{AST: x, Type: c.expected, Entries: nil}
	}
	var keyExpected, valExpected *ir.Type
	if len(c.expected.Elems) == 2 {
		keyExpected = c.expected.Elems[0]
		valExpected = c.expected.Elems[1]
	}
	var keyT, valT *ir.Type
	var entries []ir.MapEntry
	written := map[string]bool{}
	for _, e := range x.Entries {
		k := c.checkExprExpecting(e.Key, keyExpected)
		if lit, ok := k.(*ir.Literal); ok {
			if written[lit.Value] {
				key := lit.Value
				if lit.Type.Kind == ir.TypeString {
					key = strconv.Quote(key)
				}
				c.error(e.Pos, "duplicate key %s in map literal", key)
			}
			written[lit.Value] = true
		}
		v := c.checkExprExpecting(e.Value, valExpected)
		kT := exprType(k)
		vT := exprType(v)
		if keyT == nil {
			keyT = kT
		} else if !keyT.Equal(kT) {
			c.error(e.Pos, "map key type %s does not match earlier %s", kT, keyT)
		}
		if valT == nil {
			valT = vT
		} else if !valT.Equal(vT) {
			c.error(e.Pos, "map value type %s does not match earlier %s", vT, valT)
		}
		entries = append(entries, ir.MapEntry{Key: k, Value: v})
	}
	if !isComparable(keyT) {
		c.error(x.Pos, "map key type %s is not comparable", keyT)
	}
	return &ir.MapLitIR{AST: x, Type: c.mapOf(keyT, valT), Entries: entries}
}

// interpolateFormat is a field of an interpolated string as the string its
// format method writes: `{x}` is `x.format()` and `{x, a, b}` is
// `x.format(a, b)`, checked as any call is. A zero-arg function is called
// first, `{fn}` being `{fn()}`. A string is itself; a type without a format
// method may not be formatted, and an enum carrying no payload and a unit have
// the one the compiler declares where they declare none (ir.DefaultFormat).
func (c *checker) interpolateFormat(part ast.Expr) ir.Expr {
	valueAST, args := part, ast.ArgList{}
	if f, ok := part.(*ast.FormatExpr); ok {
		valueAST, args = f.Value, f.Args
	}
	pos := *valueAST.ExprPos()
	// What the format's arguments are refused for is said where the field
	// is: `"{xs}"` has no argument list to point at.
	args.Pos = pos
	expr := c.derefOf(c.checkExpr(valueAST))
	t := exprType(expr)
	// Implicit call: `{fn}` where fn returns T becomes `{fn()}`. Re-check via
	// the ast layer so Func resolution (plain / method / namespace) runs.
	if t != nil && t.Kind == ir.TypeFunc && t.Sig != nil &&
		len(t.Sig.Params) == 0 && t.Sig.Return != nil {
		valueAST = &ast.CallExpr{Pos: pos, Func: valueAST}
		expr = c.checkExpr(valueAST)
		t = exprType(expr)
	}
	if t == nil || t.Kind == ir.TypeInvalid {
		c.checkCallArgs(args, nil)
		return expr
	}
	if len(args.Args) == 0 && t.Kind == ir.TypeString {
		return expr
	}
	recv := t
	if (recv.Kind == ir.TypeRef || recv.Kind == ir.TypeReadonly) && len(recv.Elems) > 0 {
		recv = recv.Elems[0]
	}
	if _, _, ok := c.resolveMethod(recv, "format"); !ok {
		c.error(pos, "cannot format %s: type has no format method", t)
		c.checkCallArgs(args, nil)
		// Still a string, so that nothing reading it reports again.
		return &ir.Conversion{Type: TypString, Operand: expr}
	}
	sel := &ast.SelectExpr{Pos: pos, Operand: valueAST, Field: "format"}
	out := c.inferMethodCallOn(sel, &ast.CallExpr{Pos: pos, Func: sel, Args: args}, expr, false)
	if rt := exprType(out); rt != nil && rt.Kind != ir.TypeInvalid && rt.Kind != ir.TypeString {
		c.error(pos, "cannot format %s: its format method returns %s, not string", t, rt)
	}
	return out
}

func (c *checker) inferInterpolation(x *ast.InterpolationExpr) ir.Expr {
	// Each string literal part becomes an ir.Literal; each expression part is
	// the string its format method writes (interpolateFormat). A string with a
	// part a builder appends better is written by one (buildInterpolation),
	// and any other is a chain of Binary + operations, string-typed end to
	// end.
	var parts []ir.Expr
	var text []bool
	for _, part := range x.Parts {
		if lit, ok := x.Text(part); ok {
			v, _ := lit.StringValue()
			parts = append(parts, &ir.Literal{AST: lit, Type: TypString, Value: v})
			text = append(text, true)
		} else {
			parts = append(parts, c.interpolateFormat(part))
			text = append(text, false)
		}
	}
	if built := c.buildInterpolation(x, parts, text); built != nil {
		return built
	}
	var chain ir.Expr
	for _, partExpr := range parts {
		if chain == nil {
			chain = partExpr
		} else {
			chain = &ir.Binary{Type: TypString, Op: ast.BinAdd, Left: chain, Right: partExpr}
		}
	}
	if chain == nil {
		// Value is the value, not its source spelling — `""` here would be the
		// two-character string, which Go codegen duly renders as "\"\"".
		return &ir.Literal{Type: TypString, Value: ""}
	}
	return chain
}

func (c *checker) inferLambda(x *ast.LambdaExpr) ir.Expr {
	// Infer unannotated lambda params from the expected function-type context
	// (e.g. callback passed to `t.test(name, func(t, c) { ... })`). Falling back
	// to `buildParams` would error on every untyped param; the contextual sig
	// supplies those types.
	var expectedSig *ir.FuncSig
	if c.expected != nil && c.expected.Kind == ir.TypeFunc {
		expectedSig = c.expected.Sig
	}
	c.refuseParamMarks(x.Params.Params)
	c.refuseConstParams(x.Params.Params, "a lambda's")
	for _, p := range x.Params.Params {
		if p.Default != nil {
			c.error(*p.Default.ExprPos(), "a lambda's parameter %q takes no default: a call through a function value passes every argument", p.Name)
		}
	}
	params := c.buildLambdaParams(x.Params, expectedSig)
	var ret *ir.Type
	if x.ReturnType != nil {
		ret = c.resolveType(x.ReturnType)
	} else if expectedSig != nil {
		ret = expectedSig.Return
	}
	fn := &ir.Func{
		Params: params,
		Return: ret,
	}

	c.pushScope()
	for _, p := range fn.Params {
		c.declare(x.Pos, p)
	}
	prevReturn, prevNothing := c.returnType, c.returnsNothing
	c.returnType, c.returnsNothing = fn.Return, false
	if x.Body != nil {
		// The body runs when the lambda is called, which may be after a test
		// that narrowed something it captured has stopped holding. The block
		// form gets this from enterFuncBody; an expression body never reaches
		// one, so it says the same thing here.
		restoreNarrow := c.clearNarrowings()
		var prelude []ir.Stmt
		restoreSeq := c.scopeMatchSeq()
		restorePrelude := c.bodyPrelude(&prelude)
		bodyExpr := c.checkExprExpecting(x.Body, fn.Return)
		restorePrelude()
		restoreSeq()
		if fn.Return != nil && fn.Return.Kind != ir.TypeVoid {
			// A return type taken from context may still name a parameter the
			// call is inferring.
			s := returnSlot(*x.Body.ExprPos())
			s.later = true
			bodyExpr = c.coerce(x.Body, bodyExpr, fn.Return, s)
		}
		restoreNarrow()
		if fn.Return == nil {
			// Expression-body lambda with no annotation and no contextual
			// return type: take the body's type as the return type. A body
			// that yields nothing gives it nothing to return, and the lowered
			// `return xs.push(v)` is not something any target can spell.
			c.requireValueType(exprType(bodyExpr), *x.Body.ExprPos())
			fn.Return = c.inferredType(exprType(bodyExpr), *x.Body.ExprPos())
			c.returnType = fn.Return
		}
		fn.Block = append(prelude, &ir.Return{AST: &ast.ReturnStmt{Pos: *x.Body.ExprPos(), Value: x.Body}, Value: bodyExpr})
	}
	if x.Block.IsDefined() {
		restore := c.enterFuncBody()
		fn.Block = c.checkBlockIR(&x.Block)
		restore()
	}
	c.returnType, c.returnsNothing = prevReturn, prevNothing
	c.popScope()

	return &ir.Lambda{AST: x, Type: &ir.Type{Kind: ir.TypeFunc, Sig: fn.FuncSig()}, Func: fn}
}

// inferTypeParams infers concrete types for generic type params by matching
// argument types against parameter types, then returns a substituted FuncSig.
func (c *checker) inferTypeParams(at ast.Pos, sig *ir.FuncSig, args ast.ArgList, written map[string]*ir.Type) *ir.FuncSig {
	// What the call site wrote binds first, so an argument is held to it
	// rather than binding the parameter itself.
	bindings := make(map[string]*ir.Type, len(written))
	maps.Copy(bindings, written)
	bind := func(p *ir.Param, t *ir.Type) {
		if p != nil && t != nil && t.Kind != ir.TypeInvalid {
			ir.BindTypeParams(p.Type, t, bindings)
		}
	}
	// A parameter whose type the written arguments already settle has
	// nothing to bind, and its argument is checked against that type when the
	// call is: checked here with nothing expected, `apply[F]([])` met an
	// empty list it could not type.
	//
	// So has one whose type names no type parameter at all: checked here
	// with nothing expected, `headers={"X-Sngl" = "on"}` was an anonymous map
	// literal with no type to read.
	settled := func(p *ir.Param) bool {
		return p == nil || !p.Type.Substitute(bindings).HasTypeParam()
	}
	// An argument is read for what it states, not for what the call's result
	// is wanted as: under that expectation `b(http.get(query={n=2}))` read
	// the query literal as b's parameter's type.
	expected := c.expected
	c.expected = nil
	pos := 0
	for _, a := range args.Args {
		arg, ok := a.(ast.Arg)
		if !ok || arg.Value == nil {
			continue
		}
		// Arguments bind by the parameter they fill, which is what bindArgs
		// will match them to: a named argument or a spread field by name.
		if sp, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
			fields, _ := spreadFieldsOf(c.checkExpr(sp.Operand))
			for _, f := range fields {
				bind(paramNamed(sig, f.name), f.typ)
			}
			continue
		}
		if arg.Name != "" {
			if p := paramNamed(sig, arg.Name); !settled(p) {
				bind(p, exprType(c.checkExpr(arg.Value)))
			}
			continue
		}
		if pos < len(sig.Params) && !settled(sig.Params[pos]) {
			bind(sig.Params[pos], exprType(c.inferArgExpr(arg.Value, sig.Params[pos].Type, slices.Concat(sig.TypeParams, sig.RecvTypeParams), bindings)))
		}
		pos++
	}
	c.expected = expected
	// What the arguments bound binds what its constraint names:
	// `[T any, U struct { value T }]` handed a U binds T.
	inferFromConstraints(sig.TypeParams, bindings)
	// A parameter neither written nor pinned by the arguments is bound from
	// the type the context wants: `func empty[T any]() list[T]` takes no
	// arguments, and `var xs list[int] = empty()` says what T is without
	// `empty[int]()` saying it again.
	//
	// Arguments come first on purpose. An argument states the type directly,
	// while the expected type states what the result has to be assignable to,
	// and the two disagree wherever a conversion would have been applied.
	if c.expected != nil && c.expected.Kind != ir.TypeInvalid {
		ir.BindTypeParams(sig.Return, c.expected, bindings)
	}
	c.checkConstraints(at, sig.TypeParams, bindings)
	// A parameter neither pinned nor implied falls back to its default, the way
	// a struct's does when the type-argument list stops short.
	for _, tp := range sig.TypeParams {
		if tp.Default == nil {
			continue
		}
		if _, bound := bindings[tp.Name]; !bound {
			bindings[tp.Name] = tp.Default
		}
	}
	if len(bindings) == 0 {
		return sig
	}
	return sig.Substitute(bindings)
}

// inferArgExpr checks an argument for inference. A lambda whose parameters
// carry no annotation takes their types from the parameter it fills, with what
// is bound so far substituted -- `ps.map(func(p) => p.name)` has its p from the
// receiver -- and its return type from its body wherever the parameter's
// still names a type parameter, which is what the body is binding.
//
// What is still to bind is a parameter of the callee, params, that nothing has
// bound yet. A type parameter of the body the call is written in is a type
// like any other there: a select's override maps `options`, a
// `list[choice[T]]`, with its own T in hand.
func (c *checker) inferArgExpr(e ast.Expr, want *ir.Type, params []ir.TypeParam, bindings map[string]*ir.Type) ir.Expr {
	lam, ok := e.(*ast.LambdaExpr)
	if !ok || want == nil || want.Kind != ir.TypeFunc || want.Sig == nil {
		return c.checkExpr(e)
	}
	unbound := func(t *ir.Type) bool {
		return t.Any(func(t *ir.Type) bool {
			if t.Kind != ir.TypeTypeParam {
				return false
			}
			_, bound := bindings[t.ParamName]
			return !bound && slices.ContainsFunc(params, func(tp ir.TypeParam) bool { return tp.Name == t.ParamName })
		})
	}
	sig := want.Sig.Substitute(bindings)
	for _, p := range sig.Params {
		if unbound(p.Type) {
			return c.checkExpr(e)
		}
	}
	exp := &ir.FuncSig{Params: sig.Params}
	if lam.ReturnType == nil && sig.Return != nil && !unbound(sig.Return) {
		exp.Return = sig.Return
	}
	return c.checkExprExpecting(e, &ir.Type{Kind: ir.TypeFunc, Sig: exp})
}

// paramNamed is the parameter of sig a call site can target by name, or nil.
func paramNamed(sig *ir.FuncSig, name string) *ir.Param {
	for _, p := range sig.Params {
		if paramNameOK(p) && p.Name == name {
			return p
		}
	}
	return nil
}

// paramNameOK reports whether a param can be targeted by name at a call site.
func paramNameOK(p *ir.Param) bool {
	return p.Name != "" && !strings.HasPrefix(p.Name, "_")
}

// bindArgs resolves args against a FuncSig using Pythonic rules. Returns one
// *ir.Expr per param slot (nil = use default). Reports errors via c.error.
func (c *checker) bindArgs(callPos ast.Pos, args []ast.ArgOrEventHandler, sig *ir.FuncSig) ([]*ir.Expr, bool) {
	n := len(sig.Params)
	bound := make([]*ir.Expr, n)
	positional := 0
	seenNamed := false
	ok := true

	// A variadic last parameter takes the positional arguments past the
	// others, and the elements of a list spread among them, as one list
	// literal: written by hand, the caller would have built the same.
	variadic := -1
	var extras []ir.Expr
	var extrasPos *ast.Pos
	if n > 0 && sig.Params[n-1].Variadic {
		variadic = n - 1
	}
	variadicElem := func() *ir.Type {
		if t := sig.Params[variadic].Type; t != nil && t.Kind == ir.TypeList && len(t.Elems) == 1 {
			return t.Elems[0]
		}
		return TypInvalid
	}

	// A format's `_formatArgs` parameter takes the named arguments the
	// function declares no parameter for: they are the formatted type's.
	pack := ir.FormatArgsParam(sig.Params)
	var packArgs []ast.ArgOrEventHandler

	for _, a := range args {
		arg, isArg := a.(ast.Arg)
		if !isArg {
			continue
		}
		if arg.Value == nil {
			continue
		}

		if sp, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
			var operand ir.Expr
			if variadic >= 0 && !seenNamed && positional >= variadic {
				elem := variadicElem()
				operand = c.checkExprExpecting(sp.Operand, c.listOf(elem))
				if t := exprType(operand); t != nil && (t.Kind == ir.TypeList || t.Kind == ir.TypeInvalid) {
					if t.Kind == ir.TypeList && len(t.Elems) == 1 && !t.Elems[0].IsAssignableTo(elem) {
						c.error(sp.Pos, "cannot spread %s into ...%s", t, elem)
						ok = false
						continue
					}
					extras = append(extras, &ir.Spread{AST: sp, Type: t, Operand: operand})
					if extrasPos == nil {
						extrasPos = &sp.Pos
					}
					continue
				}
			}
			seenNamed = true
			var spread *spreadArg
			var expanded bool
			if operand != nil {
				spread, expanded = c.expandSpreadOf(sp, operand)
			} else {
				spread, expanded = c.expandSpread(sp)
			}
			if !expanded {
				ok = false
				continue
			}
			for _, f := range spread.fields {
				idx := -1
				for i, p := range sig.Params {
					if paramNameOK(p) && p.Name == f.name {
						idx = i
						break
					}
				}
				if idx == -1 {
					continue
				}
				spread.bound++
				if bound[idx] != nil {
					c.error(sp.Pos, "parameter %q already provided", f.name)
					ok = false
					continue
				}
				p := sig.Params[idx]
				val, fits := c.bindSpreadField(spread, f, p.Type, "parameter "+strconv.Quote(p.Name))
				if !fits {
					ok = false
					continue
				}
				bound[idx] = &val
				if p.Const {
					c.deferConstArg(sp.Pos, val, constParamLabel(p.Name))
				}
			}
			if !c.finishSpread(spread) {
				ok = false
			}
			continue
		}

		if arg.Name == "" {
			if seenNamed {
				c.error(*arg.Value.ExprPos(), "positional argument after named argument")
				ok = false
				// Still check the expression for side-effects (e.g. async detection).
				c.checkExpr(arg.Value)
				continue
			}
			if variadic >= 0 && positional >= variadic {
				expr := c.checkArgExpr(arg.Value, &ir.Param{Type: variadicElem()})
				extras = append(extras, expr)
				if extrasPos == nil {
					extrasPos = arg.Value.ExprPos()
				}
				positional++
				continue
			}
			// A callback's context is the translator's to pass, so a
			// positional argument goes to the parameter after it.
			for positional < n && sig.Params[positional].CompilerPassed() {
				positional++
			}
			if positional >= n {
				c.error(*arg.Value.ExprPos(), "too many arguments: expected %d", n)
				ok = false
				positional++
				continue
			}
			expr := c.checkArgExpr(arg.Value, sig.Params[positional])
			bound[positional] = &expr
			if p := sig.Params[positional]; p.Const {
				c.deferConstArg(*arg.Value.ExprPos(), expr, constParamLabel(p.Name))
			}
			positional++
		} else {
			seenNamed = true
			idx := -1
			for i, p := range sig.Params {
				if p.Name == arg.Name {
					idx = i
					break
				}
			}
			if idx == -1 && pack >= 0 {
				packArgs = append(packArgs, arg)
				continue
			}
			if idx == -1 {
				hasUnnamed := false
				for _, p := range sig.Params {
					if p.Name == "" {
						hasUnnamed = true
						break
					}
				}
				if hasUnnamed {
					c.error(arg.NamePos, "no parameter name: the parameters here are unnamed, so pass them positionally")
				} else {
					c.error(arg.NamePos, "unknown parameter %q", arg.Name)
				}
				ok = false
				continue
			}
			p := sig.Params[idx]
			if p.CompilerPassed() {
				c.error(arg.NamePos, "parameter %q is what C hands its callback, or calls to release it, which the compiler passes", p.Name)
				ok = false
				c.checkExpr(arg.Value)
				continue
			}
			if !paramNameOK(p) {
				c.error(arg.NamePos, "parameter %q must be passed positionally", p.Name)
				ok = false
				continue
			}
			if bound[idx] != nil {
				c.error(arg.NamePos, "parameter %q already provided", p.Name)
				ok = false
				continue
			}
			expr := c.checkArgExpr(arg.Value, p)
			bound[idx] = &expr
			if p.Const {
				c.deferConstArg(*arg.Value.ExprPos(), expr, constParamLabel(p.Name))
			}
		}
	}

	if variadic >= 0 {
		switch {
		case bound[variadic] == nil:
			// Given nothing, it is the empty list.
			lit := ir.Expr(&ir.ListLit{Type: sig.Params[variadic].Type, Elems: extras})
			bound[variadic] = &lit
		case extras != nil:
			c.error(*extrasPos, "parameter %q already provided", sig.Params[variadic].Name)
			ok = false
		}
	}

	if pack >= 0 {
		switch {
		case bound[pack] == nil:
			lit, fits := c.formatArgsLit(callPos, sig.Params[pack].Type, packArgs)
			if !fits {
				ok = false
			}
			bound[pack] = &lit
		case len(packArgs) > 0:
			for _, a := range packArgs {
				arg := a.(ast.Arg)
				c.error(arg.NamePos, "unknown parameter %q", arg.Name)
				c.checkExpr(arg.Value)
			}
			ok = false
		}
	}

	// Every required param must be filled.
	for i, p := range sig.Params {
		if bound[i] == nil && p.Default == nil {
			if p.Name != "" {
				c.error(callPos, "missing required argument %q", p.Name)
			} else {
				c.error(callPos, "missing required argument at position %d", i+1)
			}
			ok = false
		}
	}

	return bound, ok
}

// typeParamZeroFor is a default as a call site binding typ writes it, where
// the declaration's default holds a type parameter's zero: the default at the
// types typ binds, each `T{}` in it -- the whole default, or a part of one,
// `{v=T{}}`, `[T{}]` -- the zero of what T is bound to. Only the call knows
// that, and the declaration's default names a type no backend can spell. Any
// other default is def.
func typeParamZeroFor(def ir.Expr, typ *ir.Type) ir.Expr {
	if !holdsTypeParamZero(def) || typ == nil || typ.HasTypeParam() {
		return def
	}
	b := map[string]*ir.Type{}
	ir.BindTypeParams(exprType(def), typ, b)
	holder := &ir.Return{Value: ir.CloneExprSharingDecls(def)}
	_ = ir.RewriteExprs(holder, func(e ir.Expr) (ir.Expr, error) {
		if !typeParamZero(e) {
			return e, nil
		}
		if t := exprType(e).Substitute(b); !t.HasTypeParam() {
			if zero := ir.ZeroExpr(t); zero != nil {
				return zero, ir.SkipDir
			}
		}
		return e, nil
	})
	return ir.SubstituteExprTypes(holder.Value, b)
}

// holdsTypeParamZero reports whether def is, or holds, a type parameter's
// zero.
func holdsTypeParamZero(def ir.Expr) bool {
	found := false
	_ = ir.Walk(def, func(n ir.Node) error {
		if e, ok := n.(ir.Expr); ok && typeParamZero(e) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// typeParamZero reports whether a default is `T{}` for a type parameter T --
// the one default a parameter typed T can be written with. A call checked
// before its callee's body still holds buildParams' placeholder, a literal of
// the declared type, which says as much.
func typeParamZero(def ir.Expr) bool {
	switch d := def.(type) {
	case *ir.StructLit:
		return len(d.Fields) == 0 && d.Type != nil && d.Type.Kind == ir.TypeTypeParam
	case *ir.Literal:
		return d.Value == "" && d.Type != nil && d.Type.Kind == ir.TypeTypeParam
	}
	return false
}

func (c *checker) checkArgExpr(value ast.Expr, p *ir.Param) ir.Expr {
	s := passSlot()
	// A plain value stands for a ref[T], and is not wrapped in a conversion to
	// it: see refcoerce.go for why the argument keeps its own type.
	s.accept = func(_ ir.Expr, got *ir.Type) bool { return c.coerceValueToRef(got, p, *value.ExprPos()) }
	return c.checkExprAs(value, p.Type, s)
}

// checkCallArgs type-checks all arguments in an ArgList and returns resolved CallArgs.
// If sig is non-nil, validates arg types and arity against it using Pythonic named/positional rules.

// checkEmitArgs checks and returns what an `event(...)` hands over. Nothing
// checked it before, so an override body could forward a value of any type into
// an event declared to carry another, and the mismatch surfaced as a type error
// in the generated program rather than against the declaration that was wrong.
//
// An emit is a call of the event's signature: one argument per declared
// parameter, by position, each checked against its parameter's type -- so a
// struct literal here is typed by the declaration, and `change({value = opt})`
// names no type and needs none. A handler may stop short; an emit may not,
// because a handler that binds the parameter would read a value nobody sent.
func (c *checker) checkEmitArgs(pos ast.Pos, evt *ir.Prop, args ast.ArgList) []ir.CallArg {
	var vals []ast.Expr
	for _, a := range args.Args {
		arg, ok := a.(ast.Arg)
		if !ok || arg.Value == nil {
			continue
		}
		vals = append(vals, arg.Value)
	}
	if len(vals) != len(evt.Params()) {
		passes := "no parameters"
		if len(evt.Params()) > 0 {
			passes = countOf(len(evt.Params()), "parameter")
		}
		c.error(pos, "event %q passes %s, got %s", evt.Name, passes, countOf(len(vals), "argument"))
		return nil
	}
	if len(vals) == 0 {
		return nil
	}
	// An event's parameter names are documentation, so the arguments bind
	// positionally: a name, or a spread's fields, has nothing to name.
	sig := &ir.FuncSig{Params: make([]*ir.Param, len(evt.Params()))}
	for i, p := range evt.Params() {
		sig.Params[i] = &ir.Param{Type: p.Type}
	}
	bound, ok := c.bindArgs(args.Pos, args.Args, sig)
	if !ok {
		return nil
	}
	out := make([]ir.CallArg, len(bound))
	for i, b := range bound {
		if b == nil {
			return nil
		}
		out[i] = ir.CallArg{Value: *b}
	}
	return out
}

// eventParamLabel names an event's parameter in a diagnostic: by the name the
// declaration gave it, or by its ordinal from one when it has none.
func eventParamLabel(evt *ir.Prop, i int) string {
	if n := evt.Params()[i].Name; n != "" {
		return "parameter " + strconv.Quote(n)
	}
	return fmt.Sprintf("parameter %d", i+1)
}

// countOf is "1 parameter", "2 parameters".
func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func (c *checker) checkCallArgs(args ast.ArgList, sig *ir.FuncSig) []ir.CallArg {
	// No sig: check exprs, pass through names unchanged (dynamic call).
	if sig == nil {
		var result []ir.CallArg
		for _, a := range args.Args {
			switch arg := a.(type) {
			case ast.Arg:
				if arg.Value != nil {
					if spread, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
						c.error(spread.Pos, "... struct spread cannot be used in a dynamic function call")
						continue
					}
					expr := c.checkExpr(arg.Value)
					c.requireValueType(exprType(expr), *arg.Value.ExprPos())
					result = append(result, ir.CallArg{Name: arg.Name, NamePos: arg.NamePos, Value: expr})
				}
			case ast.EventHandler:
				// Per-call @error handlers are extracted (with the boundary payload
				// defaulting on the param) by resolveCallStmt. Skip here.
				if arg.Name == "error" {
					continue
				}
				// Inline event handler — check body.
				c.pushScope()
				c.refuseConstParams(arg.Params.Params, "a handler's")
				for _, p := range arg.Params.Params {
					c.declare(p.Pos, &ir.Param{
						Name: p.Name,
						Type: c.resolveType(p.Type),
					})
				}
				c.checkBlock(&arg.Body)
				c.popScope()
			}
		}
		return result
	}

	bound, _ := c.bindArgs(args.Pos, args.Args, sig)

	// Build result in param order; omit slots with nil (default param).
	var result []ir.CallArg
	for i, expr := range bound {
		if expr == nil {
			// A default holding its type parameter's zero, `v T = T{}` or
			// `w struct { v T } = {v=T{}}`, is written at the types this call
			// bound, and only the call knows those: the declaration's default
			// names a type no backend can spell. So it is written here, where
			// every one of them reads it.
			if p := sig.Params[i]; holdsTypeParamZero(p.Default) && p.Type != nil && !p.Type.HasTypeParam() {
				result = append(result, ir.CallArg{Name: p.Name, Value: typeParamZeroFor(p.Default, p.Type)})
			}
			continue
		}
		result = append(result, ir.CallArg{
			Name:  sig.Params[i].Name,
			Value: *expr,
		})
	}

	// For error recovery, check and append any overflow positional args (those
	// beyond len(sig.Params)). Downstream passes (e.g. async analysis) need
	// their IR exprs to be reachable via call args even when arity is wrong.
	positional := 0
	for _, a := range args.Args {
		arg, isArg := a.(ast.Arg)
		if !isArg || arg.Value == nil || arg.Name != "" {
			continue
		}
		if _, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
			continue
		}
		if positional >= len(sig.Params) && !(len(sig.Params) > 0 && sig.Params[len(sig.Params)-1].Variadic) {
			expr := c.checkExpr(arg.Value)
			result = append(result, ir.CallArg{Value: expr})
		}
		positional++
	}

	return result
}

// checkBlock type-checks all statements in a StmtBlock (legacy, does not return IR).
func (c *checker) checkBlock(block *ast.StmtBlock) {
	if block == nil || !block.IsDefined() {
		return
	}
	c.pushScope()
	defer c.popScope()
	for _, stmt := range block.Stmts {
		c.checkStmt(stmt)
	}
}

func (c *checker) checkBlockIR(block *ast.StmtBlock) []ir.Stmt {
	return c.checkBlockScoped(block, false, nil)
}

// checkScopeBlockIR is checkBlockIR for the two blocks that are a scope in the
// language rather than only in this checker: an `if` body and a `for` body.
// Their node ids are hoisted into the scope it pushes, which is what makes a
// read from inside one the plain handle where a read from outside carries the
// count -- and what lets an id there shadow an outer binding, as any nested
// declaration does.
//
// Every other block pushes a scope too, a node's children included, but is not
// one: `vbox { text #label }` beside a `var label` is the same scope written
// with braces in it, and hoisting there let the id shadow a var it sits under.
func (c *checker) checkScopeBlockIR(block *ast.StmtBlock, headNames ...string) []ir.Stmt {
	return c.checkBlockScoped(block, true, headNames)
}

func (c *checker) checkBlockScoped(block *ast.StmtBlock, isScope bool, headNames []string) []ir.Stmt {
	if block == nil || !block.IsDefined() {
		return nil
	}
	until := c.untilAssigned
	c.untilAssigned = nil
	defer func(once bool) { c.once = once }(c.once)
	c.once, c.onceNext = c.onceNext, false
	c.pushScope()
	defer c.popScope()
	if isScope {
		c.declareOwnNodeIDs(block, headNames...)
		for _, s := range block.Stmts {
			c.preSpecializeHandles(s, false)
		}
	}
	var out []ir.Stmt
	// What narrows to the end of the block: each null test whose branch
	// always leaves, from the statement after it.
	type leftNarrowing struct {
		restore func()
		region  []ir.Stmt
		start   int
	}
	var left []*leftNarrowing
	// A loop head's null test holds in its body until the body assigns
	// what it tested: the statements before that one are its region, and
	// the value assigned is read under it.
	var untilRegion []ir.Stmt
	var untilExpr ir.Expr
	var restoreUntil func()
	if len(until) > 0 {
		restoreUntil = c.pushNarrowings(until, &untilRegion, &untilExpr)
	}
	for _, stmt := range block.Stmts {
		var prelude []ir.Stmt
		restore := c.preludeFor(&prelude)
		var checked []ir.Stmt
		if vd, ok := stmt.(*ast.VarDecl); ok {
			checked = c.checkLocalVarDecl(vd)
		} else if s := c.checkStmt(stmt); s != nil {
			checked = []ir.Stmt{s}
		}
		restore()
		out = append(out, prelude...)
		at := len(out)
		out = append(out, checked...)
		if restoreUntil != nil {
			for i, s := range checked {
				if a, ok := s.(*ir.Assign); ok && assignsNarrowed(a, until) {
					untilRegion, untilExpr = out[:at+i], a.Value
					restoreUntil()
					restoreUntil = nil
					break
				}
			}
		}
		if c.funcDepth == 0 {
			continue
		}
		for _, s := range checked {
			facts := narrowingsAfter(s)
			for k := range facts {
				if _, held := until[k]; held && restoreUntil != nil {
					delete(facts, k)
				}
			}
			if len(facts) > 0 {
				l := &leftNarrowing{start: len(out)}
				l.restore = c.pushNarrowings(facts, &l.region, nil)
				left = append(left, l)
			}
		}
	}
	for _, l := range slices.Backward(left) {
		l.region = out[l.start:]
		l.restore()
	}
	if restoreUntil != nil {
		untilRegion = out
		restoreUntil()
	}
	return out
}

// checkLocalVarDecl type-checks a var declaration inside a block and returns
// its LocalVar IR stmts. Unlike top-level registerVars, this does NOT append
// to pkg.Vars — local vars live in their enclosing function scope.
func (c *checker) checkLocalVarDecl(decl *ast.VarDecl) []ir.Stmt {
	var out []ir.Stmt
	for _, spec := range decl.Specs {
		typ := c.varSpecType(spec.Pos, spec.Names, spec.Type, spec.Default)
		var initExpr ir.Expr
		if spec.Default != nil {
			initExpr = c.checkExprExpecting(spec.Default, annotated(spec.Type, typ))
			// Capturing a context into a local var would freeze the value and
			// miss reactive updates. Reject here; read the context at each use site.
			if _, ok := initExpr.(*ir.ContextRead); ok {
				c.error(decl.Pos, "context value cannot be captured into a local var (read at use site instead)")
			}
			initExpr = c.coerce(spec.Default, initExpr, typ, initSlot(decl.Pos))
			if exprType(initExpr).Kind != ir.TypeVoid && typ.Kind != ir.TypeInvalid {
				initExpr = wrapIfNeeded(initExpr, typ)
			}
			typ = c.typeFromInit(typ, initExpr, *spec.Default.ExprPos())
		}
		for _, name := range spec.Names {
			sym := &ir.Var{
				AST:  decl,
				Name: name,
				Type: typ,
			}
			c.applyLocalMarks(decl, sym)
			c.refuseVarHandlers(spec, name)
			c.declare(decl.Pos, sym)
			c.noteHandleLocal(sym, initExpr)
			out = append(out, &ir.LocalVar{
				Name: name,
				Type: typ,
				Init: initExpr,
				Sym:  sym,
			})
		}
	}
	return out
}

// checkStmt type-checks a single statement and returns its IR form.
// Returns nil for declarations (registered on scope) and skipped nodes.
func (c *checker) checkStmt(s ast.Stmt) ir.Stmt {
	switch x := s.(type) {
	case *ast.AssignStmt:
		restoreLvalue := c.suspendNarrowing()
		targetExpr := c.checkExpr(x.Target)
		restoreLvalue()
		targetType := exprType(targetExpr)
		valueExpr := c.checkExprExpecting(x.Value, targetType)
		valueType := exprType(valueExpr)
		if ident, ok := x.Target.(*ast.IdentExpr); ok {
			if sym, ok := c.scope.Lookup(ident.Name); ok {
				if v, ok := sym.(*ir.Var); ok && v.IsConst {
					c.error(x.Pos, "cannot assign to const %q", ident.Name)
				}
				// A trigger through the local fires on the node its
				// initializer read (throughHandleLocal), which a write would
				// leave it naming still.
				if v, ok := sym.(*ir.Var); ok && c.handleLocals[v] != nil {
					c.error(x.Pos, "cannot assign to %q: it holds the node %s, and a local holding a node holds that one; declare another local for another node", ident.Name, describeHandleRead(c.handleLocals[v]))
				}
				// Context names are read-only; assignment would bypass reactivity.
				if _, ok := sym.(*ir.Context); ok {
					c.error(x.Pos, "cannot assign to context %q", ident.Name)
					return &ir.Assign{AST: x, Target: targetExpr, Op: x.Op, Value: valueExpr}
				}
			}
		}
		c.refuseNodePropAssign(targetExpr, x.Pos, "assign to")
		c.refuseReadonlyWrite(targetExpr, x.Pos, "assign to")
		op := x.Op
		if op == ast.AssignSet {
			valueExpr = c.coerce(x.Value, valueExpr, targetType, slot{pos: x.Pos, mismatch: func(want, got string) string {
				return "cannot assign " + got + " to " + want + derefHint(x.Target, targetType)
			}})
		} else if !c.requireValueType(valueType, x.Pos) {
			// Compound assignment: both sides must be numeric (or string for +=).
			// The value type must be assignable to the target type so that any
			// implicit numeric widening is materialized as ir.Conversion.
			if targetType.Kind == ir.TypeUnit {
				// The binary it stands for, which is where a unit's arithmetic
				// is written base by base.
				value := c.finishBinary(&ast.BinaryExpr{Pos: x.Pos, Op: x.Op.Binary(), Left: x.Target, Right: x.Value}, targetExpr, valueExpr)
				if t := exprType(value); t.Kind != ir.TypeInvalid && !t.Equal(targetType) {
					c.error(x.Pos, "cannot assign %s to %s", t, targetType)
				}
				op, valueExpr = ast.AssignSet, value
			} else if targetType.Kind != ir.TypeInvalid && valueType.Kind != ir.TypeInvalid {
				if x.Op == ast.AssignAdd && targetType.Kind == ir.TypeString {
					// string += string is fine.
				} else if !targetType.IsNumeric() || !valueType.IsNumeric() {
					c.error(x.Pos, "cannot assign %s to %s%s", valueType, targetType, derefHint(x.Target, targetType))
				} else if !valueType.IsAssignableTo(targetType) {
					c.error(x.Pos, "cannot assign %s to %s", valueType, targetType)
				} else {
					valueExpr = wrapIfNeeded(valueExpr, targetType)
				}
			}
		}
		if c.rejectStmtInViewBody(x.Pos, targetDescription("an assignment", "to", x.Target)) {
			return nil
		}
		return &ir.Assign{AST: x, Target: targetExpr, Op: op, Value: valueExpr}
	case *ast.ToggleStmt:
		restoreLvalue := c.suspendNarrowing()
		targetExpr := c.checkExpr(x.Target)
		restoreLvalue()
		t := exprType(targetExpr)
		if t != nil && t.Kind != ir.TypeBool && t.Kind != ir.TypeInvalid {
			c.error(x.Pos, "toggle target must be bool, got %s%s", t, derefHint(x.Target, t))
		}
		c.refuseNodePropAssign(targetExpr, x.Pos, "toggle")
		c.refuseReadonlyWrite(targetExpr, x.Pos, "toggle")
		if c.rejectStmtInViewBody(x.Pos, targetDescription("a toggle", "of", x.Target)) {
			return nil
		}
		return &ir.Toggle{AST: x, Target: targetExpr}
	case *ast.IncDecStmt:
		op := ast.BinAdd
		if x.IsDec {
			op = ast.BinSub
		}
		what := "an increment"
		if x.IsDec {
			what = "a decrement"
		}
		if c.rejectStmtInViewBody(x.Pos, targetDescription(what, "of", x.Target)) {
			return nil
		}
		lowered := &ast.AssignStmt{
			Pos:    x.Pos,
			Target: x.Target,
			Op:     ast.AssignSet,
			Value: &ast.BinaryExpr{
				Pos:   x.Pos,
				Op:    op,
				Left:  x.Target,
				Right: &ast.LiteralExpr{Pos: x.Pos, Kind: ast.LiteralInt, Raw: "1"},
			},
		}
		return c.checkStmt(lowered)
	case *ast.VarStmt:
		typ := c.varSpecType(x.Pos, []string{x.Name}, x.Type, x.Init)
		var initExpr ir.Expr
		if x.Init != nil {
			initExpr = c.checkExprExpecting(x.Init, annotated(x.Type, typ))
			// Capturing a context into a local var would freeze the value and
			// miss reactive updates. Reject here; read the context at each use site.
			if _, ok := initExpr.(*ir.ContextRead); ok {
				c.error(x.Pos, "context value cannot be captured into a local var (read at use site instead)")
			}
			initExpr = c.coerce(x.Init, initExpr, typ, initSlot(x.Pos))
			typ = c.typeFromInit(typ, initExpr, *x.Init.ExprPos())
		}
		sym := &ir.Var{
			AST:  x,
			Name: x.Name,
			Type: typ,
		}
		c.declare(x.Pos, sym)
		c.noteHandleLocal(sym, initExpr)
		return &ir.LocalVar{AST: x, Name: x.Name, Type: typ, Init: initExpr, Sym: sym}
	case *ast.ReturnStmt:
		var valExpr ir.Expr
		if x.Value != nil {
			valExpr = c.checkExprAs(x.Value, c.returnType, returnSlot(x.Pos))
			if c.returnsNothing {
				c.error(x.Pos, "unexpected return value: the function declares no return type")
			}
		} else if rt := c.returnType; rt != nil && rt.Kind != ir.TypeVoid && rt.Kind != ir.TypeInvalid {
			c.error(x.Pos, "missing return value: the function returns %s", rt)
		}
		if c.rejectStmtInViewBody(x.Pos, "a return") {
			return nil
		}
		return &ir.Return{AST: x, Value: valExpr}
	case *ast.BreakStmt:
		c.requireLoop(x.Pos, "break")
		return &ir.Break{AST: x}
	case *ast.ContinueStmt:
		c.requireLoop(x.Pos, "continue")
		return &ir.Continue{AST: x}
	case *ast.CallStmt:
		// `tagged[int](v=1)`: a node written with its component's type
		// arguments is a node like any other.
		if ix, ok := x.Call.Func.(*ast.IndexExpr); ok {
			if target, ok := ix.Operand.(ast.TargetExpr); ok {
				vn := &ast.VisualNode{Pos: x.Pos, Target: target, TypeArgs: ix.Indices, ID: x.Call.ID, Args: x.Call.Args, HasParens: true, Attrs: x.Attrs}
				if c.componentNamed(vn.TargetName()) != nil {
					return c.checkVisualNodeIR(vn)
				}
			}
		}
		// Bodyless forms of root-ish visual nodes (e.g. `timer(...)` with
		// the tick handler inside the parens) parse as CallStmt but must
		// dispatch through the VisualNode special-cases so they register
		// on package/component instead of becoming a generic node instance.
		if id, ok := x.Call.Func.(*ast.IdentExpr); ok && x.Call.ID == "" {
			// A named slot's insertion is written as an ordinary node, so a
			// bodyless one (`cell(r)`) parses as a call like any other and has
			// to come back through the node path to be recognized.
			isRootish := c.builtinNodeKind(id.Name) != ir.BuiltinNone ||
				c.enclosingSlot(id.Name) != nil ||
				c.boundEntry(id.Name) != nil
			if isRootish {
				vn := &ast.VisualNode{
					Pos:    x.Pos,
					Target: id,
					Args:   x.Call.Args,
					Attrs:  x.Attrs,
				}
				return c.checkVisualNodeIR(vn)
			}
		}
		// `r.content(…)`: what a record was written with, inserted with
		// parentheses.
		if sel, ok := x.Call.Func.(*ast.SelectExpr); ok && x.Call.ID == "" {
			if id, ok := sel.Operand.(*ast.IdentExpr); ok {
				vn := &ast.VisualNode{Pos: x.Pos, Target: sel, Args: x.Call.Args, Attrs: x.Attrs, HasParens: true}
				if st, ok := c.recordContent(vn, id.Name+"."+sel.Field); ok {
					return st
				}
			}
		}
		// A bare `event(args)` whose name matches an event declared on the
		// enclosing component is an emit, not a function call. Events share
		// the component's namespace but cannot collide with funcs/vars, so
		// resolving by name here is unambiguous. A `name #id(...)` element-ref
		// declaration (ID set) is never an emit.
		if id, ok := x.Call.Func.(*ast.IdentExpr); ok && x.Call.ID == "" && c.currentComponent != nil {
			if evt := c.currentComponent.EventNamed(id.Name); evt != nil {
				args := c.checkEmitArgs(x.Pos, evt, x.Call.Args)
				raise := ir.Raise(propParam(evt), args...)
				raise.AST, raise.Call.AST = x, x.Call
				return raise
			}
		}
		// Check if the call target is a component — handle directly to avoid
		// double-checking args through both inferCall and resolveCallStmt.
		// Bare `Foo(...)` resolves through the lexical chain, the way
		// checkVisualNodeIR resolves a node that has a body; qualified
		// `pkg.Foo(...)` resolves through the namespace's package.
		var comp *ir.Component
		if id, ok := x.Call.Func.(*ast.IdentExpr); ok {
			if sym, ok := c.lookupComponentInScope(x.Pos, id.Name); ok {
				if !c.inLibSource() && !c.resolvedInPackage(id.Name) && c.rejectUnexported(x.Pos, sym) {
					return nil
				}
				if co, ok := sym.(*ir.Component); ok {
					comp = co
				}
			}
		} else if sel, ok := x.Call.Func.(*ast.SelectExpr); ok {
			if nsIdent, ok := sel.Operand.(*ast.IdentExpr); ok {
				if sym, ok := c.scope.Lookup(nsIdent.Name); ok {
					if ns, ok := sym.(*ir.Namespace); ok {
						// A declared component in the namespace's package.
						// Visibility (unexported names) is enforced by
						// rejectUnexported, not by casing heuristics.
						// Declared only: a wildcard answers to every name,
						// and one reached that way is named by the name it
						// matched — the branch below, which knows that.
						if ns.Pkg != nil {
							if fsym, ok := ns.Pkg.Symbols.LookupDeclaredComponent(sel.Field); ok {
								if c.rejectUnexported(x.Pos, fsym) {
									return nil
								}
								if co, ok := fsym.(*ir.Component); ok {
									comp = co
								}
							}
						}
						// Bodyless raw platform elements (`html.progress(...)`,
						// `html.hr`) resolve through the platform namespace's
						// Resolve(). They are visual nodes, not function calls,
						// so emit an ir.NodeInst — mirroring the with-body path
						// in checkVisualNodeIR — so the reactivity lowering pass
						// walks their reactive props and wires the mutation
						// updaters. Without this they became ir.CallStmt, which
						// lowering skips, leaving reactive attributes frozen.
						if comp == nil {
							if resolved := c.nsMember(sel.Pos, ns, sel.Field); resolved != nil {
								if _, ok := resolved.(*ir.Component); ok {
									comp = resolved.(*ir.Component)
								}
							}
						}
					}
				}
			}
		}
		// A call whose target names a node *is* a node, and a node is
		// checkVisualNodeIR's: the same resolution, the same prop check, the
		// same slot and tree rules as one written with a block. `foo(1)`
		// cannot be told from a function call until the name is resolved, so
		// the disambiguation is here -- but the answer is an ast.VisualNode
		// either way, which is what the rootish conversion above already did
		// for a builtin kind and a slot insertion.
		_, _, isElem := elementRefCallInfo(x.Call)
		if comp != nil || isElem {
			if target, ok := x.Call.Func.(ast.TargetExpr); ok {
				return c.checkVisualNodeIR(&ast.VisualNode{
					Pos:       x.Pos,
					Target:    target,
					ID:        x.Call.ID,
					Args:      x.Call.Args,
					HasParens: true,
					Attrs:     x.Attrs,
				})
			}
		}
		// A call that is no node places nothing, so a mark on it is refused.
		if len(x.Attrs) > 0 {
			c.applyMarks(x, nil)
		}
		c.stmtCall = x.Call
		callExpr := c.checkExpr(x.Call)
		c.stmtCall = nil
		return c.resolveCallStmt(x, callExpr)
	case *ast.IfStmt:
		condExpr := c.checkExpr(x.Cond)
		condType := exprType(condExpr)
		// Implicit call: zero-arg func returning bool.
		if wrapped, ret := c.implicitCall(x.Cond, condType, TypBool); wrapped != nil {
			x.Cond = wrapped
			condExpr = c.checkExpr(x.Cond)
			condType = ret
		}
		if condType.Kind != ir.TypeInvalid && condType.Kind != ir.TypeBool {
			c.error(x.Pos, "if condition must be bool, got %s%s", condType, derefHint(x.Cond, condType))
		}
		thenFacts := map[narrowKey]narrowFact{}
		narrowingsFrom(condExpr, true, thenFacts)
		var thenRegion []ir.Stmt
		restoreThen := c.pushNarrowings(thenFacts, &thenRegion, nil)
		body := c.checkScopeBlockIR(&x.Body)
		thenRegion = body
		restoreThen()

		var elseBody []ir.Stmt
		if x.Else.IsDefined() {
			elseFacts := map[narrowKey]narrowFact{}
			narrowingsFrom(condExpr, false, elseFacts)
			var elseRegion []ir.Stmt
			restoreElse := c.pushNarrowings(elseFacts, &elseRegion, nil)
			elseBody = c.checkScopeBlockIR(&x.Else)
			elseRegion = elseBody
			restoreElse()
		}
		return &ir.If{AST: x, Cond: condExpr, Body: body, Else: elseBody}
	case *ast.MatchStmt:
		return c.checkMatchStmt(x)
	case *ast.ForStmt:
		// A condition loop's head is evaluated every iteration, so nothing in
		// it may be bound once ahead of the loop.
		defer c.noPrelude()()
		// No head at all is the forever loop. A head is checked before it is
		// classified, because what it *evaluates to* is what the loop does:
		// a bool is a condition tested before each iteration, anything else
		// is an iterable to walk.
		if x.Iter == nil {
			return c.checkHeadlessFor(x, nil)
		}
		iterExpr := c.checkTypeOperand(x.Iter, nil)
		iter := exprType(iterExpr)
		if iter.Kind == ir.TypeBool {
			return c.checkHeadlessFor(x, iterExpr)
		}
		// An enum's name walks its members, in the order the type declares
		// them: the loop is over the list of them.
		if ed, ok := iter.Decl.In(c.pkg).(*ir.EnumDef); ok && iter.Kind == ir.TypeEnum && namesEnumType(iterExpr, ed) {
			iterExpr = c.enumMembers(*x.Iter.ExprPos(), iter, ed)
			iter = exprType(iterExpr)
		}
		// A zero-arg computed is called where its result is what is wanted, so
		// `for var x = items` iterates what `func items() list[T]` returns. There
		// is no single expected type to hand implicitCall here: any of the
		// three iterable kinds will do.
		if iter.Kind == ir.TypeFunc && iter.Sig != nil && len(iter.Sig.Params) == 0 && iter.Sig.Return != nil {
			switch iter.Sig.Return.Kind {
			case ir.TypeList, ir.TypeIter, ir.TypeMap:
				x.Iter = &ast.CallExpr{Pos: *x.Iter.ExprPos(), Func: x.Iter}
				iterExpr = c.checkExpr(x.Iter)
				iter = exprType(iterExpr)
			}
		}
		c.checkViewMapFor(x.Pos, iter)
		c.pushScope()
		// Resolve &-binding: only the ELEMENT loop var may be &-bound, only
		// over a mutable addressable list. The element is Key in single-var
		// form and Value in two-var form. `&` on the index (two-var Key) is an
		// error. An invalid `&` is reported and downgraded to a value binding.
		// A plain loop variable is read-only (refuseReadonlyWrite): it is a copy
		// of the element, and a write to it would change nothing read again.
		elemRef := x.KeyRef
		// A loop that declares nothing (`for seq.count(3) { }`) has no
		// variable to bind, to ref-bind, or to complain about: only the
		// iterable is checked, and each backend emits a discard for the
		// element.
		declares := x.Key != ""
		if x.Value != "" {
			if x.KeyRef {
				c.error(x.Pos, "& cannot bind the index variable; write `for var i, &%s = …`", x.Value)
			}
			elemRef = x.ValueRef
		}
		if elemRef {
			if iter.Kind != ir.TypeList {
				c.error(x.Pos, "&-bound loop variable requires a list; got %s", iter)
				elemRef = false
			} else if !isAddressableListExpr(iterExpr) {
				c.error(x.Pos, "cannot &-bind: the iterable is not an addressable mutable list; iterate a list variable or field, or drop the &")
				elemRef = false
			}
		}
		// elemDeclType wraps the element type in ref[T] when &-bound, so the
		// variable is used as a ref parameter is; the lowering rewrites uses
		// to indexed list access.
		elemDeclType := func(t *ir.Type) *ir.Type {
			if elemRef {
				return ir.RefOf(t)
			}
			return t
		}
		// Declare loop variables based on iterator type, keeping the symbols
		// so the For statement carries what its body's Idents resolve to.
		var keySym, valueSym *ir.LoopVar
		// Every loop variable but an &-bound element is readonly[T]: a copy, or
		// an index, which a write would change nothing by writing.
		readonly := func(t *ir.Type) *ir.Type {
			if t != nil && t.Kind == ir.TypeRef {
				return t
			}
			return ir.ReadonlyOf(t)
		}
		declKey := func(t *ir.Type) {
			if !declares {
				return
			}
			keySym = &ir.LoopVar{Name: x.Key, Type: readonly(t)}
			c.declare(x.Pos, keySym)
		}
		declValue := func(t *ir.Type) {
			valueSym = &ir.LoopVar{Name: x.Value, Type: readonly(t)}
			c.declare(x.Pos, valueSym)
		}

		elemType := TypInvalid
		switch iter.Kind {
		case ir.TypeList:
			if len(iter.Elems) > 0 {
				elemType = iter.Elems[0]
			}
			if x.Value != "" {
				// for var key, value = list: key is index (int), value is element.
				declKey(TypInt)
				declValue(elemDeclType(elemType))
			} else {
				// for var item = list: item is element.
				declKey(elemDeclType(elemType))
			}
		case ir.TypeIter:
			if len(iter.Elems) > 0 {
				elemType = iter.Elems[0]
			}
			if x.Value != "" {
				// for var key, value = iter: key is index (int), value is element.
				declKey(TypInt)
				declValue(elemType)
			} else {
				// for var item = iter: item is element.
				declKey(elemType)
			}
		case ir.TypeMap:
			if x.Value == "" && declares {
				c.error(x.Pos, "iterating over map requires two variables: for var k, v = m")
			} else if len(iter.Elems) == 2 {
				// for var k, v = map: k is key type, v is value type.
				declKey(iter.Elems[0])
				declValue(iter.Elems[1])
				elemType = iter.Elems[1]
			}
		case ir.TypeInvalid:
			if x.Value != "" {
				declKey(TypInvalid)
				declValue(TypInvalid)
			} else {
				declKey(TypInvalid)
			}
		default:
			c.error(x.Pos, "for iterator must be list, iter, or map; got %s", iter)
			if x.Value != "" {
				declKey(TypInvalid)
				declValue(TypInvalid)
			} else {
				declKey(TypInvalid)
			}
		}
		if elemRef {
			elem := keySym
			if x.Value != "" {
				elem = valueSym
			}
			if c.refLoopList == nil {
				c.refLoopList = map[*ir.LoopVar]ir.Symbol{}
			}
			c.refLoopList[elem] = rootSymbolOf(iterExpr)
		}
		c.loopDepth++
		// An element of an addressable list is what `&` can bind instead,
		// which a refused write through the plain binding suggests.
		if !elemRef && iter.Kind == ir.TypeList && isAddressableListExpr(iterExpr) {
			elem := keySym
			if x.Value != "" {
				elem = valueSym
			}
			if elem != nil {
				if c.refBindable == nil {
					c.refBindable = map[*ir.LoopVar]bool{}
				}
				c.refBindable[elem] = true
			}
		}
		body := c.checkScopeBlockIR(&x.Body, x.Key, x.Value)
		c.loopDepth--
		var elseBody []ir.Stmt
		if x.Else.IsDefined() {
			// The else runs when the body never did, so it is outside this
			// loop: an escape written there acts on whichever loop encloses
			// it, which is why loopEscapes reads a nested loop's else and not
			// its body.
			elseBody = c.checkScopeBlockIR(&x.Else, x.Key, x.Value)
		}
		var identity ir.Expr
		if c.funcDepth == 0 {
			identity = c.loopIdentity(x, iter, elemType, keySym, valueSym, elemRef)
		}
		c.popScope()
		// readonly[T] is the checker's: every read and write of the variables
		// has been checked, so nothing after the check meets one.
		for _, lv := range []*ir.LoopVar{keySym, valueSym} {
			if lv == nil {
				continue
			}
			if lv.Type.IsReadonly() {
				lv.Type = lv.Type.Elems[0]
			}
			if c.loopIter == nil {
				c.loopIter = map[*ir.LoopVar]ir.Expr{}
			}
			c.loopIter[lv] = iterExpr
		}
		loop := &ir.For{AST: x, Key: x.Key, Value: x.Value, KeySym: keySym, ValueSym: valueSym, Iter: iterExpr, ElemType: elemType, Body: body, Else: elseBody, RefElem: elemRef, Identity: identity}
		c.checkViewForElse(x.Pos, loop, iter)
		return loop
	case *ast.VisualNode:
		return c.checkVisualNodeIR(x)
	case *ast.ConstDecl:
		c.registerConsts(x)
		return nil
	case *ast.VarDecl:
		c.registerVars(x)
		return nil
	case *ast.FuncDef:
		c.checkNestedFunc(x)
		return nil
	case *ast.StructDef, *ast.EnumDef, *ast.UnitDef:
		// One at the top of a component body was registered in pass1
		// (collectComponentDecls); what reaches here is one in a nested block
		// or a function body, which pass1 does not walk.
		c.registerBodyDecl(x, c.bodyOwnerName())
		return nil
	case *ast.ComponentDecl:
		// Position says what a `component` in a body means: at the root of a
		// component definition it is a nested declaration (pass1), and directly
		// in a child node's block it is a slot population (checkSlotPopulations
		// peels it off before the children are checked). Neither reaches here,
		// so what does is one written where it is neither.
		c.error(x.Pos, "component %q: a component is declared at the root of a file or of a component body; inside a node's block a component declaration populates one of that node's slots", x.Name)
		return nil
	case *ast.ContextDecl:
		c.error(x.Pos, "a context is declared at the root of a file: component var %s = default", x.Name)
		return nil
	case *ast.Import:
		c.error(x.Pos, "an import may only be written at the root of a file")
		return nil
	case *ast.Comment:
		return nil
	case *ast.DisabledDecl:
		return nil
	}
	return nil
}

// targetPkgScope builds (and caches) a scope containing the declarations of the
// target package sngl:<uri>, for either tier: a language ships a package the
// way a platform does, and source in it is written against its own
// declarations the same way.
func (c *checker) targetPkgScope(uri string) *ir.Scope {
	if c.platformScopeCache != nil {
		if s, ok := c.platformScopeCache[uri]; ok {
			// Clone so each insertion point gets its own parent chain.
			clone := ir.NewScopeSize(nil, len(s.Symbols))
			maps.Copy(clone.Symbols, s.Symbols)
			clone.Wildcards = slices.Clone(s.Wildcards)
			return clone
		}
	}

	name, kind, ok := targetTierName(uri)
	if !ok {
		return nil
	}
	t := c.lookupTargetIn(name, kind)
	if t == nil || targetUnavailable(t) != nil {
		return nil
	}
	if !c.hasLibPkg(uri) {
		return nil
	}
	// The same instance user code imports: a `platform x { ... }` block and an
	// `import "sngl:platform/x"` must name one declaration, not two.
	pkg := c.libPkg(uri)

	scope := ir.NewScopeSize(nil, len(pkg.Symbols.Root.Symbols))
	maps.Copy(scope.Symbols, pkg.Symbols.Root.Symbols)
	scope.Wildcards = slices.Clone(pkg.Symbols.Root.Wildcards)
	// The package's own import aliases, which its root chains to and which
	// this scope would otherwise drop: it is built with no parent and the
	// caller reassigns one, so the link to them is lost by construction.
	//
	// A target package's source is compiler-internal, and so are its imports
	// -- `import math "sngl:math"` at the top of gtk4.sngl is as much part of
	// that file as its declarations. Without them a body could name the
	// package's own declarations and the stdlib's, but nothing it imported:
	// `math.tau` and `shapes.Point` were "undefined" inside an override while
	// resolving fine in the same file's signatures, which are read at
	// registration.
	//
	// The package's own symbols win, so an alias cannot shadow a declaration.
	if imports := pkg.Symbols.Root.Parent; imports != nil {
		for name, sym := range imports.Symbols {
			if _, taken := scope.Symbols[name]; !taken {
				scope.Symbols[name] = sym
			}
		}
	}
	// Declare the platform namespace with its package so qualified access
	// (e.g., html.element) works inside platform blocks. Replace, not Declare:
	// the package also declares a component under the target's own name -- its
	// build-target node -- and inside the package the bare name is the
	// package. A build resolves target nodes off the package rather than
	// through this scope.
	scope.Replace(&ir.Namespace{Name: name, Pkg: pkg})

	if c.platformScopeCache == nil {
		c.platformScopeCache = make(map[string]*ir.Scope)
	}
	c.platformScopeCache[uri] = scope

	// Return a clone for this usage.
	clone := ir.NewScopeSize(nil, len(scope.Symbols))
	maps.Copy(clone.Symbols, scope.Symbols)
	clone.Wildcards = slices.Clone(scope.Wildcards)
	return clone
}

// nsMember resolves a name a namespace's package does not declare: a wildcard
// component of that package, which says in source which names it stands for.
func (c *checker) nsMember(pos ast.Pos, ns *ir.Namespace, name string) ir.Symbol {
	return c.scopeWildcard(pos, nsScope(ns), name)
}

func nsScope(ns *ir.Namespace) *ir.Scope {
	if ns == nil || ns.Pkg == nil || ns.Pkg.Symbols == nil {
		return nil
	}
	return ns.Pkg.Symbols.Root
}

// scopeWildcard is the wildcard binding of scope that covers name. A declared
// name was already looked up by the caller; two wildcards covering one name is
// an ambiguity rather than whichever was written first.
func (c *checker) scopeWildcard(pos ast.Pos, scope *ir.Scope, name string) ir.Symbol {
	if scope == nil {
		return nil
	}
	matches := scope.WildcardMatches(name)
	switch len(matches) {
	case 0:
		return nil
	case 1:
		return matches[0]
	default:
		c.error(pos, "%q matches wildcards %s and %s", name, matches[0].SymName(), matches[1].SymName())
		return nil
	}
}

// resolveQualifiedIdent reports whether a qualified name "ns.Field" resolves
// to a namespace member (component or func) via an in-scope Namespace.
func (c *checker) resolveQualifiedIdent(name string) bool {
	ns, field, ok := strings.Cut(name, ".")
	if !ok {
		return false
	}
	sym, ok := c.scope.Lookup(ns)
	if !ok {
		return false
	}
	nsSym, ok := sym.(*ir.Namespace)
	if !ok {
		return false
	}
	if nsSym.Pkg != nil {
		if _, ok := nsSym.Pkg.Symbols.LookupMember(field); ok {
			return true
		}
	}
	return false
}

// elementRefCallInfo recognizes CallStmts whose callee represents an element
// tag — either `text #id(...)` (a call carrying an element-ref id) or a bare
// tag ident like `button(...)` that carries event handlers. Returns the tag
// name, the #id (possibly empty), and whether this looks like an element call.
// callTargetName is the dotted name a call's callee spells, and "" for a
// callee that is neither an ident nor a qualified one. ast.VisualNode answers
// the same question about its own target with TargetName.
func callTargetName(fn ast.Expr) string {
	switch f := fn.(type) {
	case *ast.IdentExpr:
		return f.Name
	case *ast.SelectExpr:
		if id, ok := f.Operand.(*ast.IdentExpr); ok {
			return id.Name + "." + f.Field
		}
	}
	return ""
}

func elementRefCallInfo(call *ast.CallExpr) (string, string, bool) {
	// `text #id(...)` — a tag carrying an element-ref id, qualified or bare.
	// `ui.text #row(…)` is the same node as `text #row(…)`, and matching only
	// a bare ident made the two differ: the qualified one was not an element
	// call at all, so declareNodeIDs bound no handle for it and a handler
	// naming it was `undefined: row` under an aliased import and fine under a
	// dot import.
	if call.ID != "" {
		if name := callTargetName(call.Func); name != "" {
			return name, call.ID, true
		}
	}
	switch f := call.Func.(type) {
	case *ast.IdentExpr:
		// Bare ident with an event handler — treat as element call so the
		// handler body lands on an ir.NodeInst rather than disappearing.
		// @error is the exception: it's a per-call error handler on a
		// function call, not an element event. Skip the element-ref path
		// when every handler is @error.
		hasNonError := false
		hasHandler := false
		for _, a := range call.Args.Args {
			if eh, ok := a.(ast.EventHandler); ok {
				hasHandler = true
				if eh.Name != "error" {
					hasNonError = true
				}
			}
		}
		if hasHandler && hasNonError {
			return f.Name, "", true
		}
	}
	return "", "", false
}

// resolveCallStmt converts a checked call expression into a CallStmt.
// Component instantiations are handled before this is called.
func (c *checker) resolveCallStmt(x *ast.CallStmt, callExpr ir.Expr) ir.Stmt {
	// A conversion runs nothing: in a view body it is a value where a node
	// goes, and in a function it was a call of no function, written `()`.
	if _, ok := callExpr.(*ir.Conversion); ok {
		c.error(x.Pos, "a value is not a statement: show it with a node, such as ui.text(value=…), or use it in one")
		return nil
	}
	var call *ir.Call
	if c, ok := callExpr.(*ir.Call); ok {
		call = c
	} else {
		// For conversions or other expression types, wrap in a Call.
		call = &ir.Call{AST: x.Call, Type: exprType(callExpr)}
	}
	if x.Call != nil {
		call.ErrorHandler = c.extractCallErrorHandler(x.Call)
	}
	// A result nothing takes binds nothing, where a declaration's would have
	// been refused by inferredType.
	if name := c.unboundTypeParam(call.Type); name != "" {
		c.error(x.Pos, "cannot infer %s: nothing here binds it; write it at the call, as in f[…](…)", name)
		return nil
	}
	if c.rejectCallInViewBody(x.Pos, call.Func.In(c.pkg)) {
		return nil
	}
	if call.Func.In(c.pkg) != nil && call.Func.In(c.pkg).Intrinsic != "" && len(call.Args) > 0 {
		if def, ok := c.libs.builtins.IntrinsicByName(call.Func.In(c.pkg).Intrinsic); ok && def.MutatesReceiver {
			c.refuseReadonlyWrite(call.Args[0].Value, x.Pos, call.Func.In(c.pkg).Name)
		}
	}
	return &ir.CallStmt{AST: x, Call: call}
}

// refuseReadonlyWrite reports a write whose root is a readonly[T] variable:
// a loop's variable the loop did not bind by reference. `for var x = xs` hands
// the body each element to read; a write to it, or to a field or element of
// it, would change a copy nothing reads again, so it is refused rather than
// dropped. `for var &x = xs` is the spelling that writes the element, and the
// index of either form is read-only.
func (c *checker) refuseReadonlyWrite(target ir.Expr, pos ast.Pos, verb string) {
	for {
		switch n := target.(type) {
		case *ir.Select:
			if ir.PayloadEnum(c.pkg, n.Operand.ExprType()) != nil && n.AST != nil {
				operand := exprSpelling(n.AST.Operand)
				c.error(pos, "%s.%s is read off the member %s holds and cannot be assigned: assign %s a new value", operand, n.Field, operand, operand)
				return
			}
			target = n.Operand
			continue
		case *ir.Index:
			target = n.Operand
			continue
		case *ir.Ident:
			if v, ok := n.Sym.In(c.pkg).(*ir.Var); ok && c.matchBinds[v] {
				c.error(pos, "%s is named by match var and is read-only here: only an arm that is a block in a function may write it", n.Name)
				return
			}
			lv, isLoop := n.Sym.In(c.pkg).(*ir.LoopVar)
			if !isLoop || !lv.Type.IsReadonly() {
				return
			}
			if c.refBindable[lv] {
				c.error(pos, "cannot %s the loop variable %q, which holds a copy of the element; bind it with `for var &%s` to write the element", verb, n.Name, n.Name)
			} else {
				c.error(pos, "cannot %s the loop variable %q; a loop's variables are read-only", verb, n.Name)
			}
		}
		return
	}
}

// refuseExprErrorHandler reports an @error on a call whose value is used.
// Only a call statement has somewhere for execution to continue after the
// handler runs; what such a call evaluates to after a caught raise is not
// decided, and the handler was dropped without a word.
func (c *checker) refuseExprErrorHandler(call *ast.CallExpr) {
	for _, a := range call.Args.Args {
		if eh, ok := a.(ast.EventHandler); ok && eh.Name == "error" {
			c.error(eh.Pos, "@error is only handled on a call statement; this call's value is used, so write the call on its own line and read what it set")
			return
		}
	}
}

// extractCallErrorHandler finds an inline @error handler in a CallExpr's args
// and returns it as an ir.Func (param defaulted to the boundary's
// payload type when no annotation was given). Returns nil if no @error is
// attached.
func (c *checker) extractCallErrorHandler(call *ast.CallExpr) *ir.Func {
	for i := range call.Args.Args {
		eh, ok := call.Args.Args[i].(ast.EventHandler)
		if !ok || eh.Name != "error" {
			continue
		}
		return c.buildErrorHandler(&eh)
	}
	return nil
}

// buildErrorHandler type-checks the body of an @error handler with the param
// defaulted to the boundary's own payload type when no explicit type was
// given. Reports a diagnostic if the handler has more than one param or if the
// declared type is not that one.
func (c *checker) buildErrorHandler(eh *ast.EventHandler) *ir.Func {
	errEvtType := c.errorEventType()
	c.refuseParamMarks(eh.Params.Params)
	c.refuseConstParams(eh.Params.Params, "a handler's")
	params := make([]*ir.Param, len(eh.Params.Params))
	for i, p := range eh.Params.Params {
		if p.Default != nil {
			c.rejectBindDefault(ast.Pos(*p.Default.ExprPos()), bindParamWhat(p.Name, "@"+eh.Name), "the error")
		}
		typ := c.resolveType(p.Type)
		if typ == nil || typ.Kind == ir.TypeInvalid {
			typ = errEvtType
		}
		params[i] = &ir.Param{Name: p.Name, Type: typ}
	}
	if len(params) > 1 {
		c.error(eh.Pos, "@error handler accepts at most one %s parameter", errorEventName(errEvtType))
	}
	if len(params) == 1 && errEvtType != nil && !params[0].Type.IsAssignableTo(errEvtType) {
		c.error(eh.Pos, "@error handler parameter must be %s, got %s", errorEventName(errEvtType), params[0].Type)
	}
	fn := &ir.Func{Params: params}
	c.pushScope()
	for _, p := range params {
		c.declare(eh.Pos, p)
	}
	restore := c.enterFuncBody()
	fn.Block = c.checkBlockIR(&eh.Body)
	restore()
	c.popScope()
	return fn
}

// errorEventType is the payload an @error handler is handed, read off the
// #[builtin("errorBoundary")] component's own @error declaration.
//
// Read rather than looked up by name: the boundary is what defines the
// channel, so its declaration is the one place the payload type is written,
// and a lib rename does not need a matching edit here. It was
// `structDecl(c.symtab, "ErrorEvent")` while the payload was a struct of that
// name in sngl:ui, which is a name match of exactly the kind a #[builtin]
// mark exists to remove.
func (c *checker) errorEventType() *ir.Type {
	if c.boundaryComp == nil {
		return nil
	}
	if e := c.boundaryComp.EventNamed("error"); e != nil && len(e.Params()) == 1 {
		return e.Params()[0].Type
	}
	return nil
}

// checkVisualNodeIR validates a visual node and returns the appropriate IR statement.
// Disambiguates components, platform elements, slots, and function calls.
func (c *checker) checkVisualNodeIR(vn *ast.VisualNode) ir.Stmt {
	st := c.checkVisualNode(vn)
	// The marks a placement carries, applied to what it became: a node or a
	// slot insertion takes #[family.crosses], and anything else refuses it.
	if len(vn.Attrs) > 0 {
		c.applyMarks(vn, st)
	}
	return st
}

// rejectValueAsNode reports a node written where name is a plain value,
// `count { … }`, which no target renders.
func (c *checker) rejectValueAsNode(pos ast.Pos, name string, sym ir.Symbol) bool {
	t := c.symType(sym)
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString, ir.TypeStruct, ir.TypeEnum, ir.TypeUnit, ir.TypeMap, ir.TypeList:
		c.error(pos, "%s is a value of type %s, not a component", name, t)
		return true
	case ir.TypeComponent, ir.TypeInstance:
		if _, ok := sym.(*ir.Component); !ok {
			c.error(pos, "%s is a %s node already made, not a component: only the component's name makes one", name, t)
			return true
		}
	}
	return false
}

func (c *checker) checkVisualNode(vn *ast.VisualNode) ir.Stmt {
	name := visualNodeTarget(vn)
	// Only a component takes type arguments; a slot, a provider or a
	// function written where a node goes takes none.
	if len(vn.TypeArgs) > 0 && c.componentNamed(vn.TargetName()) == nil {
		// Written bare, the bracket was an index: `xs[0]` on a line of its
		// own, which the parser reads as a node because it cannot tell a
		// value from a component.
		if !vn.HasParens && !vn.Block.IsDefined() && vn.ID == "" && len(vn.Args.Args) == 0 {
			c.error(vn.Pos, "a value is not a statement: show it with a node, such as ui.text(value=…), or use it in one")
			return nil
		}
		c.resolveTypeArgs(vn.TypeArgs)
		c.error(vn.Pos, "%s takes no type arguments", name)
	}

	// Built-in nodes — the compiler's own constructs, dispatched on the
	// #[builtin] mark of whatever the target resolves to rather than on the
	// literal name, so a user component of the same name shadows them (D3).
	kind, builtinComp := c.builtinNode(name)
	if kind == ir.BuiltinGenInputs && !slices.Contains(c.genInputs, vn) {
		c.error(vn.Pos, "%s may only be written at the root of a file: it says what the file was generated from, not what it renders", name)
		return nil
	}
	if kind == ir.BuiltinCLink && !slices.Contains(c.cLinks, vn) {
		c.error(vn.Pos, "%s may only be written at the root of a file: it says what the package links, not what it renders", name)
		return nil
	}
	if kind == ir.BuiltinGenScheme && !slices.Contains(c.genSchemes, vn) {
		c.error(vn.Pos, "%s may only be written at the root of a file: it declares an import scheme, not something the package renders", name)
		return nil
	}
	if kind != ir.BuiltinNone && c.rejectNodeInFuncBody(vn.Pos, name) {
		return nil
	}
	switch kind {
	case ir.BuiltinErrorBoundary:
		return c.buildErrorBoundary(vn, builtinComp)
	case ir.BuiltinEffect:
		// Validated here and then left to the ordinary component path: an
		// effect is resolved, checked and lowered as the declaration it is,
		// and the kind says only that this node brackets a lifetime.
		c.checkEffectHandlers(vn)
	}
	// A named slot renders as an ordinary node: the tag is the slot's name and
	// the arguments are the values passed to it. Resolved before components so
	// a slot wins inside the body that declares it, which is what makes the
	// insertion unmarked; a slot sharing a component's name shadows it there,
	// as an inner-scope binding does anywhere else.
	if entry := c.boundEntry(name); entry != nil {
		return c.checkSlotInsertion(vn, entry, name, true)
	}
	if slot := c.enclosingSlot(name); slot != nil {
		return c.checkSlotInsertion(vn, slot, name, false)
	}
	if st, ok := c.recordContent(vn, name); ok {
		return st
	}

	// Look up component — supports bare ("Foo") and qualified ("pkg.Foo") names.
	var comp *ir.Component
	// qualifiedLocal is the local part of a qualified name, used as the IR
	// NodeInst.Name (e.g. "html.input" → "input") so downstream codegen sees
	// the native tag, not the namespace-qualified form.
	var qualifiedLocal string
	if ns, field, ok := strings.Cut(name, "."); ok {
		if sym, sok := c.scope.Lookup(ns); sok {
			if nsSym, nok := sym.(*ir.Namespace); nok {
				if nsSym.Pkg != nil {
					if fsym, ok := packageComponent(nsSym.Pkg, field); ok {
						if c.rejectUnexported(vn.Pos, fsym) {
							return nil
						}
						if co, ok := fsym.(*ir.Component); ok {
							comp = co
							qualifiedLocal = field
						}
					}
				}
				// A name the package does not declare: a wildcard component
				// of its own, else the platform's Resolve (gtk.GtkBox →
				// GIR-resolved widget). Lets platform-extension bodies
				// reference native tags qualified by platform name.
				if comp == nil {
					if resolved := c.nsMember(vn.Pos, nsSym, field); resolved != nil {
						if co, ok := resolved.(*ir.Component); ok {
							comp = co
							qualifiedLocal = field
						}
					}
				}
			}
		}
	} else if sym, ok := c.lookupComponentInScope(vn.Pos, name); ok {
		// The export rule is between packages, as it is for a type name: a
		// library body renders its own unexported components.
		if !c.inLibSource() && !c.resolvedInPackage(name) && c.rejectUnexported(vn.Pos, sym) {
			return nil
		}
		if co, ok := sym.(*ir.Component); ok {
			comp = co
		}
	}

	// If not a component, check if it's a function or bare expression.
	if comp == nil {
		sym, ok := c.scope.Lookup(name)
		if !ok {
			// A qualified name: the scope holds the alias, not the dotted
			// string. A declaration reached through an import is reached the
			// same way whatever it is, so `i18n.locale(...) { }` finds the
			// context that `i18n.tr(...)` finds the function in.
			sym, ok = c.lookupQualified(name)
		}
		if ok {
			// Context name used as visual node → ContextProvider.
			if ctx, ok := sym.(*ir.Context); ok {
				return c.buildContextProvider(vn, ctx)
			}
			// Bare variable used as statement — flag it (no block, no args).
			if _, isFunc := sym.(*ir.Func); !isFunc && !vn.Block.IsDefined() && len(vn.Args.Args) == 0 {
				c.error(vn.Pos, "expression must be a statement")
				return nil
			}
			if fn, ok := sym.(*ir.Func); ok {
				// This is a function call, not a visual node, and its
				// arguments are checked against the function as any call's
				// are: `async.start` alone is a call missing its argument.
				// Written bare, the list has no position of its own, so
				// what it is missing is reported at the name.
				argList := vn.Args
				if !vn.HasParens {
					argList.Pos = vn.Pos
				}
				args := c.checkCallArgs(argList, fn.FuncSig())
				if c.rejectCallInViewBody(vn.Pos, fn) {
					return nil
				}
				return &ir.CallStmt{AST: vn, Call: &ir.Call{Type: callRetType(fn.FuncSig()), Func: ir.RefTo(fn), Args: args}}
			}
		}
	}

	// A name in scope or reached through an import is not unknown, though a
	// package or a plain value is still no component.
	if comp == nil && name != "" {
		// `w #w { … }`: the id the node declares is not what it renders.
		if name == vn.ID {
			c.error(vn.Pos, "unknown component %q: #%s names this node, not what it renders", name, vn.ID)
			return nil
		}
		if sym, inScope := c.scope.Lookup(name); inScope {
			// `ui { … }`: the package, where one of its components was meant.
			if _, isNS := sym.(*ir.Namespace); isNS {
				c.error(vn.Pos, "%s is a package, not a component", name)
				return nil
			}
			if c.rejectValueAsNode(vn.Pos, name, sym) {
				return nil
			}
		} else if sym, ok := c.lookupQualified(name); ok {
			if c.rejectValueAsNode(vn.Pos, name, sym) {
				return nil
			}
		} else if !c.resolveQualifiedIdent(name) {
			c.error(vn.Pos, "unknown component %q%s", name, c.stdlibHintFor(name, hintComponent))
		}
	}
	// A target that is neither a name nor a name in a package -- `ui.ui.vbox`
	// -- names no component. Unreported, it checked as a node of nothing,
	// which the lowering met with no family to place it in.
	if comp == nil && name == "" && vn.Target != nil {
		c.error(vn.Pos, "%s names no component: a node is a component's name, or its name in a package", exprSpelling(vn.Target))
		return nil
	}

	if comp != nil {
		// Past the function-call fallthrough above, so the name is a
		// component rather than something that parsed like one.
		if c.rejectNodeInFuncBody(vn.Pos, name) {
			return nil
		}
		// A family names the components that join it and is not one of them:
		// nothing renders it, so writing one in a tree is written in no
		// family's place.
		if comp.IsFamily() {
			c.error(vn.Pos, "%s is a family, which is named in a return position or a slot and never placed in a tree", comp.Name)
			return nil
		}
		c.validateVisualNodeProps(vn, comp)
	}

	// The specialization is what the whole call site is checked against, so it
	// is minted before any of it -- a slot's content is checked here, above the
	// props, and against the unspecialized declaration `slot cell(T)` handed
	// the population a parameter named T. Once, not once per user: binding
	// walks the argument expressions, and a second walk reports each of their
	// diagnostics twice.
	var written map[string]*ir.Type
	var writtenTypes []*ir.Type
	if comp != nil {
		written, writtenTypes = c.bindWritten(vn.Pos, name, vn.TypeArgs, comp.TypeParams)
		if m := c.dataMember; written == nil && m != nil && m.Decl.Raw == ir.Symbol(comp) && len(m.Elems) == len(comp.TypeParams) {
			written = map[string]*ir.Type{}
			for i, tp := range comp.TypeParams {
				if m.Elems[i] != nil && m.Elems[i].Kind != ir.TypeInvalid {
					written[tp.Name] = m.Elems[i]
				}
			}
		}
	}
	outerArgsID := c.ownArgsID
	c.ownArgsID = vn.ID
	spec := c.bindComponentTypeParams(vn.Pos, comp, vn.Args, written)
	c.ownArgsID = outerArgsID
	if spec != comp {
		c.specializeHandle(vn.ID, comp, spec)
	}

	// A named slot's content is written in the callsite's block beside the
	// ordinary children, marked with `slot` so it reads as supplied rather
	// than rendered. Peel those off before the children are checked, so the
	// arity and tree-kind rules below see only what the anonymous slot gets.
	slotContent, childBlock := c.checkSlotPopulations(vn, spec)
	data := 0
	outerMember := c.dataMember
	c.dataMember = nil
	if rest := spec.RestSlot(); rest != nil && rest.Values != nil {
		data = 1
		// Not where the container has yet to bind them itself: a select
		// written with no value takes its T from its choices, which a
		// member told it was a `choice[T]` could not give it.
		if rest.Content != nil && len(rest.Content.Elems) > 0 && !slices.ContainsFunc(rest.Content.Elems, ownTypeParam(spec)) {
			c.dataMember = rest.Content
		}
	}
	c.dataPopulation += data
	c.onceNext = c.once && childBlock.IsDefined()
	children := c.checkBlockIR(&childBlock)
	c.dataPopulation -= data
	c.dataMember = outerMember
	if bound := c.bindFromChildren(comp, spec, children); bound != spec {
		spec = bound
		c.specializeHandle(vn.ID, comp, spec)
	}
	if name := c.unboundComponentParam(comp, spec); name != "" {
		c.error(vn.Pos, "cannot infer %s of %s: nothing here binds it; bind it with a prop or a child, or write %s[…]", name, comp.DisplayName(), comp.DisplayName())
	}
	if spec != nil && spec.AST != nil {
		rest := spec.RestSlot()
		n := len(children)
		if rest != nil && slotContent[rest.Name] != nil {
			// The rest slot was populated by name, and checkSlotContent has
			// already held that content to the slot's count. Bare children
			// alongside it are the double population, reported there.
			rest, n = nil, 0
		}
		switch {
		case rest == nil:
			if n > 0 {
				c.error(vn.Pos, "component %s does not accept children", spec.DisplayName())
			}
		default:
			// The count is what the children render, not how many
			// statements wrote them: a `for` is one statement.
			if lo, hi := c.renderedRange(c.currentComponent, children); !fitsCard(rest.Card, lo, hi) {
				switch rest.Card {
				case ir.SlotOne:
					c.error(vn.Pos, "component %s requires exactly one child, and this renders %s", spec.Name, rangeWords(lo, hi))
				case ir.SlotOptional:
					c.error(vn.Pos, "component %s accepts at most one child, and this renders %s", spec.Name, rangeWords(lo, hi))
				}
			}
		}
		owner, node, at := c.currentComponent, spec, vn.Pos
		c.deferFamilyCheck(func() {
			c.checkFamilyMembership(owner, at, children, slotWant(node, node.RestSlot(), children), "in "+node.DisplayName())
		})
	}
	c.ownArgsID = vn.ID
	// A node written without parentheses has no list to report at.
	args := vn.Args
	if len(args.Args) == 0 {
		args.Pos = vn.Pos
	}
	props, handlers := c.checkAndSplitArgs(args, spec)
	c.ownArgsID = outerArgsID

	emitName := name
	if qualifiedLocal != "" {
		emitName = qualifiedLocal
	}
	props = append(bindWildcardName(comp, emitName, props), handlers...)
	node := &ir.NodeInst{
		AST:       vn,
		Name:      emitName,
		Component: ir.RefTo(comp),
		Props:     props,
		Children:  children,
		Slots:     slotContent,
		ID:        vn.ID,
		Handle:    c.nodeHandleSym(vn.ID),
	}
	node.TypeArgs = c.specArgs[spec]
	node.WrittenTypeArgs = writtenTypes
	c.deferConstSlots(node)
	c.deferFamilyCheck(func() { c.checkSlotEmptyAnswers(node) })
	return node
}

// callComputedOperand inserts the elided call when expr is a bare reference to a
// zero-argument function used as an operand. `total.length()`, `doubled[0]` and
// `pt.x` all mean the computed's *result*: nothing in SNGL declares a method, an
// index or a field on a function, so a function reaching one of those positions
// can only be a call whose parentheses were left off — the same elision argument
// position gets through implicitCall.
//
// It is separate from implicitCall because these positions have no expected type
// to offer it. They do not need one: in argument position a bare function may
// legitimately be the value wanted, and there the expected type is what decides;
// here it never can be.
//
// The operand becomes a Call rather than staying an Ident bound to the func,
// so a bogus member (`plain.bogusMethod()`) is reported against the result, and
// reactivity reaches the vars the computed reads, so a prop reading one
// re-renders.
//
// Args stays nil: this is the implicit-receiver shape passNoImplicitRecv
// normalizes, so a component's computed picks up its `this` there rather than in
// two places that could disagree.
func callComputedOperand(expr ir.Expr, t *ir.Type) (ir.Expr, *ir.Type) {
	if t == nil || t.Kind != ir.TypeFunc || t.Sig == nil ||
		len(t.Sig.Params) != 0 || t.Sig.Return == nil {
		return expr, t
	}
	id, isIdent := expr.(*ir.Ident)
	if !isIdent {
		return expr, t
	}
	fn, isFunc := id.Sym.Raw.(*ir.Func)
	if !isFunc {
		return expr, t
	}
	ret := t.Sig.Return
	return &ir.Call{Type: ret, Func: ir.RefTo(fn)}, ret
}

// implicitCall checks whether actual is a zero-arg func whose return type is
// assignable to expected. If so it wraps expr in a CallExpr
// and returns (callExpr, returnType). Otherwise returns (nil, actual).
func (c *checker) implicitCall(expr ast.Expr, actual, expected *ir.Type) (ast.Expr, *ir.Type) {
	if expected == nil || actual.Kind != ir.TypeFunc || actual.Sig == nil {
		return nil, actual
	}
	// Where a function is what is wanted, the function is the answer. Calling
	// it would be the one reading of `var h func() string = api.fetchHello`
	// that throws away what was asked for.
	if expected.Kind == ir.TypeFunc {
		return nil, actual
	}
	if len(actual.Sig.Params) != 0 || actual.Sig.Return == nil {
		return nil, actual
	}
	// The call is implied only when its result is what is wanted. A result
	// that would need a conversion is not: `var s string = count` is a
	// function where a string is wanted, not `string(count())`.
	if !actual.Sig.Return.IsAssignableTo(expected) {
		return nil, actual
	}
	call := &ast.CallExpr{Pos: *expr.ExprPos(), Func: expr}
	return call, actual.Sig.Return
}

// lookupQualified resolves an `alias.member` name through the namespace the
// alias binds.
func (c *checker) lookupQualified(name string) (ir.Symbol, bool) {
	alias, member, isQualified := strings.Cut(name, ".")
	if !isQualified {
		return nil, false
	}
	sym, ok := c.scope.Lookup(alias)
	if !ok {
		return nil, false
	}
	ns, isNS := sym.(*ir.Namespace)
	if !isNS || ns.Pkg == nil || ns.Pkg.Symbols == nil {
		return nil, false
	}
	return ns.Pkg.Symbols.LookupMember(member)
}

// structDeclOf is the declaration behind a plain struct type, and false for
// anything else -- a built-in that happens to be declared as a struct
// included, since those carry no fields to default.
func structDeclOf(t *ir.Type) (*ir.StructDef, bool) {
	if t == nil || t.Kind != ir.TypeStruct {
		return nil, false
	}
	sd, ok := t.Decl.Raw.(*ir.StructDef)
	if !ok || sd.Builtin != ir.BuiltinNone {
		return nil, false
	}
	return sd, true
}

func componentPropType(comp *ir.Component, name string) *ir.Type {
	if p := comp.PropNamed(name); p != nil {
		return p.Holds()
	}
	// A name nobody declared still has a type when a wildcard prop covers it,
	// which is what makes its value checkable. The prop is a map keyed by the
	// name, so the value's type is the map's, not the prop's. An ambiguity is
	// reported by validateVisualNodeProps, at the use site; here it simply
	// types nothing.
	if p, ok, err := wildcardProp(comp, name); ok && err == nil {
		return wildcardValueType(p)
	}
	return nil
}

// wildcardValueType is the type a wildcard prop checks one matched value
// against: its map's value type. A wildcard prop that is not a map is a
// declaration error reported where it was written, and types nothing here.
func wildcardValueType(p *ir.Prop) *ir.Type {
	if p == nil || p.Holds() == nil || p.Holds().Kind != ir.TypeMap || len(p.Holds().Elems) != 2 {
		return nil
	}
	return p.Holds().Elems[1]
}

// wildcardTarget is the wildcard prop a written prop name is collected into,
// or nil when a declared prop binds the name. A declared name always beats a
// wildcard, so the declared lookup comes first.
func wildcardTarget(comp *ir.Component, name string) *ir.Prop {
	if comp == nil {
		return nil
	}
	if comp.PropNamed(name) != nil {
		return nil
	}
	p, ok, err := wildcardProp(comp, name)
	if !ok || err != nil {
		return nil
	}
	// Only a map collects: a wildcard prop declared in source must be one
	// (checkWildcardPropType).
	if wildcardValueType(p) == nil {
		return nil
	}
	return p
}

// onComponent names the component in a diagnostic when there is one to name.
func onComponent(comp *ir.Component) string {
	if comp == nil {
		return ""
	}
	return " on component " + comp.Name
}

// componentEventParams is the signature a handler for the named event binds
// against: a declared event's, or the wildcard event covering the name. Nil
// when the component declares neither, which is reported elsewhere.
func componentEventParams(comp *ir.Component, name string) []*ir.Param {
	if comp == nil {
		return nil
	}
	if e := comp.EventNamed(name); e != nil {
		return nonNilParams(e.Params())
	}
	if p := handledProp(comp, name); p != nil {
		return nonNilParams(p.Params())
	}
	if e, ok, _ := wildcardEvent(comp, name); ok {
		return nonNilParams(e.Params())
	}
	return nil
}

// handledProp is the prop `@name { … }` hands a function literal to: one that
// takes a function with no result and declares no default, so that it is no
// event.
func handledProp(comp *ir.Component, name string) *ir.Prop {
	if comp == nil {
		return nil
	}
	if p := comp.PropNamed(name); p != nil && answersNothing(p.Holds()) {
		return p
	}
	return nil
}

// unknownEvent is what is wrong with `@name { … }` where comp has no name a
// handler can be given to.
func unknownEvent(comp *ir.Component, name string) string {
	if p := comp.PropNamed(name); p != nil {
		return fmt.Sprintf("@%s gives a handler to a function with no result, and prop %q of component %s is %s", name, name, comp.DisplayName(), p.Type)
	}
	return fmt.Sprintf("unknown event %q on component %s", name, comp.DisplayName())
}

// nonNilParams keeps "declares none" distinct from "no signature to read".
func nonNilParams(ps []*ir.Param) []*ir.Param {
	if ps == nil {
		return []*ir.Param{}
	}
	return ps
}

func (c *checker) validateVisualNodeProps(vn *ast.VisualNode, comp *ir.Component) {
	for _, a := range vn.Args.Args {
		switch arg := a.(type) {
		case ast.Arg:
			if arg.Name == "" {
				continue
			}
			if _, err := componentWildcardProp(comp, arg.Name); err != nil {
				c.error(vn.Pos, "%s", err)
			} else if !componentHasProp(comp, arg.Name) && !componentDeclaresEventNamed(comp, arg.Name) {
				c.error(vn.Pos, "unknown prop %q on component %s", arg.Name, comp.DisplayName())
			}
		case ast.EventHandler:
			if ok, err := componentWildcardEvent(comp, arg.Name); err != nil {
				c.error(vn.Pos, "%s", err)
			} else if !ok && !componentHasEvent(comp, arg.Name) {
				c.error(vn.Pos, "%s", unknownEvent(comp, arg.Name))
			}
		}
	}
}

// checkAndSplitArgs checks values and splits a checked ArgList into IR property
// assignments and event handlers. Unlike splitNodeArgs, this re-checks values
// to produce ir.Expr rather than using ast.Expr.
func (c *checker) checkAndSplitArgs(args ast.ArgList, comp *ir.Component) (props, handlers []ir.Arg) {
	seen := make(map[string]ast.Pos)

	argNames := argPropNames(args, comp)
	boundProps := make(map[string]bool)
	// Entries a wildcard prop collected, keyed by the prop's own name. Built
	// alongside props and appended as one map arg once every name is in.
	var wildcardEntries map[string][]ir.MapEntry
	// The first matched name routed into each wildcard prop, and the call site
	// that bound that prop under its own name. A call may do one or the other;
	// doing both is reported once the whole arg list has been read, so the
	// diagnostic does not depend on which spelling came first.
	var wildcardFirstName map[string]string
	var wildcardDirect map[string]ast.Pos
	noteDirect := func(name string, pos ast.Pos) {
		if p := comp.PropNamed(name); p == nil || p.Wildcard == "" {
			return
		}
		if wildcardDirect == nil {
			wildcardDirect = map[string]ast.Pos{}
		}
		if _, dup := wildcardDirect[name]; !dup {
			wildcardDirect[name] = pos
		}
	}
	collectWildcard := func(wc *ir.Prop, name string, val ir.Expr) {
		if wildcardEntries == nil {
			wildcardEntries = map[string][]ir.MapEntry{}
		}
		if wildcardFirstName == nil {
			wildcardFirstName = map[string]string{}
		}
		key := &ir.Literal{Type: TypString, Value: name}
		wildcardEntries[wc.Name] = append(wildcardEntries[wc.Name], ir.MapEntry{Key: key, Value: val})
		if _, had := wildcardFirstName[wc.Name]; !had {
			wildcardFirstName[wc.Name] = name
		}
	}

	// Order check: positional after named is an error.
	// Spread args (...expr) expand to named props and are exempt from this check.
	seenNamed := false
	for _, a := range args.Args {
		if arg, ok := a.(ast.Arg); ok {
			if arg.Name != "" {
				seenNamed = true
			} else if arg.Name == "" && seenNamed && arg.Value != nil {
				if _, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
					continue // spread expands to named props; not a positional arg
				}
				c.error(*arg.Value.ExprPos(), "positional argument after named argument")
				return nil, nil
			}
		}
	}

	for i, a := range args.Args {
		switch arg := a.(type) {
		case ast.Arg:
			if arg.Value != nil {
				if sp, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
					seenNamed = true
					c.spreadProps(sp, comp, boundProps, func(name string, v ir.Expr) {
						// A spread field is a written prop name like any
						// other, so a name a wildcard prop covers is
						// collected into it rather than becoming an arg under
						// its own name — which named no prop, and was dropped
						// by every backend.
						if wc := wildcardTarget(comp, name); wc != nil {
							collectWildcard(wc, name, v)
							return
						}
						noteDirect(name, sp.Pos)
						c.deferConstProp(sp.Pos, v, comp, name)
						props = append(props, ir.Arg{Name: name, Value: v})
					})
					continue
				}
			}
			if comp != nil && arg.Name != "" && arg.Value != nil && comp.PropNamed(arg.Name) == nil && componentHasEvent(comp, arg.Name) {
				if prevPos, exists := seen[arg.Name]; exists {
					c.error(arg.NamePos, "duplicate event handler %q (first at %v)", arg.Name, prevPos)
					continue
				}
				seen[arg.Name] = arg.NamePos
				if h := c.handlerByName(comp, comp.EventNamed(arg.Name), arg); h != nil {
					handlers = append(handlers, ir.Handle(arg.Name, h))
				}
				continue
			}
			var resolvedName string
			var expected *ir.Type

			if arg.Name == "" {
				// Positional: bind to next prop slot (only when comp is known).
				// With no component it passes through unchanged (a dynamic
				// call).
				if comp != nil {
					resolvedName = argNames[i]
					if resolvedName == "" {
						if arg.Value != nil {
							c.error(*arg.Value.ExprPos(), "too many positional arguments")
						}
						continue
					}
					expected = componentPropType(comp, resolvedName)
				}
			} else {
				resolvedName = arg.Name
				if comp != nil {
					expected = componentPropType(comp, resolvedName)
				}
			}

			var val ir.Expr
			if arg.Value != nil {
				mismatched, bound := false, false
				s := slot{later: true, mismatch: func(want, got string) string {
					mismatched = true
					return fmt.Sprintf("cannot use %s as %s for prop %q%s", got, want, resolvedName, onComponent(comp))
				}}
				if isTwoWay(comp, resolvedName) {
					s.bound = &bound
				}
				val = c.checkExprAs(arg.Value, expected, s)
				// A mismatched value binds nothing: wrapped, it reached lowering
				// as a cast to a struct, which the language does not have. The
				// prop was written all the same, so it is not also missing.
				if mismatched {
					boundProps[resolvedName] = true
					continue
				}
				if bound {
					val = c.bindProp(resolvedName, arg, val)
				}
			}
			if comp != nil && resolvedName != "" {
				pos := args.Pos
				if arg.Value != nil {
					pos = *arg.Value.ExprPos()
				}
				if boundProps[resolvedName] {
					c.error(pos, "prop %q already provided on component %s", resolvedName, comp.Name)
					continue
				}
				boundProps[resolvedName] = true
				noteDirect(resolvedName, pos)
			}
			// A wildcard prop collects the names it matched rather than
			// being one: the value is an entry keyed by the written name,
			// and every match on this call site lands in the same map.
			if arg.Value != nil {
				c.deferConstProp(*arg.Value.ExprPos(), val, comp, resolvedName)
			}
			if wc := wildcardTarget(comp, resolvedName); wc != nil {
				collectWildcard(wc, resolvedName, val)
				continue
			}
			props = append(props, ir.Arg{Name: resolvedName, NamePos: arg.NamePos, Value: val})

		case ast.EventHandler:
			if prevPos, exists := seen[arg.Name]; exists {
				c.error(arg.Pos, "duplicate event handler %q (first at %v)", arg.Name, prevPos)
				continue
			}
			seen[arg.Name] = arg.Pos
			prop := handledProp(comp, arg.Name)
			want := componentEventParams(comp, arg.Name)
			fn := &ir.Func{Params: c.bindParams(arg.Params, want, "@"+arg.Name, "the event")}
			// Check the handler body in a scoped context.
			c.pushScope()
			for _, p := range fn.Params {
				c.declare(arg.Pos, p)
			}
			restore := c.enterFuncBody()
			// A handler runs once the node is built, so it may read the node.
			ownArgsID := c.ownArgsID
			c.ownArgsID = ""
			fn.Block = c.checkBlockIR(&arg.Body)
			c.ownArgsID = ownArgsID
			restore()
			c.popScope()
			if prop != nil {
				if boundProps[arg.Name] {
					c.error(arg.Pos, "prop %q already provided on component %s", arg.Name, comp.Name)
					continue
				}
				boundProps[arg.Name] = true
				for i := len(fn.Params); i < len(want); i++ {
					fn.Params = append(fn.Params, &ir.Param{Name: forwardedName(i), Type: want[i].Type})
				}
				fn.Return, fn.Purity = prop.Holds().Sig.Return, ir.PurityMutates
				props = append(props, ir.Arg{Name: arg.Name, NamePos: arg.Pos, Value: &ir.Lambda{Type: prop.Holds(), Func: fn}})
				continue
			}
			h := ir.Handle(arg.Name, fn)
			h.NamePos = arg.Pos
			handlers = append(handlers, h)
		}
	}

	// One arg per wildcard prop, under the prop's own name, so the body that
	// declared it has something to read and every backend reaches the values
	// through the declaration rather than through the raw argument list.
	if comp != nil {
		for _, p := range comp.Props {
			entries := wildcardEntries[p.Name]
			if len(entries) == 0 {
				continue
			}
			// The prop's own name and a name its wildcard covers are two ways
			// to write the same map, and the second one appended here would
			// silently replace the first. Neither is wrong on its own, so the
			// call site is told to pick one rather than one being preferred.
			if pos, direct := wildcardDirect[p.Name]; direct {
				c.error(pos, "prop %q on component %s is bound directly and as %q, which its wildcard collects into it; bind the map or the matched names, not both",
					p.Name, comp.Name, wildcardFirstName[p.Name])
				continue
			}
			props = append(props, ir.Arg{Name: p.Name, Value: &ir.MapLitIR{Type: p.Holds(), Entries: entries}})
			boundProps[p.Name] = true
		}
	}

	c.refuseInheritedProps(args.Pos, comp, boundProps)
	// Arity: a prop with no default must be bound, whichever package declared
	// the component -- unless a target renders it from its declaration, which
	// reads a prop the call omitted as absent (RendersFromDeclaration).
	if comp != nil {
		for _, p := range comp.Props {
			// A wildcard prop stands for names rather than being one, so
			// there is nothing to require: its own name binds nothing.
			if p.Wildcard != "" {
				continue
			}
			if !boundProps[p.Name] && p.Default == nil && !p.DefaultWritten && !comp.RendersFromDeclaration() {
				c.error(args.Pos, "missing required prop %q on component %s", p.Name, comp.Name)
			}
		}
		// A prop the call omits is supplied here, so every consumer reads one
		// list of arguments rather than each evaluating the declaration's
		// defaults for itself. This is what a struct literal does with its
		// field defaults. A component rendered from its declaration reads an
		// omitted prop as absent, and a bodyless one is rendered by a target's
		// override, which reads the declaration's defaults where it uses them;
		// for either, only the zero of a type parameter is written, since that
		// names a type only this call site has bound.
		fromDecl := comp.RendersFromDeclaration() || comp.Bodyless
		for _, p := range comp.Props {
			// A data slot's list is what lower.DataFamilies writes from the
			// population, which is not written yet.
			if p.Default == nil || p.IsEvent() || boundProps[p.Name] || comp.DataSlotOf(p) != nil {
				continue
			}
			if fromDecl && (!holdsTypeParamZero(p.Default) || p.Holds().HasTypeParam()) {
				continue
			}
			props = append(props, ir.Arg{Name: p.Name, Value: typeParamZeroFor(p.Default, p.Holds())})
		}
	}

	c.refuseUnboundConstProps(args.Pos, comp, props)
	return props, handlers
}

// refuseUnboundConstProps holds a const component's two-way props to a
// binding. One left unbound is state of the instance (ir.UnboundProps), and a
// const component keeps none: its render depends only on its props. A
// one-way value is no answer, since all it says is where the cell starts.
func (c *checker) refuseUnboundConstProps(pos ast.Pos, comp *ir.Component, props []ir.Arg) {
	if comp == nil || !comp.Const {
		return
	}
	for _, p := range ir.UnboundProps(comp, &ir.NodeInst{Props: props}) {
		c.error(pos, "%s is const, so it keeps no state of its own: bind it, %s=&…", comp.DisplayName(), p.Name)
	}
}

// checkComponentCallArgs validates and type-checks a component call (text(value="hi"))
// against the component's prop and event declarations, returning resolved args.
func (c *checker) checkComponentCallArgs(call *ast.CallExpr, comp *ir.Component) []ir.CallArg {
	var result []ir.CallArg

	// Order check: positional after named is an error.
	// Spread args (...expr) expand to named props and are exempt from this check.
	seenNamed := false
	for _, a := range call.Args.Args {
		if arg, ok := a.(ast.Arg); ok {
			if arg.Name != "" {
				seenNamed = true
			} else if arg.Name == "" && seenNamed && arg.Value != nil {
				if _, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
					continue // spread expands to named props; not a positional arg
				}
				c.error(*arg.Value.ExprPos(), "positional argument after named argument")
				return nil
			}
		}
	}

	boundProps := make(map[string]bool)
	values := slices.Collect(comp.ValueProps())
	positional := 0
	for _, a := range call.Args.Args {
		switch arg := a.(type) {
		case ast.Arg:
			if arg.Value != nil {
				if sp, isSpr := arg.Value.(*ast.SpreadExpr); isSpr {
					seenNamed = true
					c.spreadProps(sp, comp, boundProps, func(name string, v ir.Expr) {
						result = append(result, ir.CallArg{Name: name, Value: v})
					})
					continue
				}
			}
			var resolvedName string
			var expected *ir.Type

			if arg.Name == "" {
				if positional >= len(values) {
					if arg.Value != nil {
						c.error(*arg.Value.ExprPos(), "too many positional arguments")
					}
					positional++
					continue
				}
				p := values[positional]
				resolvedName = p.Name
				expected = p.Holds()
				positional++
			} else {
				resolvedName = arg.Name
				if !componentHasProp(comp, arg.Name) && !componentDeclaresEventNamed(comp, arg.Name) {
					c.error(*call.Func.ExprPos(), "unknown prop %q on component %s", arg.Name, comp.DisplayName())
					continue
				}
				if evt := comp.EventNamed(arg.Name); evt != nil && comp.PropNamed(arg.Name) == nil {
					if arg.Value != nil {
						c.handlerByName(comp, evt, arg)
					}
					continue
				}
				expected = componentPropType(comp, arg.Name)
			}

			if arg.Value != nil {
				if resolvedName != "" && boundProps[resolvedName] {
					c.error(arg.NamePos, "prop %q already provided on component %s", resolvedName, comp.Name)
					continue
				}
				s := passSlot()
				if isTwoWay(comp, resolvedName) {
					s.bound = new(bool)
				}
				argExpr := c.checkExprAs(arg.Value, expected, s)
				c.deferConstProp(*arg.Value.ExprPos(), argExpr, comp, resolvedName)
				result = append(result, ir.CallArg{Name: resolvedName, NamePos: arg.NamePos, Value: argExpr})
				if resolvedName != "" {
					boundProps[resolvedName] = true
				}
			}

		case ast.EventHandler:
			c.pushScope()
			want := componentEventParams(comp, arg.Name)
			c.refuseConstParams(arg.Params.Params, "a handler's")
			for i, p := range arg.Params.Params {
				typ := c.resolveType(p.Type)
				if typ.Kind == ir.TypeInvalid && i < len(want) && want[i].Type != nil {
					typ = want[i].Type
				}
				c.declare(p.Pos, &ir.Param{Name: p.Name, Type: typ})
			}
			c.checkBlock(&arg.Body)
			c.popScope()
			if !componentAcceptsEvent(comp, arg.Name) {
				c.error(*call.Func.ExprPos(), "%s", unknownEvent(comp, arg.Name))
			}
		}
	}

	argsPos := call.Args.Pos
	if len(call.Args.Args) == 0 {
		argsPos = *call.Func.ExprPos()
	}
	c.refuseInheritedProps(argsPos, comp, boundProps)
	// Arity: as checkAndSplitArgs.
	if !comp.RendersFromDeclaration() {
		for _, p := range comp.Props {
			// A wildcard prop stands for names rather than being one, so
			// there is nothing to require: its own name binds nothing.
			if p.Wildcard != "" {
				continue
			}
			if !boundProps[p.Name] && p.Default == nil && !p.DefaultWritten {
				c.error(argsPos, "missing required prop %q on component %s", p.Name, comp.Name)
			}
		}
	}

	return result
}

// validateCallStmtComponentArgs validates prop/event names on a component call
// parsed as a CallStmt. Value checking is deferred to checkAndSplitArgs.
func (c *checker) validateCallStmtComponentArgs(call *ast.CallExpr, comp *ir.Component) {
	for _, a := range call.Args.Args {
		switch arg := a.(type) {
		case ast.Arg:
			if arg.Name == "" {
				continue
			}
			if _, err := componentWildcardProp(comp, arg.Name); err != nil {
				c.error(*call.Func.ExprPos(), "%s", err)
			} else if !componentHasProp(comp, arg.Name) && !componentDeclaresEventNamed(comp, arg.Name) {
				c.error(*call.Func.ExprPos(), "unknown prop %q on component %s", arg.Name, comp.DisplayName())
			}
		case ast.EventHandler:
			if ok, err := componentWildcardEvent(comp, arg.Name); err != nil {
				c.error(*call.Func.ExprPos(), "%s", err)
			} else if !ok && !componentHasEvent(comp, arg.Name) {
				c.error(*call.Func.ExprPos(), "%s", unknownEvent(comp, arg.Name))
			}
		}
	}
}

func componentHasProp(comp *ir.Component, name string) bool {
	if comp.PropNamed(name) != nil {
		return true
	}
	ok, _ := componentWildcardProp(comp, name)
	return ok
}

// componentWildcardProp reports whether a wildcard prop covers a name no
// declared prop binds, and the ambiguity if two of them do.
func componentWildcardProp(comp *ir.Component, name string) (bool, error) {
	_, ok, err := wildcardProp(comp, name)
	return ok, err
}

func componentHasEvent(comp *ir.Component, name string) bool {
	return comp.EventNamed(name) != nil || handledProp(comp, name) != nil
}

// componentWildcardEvent reports whether a wildcard event covers name when no
// declared event binds, and the ambiguity if two of them do.
func componentWildcardEvent(comp *ir.Component, name string) (bool, error) {
	_, ok, err := wildcardEvent(comp, name)
	return ok, err
}

// componentAcceptsEvent reports whether a handler may be attached for name. A
// declared event binds first; failing that, an event carrying #[wildcard] with
// a matching pattern does. An ambiguity is reported where the name was
// written, and accepts here rather than reporting twice.
func componentAcceptsEvent(comp *ir.Component, name string) bool {
	if componentHasEvent(comp, name) {
		return true
	}
	ok, _ := componentWildcardEvent(comp, name)
	return ok
}

// componentDeclaresEventNamed reports whether comp declares an event of this
// exact name. Deliberately not a wildcard match: this answers "is this
// prop-position name actually an event", and a wildcard event stands for the
// names of a whole open set -- every DOM event, for html's `element` -- not for
// any name a caller might write in prop position. Accepting the wildcard there
// let `html.div(innerTxt = "x")` through, because a camelCase misspelling of a
// DOM property matches "any event name" perfectly well.
func componentDeclaresEventNamed(comp *ir.Component, name string) bool {
	return componentHasEvent(comp, name)
}

// bindWildcardName binds the name a wildcard component was resolved by to the
// prop its mark named. A component reached through a wildcard was reached by a
// name it otherwise has no way to read — `html.div` resolves `element`, and
// nothing downstream could say which tag that was. A name the call site wrote
// itself wins: that is how a name no identifier can spell is given.
func bindWildcardName(comp *ir.Component, name string, props []ir.Arg) []ir.Arg {
	if comp == nil || comp.Wildcard == "" || comp.WildcardInto == "" || name == "" {
		return props
	}
	for _, p := range props {
		if p.Name == comp.WildcardInto {
			return props
		}
	}
	return append(props, ir.Arg{
		Name:  comp.WildcardInto,
		Value: &ir.Literal{Type: TypString, Value: name},
	})
}

// rejectNodeInFuncBody reports a visual node written in an imperative body --
// a function, an event handler, a timer or a lambda -- and says
// whether it did.
//
// A node is a piece of a rendered tree: it is placed once, where it is
// written, and every backend builds that tree by walking a view body. An
// imperative body is a statement stream, walked by a different emitter that
// has nowhere to put a node -- so one written there was checked, lowered and
// then dropped, and `func setup() { effect(@mount { ... }) }` compiled to an
// empty function on all three targets. The boundary is funcDepth, the same one
// checkHeadlessFor and requireLoop read from the other side: a slot's content
// and a canvas's shapes are written in view bodies and so are unaffected,
// whatever they later lower to.
func (c *checker) rejectNodeInFuncBody(pos ast.Pos, name string) bool {
	if c.funcDepth == 0 {
		return false
	}
	c.error(pos, "%s cannot be written in a function body: a node is placed in a rendered tree, and a function body renders nothing", nodeDescription(name))
	return true
}

// rejectCallInViewBody reports a function call written as a statement of a
// component's or window's body.
//
// The complement of rejectNodeInFuncBody, on the same boundary and for the
// mirror-image reason: a view body describes a tree, so a backend walking it
// has nowhere to put a call. One written there was checked, lowered and then
// dropped -- `run(fired)` at the top of a component compiled clean and never
// ran, which is a silence a program has no way to notice.
//
// A node instantiation is not this: `text(value=…)` also parses as a call and
// is routed to the node path before either CallStmt is built. Nor is an emit,
// which is how a wrapper forwards its own event and which every backend
// substitutes away. What is left is a call to a plain function, and the place
// for one is a handler, a function or an effect's bracket.
//
// It has to have resolved to a declaration, which is what keeps a *component*
// out of the net: a qualified instantiation whose package the caller could not
// resolve -- `w.Counter(label=…)` under a test stub, and anything a dynamic
// callee reaches -- arrives here as a call with no Func, and the rule has no
// business guessing what such a name will turn out to be.
func (c *checker) rejectCallInViewBody(pos ast.Pos, fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	what := "a function call"
	if fn.Name != "" {
		what = "a call to " + strconv.Quote(fn.Name)
	}
	return c.rejectStmtInViewBody(pos, what)
}

func (c *checker) rejectStmtInViewBody(pos ast.Pos, what string) bool {
	if c.funcDepth > 0 {
		return false
	}
	c.error(pos, "%s is not a statement in a view body: a view body describes a rendered tree, so nothing runs it -- put it in a handler, a function, or an effect's @mount", what)
	return true
}

func targetDescription(what, prep string, target ast.Expr) string {
	if id, ok := target.(*ast.IdentExpr); ok {
		return what + " " + prep + " " + strconv.Quote(id.Name)
	}
	return what
}

// nodeDescription names the node a diagnostic is about, falling back to the
// generic wording when the node has no name to quote (a bare `slot`).
func nodeDescription(name string) string {
	if name == "" {
		return "a visual node"
	}
	return "visual node " + strconv.Quote(name)
}

// requireLoop reports a `break` or `continue` written where no loop encloses
// it. What counts as enclosing is loopDepth, which resets at every imperative
// body: the loop has to be one this statement can still be running inside.
//
// A view body's loop does not count either, for the reason checkHeadlessFor
// gives: the body is a template stamped once per element, not a statement
// stream, so there is no iteration for an escape to cut short.
func (c *checker) requireLoop(pos ast.Pos, kw string) {
	switch {
	case c.funcDepth == 0:
		c.error(pos, "`%s` cannot be written in a view body", kw)
	case c.loopDepth == 0:
		c.error(pos, "`%s` outside a loop", kw)
	}
}

// checkHeadlessFor checks the two loops that walk nothing: `for cond { }`,
// whose head is the already-checked bool cond, and `for { }`, which has no
// head at all and is what a nil cond means.
//
// Both are imperative-only. A view body renders a tree, and a loop there is
// how many copies of its body the tree holds: a list gives that a length and
// a count gives it a number, while a condition gives it neither. Nothing a
// mutation model could diff, and nothing a static renderer could write down --
// so it is refused here, with a position, rather than emitted as a loop that
// two of the platforms would render exactly once.
func (c *checker) checkHeadlessFor(x *ast.ForStmt, cond ir.Expr) *ir.For {
	kind := "a loop over a condition"
	if cond == nil {
		kind = "a loop with no condition"
	}
	if c.funcDepth == 0 {
		c.error(x.Pos, "%s cannot be written in a view body: a view repeats its body once per element, and there is no element here", kind)
	}
	// Only the condition form can reach this: the grammar takes `var` solely
	// in the branch that goes on to require an `=` and an expression, so a
	// headless loop carrying a variable does not parse in the first place.
	if x.Key != "" {
		c.error(x.Pos, "a loop over a condition declares no variable: drop the `var`")
	}
	if cond == nil && x.Else.IsDefined() {
		// else means the body never ran, and a loop with no condition always
		// runs its body: the block is unreachable, not empty-case handling.
		c.error(x.Pos, "`for { } else { }` has no else case: the body always runs, so drop the else")
	}
	c.pushScope()
	c.loopDepth++
	// The head is tested before each turn, so what it establishes holds in
	// the body until the body assigns it.
	if cond != nil {
		facts := map[narrowKey]narrowFact{}
		narrowingsFrom(cond, true, facts)
		if len(facts) > 0 {
			c.untilAssigned = facts
		}
	}
	body := c.checkScopeBlockIR(&x.Body)
	c.untilAssigned = nil
	c.loopDepth--
	var elseBody []ir.Stmt
	if cond != nil && x.Else.IsDefined() {
		elseBody = c.checkScopeBlockIR(&x.Else)
	}
	c.popScope()
	return &ir.For{AST: x, Iter: cond, ElemType: TypInvalid, Body: body, Else: elseBody}
}

// checkViewMapFor reports a loop over a map written in a view body. It is the
// fourth member of the family checkHeadlessFor states: a view body's loop is
// how many copies of its body the rendered tree holds, and *in what order*. A
// map answers the first question and not the second, so there is nothing for a
// mutation model to diff against and nothing for a static renderer to write
// down -- two renders of the same map may lay the body out differently.
//
// Imposing an order instead was the alternative, and it costs a per-platform
// contingency at every backend: a key type the host cannot sort, a widget
// emitter that walks the map again elsewhere, a host map that happens to be
// insertion-ordered so the bug only appears on the other three targets.
//
// A map cannot reach the head with its map-ness erased: map[K, V] is not
// assignable to `iter[T]`, the one type a loop head could erase it to.
func (c *checker) checkViewMapFor(pos ast.Pos, iter *ir.Type) {
	if c.funcDepth > 0 || iter == nil || iter.Kind != ir.TypeMap {
		return
	}
	c.error(pos, "a loop over a map cannot be written in a view body: a view repeats its body once per element, and a map yields its elements in no defined order -- iterate a list, or build one in a handler")
}

// checkViewForElse reports a `for … else` in a view body whose else cannot be
// rendered. passViewForElse asks the iterable whether it is empty rather than
// storing a flag, which puts two requirements on the head that the loop itself
// does not have:
//
//   - It must be measurable. A list and a map report a length and a sngl:seq
//     range has bounds; a pull sequence answers only by consuming the element
//     that would have been the answer.
//   - It must survive a second evaluation, being written once and read twice.
//
// loopIdentity is what tells one copy of a view loop from another: the
// element's `key()` where its type declares one, where a data family's record
// was written, the element itself where it is a scalar or an enum carrying no
// payload, and otherwise nil, the copy's position. An element bound by `&` is not its own identity, since
// a write through it would make the copy another; its `key()` still is.
func (c *checker) loopIdentity(x *ast.ForStmt, iter, elemType *ir.Type, keySym, valueSym *ir.LoopVar, elemRef bool) ir.Expr {
	if iter == nil || keySym == nil {
		return nil
	}
	read := func(lv *ir.LoopVar, t *ir.Type) *ir.Ident {
		return &ir.Ident{Name: lv.Name, Type: t, Sym: ir.SymRef(lv)}
	}
	// A map is no view loop's (checkViewMapFor), so its copies need none.
	if iter.Kind == ir.TypeMap {
		return nil
	}
	elem := keySym
	if valueSym != nil {
		elem = valueSym
	}
	if elemType == nil || elemType.Kind == ir.TypeInvalid {
		return nil
	}
	// An element whose type is a type parameter has the identity of the type
	// the parameter is bound to, which `_identity` asks once it is: a generic
	// component's loop over its T keys its copies as the caller's own loop
	// over the list would.
	if elemType.Kind == ir.TypeTypeParam && !elemRef {
		if fn := c.identityFunc(); fn != nil {
			return &ir.Call{Type: TypString, Func: ir.RefTo(fn), Args: []ir.CallArg{{Value: read(elem, elemType)}}}
		}
		return nil
	}
	// Only a key taking nothing but the element is its identity; any other
	// is a method of the name, and the copies are told apart by position.
	if fn, _, ok := c.resolveMethod(elemType, "key"); ok && fn != nil && !ir.IsConstraintMethod(fn) && c.takesOnlyReceiver(elemType, "key") {
		var recv ir.Expr = read(elem, elemType)
		if elemRef {
			recv = read(elem, ir.RefOf(elemType))
		}
		sel := &ast.SelectExpr{Pos: x.Pos, Operand: &ast.IdentExpr{Pos: x.Pos, Name: elem.Name}, Field: "key"}
		call := c.inferMethodCallOn(sel, &ast.CallExpr{Pos: x.Pos, Func: sel}, recv, false)
		t := exprType(call)
		if t == nil || t.Kind == ir.TypeInvalid {
			return nil
		}
		if bad := ir.RebuildIncomparable(t); bad != "" {
			c.error(x.Pos, "%s.key() is what tells one copy of this loop from another, so it must compare alike on every target; %s does not", elemType, bad)
			return nil
		}
		if _, _, ok := c.resolveMethod(t, "format"); !ok {
			c.error(x.Pos, "%s.key() is what tells one copy of this loop from another, which a target keeps as a string; %s has no format method", elemType, t)
			return nil
		}
		return c.identityString(x, elem.Name+".key()", call)
	}
	// A data family's record is told apart by where it was written among
	// the call site's (ir.RecordID): one written under an `if` coming or
	// going leaves the others their copies -- a tab's panel its state.
	if !elemRef && isRecordWithID(elemType) {
		id := &ir.Select{Type: TypInt, Operand: read(elem, elemType), Field: ir.RecordID}
		return c.identityString(x, elem.Name+"."+ir.RecordID, id)
	}
	if elemRef || !implicitIdentity(elemType) {
		return nil
	}
	return c.identityString(x, elem.Name, read(elem, elemType))
}

// ownTypeParam reports whether a type is one of comp's own type parameters,
// still unbound.
func ownTypeParam(comp *ir.Component) func(*ir.Type) bool {
	return func(t *ir.Type) bool {
		if t == nil || t.Kind != ir.TypeTypeParam {
			return false
		}
		return slices.ContainsFunc(comp.TypeParams, func(tp ir.TypeParam) bool { return tp.Name == t.String() })
	}
}

// identityFunc is the library's `#[builtin("identity")]` function, which a
// loop over a type parameter's values asks for an element's identity. It is
// declared in a package no program imports, so it loads here.
func (c *checker) identityFunc() *ir.Func {
	pkg := c.libPkg(listsPkg)
	if pkg == nil {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if fn.Builtin == ir.BuiltinIdentity {
			return fn
		}
	}
	return nil
}

// listsPkg declares what a library package needs of the builtin list: the
// identity a view loop keys its copies by among it.
const listsPkg = "internal/lists"

// isRecordWithID reports whether t is a data family's record carrying the
// number of the record written (ir.RecordID), which a family declaring
// content does.
func isRecordWithID(t *ir.Type) bool {
	if t.Kind != ir.TypeStruct {
		return false
	}
	sd, ok := t.Decl.Raw.(*ir.StructDef)
	return ok && slices.ContainsFunc(sd.Fields, func(f *ir.StructField) bool { return f.Name == ir.RecordID })
}

// takesOnlyReceiver reports whether t's method takes nothing but what it is
// called on, whichever way it declares it.
func (c *checker) takesOnlyReceiver(t *ir.Type, method string) bool {
	_, params, _, ok := ir.MethodParams(c.pkg, c.scope, t, method)
	return ok && len(params) == 0
}

// identityString is a loop's identity as the string each target keeps it
// under: what its format writes, as `"{v}"` would.
func (c *checker) identityString(x *ast.ForStmt, spelled string, v ir.Expr) ir.Expr {
	if t := exprType(v); t != nil && t.Kind == ir.TypeString {
		return v
	}
	sel := &ast.SelectExpr{Pos: x.Pos, Operand: &ast.IdentExpr{Pos: x.Pos, Name: spelled}, Field: "format"}
	return c.inferMethodCallOn(sel, &ast.CallExpr{Pos: x.Pos, Func: sel}, v, false)
}

// implicitIdentity reports whether a value of t is its own identity in a loop:
// a scalar or an enum carrying no payload, which compares alike everywhere and
// formats as itself. A struct is not, though it compares: two values of one
// are equal or not by every field, and a row whose `done` flipped would be
// another row.
func implicitIdentity(t *ir.Type) bool {
	switch t.Kind {
	case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString, ir.TypeUnit:
		return true
	case ir.TypeEnum:
		return ir.PayloadEnum(nil, t) == nil
	}
	return false
}

func (c *checker) checkViewForElse(pos ast.Pos, loop *ir.For, iter *ir.Type) {
	if c.funcDepth > 0 || len(loop.Else) == 0 || iter == nil {
		return
	}
	if ir.EmptyTest(loop, nil) != nil {
		if !ir.Reevaluable(loop.Iter) {
			c.error(pos, "`for … else` in a view body evaluates its iterable a second time to decide whether the else renders, so the head must be free of side effects: bind it to a var and iterate that")
		}
		return
	}
	switch {
	case ir.SeqIntrinsic(loop) != "":
		c.error(pos, "`for … else` over %s needs a literal non-zero step: which comparison says \"empty\" depends on the step's sign, and the else is decided when this compiles", ir.SeqIntrinsic(loop))
	case iter.Kind == ir.TypeInvalid:
		// Reported where the iterable went wrong.
	default:
		c.error(pos, "`for … else` over %s cannot be written in a view body: the else renders when the iterable yields nothing, and a pull sequence reports that only by consuming an element -- iterate a list, a map, or a sngl:seq range", iter)
	}
}

// errorNotCallable reports a call whose callee is neither a function nor a
// castable type. The message distinguishes a cast to a non-castable type from a
// call on an ordinary value, because the fix differs: use the type's literal
// syntax versus call the right thing.
func (c *checker) errorNotCallable(x *ast.CallExpr, callee ir.Expr, t *ir.Type) {
	id, ok := callee.(*ir.Ident)
	if !ok {
		c.error(x.Pos, "%s is not a function", t)
		return
	}
	switch sym := id.Sym.In(c.pkg).(type) {
	case *ir.StructDef:
		// The built-in generics are struct-backed but have no literal form of
		// their own, so the struct-literal hint would be wrong for them.
		if sym.Builtin.IsGeneric() {
			c.error(x.Pos, "cannot cast to %s", t)
			return
		}
		// A handle is C's pointer, which C hands out or a cast function
		// makes; it has no fields a literal could fill either.
		if ct := ir.CTypeOf(t); ct != nil && ir.CStructOf(c.pkg, t) == nil {
			c.error(x.Pos, "cannot convert to %s, a C handle: a handle is made by a cast function, #[c.native(%q, cast)] func f(v T) %s", t, ct.String(), t)
			return
		}
		c.error(x.Pos, "cannot cast to struct %s (use a struct literal: {field = value})", t)
	case *ir.EnumDef:
		c.error(x.Pos, "cannot cast to enum %s (use one of its members)", t)
	case *ir.UnitDef:
		c.error(x.Pos, "cannot cast to unit %s (use a unit literal, e.g. 5%s)", t, t)
	default:
		c.error(x.Pos, "%s is not a function", t)
	}
}

// lookupComponentInScope resolves a bare component name through the scope
// chain, the way every other identifier resolves. Which is also what keeps a
// platform-extension body, checked against the stdlib scope, from picking up a
// same-named user component in place of the platform's blueprint.
func (c *checker) lookupComponentInScope(pos ast.Pos, name string) (ir.Symbol, bool) {
	sym, ok := c.scope.LookupComponent(name)
	if !ok {
		// A name nobody declared is still a node name when a wildcard covers
		// it — an open element set, reached unqualified inside a `platform x
		// { ... }` body, whose scope carries the target package's wildcards.
		// Asked for here rather than in Scope.Lookup because a visual node is
		// the only bare position a wildcard stands in: as an expression the
		// same name is a misspelling. A name the scope declares is not one
		// nobody declared, so a func the package wrote is called rather than
		// rendered as an element of its name.
		if _, declared := c.scope.Lookup(name); declared {
			return nil, false
		}
		sym = c.scopeWildcard(pos, c.scope, name)
		if sym == nil {
			return nil, false
		}
	}
	if _, isComp := sym.(*ir.Component); !isComp {
		return nil, false
	}
	return sym, true
}

// enclosingSlot returns the slot of the component being checked that name
// names. Only the declaring component may insert one, and only in visual
// position — hence the funcDepth guard.
func (c *checker) enclosingSlot(name string) *ir.SlotDecl {
	if c.currentComponent == nil || name == "" || c.funcDepth > 0 {
		return nil
	}
	for _, s := range c.currentComponent.Slots {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// ownerSlot is the slot of that name on owner, or nil. enclosingSlot is the
// same lookup asked of the component being checked; this one is asked later,
// of the component recorded when the check was deferred -- which is why it
// carries no `funcDepth` guard: every caller runs from runTreeChecks, where
// no body is being walked and the depth is zero.
func ownerSlot(owner *ir.Component, name string) *ir.SlotDecl {
	if owner == nil || name == "" {
		return nil
	}
	for _, s := range owner.Slots {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// boundEntry is the component entry a population being checked bound name to,
// or nil. Innermost population first, so a nested one shadows its enclosers.
func (c *checker) boundEntry(name string) *ir.SlotDecl {
	if name == "" || c.funcDepth > 0 {
		return nil
	}
	for _, scope := range slices.Backward(c.entryScopes) {
		if e := scope[name]; e != nil {
			return e
		}
	}
	return nil
}

// checkSlotInsertion checks an insertion point: its arguments, bound against
// the declaration's parameters as a call's are, the populations of the slot's component
// entries, and the fallback block. written is the name the insertion was
// written under, which for an entry is the population's and not the entry's.
func (c *checker) checkSlotInsertion(vn *ast.VisualNode, slot *ir.SlotDecl, written string, entry bool) ir.Stmt {
	// A data slot is a value, inserted only where it is forwarded: into
	// another data slot's population, whose list it is spread into.
	if c.dataPopulation == 0 && c.refuseDataSlotInsertion(vn.Pos, slot) {
		return nil
	}
	inst := &ir.SlotInst{AST: vn, Name: written, Rest: slot.Rest}
	if entry {
		inst.Entry = slot
		if decl := c.entryOrigin[slot]; decl != nil {
			inst.Entry = decl
			if c.entrySpec == nil {
				c.entrySpec = map[*ir.SlotInst]*ir.SlotDecl{}
			}
			c.entrySpec[inst] = slot
		}
	} else {
		inst.Decl = slot
	}
	bound, _ := c.bindArgs(vn.Pos, vn.Args.Args, &ir.FuncSig{Params: slot.Params})
	for _, e := range bound {
		if e != nil {
			inst.Args = append(inst.Args, *e)
		}
	}
	fallback := vn.Block
	fallback.Stmts = nil
	for _, s := range vn.Block.Stmts {
		cd, ok := s.(*ast.ComponentDecl)
		if !ok {
			fallback.Stmts = append(fallback.Stmts, s)
			continue
		}
		e := findEntry(slot, cd.Name)
		switch {
		case cd.Target != nil || strings.IndexByte(cd.Name, '.') > 0:
			c.error(cd.Pos, "a population names a component entry of slot %q, not an override target", written)
		case e == nil:
			c.error(cd.Pos, "slot %q has no component entry %q", written, cd.Name)
		case inst.Slots[cd.Name] != nil:
			c.error(cd.Pos, "entry %q of slot %q is already populated", cd.Name, written)
		default:
			if inst.Slots == nil {
				inst.Slots = map[string]*ir.SlotContent{}
			}
			inst.Slots[cd.Name] = c.checkSlotContent(cd, e, c.currentComponent)
		}
	}
	inst.Children = c.checkBlockIR(&fallback)
	return inst
}

func findEntry(slot *ir.SlotDecl, name string) *ir.SlotDecl {
	for _, e := range slot.Slots {
		if e.Name == name {
			return e
		}
	}
	return nil
}

func findSlot(comp *ir.Component, name string) *ir.SlotDecl {
	if comp == nil {
		return nil
	}
	for _, s := range comp.Slots {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// checkSlotPopulations pulls the `component name(bindings) { … }` entries out
// of a call site's block, returning them by name and the block with them
// removed -- what is left are the ordinary children. A component declaration
// directly in a child node's block *is* a population; the same form at the root
// of a component body is a nested declaration, and that position is pass1's.
func (c *checker) checkSlotPopulations(vn *ast.VisualNode, comp *ir.Component) (map[string]*ir.SlotContent, ast.StmtBlock) {
	rest := vn.Block
	rest.Stmts = nil
	var content map[string]*ir.SlotContent
	for _, s := range vn.Block.Stmts {
		cd, ok := s.(*ast.ComponentDecl)
		if !ok {
			rest.Stmts = append(rest.Stmts, s)
			continue
		}
		if comp == nil {
			// A platform element declares no slots, so there is nothing here
			// for a population to name.
			c.error(cd.Pos, "%s declares no slots to populate", visualNodeTarget(vn))
			continue
		}
		if cd.Target != nil || strings.IndexByte(cd.Name, '.') > 0 {
			c.error(cd.Pos, "a population names a slot of %s, not an override target", comp.Name)
			continue
		}
		decl := findSlot(comp, cd.Name)
		if decl == nil {
			c.error(cd.Pos, "component %s has no slot %q", comp.Name, cd.Name)
			continue
		}
		if _, dup := content[cd.Name]; dup {
			c.error(cd.Pos, "slot %q is already populated on component %s", cd.Name, comp.Name)
			continue
		}
		if content == nil {
			content = map[string]*ir.SlotContent{}
		}
		content[cd.Name] = c.checkSlotContent(cd, decl, comp)
	}
	if comp == nil {
		return nil, rest
	}
	if r := comp.RestSlot(); r != nil && content[r.Name] != nil && len(rest.Stmts) > 0 {
		c.error(vn.Pos, "slot %q is populated by name and by the children written bare on component %s", r.Name, comp.Name)
	}
	return content, rest
}

// checkSlotContent checks one population. The bound names are the caller's own,
// matched by position against the declaration's types, and are ordinary
// block-scoped bindings.
func (c *checker) checkSlotContent(cd *ast.ComponentDecl, decl *ir.SlotDecl, owner *ir.Component) *ir.SlotContent {
	// A population binds by position and may leave trailing parameters
	// unbound, as a handler may: `component failed { … }` ignores the error
	// the boundary hands it. Binding more than the slot passes is the error.
	params := cd.Props.Props
	if len(params) > decl.Arity() {
		c.error(cd.Pos, "slot %q binds %d parameter(s), but declares %d", cd.Name, len(params), decl.Arity())
	}
	if cd.ChildrenType != nil {
		c.error(cd.Pos, "slot %q: a population names no family; what it accepts is the declaration's", cd.Name)
	}
	sc := &ir.SlotContent{}
	var entries map[string]*ir.SlotDecl
	c.pushScope()
	for i, a := range params {
		c.refuseConstParams([]ast.Param{a}, "a slot population's")
		if a.Default != nil {
			c.error(a.Pos, "slot %q: parameter %q takes no default value; the insertion supplies it", cd.Name, a.Name)
		}
		if e, _ := decl.EntryAt(i); e != nil && i < decl.Arity() {
			if a.Type != nil {
				c.error(a.Pos, "slot %q: %q binds the component entry %q, which is inserted rather than typed, so it takes no type", cd.Name, a.Name, e.Name)
			}
			if entries == nil {
				entries = map[string]*ir.SlotDecl{}
			}
			entries[a.Name] = e
			continue
		}
		var want *ir.Type
		if _, v := decl.EntryAt(i); i < decl.Arity() && v < len(decl.Params) {
			want = decl.Params[v].Type
		}
		what := bindParamWhat(a.Name, "slot "+strconv.Quote(cd.Name))
		p := &ir.Param{Name: a.Name, Type: c.bindParamType(a.Type, want, what)}
		c.declare(a.Pos, p)
		sc.Params = append(sc.Params, p)
	}
	c.entryScopes = append(c.entryScopes, entries)
	// A population is a scope of its own, as a component's body is: the ids
	// its nodes declare are hoisted there, a node's children included, so a
	// sibling reads one written inside a vbox or a canvas. Checked as a plain
	// block, only a node's own `#id` at the top was bound. The names it binds
	// are its head, which an id gives way to as a loop's variables do.
	var bound []string
	for _, a := range params {
		bound = append(bound, a.Name)
	}
	sc.Body = c.checkScopeBlockIR(&cd.Body, bound...)
	c.entryScopes = c.entryScopes[:len(c.entryScopes)-1]
	c.popScope()
	c.checkSlotArity(cd.Pos, decl, sc.Body, "slot \""+cd.Name+"\"")
	written, at := c.currentComponent, cd.Pos
	c.deferFamilyCheck(func() {
		c.checkFamilyMembership(written, at, sc.Body, slotWant(owner, decl, sc.Body), "in slot \""+cd.Name+"\"")
	})
	return sc
}

// childrenTypeFor is the children contract a rest slot stands for, in the shape
// the existing arity checks read.
func (c *checker) childrenTypeFor(slot *ir.SlotDecl) *ir.Type {
	elem := slot.Content
	if elem == nil {
		elem = &ir.Type{Kind: ir.TypeComponent}
	}
	switch slot.Card {
	case ir.SlotOne:
		return elem
	case ir.SlotOptional:
		return ir.OptionOf(elem)
	}
	return c.listOf(elem)
}

func (c *checker) checkSlotArity(pos ast.Pos, slot *ir.SlotDecl, body []ir.Stmt, what string) {
	if lo, hi := c.renderedRange(c.currentComponent, body); !fitsCard(slot.Card, lo, hi) {
		switch slot.Card {
		case ir.SlotOne:
			c.error(pos, "%s takes exactly one node, and this renders %s", what, rangeWords(lo, hi))
		case ir.SlotOptional:
			c.error(pos, "%s takes at most one node, and this renders %s", what, rangeWords(lo, hi))
		}
	}
}

// rangeWords spells a renderedRange for a diagnostic.
func rangeWords(lo, hi int) string {
	switch {
	case hi == unbounded:
		return fmt.Sprintf("%d or more", lo)
	case lo == hi:
		return strconv.Itoa(lo)
	}
	return fmt.Sprintf("%d to %d", lo, hi)
}

// slotFamily is the segmented tree a slot accepts, or nil where nothing pins one
// — a tree-less owner's bare slot, or a tree parameter no call site has bound.
//
// owner is the component the slot is declared on: a slot naming no tree accepts
// the owner's.
func slotFamily(owner *ir.Component, slot *ir.SlotDecl) *ir.Component {
	if slot == nil {
		return nil
	}
	if slot.Content == nil {
		if owner == nil {
			return nil
		}
		return owner.Family.Raw
	}
	return ir.TypeFamily(nil, slot.Content)
}

// slotWant is the tree one population of a slot is held to: what the
// declaration names, or -- for a slot typed by the tree parameter its owner
// returns -- what the content supplied here turns out to be.
//
// owner is the specialization the call site produced, so a parameter a prop
// pinned is already substituted and only an unpinned one reaches the second
// case.
func slotWant(owner *ir.Component, slot *ir.SlotDecl, content []ir.Stmt) *ir.Component {
	if sd := slotFamily(owner, slot); sd != nil {
		return sd
	}
	if owner == nil || owner.FamilyParam == nil || slot == nil || !slot.Content.Equal(owner.FamilyParam) {
		return nil
	}
	return childrenFamily(content)
}

// childrenFamily is the tree the nodes written in a block belong to, for a slot
// whose content type is the component's own tree parameter. Nothing at the
// call site names a type argument, so the children are what binds it: the
// first one that belongs to a family says which, and checkTreeMembership then
// holds the rest to it.
//
// An empty body binds nothing and is left unbound. There is no content to
// check, and a default would have to name a family the wrapper has no reason
// to prefer.
//
// treeTransparent's *binding* blocks, which is every block but a boundary's
// fallback: that one stands where the content stood and is held to the
// content's answer rather than supplying one.
func childrenFamily(content []ir.Stmt) *ir.Component {
	for _, st := range content {
		if _, binds, ok := familyTransparent(st); ok {
			for _, b := range binds {
				if sd := childrenFamily(b); sd != nil {
					return sd
				}
			}
			continue
		}
		if ni, ok := st.(*ir.NodeInst); ok && ni.Component.Raw != nil && ni.Component.Raw.Family.Raw != nil {
			return ni.Component.Raw.Family.Raw
		}
	}
	return nil
}

// stmtPos is a statement's position, or nil for a synthesized node that has no
// AST to take one from.
func stmtPos(s ast.Stmt) *ast.Pos {
	if s == nil {
		return nil
	}
	return s.StmtPos()
}

// checkFamilyMembership holds every supplied node to the tree the position
// accepts. Compared by declaration, so two packages each declaring a tree of
// the same name are two trees.
//
// owner is the component the content was written in, and is passed rather than
// read from the checker because the call is deferred: every one of these runs
// after the last body has been checked, so that a family read off a body is
// settled before anything is held to it.
//
// A node reports its family or it reports none, and only a *different* family
// is the error. Belonging to none is a claim a declaration makes with
// #[tree.none], and it is honored everywhere: an effect goes in a canvas as
// readily as in a layout. The compiler's own constructs -- an error boundary,
// a context override -- say the same thing by not being a node instance at
// all, and each holds its own children to a family of their own.
func (c *checker) checkFamilyMembership(owner *ir.Component, pos ast.Pos, content []ir.Stmt, want *ir.Component, where string) {
	if want == nil {
		return
	}
	for _, st := range content {
		// Not a node in the tree, but how the nodes under it got there -- so
		// the rule applies to its blocks. Reading only the direct children is
		// what rejected a canvas whose shapes come from a list. A boundary is
		// the subtle one: its own check binds T off its content, and reaching
		// through it here is what holds that T to the family this position
		// accepts.
		if blocks, _, ok := familyTransparent(st); ok {
			for _, b := range blocks {
				c.checkFamilyMembership(owner, pos, b, want, where)
			}
			continue
		}
		switch s := st.(type) {
		// A slot insertion is a position rather than a node: what lands there
		// is whatever the caller supplies, so the slot's own tree is what has
		// to match, and the population is where the content is checked.
		case *ir.SlotInst:
			got := c.insertedFamily(owner, s)
			// The fallback stands where the content would have, so it is
			// held to the slot's family rather than the position's: an
			// insertion renders one family whichever of the two it shows.
			// Crossing lifts the position's check, never that one.
			if len(s.Children) > 0 {
				hold := got
				if hold == nil {
					hold = want
				}
				c.checkFamilyMembership(owner, pos, s.Children, hold, "in the fallback of the slot "+s.Name)
			}
			if s.Crosses {
				continue
			}
			if got != nil && got != want {
				c.error(pos, "expected %s component %s, got the %s slot %s", want.Name, where, got.Name, s.Name)
			}
		// A window is the checker's own IR rather than a NodeInst, so it
		// carries the declaration it instantiates separately -- the arm below
		// reads the same two fields off the same kind of pointer, and the two
		// collapse when a window becomes a marked NodeInst.
		case *ir.NodeInst:
			if s.Crosses || s.Component.In(c.pkg) == nil || s.Component.In(c.pkg).Family.In(c.pkg) == nil || s.Component.In(c.pkg).Family.In(c.pkg) == want {
				continue
			}
			// The offending child is a better place to point than the position
			// that hosts it.
			at := pos
			if sp := stmtPos(s.AST); sp != nil {
				at = *sp
			}
			c.error(at, "expected %s component %s, got %s", want.Name, where, s.Component.In(c.pkg).DisplayName())
		}
	}
}

// insertedFamily is the family a slot insertion puts where it stands: the slot's
// own, read off the declaration the insertion names.
func (c *checker) insertedFamily(owner *ir.Component, s *ir.SlotInst) *ir.Component {
	decl := c.entrySpec[s]
	if decl == nil {
		decl = s.Entry
	}
	if decl == nil {
		decl = ownerSlot(owner, s.Name)
	}
	return slotFamily(owner, decl)
}

// errorEventName spells the payload type for a diagnostic, falling back to the
// word when the boundary declaration is out of reach -- a check with no
// library loaded still has to say something.
func errorEventName(t *ir.Type) string {
	if t == nil {
		return "error"
	}
	return t.String()
}

// refuseNodePropAssign reports an imperative write to a node's one-way prop,
// through its handle or through a parameter the handle was passed to.
//
// A prop is declarative: `ui.text(value=greeting)` says what the node shows
// for as long as it is rendered, and reactivity re-evaluates it when
// `greeting` changes. Writing `label.value = "bye"` puts a second source of
// truth beside that one, which the next render of the first overwrites -- so
// the program that looks like it worked is the program whose write is silently
// undone. Changing the state the prop reads is the way to say it, and it is
// the only way that survives a re-render.
//
// So the answer is the same on every target and does not wait for one. It used
// to be neither: the write type-checked, and what became of it was whatever
// each backend made of a field it had never been told about -- `label.Value`
// on fyne, against a `widget.Label` that spells it `Text`, and with no
// receiver at all; on html an assignment the platform dropped without a word
// once the reference reached it.
//
// What a *lowering* writes is untouched. passReactivity and passDeclarative
// emit `__n0.text = expr` by the hundred, and those are how a prop reaches the
// host; they are built after this check and never meet it.
func (c *checker) refuseNodePropAssign(target ir.Expr, pos ast.Pos, verb string) {
	sel, ok := target.(*ir.Select)
	if !ok {
		return
	}
	id, ok := sel.Operand.(*ir.Ident)
	if !ok {
		return
	}
	var typ *ir.Type
	switch sym := id.Sym.In(c.pkg).(type) {
	case *ir.Var:
		if !sym.NodeHandle {
			return
		}
		// A handle a lowering pass made is exempt, because the rule is about
		// what a *program* may write: passReactivity and passDeclarative emit
		// `__n0.value = expr` by the hundred, and that is how a prop reaches
		// the host at all.
		//
		// Config.Lowered is the same exemption for a document *printed* from
		// that IR and checked again. The flag is lost in the text -- `text
		// #__n0(…)` re-parses as an ordinary node with an ordinary id -- so the
		// caller that lowered it says so instead.
		if sym.Synthesized || c.cfg.Lowered {
			return
		}
		typ = sym.Type
	case *ir.Param:
		// A handle passed on: `func window.open(w window)` writes the
		// instance's prop through the receiver it is handed. A test's own
		// instance is the exception: the test is its call site, and setting
		// a prop is how it says what the call site wrote.
		if f := c.currentFunc; f != nil && f.IsTest {
			return
		}
		typ = sym.Type
	default:
		return
	}
	comp := handleComponent(typ)
	if comp == nil {
		return
	}
	// A two-way prop is already a cell the host writes -- a checkbox reports
	// its clicks through it -- so a write from the program is one more writer
	// of that cell and lands where the host's report does: the var the call
	// site bound, or the instance's own (passHandleParams, passImplicitState).
	//
	// What is not a prop -- a test's `c.count = 1` writes the component's
	// own var -- is not this rule's.
	if p := comp.PropNamed(sel.Field); p == nil || p.TwoWay() {
		return
	}
	c.error(pos, "cannot %s %s.%s: a node's one-way prop is what the tree says it is, not a cell to write; change the state it reads instead",
		verb, id.Name, sel.Field)
}

// handleComponent is the component a handle's type names, nil for any other
// type.
func handleComponent(t *ir.Type) *ir.Component {
	if t == nil || (t.Kind != ir.TypeComponent && t.Kind != ir.TypeInstance) {
		return nil
	}
	comp, _ := t.Decl.Raw.(*ir.Component)
	return comp
}

// handleOwner is the component whose instance e is, nil for anything else.
func handleOwner(e ir.Expr) *ir.Component {
	if e == nil {
		return nil
	}
	t := e.ExprType()
	if t == nil || t.Kind != ir.TypeComponent {
		return nil
	}
	comp, _ := t.Decl.Raw.(*ir.Component)
	return comp
}

// refuseAmbiguousReach reports a read of a node through an instance, `c.x` or
// `c.card.x`, where the instance's component renders more than one node named
// x: one in a slot population and another beside it, say. Each is legal where
// it is written -- a population is a scope of its own -- but every target
// reaches a node from outside the component by the id it renders, which is
// then two nodes, and the read cannot say which it means.
func (c *checker) refuseAmbiguousReach(x *ast.SelectExpr, comp *ir.Component, id string) {
	if comp == nil || comp.AST == nil {
		return
	}
	var at []ast.Pos
	var walk func(stmts []ast.Stmt)
	walk = func(stmts []ast.Stmt) {
		for _, ref := range collectElementRefIDs(stmts) {
			if ref.name == id {
				at = append(at, ref.pos)
			}
		}
		// The populations collectElementRefIDs leaves to their own scope.
		var pops func(stmts []ast.Stmt)
		pops = func(stmts []ast.Stmt) {
			for _, s := range stmts {
				switch n := s.(type) {
				case *ast.VisualNode:
					for _, inner := range n.Block.Stmts {
						if cd, ok := inner.(*ast.ComponentDecl); ok {
							walk(cd.Body.Stmts)
						}
					}
					pops(n.Block.Stmts)
				default:
					for _, b := range ast.BranchBlocks(n) {
						pops(b.Stmts)
					}
				}
			}
		}
		pops(stmts)
	}
	walk(comp.AST.Body.Stmts)
	if len(at) > 1 {
		c.error(x.Pos, "#%s names %d nodes %s renders (at %s and %s): each is legal in its own scope, but a read from outside reaches a node by the id it renders and cannot say which; give one another name",
			id, len(at), comp.Name, at[0], at[1])
	}
}

// forwardedName names parameter i of a handler that binds none of its own.
func forwardedName(i int) string { return fmt.Sprintf("__fwd%d", i) }

// handlerByName is the handler `name=fn` gives comp's event evt: one calling
// fn with everything the event passes. fn takes exactly that; only the
// `@name { … }` form may leave parameters out. nil where fn is null, or was
// refused.
func (c *checker) handlerByName(comp *ir.Component, evt *ir.Prop, arg ast.Arg) *ir.Func {
	pos := *arg.Value.ExprPos()
	id, isIdent := arg.Value.(*ast.IdentExpr)
	if isIdent && id.Name == "null" {
		return nil
	}
	if isIdent && c.currentComponent != nil {
		if own := c.currentComponent.EventNamed(id.Name); own != nil {
			if !c.sameParams(own.Params(), evt.Params()) {
				c.error(pos, "cannot use %s as %s for event %q%s; write a handler that passes what it takes, @%s(…) { %s(…) }",
					own.Type, evt.Type, evt.Name, onComponent(comp), evt.Name, own.Name)
				return nil
			}
			fn, emit := &ir.Func{}, ir.Raise(propParam(own))
			fn.Block = []ir.Stmt{emit}
			// A primitive's handler is the host callback itself, which hands
			// the event what it reports.
			if !comp.Primitive() {
				for i, p := range evt.Params() {
					param := &ir.Param{Name: forwardedName(i), Type: p.Type}
					fn.Params = append(fn.Params, param)
					emit.Call.Args = append(emit.Call.Args, ir.CallArg{Value: &ir.Ident{Name: param.Name, Type: param.Type, Sym: ir.SymRef(param)}})
				}
			}
			return fn
		}
	}
	mismatched := false
	fv := c.checkExprAs(arg.Value, evt.Type, slot{later: true, mismatch: func(want, got string) string {
		mismatched = true
		return fmt.Sprintf("cannot use %s as %s for event %q%s", got, want, evt.Name, onComponent(comp))
	}})
	if t := exprType(fv); mismatched || t == nil || t.Kind != ir.TypeFunc {
		return nil
	}
	if lam, ok := fv.(*ir.Lambda); ok {
		return lam.Func
	}
	switch arg.Value.(type) {
	case *ast.IdentExpr, *ast.SelectExpr:
	default:
		// The handler evaluates what it names each time it runs.
		c.error(pos, "event %q takes a function by name or a handler, @%s { … }", evt.Name, evt.Name)
		return nil
	}
	fn := &ir.Func{}
	call := &ast.CallExpr{Pos: pos, Func: arg.Value}
	c.pushScope()
	defer c.popScope()
	for i, p := range evt.Params() {
		param := &ir.Param{Name: forwardedName(i), Type: p.Type}
		fn.Params = append(fn.Params, param)
		c.declare(pos, param)
		call.Args.Args = append(call.Args.Args, ast.Arg{Value: &ast.IdentExpr{Pos: pos, Name: param.Name}})
	}
	restore := c.enterFuncBody()
	defer restore()
	fn.Block = c.checkBlockIR(&ast.StmtBlock{Pos: pos, Stmts: []ast.Stmt{&ast.CallStmt{Pos: pos, Call: call}}})
	return fn
}

// sameParams reports whether a function of parameters to may stand where one
// of parameters from is called.
func (c *checker) sameParams(to, from []*ir.Param) bool {
	return slices.EqualFunc(to, from, func(t, f *ir.Param) bool {
		return t.Type == nil || f.Type == nil || f.Type.IsAssignableTo(t.Type)
	})
}

// symbolKind is what a declaration is, as a diagnostic names it.
func symbolKind(sym ir.Symbol) string {
	switch s := sym.(type) {
	case *ir.Func:
		return "func"
	case *ir.Component:
		return "component"
	case *ir.Param:
		return "parameter"
	case *ir.Var:
		if s.IsConst {
			return "const"
		}
		return "var"
	}
	return "declaration"
}

// namesComponent reports whether e is a component's own name, bare or
// qualified, rather than a value of its type.
func namesComponent(e ir.Expr) bool {
	id, ok := e.(*ir.Ident)
	if !ok {
		return false
	}
	_, ok = id.Sym.Raw.(*ir.Component)
	return ok
}
