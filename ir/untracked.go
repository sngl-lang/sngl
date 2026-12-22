package ir

// UntrackedRead leaves out a var that a called function also writes: its cache.
func UntrackedRead(pkg *Package, e Expr) *Var {
	return readsOfUntracked(pkg, e).shown()
}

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
	if v := RootVar(r.pkg, target); v != nil {
		r.written[v] = true
	}
}

// RootVar is the var a place is rooted at: `xs` of `xs[i].name`.
func RootVar(pkg *Package, e Expr) *Var {
	for {
		switch x := e.(type) {
		case *Select:
			e = x.Operand
		case *Index:
			e = x.Operand
		case *Ident:
			v, _ := x.Sym.In(pkg).(*Var)
			return v
		default:
			return nil
		}
	}
}
