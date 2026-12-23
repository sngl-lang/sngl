package ir

// HeardEvent is the event e, a call of `events.heard`, asks after; nil where e
// is no such call.
func HeardEvent(e Expr) *Param {
	call, ok := e.(*Call)
	if !ok || call.Func.IsNil() || call.Func.Raw.Builtin != BuiltinHeard || len(call.Args) != 1 {
		return nil
	}
	id, ok := call.Args[0].Value.(*Ident)
	if !ok {
		return nil
	}
	if p, ok := id.Sym.Raw.(*Param); ok && p.Event {
		return p
	}
	return nil
}
