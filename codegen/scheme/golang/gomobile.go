package golang

import (
	"go/types"
)

// bindRefusal is the first export of pkg gomobile bind would fail on, as
// "pkg.Name: why", or "" when it binds -- golang.org/x/mobile/bind's own
// rules, restated: a function or method whose types it cannot express it
// skips, and one whose types it expresses fails the whole bind unless it
// returns at most one value and an optional trailing error. Checked against
// one package alone, as the bind of a program's imports each is.
func bindRefusal(pkg *types.Package) string {
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		switch o := obj.(type) {
		case *types.Func:
			if why := badShape(pkg, o.Type().(*types.Signature)); why != "" {
				return pkg.Name() + "." + o.Name() + ": " + why
			}
		case *types.TypeName:
			named, ok := o.Type().(*types.Named)
			if !ok {
				continue
			}
			var methods []*types.Func
			if it, ok := named.Underlying().(*types.Interface); ok {
				for m := range it.Methods() {
					methods = append(methods, m)
				}
			} else {
				for m := range named.Methods() {
					methods = append(methods, m)
				}
			}
			for _, m := range methods {
				if !m.Exported() {
					continue
				}
				if why := badShape(pkg, m.Type().(*types.Signature)); why != "" {
					return pkg.Name() + "." + o.Name() + "." + m.Name() + ": " + why
				}
			}
		}
	}
	return ""
}

// badShape is why gobind fails on sig, or "" where it binds or skips it.
func badShape(pkg *types.Package, sig *types.Signature) string {
	for v := range sig.Params().Variables() {
		if !bindSupported(pkg, v.Type()) {
			return ""
		}
	}
	res := sig.Results()
	for v := range res.Variables() {
		if !bindSupported(pkg, v.Type()) {
			return ""
		}
	}
	switch {
	case res.Len() > 2:
		return "too many result values"
	case res.Len() == 2 && !isErrorType(res.At(1).Type()):
		return "second result value must be of type error"
	}
	return ""
}

// bindSupported is gobind's isSupported: the types it can carry across.
func bindSupported(pkg *types.Package, t types.Type) bool {
	if isErrorType(t) {
		return true
	}
	switch t := types.Unalias(t).(type) {
	case *types.Basic:
		switch t.Kind() {
		case types.Bool, types.UntypedBool, types.Int, types.Int8, types.Uint8,
			types.Int16, types.Int32, types.UntypedRune, types.Int64, types.UntypedInt,
			types.Float32, types.Float64, types.UntypedFloat, types.String, types.UntypedString:
			return true
		}
	case *types.Slice:
		b, ok := t.Elem().(*types.Basic)
		return ok && b.Kind() == types.Uint8
	case *types.Pointer:
		if n, ok := types.Unalias(t.Elem()).(*types.Named); ok {
			return n.Obj().Pkg() == pkg
		}
	case *types.Named:
		switch t.Underlying().(type) {
		case *types.Interface, *types.Pointer:
			return t.Obj().Pkg() == pkg
		}
	}
	return false
}
