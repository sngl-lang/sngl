package ir

// UntrackedRead is an untracked var evaluating e in a view shows, read by e or
// by what it calls, or nil. One a function it calls also writes is that
// function's own -- a cache it fills -- and shows nothing by itself.
func UntrackedRead(pkg *Package, e Expr) *Var {
	return readsOfUntracked(pkg, e).shown()
}

// ViewUntracked is UntrackedRead for whatever rendering a view's statements
// evaluates.
func ViewUntracked(pkg *Package, stmts []Stmt) *Var {
	var found *Var
	WalkView(stmts, func(s Stmt) bool {
		if found != nil {
			return false
		}
		r := newUntrackedReads(pkg)
		_ = Walk(s, func(n Node) error {
			switch x := n.(type) {
			case *Lambda:
				return SkipDir
			case Stmt:
				if x != s {
					return SkipDir
				}
			case Expr:
				return r.visit(x)
			}
			return nil
		})
		found = r.shown()
		return true
	})
	return found
}

// ReadsUntracked reports whether evaluating e reads an untracked var. A func
// value is read when it is called, so one e only names reads nothing.
func ReadsUntracked(pkg *Package, e Expr) bool {
	switch e.(type) {
	case nil, *Literal, *Lambda:
		return false
	}
	return len(readsOfUntracked(pkg, e).read) > 0
}

func readsOfUntracked(pkg *Package, e Expr) *untrackedReads {
	r := newUntrackedReads(pkg)
	_ = Walk(e, r.visit)
	return r
}

func newUntrackedReads(pkg *Package) *untrackedReads {
	return &untrackedReads{pkg: pkg, seen: map[*Func]bool{}, written: map[*Var]bool{}}
}

type untrackedReads struct {
	pkg     *Package
	seen    map[*Func]bool
	read    []*Var
	written map[*Var]bool
}

func (r *untrackedReads) visit(n Node) error {
	switch x := n.(type) {
	case *Assign:
		r.write(x.Target)
	case *Toggle:
		r.write(x.Target)
	case *Ident:
		if v, ok := x.Sym.In(r.pkg).(*Var); ok && v.Untracked {
			r.read = append(r.read, v)
		}
	case *Call:
		fn := x.Func.In(r.pkg)
		if fn == nil {
			return nil
		}
		if fn.MutatesReceiver && len(x.Args) > 0 {
			r.write(x.Args[0].Value)
		}
		if !r.seen[fn] {
			r.seen[fn] = true
			return Walk(fn.Block, r.visit)
		}
	}
	return nil
}

func (r *untrackedReads) shown() *Var {
	for _, v := range r.read {
		if !r.written[v] {
			return v
		}
	}
	return nil
}

func (r *untrackedReads) write(target Expr) {
	for {
		switch x := target.(type) {
		case *Select:
			target = x.Operand
		case *Index:
			target = x.Operand
		case *Ident:
			if v, ok := x.Sym.In(r.pkg).(*Var); ok {
				r.written[v] = true
			}
			return
		default:
			return
		}
	}
}
