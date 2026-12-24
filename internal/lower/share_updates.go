package lower

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// ShareUpdates calls one function from each write of a state whose view
// updates are the same, where the reactivity lowering wrote them out after
// every one. A lone update that only hands a value over stays in place, a call
// being no shorter.
func ShareUpdates(pkg *ir.Package, f Features, opts Options) {
	st := &updateSharer{pkg: pkg, groups: map[string]*updateGroup{}, shared: map[ir.Symbol]bool{}, nodes: map[string]bool{}}
	for _, vs := range [][]*ir.Var{pkg.Vars, pkg.Consts} {
		for _, v := range vs {
			st.shared[v] = true
			if v.Synthesized && v.Init == nil {
				st.nodes[v.Name] = true
			}
		}
	}
	for _, fn := range pkg.Funcs {
		st.shared[fn] = true
	}
	st.hoisted(pkg.Body)
	var owners []updateOwner
	for _, c := range pkg.Components {
		owners = append(owners, updateOwner{comp: c})
	}
	owners = append(owners, updateOwner{})
	st.walk(owners, st.count)
	var order []*updateGroup
	for _, g := range st.order {
		if len(g.sites) > 1 {
			order = append(order, g)
		}
	}
	if len(order) == 0 {
		return
	}
	names := everyName(pkg, f, opts)
	for _, g := range order {
		name := g.name()
		for i := 2; names[name]; i++ {
			name = g.name() + strconv.Itoa(i)
		}
		names[name] = true
		g.fn = &ir.Func{Name: name, Return: ir.TypVoid, Purity: ir.PurityMutates, Synthesized: true}
	}
	owners = slices.DeleteFunc(owners, func(o updateOwner) bool {
		return !slices.ContainsFunc(order, func(g *updateGroup) bool { return g.owner == o })
	})
	st.walk(owners, st.replace)
	for _, g := range order {
		if g.owner.comp != nil {
			g.owner.comp.Funcs = append(g.owner.comp.Funcs, g.fn)
		} else {
			pkg.Funcs = append(pkg.Funcs, g.fn)
		}
	}
}

// updateOwner is what a shared function is declared on: a component, or the
// package where comp is nil.
type updateOwner struct{ comp *ir.Component }

type updateGroup struct {
	owner updateOwner
	sites []*ir.Var
	fn    *ir.Func
}

type updateSharer struct {
	pkg    *ir.Package
	owner  updateOwner
	shared map[ir.Symbol]bool
	// nodes names the shared handles, which the node lowering may bind to no
	// symbol.
	nodes  map[string]bool
	groups map[string]*updateGroup
	order  []*updateGroup
}

// hoisted takes in what the functions of body's owner reach of it: its nodes
// and locals outside any block built more than once or not at all.
func (st *updateSharer) hoisted(body []ir.Stmt) {
	ir.WalkView(body, func(s ir.Stmt) bool {
		switch x := s.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				st.shared[x.Sym] = true
			}
			st.nodes[x.Name] = true
		case *ir.NodeInst:
			if x.Handle != nil {
				st.shared[x.Handle] = true
			}
			if x.ID != "" {
				st.nodes[x.ID] = true
			}
			return len(x.Slots) == 0
		default:
			return false
		}
		return true
	})
}

func (st *updateSharer) walk(owners []updateOwner, visit func([]ir.Stmt) []ir.Stmt) {
	for _, o := range owners {
		st.owner = o
		if o.comp == nil {
			for _, fn := range st.pkg.Funcs {
				if !fn.IsTest {
					ir.RewriteBlocks(fn, visit)
				}
			}
			st.pkg.Body = ir.RewriteBlocks(st.pkg.Body, visit)
			continue
		}
		kept, nodes := maps.Clone(st.shared), maps.Clone(st.nodes)
		for _, v := range o.comp.Vars {
			st.shared[v] = true
		}
		for _, fn := range o.comp.Funcs {
			st.shared[fn] = true
		}
		st.hoisted(o.comp.Stmts)
		for _, fn := range o.comp.Funcs {
			ir.RewriteBlocks(fn, visit)
		}
		o.comp.Stmts = ir.RewriteBlocks(o.comp.Stmts, visit)
		st.shared, st.nodes = kept, nodes
	}
}

func (st *updateSharer) count(block []ir.Stmt) []ir.Stmt {
	st.eachRun(block, func(key string, v *ir.Var, _ []ir.Stmt, _ ir.Expr) ir.Stmt {
		g := st.groups[key]
		if g == nil {
			g = &updateGroup{owner: st.owner}
			st.groups[key] = g
			st.order = append(st.order, g)
		}
		g.sites = append(g.sites, v)
		return nil
	})
	return block
}

func (st *updateSharer) replace(block []ir.Stmt) []ir.Stmt {
	return st.eachRun(block, func(key string, _ *ir.Var, run []ir.Stmt, self ir.Expr) ir.Stmt {
		g := st.groups[key]
		if g == nil || g.fn == nil {
			return nil
		}
		call := callOf(g.fn).(*ir.CallStmt)
		if self != nil {
			call.Call.Args = []ir.CallArg{{Value: self}}
		}
		if g.fn.Block == nil {
			if self != nil {
				p := &ir.Param{Name: recordSelf, Type: self.ExprType()}
				g.fn.Params = []*ir.Param{p}
				_ = ir.Rewrite(run, func(n ir.Node) (ir.Node, error) {
					if id, ok := n.(*ir.Ident); ok && st.isSelf(id.Sym) {
						return &ir.Ident{Name: p.Name, Sym: ir.SymRef(p), Type: p.Type, Synthesized: true}, nil
					}
					return n, nil
				})
			}
			g.fn.Block = slices.Clone(run)
		}
		return call
	})
}

// eachRun hands fn each run of updates after a write of a state in block, with
// the record it reads through, and puts what fn answers in the run's place.
func (st *updateSharer) eachRun(block []ir.Stmt, fn func(string, *ir.Var, []ir.Stmt, ir.Expr) ir.Stmt) []ir.Stmt {
	var out []ir.Stmt
	var written *ir.Var
	for i := 0; i < len(block); i++ {
		if v := st.written(block[i]); v != nil {
			written = v
			out = append(out, block[i])
			continue
		}
		var key strings.Builder
		fmt.Fprintf(&key, "%p:", st.owner.comp)
		var self ir.Expr
		j := i
		for ; written != nil && j < len(block) && st.written(block[j]) == nil; j++ {
			k, ok := st.update(block[j], &self)
			if !ok {
				break
			}
			key.WriteString(k + ";")
		}
		if j == i {
			out = append(out, block[i])
			continue
		}
		run := block[i:j]
		if call := st.shareRun(key.String(), written, run, self, fn); call != nil {
			out = append(out, call)
		} else {
			out = append(out, run...)
		}
		i = j - 1
	}
	return out
}

func (st *updateSharer) shareRun(key string, v *ir.Var, run []ir.Stmt, self ir.Expr, fn func(string, *ir.Var, []ir.Stmt, ir.Expr) ir.Stmt) ir.Stmt {
	if len(run) == 1 && !(st.addresses(run[0]) && derives(run[0])) {
		return nil
	}
	if self != nil {
		key += self.ExprType().String()
	}
	return fn(key, v, run, self)
}

// written is the state s writes, nil where s writes none: a node's prop is an
// update, and so is a cell the lowering keeps beside a state.
func (st *updateSharer) written(s ir.Stmt) *ir.Var {
	var target ir.Expr
	switch x := s.(type) {
	case *ir.Assign:
		target = x.Target
	case *ir.Toggle:
		target = x.Target
	case *ir.CallStmt:
		target = mutatingCallReceiver(st.pkg, x.Call)
	}
	for {
		switch x := target.(type) {
		case *ir.Select:
			if id, ok := x.Operand.(*ir.Ident); ok && st.isSelf(id.Sym) {
				return &ir.Var{Name: x.Field}
			}
			target = x.Operand
			continue
		case *ir.Index:
			target = x.Operand
			continue
		case *ir.Unary:
			target = x.Operand
			continue
		case *ir.Ident:
			v, ok := x.Sym.In(st.pkg).(*ir.Var)
			if !ok || v.NodeHandle || v.Synthesized || v.Type != nil && v.Type.Kind == ir.TypeComponent {
				return nil
			}
			return v
		}
		return nil
	}
}

// update keys s where it is an update the lowering wrote and a function of the
// owner could run in its place, reading a record at most, left in self.
func (st *updateSharer) update(s ir.Stmt, self *ir.Expr) (string, bool) {
	var parts []ir.Expr
	head := "call"
	switch x := s.(type) {
	case *ir.Assign:
		if x.AST != nil {
			return "", false
		}
		head = x.Op.String()
		parts = []ir.Expr{x.Target, x.Value}
	case *ir.CallStmt:
		if x.Call.Detached || (x.AST != nil || x.Call.AST != nil) && !st.addresses(x) {
			return "", false
		}
		parts = []ir.Expr{x.Call}
	default:
		return "", false
	}
	waits := false
	for _, p := range parts {
		_ = ir.Walk(p, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Ident:
				if st.isSelf(x.Sym) {
					*self = x
				}
			case *ir.Call:
				if fn := x.Func.In(st.pkg); fn != nil && fn.IsAsync {
					waits = true
				}
			}
			return nil
		})
		k, ok := ir.ExprKeyBy(p, func(id *ir.Ident) (string, bool) {
			sym := id.Sym.In(st.pkg)
			if sym == nil {
				return "#" + id.Name, st.nodes[id.Name]
			}
			if st.isSelf(id.Sym) {
				return recordSelf, true
			}
			switch sym.(type) {
			case *ir.Var, *ir.Param, *ir.LoopVar, *ir.Func:
				return fmt.Sprintf("%p", sym), st.shared[sym]
			}
			return fmt.Sprintf("%p", sym), true
		})
		if !ok || waits {
			return "", false
		}
		head += " " + k
	}
	return head, true
}

// addresses reports whether s names a node, as a prop's write and a call a
// setter came down to do.
func (st *updateSharer) addresses(s ir.Stmt) bool {
	found := false
	_ = ir.Walk(s, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && (st.isSelf(id.Sym) || st.nodes[id.Name]) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// isSelf reports whether ref is the record a function is handed. The one
// building a record holds it in a local, and its writes make nodes.
func (st *updateSharer) isSelf(ref ir.Ref[ir.Symbol]) bool {
	p, ok := ref.In(st.pkg).(*ir.Param)
	return ok && p.Name == recordSelf
}

// derives reports whether s computes what it writes.
func derives(s ir.Stmt) bool {
	found := false
	_ = ir.Walk(s, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Binary, *ir.Ternary, *ir.Index, *ir.ListLit, *ir.StructLit:
			found = true
			return ir.SkipAll
		case *ir.Assign:
			found = found || x.Op != ast.AssignSet
		}
		return nil
	})
	return found
}

// name is what the group's function is called: what it updates the view from.
func (g *updateGroup) name() string {
	var seen []string
	for _, v := range g.sites {
		n := strings.TrimLeft(copySuffix.ReplaceAllString(v.Name, ""), "_")
		if n != "" && !slices.Contains(seen, n) {
			seen = append(seen, n)
		}
	}
	if len(seen) == 0 || len(seen) > 2 {
		return "updateView"
	}
	var name strings.Builder
	name.WriteString("update")
	for _, n := range seen {
		for word := range strings.FieldsFuncSeq(strings.TrimPrefix(n, "prop_"), func(r rune) bool { return r == '_' }) {
			first, size := utf8.DecodeRuneInString(word)
			name.WriteString(string(unicode.ToUpper(first)) + word[size:])
		}
	}
	return name.String()
}
