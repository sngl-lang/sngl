package optimize

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// fact is what is known of a value without running the program: each constant
// it may be, sorted and joined by newlines, or nothing where it may be
// anything.
type fact string

const (
	factNone  fact = ""
	factNull  fact = "null"
	factTrue  fact = "true"
	factFalse fact = "false"
)

const maxFacts = 40

func boolFact(b bool) fact {
	if b {
		return factTrue
	}
	return factFalse
}

func (f fact) each() []string {
	if f == factNone {
		return nil
	}
	return strings.Split(string(f), "\n")
}

func (f fact) several() bool { return strings.Contains(string(f), "\n") }

func (f fact) or(g fact) fact {
	switch {
	case f == factNone || g == factNone:
		return factNone
	case f == g:
		return f
	}
	all := append(f.each(), g.each()...)
	slices.Sort(all)
	all = slices.Compact(all)
	if len(all) > maxFacts {
		return factNone
	}
	return fact(strings.Join(all, "\n"))
}

func (f fact) not() fact {
	switch f {
	case factTrue:
		return factFalse
	case factFalse:
		return factTrue
	}
	return factNone
}

// mapped is f with each of its numbers replaced, where all of them are.
func (f fact) mapped(to func(v float64, tag string) fact) fact {
	var out fact
	for i, one := range f.each() {
		v, tag, ok := factNumber(one)
		if !ok {
			return factNone
		}
		n := to(v, tag)
		if i > 0 {
			n = n.or(out)
		}
		if out = n; out == factNone {
			return factNone
		}
	}
	return out
}

func (f fact) negated() fact {
	return f.mapped(func(v float64, tag string) fact { return numberFact(tag, -v) })
}

func (f fact) converted(t *ir.Type) fact {
	switch {
	case t == nil:
	case t.Kind == ir.TypeInt && t.Bits == 0:
		return f.mapped(func(v float64, _ string) fact { return numberFact("i", math.Trunc(v)) })
	case t.Kind == ir.TypeFloat && t.Bits == 0:
		return f.mapped(func(v float64, _ string) fact { return numberFact("f", v) })
	}
	return factNone
}

// computed is nothing where either side may be more than one constant: a
// counter would otherwise be read once more for each value it counts to.
func (f fact) computed(op ast.BinaryOp, g fact) fact {
	if f.several() || g.several() {
		return factNone
	}
	return f.mapped(func(x float64, tag string) fact {
		return g.mapped(func(y float64, other string) fact {
			switch {
			case tag != other:
				return factNone
			case op == ast.BinAdd:
				return numberFact(tag, x+y)
			case op == ast.BinSub:
				return numberFact(tag, x-y)
			}
			return numberFact(tag, x*y)
		})
	})
}

// numberFact is nothing for a number a host's int or float could hold
// otherwise than a float64 does.
func numberFact(tag string, v float64) fact {
	if math.Abs(v) > 1<<31 || math.IsNaN(v) {
		return factNone
	}
	if v == 0 {
		v = 0
	}
	return fact(tag + strconv.FormatFloat(v, 'g', -1, 64))
}

func factNumber(one string) (v float64, tag string, ok bool) {
	if one == "" || one[0] != 'i' && one[0] != 'f' {
		return 0, "", false
	}
	v, err := strconv.ParseFloat(one[1:], 64)
	return v, one[:1], err == nil
}

// compared is what `f op g` comes to where every pair of the constants the
// two may be answers alike.
func (f fact) compared(op ast.BinaryOp, g fact) fact {
	if f == factNone || g == factNone {
		return factNone
	}
	var out fact
	for a := range strings.SplitSeq(string(f), "\n") {
		for b := range strings.SplitSeq(string(g), "\n") {
			one := comparedOne(op, a, b)
			if one == factNone || out != factNone && out != one {
				return factNone
			}
			out = one
		}
	}
	return out
}

func comparedOne(op ast.BinaryOp, a, b string) fact {
	x, tag, num := factNumber(a)
	y, other, also := factNumber(b)
	if num != also || tag != other {
		return factNone
	}
	order := cmp.Compare(x, y)
	if !num {
		if (a[0] == '"') != (b[0] == '"') || (a == string(factNull)) != (b == string(factNull)) {
			return factNone
		}
		order = cmp.Compare(a, b)
	}
	switch op {
	case ast.BinEq:
		return boolFact(order == 0)
	case ast.BinNeq:
		return boolFact(order != 0)
	}
	if !num {
		return factNone
	}
	switch op {
	case ast.BinLt:
		return boolFact(order < 0)
	case ast.BinLte:
		return boolFact(order <= 0)
	case ast.BinGt:
		return boolFact(order > 0)
	case ast.BinGte:
		return boolFact(order >= 0)
	}
	return factNone
}

func literalFact(x *ir.Literal) fact {
	if x.Type == nil {
		return factNone
	}
	switch x.Type.Kind {
	case ir.TypeBool:
		if v, err := strconv.ParseBool(x.Value); err == nil {
			return boolFact(v)
		}
	case ir.TypeInt:
		if v, err := strconv.ParseInt(x.Value, 0, 53); err == nil {
			return numberFact("i", float64(v))
		}
	case ir.TypeFloat:
		if v, err := strconv.ParseFloat(x.Value, 64); err == nil {
			return numberFact("f", v)
		}
	case ir.TypeString:
		if len(x.Value) < 64 {
			return fact(strconv.Quote(x.Value))
		}
	}
	return factNone
}

// zeroFact is what a host fills a field of t in with where nothing says.
func zeroFact(t *ir.Type) fact {
	if t == nil {
		return factNone
	}
	switch t.Kind {
	case ir.TypeBool:
		return factFalse
	case ir.TypeInt:
		return numberFact("i", 0)
	case ir.TypeFloat:
		return numberFact("f", 0)
	case ir.TypeString:
		return `""`
	}
	return factNone
}

type fieldKey struct {
	def  *ast.StructDef
	name string
}

// stored is every constant the statements read so far put in the fields of a
// platform's own structs and hand its functions' parameters.
type stored struct {
	fields map[fieldKey]fact
	params map[*ir.Param]fact
	// made is the structs something other than SNGL builds a value of, and
	// loose the functions something other than a call reaches.
	made  map[*ast.StructDef]bool
	loose map[*ir.Func]bool
	grew  bool
}

func newStored() *stored {
	return &stored{
		fields: map[fieldKey]fact{},
		params: map[*ir.Param]fact{},
		made:   map[*ast.StructDef]bool{},
		loose:  map[*ir.Func]bool{},
	}
}

// tracked is the struct of a platform's t is a value of, a reference to or an
// option of, or nil. A program's own is not tracked: a decoder, a macro or a
// host may build one.
func (h *heldTypes) tracked(t *ir.Type) *ir.StructDef {
	for t != nil && (t.Kind == ir.TypeOption || t.Kind == ir.TypeRef) && len(t.Elems) == 1 {
		t = t.Elems[0]
	}
	if t == nil {
		return nil
	}
	sd, ok := t.Decl.In(h.pkg).(*ir.StructDef)
	if !ok || sd == nil || sd.AST == nil || sd.Intrinsic != "" || sd.Foreign.Path != "" ||
		!strings.HasPrefix(sd.PkgPath(), "sngl:platform/") {
		return nil
	}
	return sd
}

func (h *heldTypes) field(t *ir.Type, name string) fact {
	sd := h.tracked(t)
	if sd == nil {
		return factNone
	}
	f := ir.FieldNamed(sd.Fields, name)
	if f == nil || zeroFact(f.Type) == factNone {
		return factNone
	}
	h.reads = true
	if h.stored.made[sd.AST] {
		return factNone
	}
	if got, ok := h.stored.fields[fieldKey{sd.AST, name}]; ok {
		return got
	}
	return h.initial(t, f)
}

func (h *heldTypes) initial(t *ir.Type, f *ir.StructField) fact {
	zero := zeroFact(f.Type)
	if d := ir.FieldZero(t, f); d != nil {
		return zero.or(h.outside.known(d))
	}
	return zero
}

func (h *heldTypes) store(t *ir.Type, name string, f fact) {
	sd := h.tracked(t)
	if sd == nil {
		return
	}
	decl := ir.FieldNamed(sd.Fields, name)
	if decl == nil {
		return
	}
	key := fieldKey{sd.AST, name}
	was, ok := h.stored.fields[key]
	if !ok {
		was = h.initial(t, decl)
	}
	if now := was.or(f); now != was {
		h.stored.fields[key] = now
		h.stored.grew = true
	}
}

// release says something but a call reaches fn, with what no walk sees.
func (h *heldTypes) release(fn *ir.Func) {
	if !h.stored.loose[fn] {
		h.stored.loose[fn] = true
		h.stored.grew = true
	}
}

func (h *heldTypes) param(fn *ir.Func, p *ir.Param) fact {
	if h.stored.loose[fn] {
		return factNone
	}
	return h.stored.params[p]
}

// note records what n stores and hands over, read where b stands.
func (h *heldTypes) note(b *bodyFacts, n ir.Node) {
	switch x := n.(type) {
	case *ir.Call:
		h.called(b, x)
	case *ir.StructLit:
		for _, f := range x.Fields {
			if !f.Spread {
				h.store(x.Type, f.Name, b.known(f.Value))
				continue
			}
			from, to := h.structOf(f.Value.ExprType()), h.tracked(x.Type)
			if to != nil && from != to.AST {
				h.make(to)
			}
		}
	case *ir.Conversion:
		if to := h.tracked(x.Type); to != nil && x.Operand != nil {
			if from := x.Operand.ExprType(); from != nil && from.Kind == ir.TypeStruct && h.structOf(from) != to.AST {
				h.make(to)
			}
		}
	case *ir.Assign:
		if sel, ok := x.Target.(*ir.Select); ok {
			f := factNone
			if x.Op == ast.AssignSet {
				f = b.known(x.Value)
			}
			h.store(sel.Operand.ExprType(), sel.Field, f)
		}
	case *ir.Toggle:
		if sel, ok := x.Target.(*ir.Select); ok {
			h.store(sel.Operand.ExprType(), sel.Field, factNone)
		}
	case *ir.Unary:
		if sel, ok := x.Operand.(*ir.Select); ok && x.Op == ast.UnaryAddr {
			h.store(sel.Operand.ExprType(), sel.Field, factNone)
		}
	}
}

func (h *heldTypes) make(sd *ir.StructDef) {
	if !h.stored.made[sd.AST] {
		h.stored.made[sd.AST] = true
		h.stored.grew = true
	}
}

// called records what c hands its function's parameters. One nothing here
// says the body of may build a value of what it answers, unless it was handed
// one.
func (h *heldTypes) called(b *bodyFacts, c *ir.Call) {
	fn := c.Func.In(h.pkg)
	if fn == nil {
		return
	}
	if !h.written(fn) {
		if fn.ReturnCAlias.IsCHeld() {
			return
		}
		handed := map[*ast.StructDef]bool{}
		for _, a := range c.Args {
			h.eachStruct(a.Value.ExprType(), 0, func(sd *ir.StructDef) { handed[sd.AST] = true })
			if t := a.Value.ExprType(); t != nil && t.Kind == ir.TypeRef && !c.ReceiverArg {
				if sd := h.tracked(t); sd != nil {
					h.make(sd)
				}
			}
		}
		h.eachStruct(c.Type, 0, func(sd *ir.StructDef) {
			if !handed[sd.AST] {
				h.make(sd)
			}
		})
		return
	}
	if h.stored.loose[fn] {
		return
	}
	if c.ReceiverArg && (len(fn.Params) == 0 || !fn.Params[0].Receiver) {
		h.release(fn)
		return
	}
	for i, p := range fn.Params {
		arg := p.Default
		if i < len(c.Args) && c.Args[i].Name == "" {
			arg = c.Args[i].Value
		}
		for _, a := range c.Args {
			if a.Name != "" && a.Name == p.Name {
				arg = a.Value
			}
		}
		f := factNone
		if arg != nil && (p.Type == nil || p.Type.Kind != ir.TypeRef) {
			f = b.known(arg)
		}
		was, met := h.stored.params[p]
		if met {
			f = f.or(was)
		}
		if !met || f != was {
			h.stored.params[p] = f
			h.stored.grew = true
		}
	}
}

// eachStruct hands visit each tracked struct a value of t may hold.
func (h *heldTypes) eachStruct(t *ir.Type, depth int, visit func(*ir.StructDef)) {
	if t == nil || depth > 4 {
		return
	}
	if sd := h.tracked(t); sd != nil {
		visit(sd)
	}
	if sd, ok := t.Decl.In(h.pkg).(*ir.StructDef); ok && sd != nil {
		for _, f := range sd.Fields {
			h.eachStruct(f.Type, depth+1, visit)
		}
	}
	for _, e := range t.Elems {
		h.eachStruct(e, depth+1, visit)
	}
	if t.Sig != nil {
		for _, p := range t.Sig.Params {
			h.eachStruct(p.Type, depth+1, visit)
		}
		h.eachStruct(t.Sig.Return, depth+1, visit)
	}
}
