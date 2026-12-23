package lower

import "duckfam.us/sngl/ir"

// DropUnreadLoopNames drops the loop variables no function's loop reads: a
// list walked for its elements loses its index, and any other name becomes
// `_`, which a backend writes as its language's walk of the half that is read.
// A view's loops keep theirs, which backends read as the copy's key.
func DropUnreadLoopNames(pkg *ir.Package) {
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		for _, fn := range *fns {
			_ = ir.Walk(fn.Block, func(n ir.Node) error {
				if loop, ok := n.(*ir.For); ok {
					dropLoopNames(pkg, loop)
				}
				return nil
			})
		}
	})
}

func dropLoopNames(pkg *ir.Package, n *ir.For) {
	if n.KeyRead || n.RefElem || n.Value == "" {
		return
	}
	reads := func(v *ir.LoopVar) bool {
		return v == nil || readsSym(pkg, n.Body, v) || readsSym(pkg, n.Else, v)
	}
	switch kind := ir.DeriveIterKind(n); {
	case kind == ir.IterIndexed && n.ValueSym != nil && !reads(n.KeySym):
		n.Key, n.KeySym, n.Value, n.ValueSym = n.Value, n.ValueSym, "", nil
		n.IterKind = ir.DeriveIterKind(n)
	case kind == ir.IterMapEntries && !reads(n.KeySym):
		n.Key, n.KeySym = "_", nil
	case (kind == ir.IterIndexed || kind == ir.IterMapEntries) && !reads(n.ValueSym):
		n.Value, n.ValueSym = "_", nil
	}
}
