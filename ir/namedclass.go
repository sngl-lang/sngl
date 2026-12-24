package ir

import (
	"maps"
	"slices"
)

// classNames gives each render of a class component that names its class
// (HostClass.NameProp) a component of its own: `android.activity(name="Player")`
// is rendered as a copy of activity whose class is Player, so everything after
// it reads two classes as it reads two components. Two renders of one name
// share the copy, which is then one class rendered twice.
type classNames struct {
	pkg    *Package
	copies map[*Component]map[string]*Component
	// handles is, by the #id of a node pointed at a copy, the component it was
	// written as and the copy.
	handles map[*Var][2]*Component
}

// name points x at the copy of c for the class x names, and is that copy; c
// where x names none.
func (cn *classNames) name(x *NodeInst, c *Component) *Component {
	v := x.Prop(c.HostClass.NameProp)
	if v == nil {
		return c
	}
	name, ok := constString(cn.pkg, v, nil)
	if !ok {
		if x.AST != nil && x.AST.StmtPos() != nil {
			cn.pkg.Reached.UnreadClass = x.AST.StmtPos().String()
		}
		return c
	}
	if name == "" || name == c.HostClass.Name {
		return c
	}
	to := cn.copies[c][name]
	if to == nil {
		to = cn.copy(c, name)
		if cn.copies[c] == nil {
			if cn.copies == nil {
				cn.copies = map[*Component]map[string]*Component{}
			}
			cn.copies[c] = map[string]*Component{}
		}
		cn.copies[c][name] = to
	}
	x.Component = RefTo(to)
	if x.Handle != nil {
		if cn.handles == nil {
			cn.handles = map[*Var][2]*Component{}
		}
		cn.handles[x.Handle] = [2]*Component{c, to}
		x.Handle.Type = x.Handle.Type.renamed(cn.pkg, c, to)
	}
	return to
}

func (cn *classNames) copy(c *Component, name string) *Component {
	to := InstantiateComponent(c, nil)
	to.TypeParams = c.TypeParams
	hc := *c.HostClass
	hc.Name = name
	to.HostClass = &hc
	// Not a component's name a program can write, and the class it is.
	to.Name = c.Name + "__" + name
	for _, v := range to.Vars {
		if v.SelfOf != nil {
			v.SelfOf = &hc
		}
	}
	for _, f := range to.Funcs {
		for _, p := range append([]*Param{f.RecvParam}, f.Params...) {
			if p != nil {
				p.Type = p.Type.renamed(cn.pkg, c, to)
			}
		}
	}
	cn.pkg.Components = append(slices.Clip(cn.pkg.Components), to)
	return to
}

// retype has what the program says through the #id of a node pointed at a copy
// say it of the copy: the id's type, and the method a call through it runs.
func (cn *classNames) retype() {
	if len(cn.handles) == 0 {
		return
	}
	of := func(e Expr) (*Ident, [2]*Component, bool) {
		id, ok := e.(*Ident)
		if !ok {
			return nil, [2]*Component{}, false
		}
		v, _ := id.Sym.In(cn.pkg).(*Var)
		to, ok := cn.handles[v]
		return id, to, ok && v != nil
	}
	visit := func(n Node) error {
		switch x := n.(type) {
		case *Ident:
			if id, to, ok := of(x); ok {
				id.Type = id.Type.renamed(cn.pkg, to[0], to[1])
			}
		case *Call:
			if len(x.Args) == 0 || x.Func.IsNil() {
				break
			}
			if _, to, ok := of(x.Args[0].Value); ok {
				if i := slices.IndexFunc(to[0].Funcs, func(f *Func) bool { return f == x.Func.In(cn.pkg) }); i >= 0 {
					x.Func = RefTo(to[1].Funcs[i])
				}
			}
		}
		return nil
	}
	_ = Walk(cn.pkg, visit)
	for _, c := range slices.Collect(maps.Values(cn.copies)) {
		for _, to := range c {
			_ = Walk(to, visit)
		}
	}
}

// renamed is t with every component type naming from naming to instead.
func (t *Type) renamed(pkg *Package, from, to *Component) *Type {
	if t == nil {
		return nil
	}
	if t.Kind == TypeComponent && t.Decl.In(pkg) == Symbol(from) {
		cp := *t
		cp.Decl = SymRef(to)
		return &cp
	}
	return t.MapChildren(func(c *Type) *Type { return c.renamed(pkg, from, to) })
}
