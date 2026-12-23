package lower

import (
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passSettle answers the tests a splice decided before reactivity reads what
// each prop turns on. A call site's `quiet=true` leaves the spliced body
// holding `true ? "quiet" : "heard{hits}"`, which the optimizer folds once
// lowering is over: read here as written, it made the text a subscriber of
// hits, and html, whose text is a constant by then and so has no id, wrote it
// through a name nothing declared -- the click threw, and every update after
// it was lost.
var passSettle = pass{
	name:    "Settle",
	enabled: passReactivity.enabled,
	apply: func(pkg *ir.Package, _ Features, _ Options) error {
		if err := ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) { return settled(pkg, e), nil }); err != nil {
			return err
		}
		ir.RewriteBlocks(pkg, func(list []ir.Stmt) []ir.Stmt {
			var out []ir.Stmt
			for i, s := range list {
				n, ok := s.(*ir.If)
				if !ok {
					if out != nil {
						out = append(out, s)
					}
					continue
				}
				taken, decided := decidedBranch(n)
				// A test may ask whether a node the branch not taken names is
				// there, `c.p.w == null`, which the id it holds answers.
				decided = decided && len(nodeHandlesIn(n)) == len(nodeHandlesIn(taken))
				if decided && out == nil {
					out = append(make([]ir.Stmt, 0, len(list)), list[:i]...)
				}
				switch {
				case decided:
					out = append(out, taken...)
				case out != nil:
					out = append(out, s)
				}
			}
			if out == nil {
				return list
			}
			return out
		})
		return nil
	},
}

// nodeHandlesIn is every node named by a `#id` in root.
func nodeHandlesIn(root any) map[*ir.Var]*ir.NodeInst {
	out := map[*ir.Var]*ir.NodeInst{}
	_ = ir.Walk(root, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok && inst.Handle != nil {
			out[inst.Handle] = inst
		}
		return nil
	})
	return out
}

// settled is e where a bool literal, or a comparison with null whose answer
// its operand holds, decides it, and otherwise e, its tests settled.
func settled(pkg *ir.Package, e ir.Expr) ir.Expr {
	switch x := e.(type) {
	case *ir.Ternary:
		x.Cond = settled(pkg, x.Cond)
		if b, ok := BoolLiteral(x.Cond); ok {
			if b {
				return settled(pkg, x.Then)
			}
			return settled(pkg, x.Else)
		}
	case *ir.Unary:
		if x.Op != ast.UnaryNot {
			return e
		}
		x.Operand = settled(pkg, x.Operand)
		if b, ok := BoolLiteral(x.Operand); ok {
			return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(!b)}
		}
	case *ir.Binary:
		x.Left, x.Right = settled(pkg, x.Left), settled(pkg, x.Right)
		if answer := SettledTest(pkg, x); answer != nil {
			return answer
		}
	}
	return e
}

// SettledTest is what x comes to where one operand decides it: a comparison
// with null of what is never null, or is null, and `&&` or `||` beside a bool
// literal. nil where neither does.
func SettledTest(pkg *ir.Package, x *ir.Binary) ir.Expr {
	if lit := settledNullTest(pkg, x); lit != nil {
		return lit
	}
	return settledLogic(pkg, x)
}

// PutsValueInOption reports whether conv is a value being placed into an
// option -- which is to say that what comes out of it is not null.
//
// Deliberately wider than ir.IsOptionWrap, which is the promotion of a bare T
// into option[T] and nothing else: an argument crossing two coercions at once
// arrives as the single conversion `option[float](2)`, an int operand under a
// float option, and that is a value in an option too.
func PutsValueInOption(conv *ir.Conversion) bool {
	if conv == nil || conv.Type == nil || conv.Type.Kind != ir.TypeOption || conv.Operand == nil {
		return false
	}
	src := conv.Operand.ExprType()
	if src == nil {
		return false
	}
	return src.Kind != ir.TypeNull && src.Kind != ir.TypeOption
}

// settledNullTest folds `x != null` and `x == null` where the type of x says
// the answer: everything in SNGL is non-nullable but `option[T]` and the
// `null` literal itself.
//
// The test is written by whoever declared the option and answered by whoever
// filled it in, and for a component prop those are two different authors. A
// platform override asks `if value != null`; a call site that supplied a value
// has had its argument wrapped by the checker, so after inlining what is left
// is a float compared against null. Unfolded, every determinate `progress` on
// android emitted a dead branch around the live one, a `!!` on a literal, and
// an unreachable arm whose type the host then had to agree with.
func settledNullTest(pkg *ir.Package, x *ir.Binary) *ir.Literal {
	if x.Op != ast.BinEq && x.Op != ast.BinNeq {
		return nil
	}
	var other ir.Expr
	switch {
	case ir.IsNull(x.Left) && ir.IsNull(x.Right):
		// null against null: no operand type to read, the literals decide.
		return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(x.Op == ast.BinEq)}
	case ir.IsNull(x.Right):
		other = x.Left
	case ir.IsNull(x.Left):
		other = x.Right
	default:
		return nil
	}
	// A value written where an option was declared reaches here as the
	// conversion the checker inserted, whose *type* is the option. What it
	// holds is the operand, and that is the half the test is about.
	for {
		conv, ok := other.(*ir.Conversion)
		if !ok || !PutsValueInOption(conv) {
			break
		}
		other = conv.Operand
	}
	if conv, ok := other.(*ir.Conversion); ok && ir.IsNullToFuncConv(conv) {
		return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(x.Op == ast.BinEq)}
	}
	if !namesFunction(pkg, other) && (!alwaysPresent(pkg, other.ExprType()) || !Droppable(pkg, other)) {
		return nil
	}
	return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(x.Op == ast.BinNeq)}
}

// namesFunction reports whether e, of a function type, which holds null, is a
// function all the same: a literal, or a declaration's name. Dropping either
// runs none of its body.
func namesFunction(pkg *ir.Package, e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Lambda:
		return true
	case *ir.Ident:
		_, ok := x.Sym.In(pkg).(*ir.Func)
		return ok
	}
	return false
}

// settledLogic answers `&&` and `||` where one operand folded to a bool and
// the other did not: a literal that cannot decide the answer leaves the other
// operand as the whole of it (`x && true` is `x`), and one that decides it is
// the answer, provided what it replaces is never evaluated or is Droppable --
// `false && x` never reads x, `x && false` does.
func settledLogic(pkg *ir.Package, x *ir.Binary) ir.Expr {
	var decides bool
	switch x.Op {
	case ast.BinAnd:
		decides = false
	case ast.BinOr:
		decides = true
	default:
		return nil
	}
	if b, ok := BoolLiteral(x.Left); ok {
		if b == decides {
			return x.Left
		}
		return x.Right
	}
	if b, ok := BoolLiteral(x.Right); ok {
		if b != decides {
			return x.Left
		}
		if Droppable(pkg, x.Left) {
			return x.Right
		}
	}
	return nil
}

// BoolLiteral is the bool e is written as, and whether it is one.
func BoolLiteral(e ir.Expr) (bool, bool) {
	lit, ok := e.(*ir.Literal)
	if !ok || lit.Type == nil || lit.Type.Kind != ir.TypeBool {
		return false, false
	}
	b, err := strconv.ParseBool(lit.Value)
	return b, err == nil
}

// alwaysPresent reports whether a value of t is necessarily there, so that
// comparing one against null has an answer the type already holds.
//
// An allowlist, and that direction is the point: the kinds that *can* be
// absent are not a closed set -- `option` and a func null converts to,
// but also an unbound type parameter, a foreign handle that is a host pointer,
// and a `remote` still in flight. Listed the other way round, each new kind
// would join the fold by default and be wrong there in silence.
func alwaysPresent(pkg *ir.Package, t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString,
		ir.TypeUnit, ir.TypeEnum, ir.TypeList, ir.TypeMap:
		return true
	case ir.TypeStruct:
		// A host type declaring no fields is what the host holds it as, a
		// pointer more often than not: gtk4's Widget is a GtkWidget*, and a
		// test's `c.w == null` of a node the program never built folded to
		// false.
		sd, _ := t.Decl.In(pkg).(*ir.StructDef)
		return sd == nil || sd.Foreign.Path == "" || len(sd.Fields) > 0
	}
	return false
}

// Droppable reports whether evaluating e can be skipped without losing
// anything. Every other fold in this file replaces an expression with what
// evaluating it produced; this one replaces it with an answer read off its
// *type*, so the operand goes unevaluated and a call inside it would never
// run.
func Droppable(pkg *ir.Package, e ir.Expr) bool {
	ok := true
	_ = ir.WalkExprs(e, func(sub ir.Expr) error {
		call, isCall := sub.(*ir.Call)
		if !isCall {
			return nil
		}
		if call.Func.In(pkg) == nil || call.Func.In(pkg).Purity != ir.PurityPure || call.ErrorMode != ir.ErrorNone {
			ok = false
		}
		return nil
	})
	return ok
}
