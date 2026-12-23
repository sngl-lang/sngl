package lower

import (
	"fmt"

	"duckfam.us/sngl/ir"
)

// passNoImplicitRecv normalizes method calls so every *ir.Call whose
// Func has a non-empty Receiver carries the receiver value in Args[0].
//
// Two source patterns currently reach IR:
//
//	Pattern A (implicit recv):
//	  ir.Call{Func: T.method (with receiver param), Args: []}
//	Pattern B (explicit recv):
//	  ir.Call{Func: T.method, Args: [recv, ...]}
//
// Pattern A arises from bare-name component-method refs (T8 elision
// followed by implicitCall) where the source has no receiver expression
// to write. After this pass, every Call is Pattern B; codegen drops its
// "is Args empty?" branching.
//
// For component receivers, the synthesized Args[0] is an *ir.Ident
// whose Sym is the *ir.Component. Each codegen target translates that
// ident to its per-instance state expression (`state` for JS, `m` for Go).
var passNoImplicitRecv = pass{
	name:    "NoImplicitRecv",
	enabled: func(c Features) bool { return !c.ImplicitRecv },
	apply:   lowerNoImplicitRecv,
}

func lowerNoImplicitRecv(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	// Walk the same selective root set as before: component bodies/funcs/timer
	// handlers, package funcs, window bodies/funcs, and the function literals in a
	// component var's initializer. A callback's error (an injection failure)
	// bubbles straight out of Inspect.
	walk := func(stmts []ir.Stmt) error { return ir.Walk(stmts, func(n ir.Node) error { return recvVisit(pkg, n) }) }
	for _, comp := range pkg.Components {
		if err := walk(comp.Stmts); err != nil {
			return err
		}
		for _, fn := range comp.Funcs {
			if err := walk(fn.Block); err != nil {
				return err
			}
		}
		for _, v := range comp.Vars {
			err := ir.Walk(v.Init, func(n ir.Node) error {
				if l, ok := n.(*ir.Lambda); ok {
					if err := walk(l.Func.Block); err != nil {
						return err
					}
					return ir.SkipDir
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	for _, fn := range pkg.Funcs {
		if err := walk(fn.Block); err != nil {
			return err
		}
	}
	if err := walk(pkg.Body); err != nil {
		return err
	}
	return nil
}

// recvVisit is the shared-visitor callback. It injects the implicit receiver
// into every method Call (the walker descends into args and receiver for us) and
// returns any injection error to bubble out. It preserves the original quirk
// that an Assign's target is not visited — only its value.
func recvVisit(pkg *ir.Package, n ir.Node) error {
	switch x := n.(type) {
	case *ir.Assign:
		if err := ir.Walk(x.Value, func(n ir.Node) error { return recvVisit(pkg, n) }); err != nil {
			return err
		}
		return ir.SkipDir
	case *ir.Call:
		return injectRecv(pkg, x)
	}
	return nil
}

// injectRecv prepends the synthesized receiver to a Pattern-A method call. A
// call that already carries its receiver (Args covers the params), a non-method
// call, or a receiverless func is left unchanged.
func injectRecv(pkg *ir.Package, c *ir.Call) error {
	if c.Func.In(pkg) == nil || !c.Func.In(pkg).IsMethod() {
		return nil
	}
	// A type method's receiver is always Args[0].
	switch c.Func.In(pkg).RecvDecl(pkg).(type) {
	case *ir.StructDef, *ir.EnumDef, *ir.UnitDef:
		return nil
	}
	if len(c.Args) >= len(c.Func.In(pkg).Params) {
		return nil
	}
	if len(c.Func.In(pkg).Params) == 0 {
		return nil
	}
	recvType := c.Func.In(pkg).Params[0].Type
	if recvType == nil {
		return nil
	}
	recv, err := synthRecv(pkg, recvType, c.Func.In(pkg).RecvName())
	if err != nil {
		return err
	}
	c.Args = append([]ir.CallArg{{Value: recv}}, c.Args...)
	return nil
}

// synthRecv returns an expression representing the implicit receiver
// for a method call whose Args[0] was elided by the checker. For
// component receivers, returns an *ir.Ident whose Sym is the
// *ir.Component (codegen translates this to per-target state).
//
// Struct and enum receivers should never reach this path.
func synthRecv(pkg *ir.Package, recvType *ir.Type, receiverName string) (ir.Expr, error) {
	switch d := recvType.Decl.In(pkg).(type) {
	case *ir.Component:
		return &ir.Ident{
			Name: d.Name,
			Type: recvType,
			Sym:  ir.SymRef(d),
		}, nil
	case *ir.StructDef:
		return nil, fmt.Errorf("noImplicitRecv: struct method %s.%s called without explicit receiver", d.Name, receiverName)
	case *ir.EnumDef:
		return nil, fmt.Errorf("noImplicitRecv: enum method %s.%s called without explicit receiver", d.Name, receiverName)
	}
	return nil, fmt.Errorf("noImplicitRecv: unsupported receiver type kind %v for %s", recvType.Kind, receiverName)
}
