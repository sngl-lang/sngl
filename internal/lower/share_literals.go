package lower

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"duckfam.us/sngl/ir"
)

// ShareLiterals declares a list or map literal the build writes more than once
// as one const of the package and reads that at each: a function answering a
// constant is spliced where it is called, a pass copies an argument to each
// use, and the target would build the value over at every one of them.
//
// The reads alias one value, which holds as long as nothing writes inside it.
// That is asked of the program's types rather than of where each value goes: a
// literal holding a list some statement writes into is left as it is.
func ShareLiterals(pkg *ir.Package, f Features, opts Options) {
	if !holdsRepeated(pkg) {
		return
	}
	written := writtenTypes(pkg)
	type use struct {
		n   int
		lit ir.Expr
	}
	uses := map[string]*use{}
	var order []string
	eachShareable(pkg, written, func(key string, lit ir.Expr) ir.Expr {
		u := uses[key]
		if u == nil {
			u = &use{lit: lit}
			uses[key] = u
			order = append(order, key)
		}
		u.n++
		return nil
	})
	consts := map[string]*ir.Var{}
	for _, c := range pkg.Consts {
		if c.Init != nil && c.Builtin == ir.BuiltinNone {
			if key, ok := literalKey(pkg, c.Init); ok && consts[key] == nil {
				consts[key] = c
			}
		}
	}
	names := sync.OnceValue(func() map[string]bool { return everyName(pkg, f, opts) })
	for _, key := range order {
		if uses[key].n < 2 || consts[key] != nil {
			continue
		}
		name := literalName(pkg, uses[key].lit)
		c := &ir.Var{Type: uses[key].lit.ExprType(), Init: ir.CloneExprSharingDecls(uses[key].lit), IsConst: true, Synthesized: true}
		c.Name = name
		for i := 2; names()[c.Name]; i++ {
			c.Name = name + strconv.Itoa(i)
		}
		names()[c.Name] = true
		consts[key] = c
		pkg.Consts = append(pkg.Consts, c)
	}
	if len(consts) == 0 {
		return
	}
	eachShareable(pkg, written, func(key string, lit ir.Expr) ir.Expr {
		if c := consts[key]; c != nil {
			return &ir.Ident{Name: c.Name, Sym: ir.SymRef(c), Type: lit.ExprType()}
		}
		return nil
	})
}

// eachShareable hands fn every literal worth sharing, outermost first, and
// puts what it answers in the literal's place. A literal a node's prop is
// given is left out with all it holds, since an emitter may read it as the
// literal it is, and so is a declaration's initial value.
func eachShareable(pkg *ir.Package, written map[string]bool, fn func(string, ir.Expr) ir.Expr) {
	skip := map[ir.Expr]bool{}
	for _, o := range ir.Owners(pkg) {
		for _, v := range slices.Concat(o.Consts, o.Vars) {
			defer func(init ir.Expr) { v.Init = init }(v.Init)
			v.Init = nil
		}
	}
	_ = ir.Rewrite(pkg, func(n ir.Node) (ir.Node, error) {
		switch x := n.(type) {
		case *ir.Assign:
			if of, ok := x.Target.(*ir.Select); ok && of.Operand.ExprType() != nil && of.Operand.ExprType().Kind == ir.TypeComponent {
				skip[x.Value] = true
			}
		case *ir.NodeInst:
			for p := range x.ValueProps() {
				skip[p.Value] = true
			}
		case ir.Expr:
			if skip[x] {
				switch v := x.(type) {
				case *ir.ListLit, *ir.MapLitIR, *ir.StructLit:
					return n, ir.SkipDir
				case *ir.Conversion:
					skip[v.Operand] = true
				}
			}
			if !worthSharing(x) || holdsWritten(x, written) {
				return n, nil
			}
			key, ok := literalKey(pkg, x)
			if !ok {
				return n, nil
			}
			if with := fn(key, x); with != nil {
				return with, ir.SkipDir
			}
			return n, ir.SkipDir
		}
		return n, nil
	})
}

// holdsRepeated reports whether pkg may write one literal twice: two of a
// length are asked of properly by what they hold.
func holdsRepeated(pkg *ir.Package) bool {
	seen := map[int]bool{}
	found := false
	_ = ir.WalkExprs(pkg, func(e ir.Expr) error {
		if !worthSharing(e) {
			return nil
		}
		size := 0
		switch x := e.(type) {
		case *ir.ListLit:
			size = len(x.Elems)
		case *ir.MapLitIR:
			size = -len(x.Entries)
		}
		if seen[size] {
			found = true
			return ir.SkipAll
		}
		seen[size] = true
		return nil
	})
	return found
}

const longScalarList = 6

func worthSharing(e ir.Expr) bool {
	var parts []ir.Expr
	switch x := e.(type) {
	case *ir.ListLit:
		parts = x.Elems
	case *ir.MapLitIR:
		for _, entry := range x.Entries {
			parts = append(parts, entry.Value)
		}
	}
	return len(parts) >= longScalarList || len(parts) > 1 && slices.ContainsFunc(parts, func(p ir.Expr) bool { return ir.HoldsValue(p.ExprType()) })
}

// writtenTypes is the type of each list, map and struct the build writes into:
// each one an assignment goes through, one a loop binds the elements of by
// reference, one handed to a call that writes it, and all that a call the
// build cannot see into is handed.
func writtenTypes(pkg *ir.Package) map[string]bool {
	out := map[string]bool{}
	mark := func(e ir.Expr) {
		if e != nil && e.ExprType() != nil {
			out[e.ExprType().String()] = true
		}
	}
	var path func(ir.Expr)
	path = func(e ir.Expr) {
		var within ir.Expr
		switch x := e.(type) {
		case *ir.Index:
			within = x.Operand
		case *ir.Select:
			within = x.Operand
		case *ir.Unary:
			within = x.Operand
		case *ir.Conversion:
			within = x.Operand
		default:
			return
		}
		mark(within)
		path(within)
	}
	var all func(*ir.Type)
	all = func(t *ir.Type) {
		t.Any(func(t *ir.Type) bool {
			if name := t.String(); !out[name] {
				out[name] = true
				fields, _ := ir.FieldsOf(t)
				for _, f := range fields {
					all(f.Type)
				}
			}
			return false
		})
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			path(x.Target)
		case *ir.Toggle:
			path(x.Target)
		case *ir.For:
			if x.RefElem {
				mark(x.Iter)
				path(x.Iter)
			}
		case *ir.Call:
			fn := x.Func.In(pkg)
			if fn == nil {
				return nil
			}
			args := []ir.Expr{x.Receiver}
			for _, a := range x.Args {
				args = append(args, a.Value)
			}
			def := ir.LookupIntrinsic(fn.Intrinsic)
			switch {
			case fn.MutatesReceiver || def != nil && def.MutatesReceiver:
				for _, a := range args {
					mark(a)
					path(a)
				}
			case fn.Foreign.Name != "" && !fn.Foreign.Marked:
				for _, a := range args {
					if a != nil {
						all(a.ExprType())
					}
				}
			}
		}
		return nil
	})
	return out
}

func holdsWritten(e ir.Expr, written map[string]bool) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.ListLit, *ir.MapLitIR, *ir.StructLit:
			found = found || written[x.(ir.Expr).ExprType().String()]
		}
		if found {
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// literalKey is what two literals of one value share, or false where e is not
// a literal through and through.
func literalKey(pkg *ir.Package, e ir.Expr) (string, bool) {
	var b strings.Builder
	if !writeLiteralKey(&b, pkg, e) {
		return "", false
	}
	return b.String(), true
}

func writeLiteralKey(b *strings.Builder, pkg *ir.Package, e ir.Expr) bool {
	if e == nil || e.ExprType() == nil {
		return false
	}
	fmt.Fprintf(b, "%s@%p(", e.ExprType(), e.ExprType().Decl.In(pkg))
	switch x := e.(type) {
	case *ir.Literal:
		fmt.Fprintf(b, "%q%s", x.Value, x.Suffix)
	case *ir.Ident:
		if x.Member == "" {
			return false
		}
		b.WriteString(x.Member)
	case *ir.Conversion:
		if ir.HoldsValue(x.Operand.ExprType()) || !writeLiteralKey(b, pkg, x.Operand) {
			return false
		}
	case *ir.ListLit:
		for _, el := range x.Elems {
			if !writeLiteralKey(b, pkg, el) {
				return false
			}
		}
	case *ir.MapLitIR:
		for _, entry := range x.Entries {
			if !writeLiteralKey(b, pkg, entry.Key) || !writeLiteralKey(b, pkg, entry.Value) {
				return false
			}
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			b.WriteString(f.Name + "=")
			if f.Spread || !writeLiteralKey(b, pkg, f.Value) {
				return false
			}
		}
	default:
		return false
	}
	b.WriteByte(')')
	return true
}

// literalName is what a const holding lit is called: the function that
// answered it, or what its elements are.
func literalName(pkg *ir.Package, lit ir.Expr) string {
	if list, ok := lit.(*ir.ListLit); ok && list.From != "" {
		return list.From
	}
	t := lit.ExprType()
	for (t.Kind == ir.TypeList || t.Kind == ir.TypeMap) && len(t.Elems) > 0 {
		t = t.Elems[len(t.Elems)-1]
	}
	decl := t.Decl.In(pkg)
	if decl == nil || strings.HasPrefix(decl.SymName(), "_") {
		return "values"
	}
	name := decl.SymName()
	if sd, ok := decl.(*ir.StructDef); ok && sd.InstanceOf != nil {
		name = sd.InstanceOf.Name
	}
	first, size := utf8.DecodeRuneInString(name)
	name = oneWordFunc(string(unicode.ToLower(first)) + name[size:])
	switch {
	case strings.HasSuffix(name, "s"), strings.HasSuffix(name, "x"), strings.HasSuffix(name, "ch"), strings.HasSuffix(name, "sh"):
		return name + "es"
	case strings.HasSuffix(name, "y") && len(name) > 1 && !strings.ContainsRune("aeiou", rune(name[len(name)-2])):
		return strings.TrimSuffix(name, "y") + "ies"
	}
	return name + "s"
}
