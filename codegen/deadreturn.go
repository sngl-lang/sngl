package codegen

import "duckfam.us/sngl/ir"

// WithoutDeadReturn drops the zero return ir.Normalize puts after a body's
// last statement where that statement already returns on every path.
func WithoutDeadReturn(block []ir.Stmt) []ir.Stmt {
	n := len(block)
	if n < 2 {
		return block
	}
	if _, ok := block[n-1].(*ir.Return); ok && terminates(block[n-2]) {
		return block[:n-1]
	}
	return block
}

// terminates is the Go spec's terminating statement, for the statements a
// match or an if is written as. Kotlin's flow analysis agrees on all of them.
func terminates(s ir.Stmt) bool {
	last := func(b []ir.Stmt) bool { return len(b) > 0 && terminates(b[len(b)-1]) }
	switch x := s.(type) {
	case *ir.Return:
		return true
	case *ir.If:
		return len(x.Else) > 0 && last(x.Body) && last(x.Else)
	case *ir.Match:
		hasDefault := false
		for i, arm := range x.Arms {
			hasDefault = hasDefault || x.Unasked(i)
			if !last(arm.Body) {
				return false
			}
		}
		return hasDefault
	}
	return false
}
