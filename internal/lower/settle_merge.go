package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ir"
)

// SettledMerge is what call, a spread's run-time merge or set, answers where
// the build can say, or nil. passFlattenStructSpread writes the merge before
// what the spread names is inlined, so a caller's `style={fontWeight=bold}`
// over a component's own is two literals only once it has been.
func SettledMerge(pkg *ir.Package, call *ir.Call) ir.Expr {
	fn := call.Func.In(pkg)
	if fn == nil || !fn.Synthesized || len(call.Args) != 2 {
		return nil
	}
	sd := mergedStruct(pkg, call)
	if sd == nil {
		return nil
	}
	base, over := call.Args[0].Value, call.Args[1].Value
	if field, ok := strings.CutPrefix(fn.Name, "__set_"+sd.Name+"_"); ok {
		lit := readableLit(base)
		if lit == nil {
			return nil
		}
		return writeFields(lit, []ir.FieldInit{{Name: field, Value: over}})
	}
	if fn.Name != mergeName(sd) {
		return nil
	}
	lit := readableLit(base)
	if lit != nil && len(lit.Fields) == 0 && blankLit(lit) {
		return over
	}
	writes, ok := spreadWrites(over)
	if ok && len(writes) == 0 {
		return base
	}
	if lit != nil {
		if writes, ok = writesOver(lit, over); ok {
			return writeFields(lit, writes)
		}
		return nil
	}
	inner, isCall := base.(*ir.Call)
	if !ok || !isCall || inner.Func.In(pkg) == nil || inner.Func.In(pkg).Name != fn.Name || len(inner.Args) != 2 {
		return nil
	}
	innerLit := readableLit(inner.Args[1].Value)
	if innerLit == nil {
		return nil
	}
	if _, ok := spreadWrites(innerLit); !ok {
		return nil
	}
	both := writeFields(innerLit, writes)
	if both == nil {
		return nil
	}
	out := *inner
	out.Args = []ir.CallArg{inner.Args[0], {Value: both}}
	return &out
}

func mergedStruct(pkg *ir.Package, call *ir.Call) *ir.StructDef {
	if call.Type == nil {
		return nil
	}
	sd, _ := call.Type.Decl.In(pkg).(*ir.StructDef)
	return sd
}

func readableLit(e ir.Expr) *ir.StructLit {
	lit, ok := e.(*ir.StructLit)
	if !ok || slices.ContainsFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Spread }) {
		return nil
	}
	return lit
}

func blankLit(lit *ir.StructLit) bool {
	writes, ok := spreadWrites(lit)
	return ok && len(writes) == 0
}

// writesOver is what a merge of over writes on base. A field that may be at
// its zero is written all the same where base holds that zero too.
func writesOver(base *ir.StructLit, over ir.Expr) ([]ir.FieldInit, bool) {
	lit := readableLit(over)
	if lit == nil {
		return nil, false
	}
	blank := map[string]bool{}
	base.LookFields(func(f ir.FieldInit) {
		zero, known := ir.ZeroKnown(f.Value)
		blank[f.Name] = known && zero
	})
	var writes []ir.FieldInit
	ok := true
	lit.LookFields(func(f ir.FieldInit) {
		switch zero, known := ir.ZeroKnown(f.Value); {
		case known && zero:
		case known, blank[f.Name]:
			writes = append(writes, f)
		default:
			ok = false
		}
	})
	return writes, ok
}

func writeFields(base *ir.StructLit, writes []ir.FieldInit) ir.Expr {
	out := *base
	out.Fields = slices.Clone(base.Fields)
	for _, w := range writes {
		i := slices.IndexFunc(out.Fields, func(f ir.FieldInit) bool { return f.Name == w.Name })
		switch {
		case i < 0:
			out.Fields = append(out.Fields, w)
		case ir.HasEffects(out.Fields[i].Value):
			return nil
		default:
			out.Fields[i] = w
		}
	}
	return &out
}

// DropUnreadMerges forgets each merge helper whose every call has settled.
func DropUnreadMerges(pkg *ir.Package) {
	if len(pkg.MergeStructs) == 0 && len(pkg.MergeSets) == 0 {
		return
	}
	called := map[string]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if call, ok := n.(*ir.Call); ok {
			if fn := call.Func.In(pkg); fn != nil && fn.Synthesized {
				called[fn.Name] = true
			}
		}
		return nil
	})
	pkg.MergeStructs = slices.DeleteFunc(pkg.MergeStructs, func(sd *ir.StructDef) bool { return !called[mergeName(sd)] })
	pkg.MergeSets = slices.DeleteFunc(pkg.MergeSets, func(s ir.MergeSet) bool { return !called[ir.MergeSetName(s)] })
}
