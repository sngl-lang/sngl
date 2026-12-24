package lower

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"duckfam.us/sngl/ir"
)

// typeArgs is what a monomorphized copy's name carries of its arguments.
var typeArgs = regexp.MustCompile(`__\d.*$`)

// plainName is name as a program would write it: without the marks a copy or
// the lowering left on it, or "" where nothing else is left.
func plainName(name string) string {
	synthesized := strings.HasPrefix(name, "__")
	name = copySuffix.ReplaceAllString(name[strings.LastIndexByte(name, '.')+1:], "")
	name = typeArgs.ReplaceAllString(name, "")
	if synthesized {
		name = strings.TrimRight(name, "0123456789")
	}
	var b strings.Builder
	for part := range strings.SplitSeq(name, "_") {
		if b.Len() == 0 {
			b.WriteString(part)
			continue
		}
		b.WriteString(upperFirst(part))
	}
	return b.String()
}

func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func lowerFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToLower(r)) + s[size:]
}

// unusedName is hint, numbered from 2 where taken holds it.
func unusedName(hint string, taken func(string) bool) string {
	name := hint
	for n := 2; taken(name); n++ {
		name = hint + strconv.Itoa(n)
	}
	return name
}

// componentName names a component lifted out of owner after what it renders.
// Go exports by the first letter's case alone, so two names apart only there
// are one.
func (st *slotChildSynth) componentName(kind string) string {
	if st.taken == nil {
		st.taken = map[string]bool{}
		for n := range spelledNames(st.pkg).taken {
			st.taken[lowerFirst(n)] = true
		}
	}
	written, _, _ := strings.Cut(st.owner, "__")
	owner := lowerFirst(plainName(written))
	if owner == "" {
		owner = "app"
	}
	name := unusedName(owner+upperFirst(kind), func(n string) bool { return st.taken[n] })
	st.taken[name] = true
	return name
}

// nodeName is what a node is called in a name made from it: its `#id`, else
// its component.
func nodeName(pkg *ir.Package, n *ir.NodeInst) string {
	if n.ID != "" && !isSynthNodeID(n.ID) {
		if name := plainName(n.ID); name != "" {
			return name
		}
	}
	if c := n.Component.In(pkg); c != nil {
		// What follows is a type argument's or a copy's.
		written, _, _ := strings.Cut(c.Name, "__")
		if name := plainName(written); name != "" {
			return name
		}
	}
	if name := plainName(n.Name); name != "" {
		return name
	}
	return "node"
}

// valueName is what a prop holding e is called.
func valueName(pkg *ir.Package, e ir.Expr) string {
	name := ""
	switch x := e.(type) {
	case *ir.Ident:
		name = plainName(x.Name)
	case *ir.Select:
		name = plainName(x.Field)
	case *ir.Call:
		if f := x.Func.In(pkg); f != nil {
			name = plainName(f.Name)
		}
	case *ir.Lambda:
		name = "callback"
	}
	if name == "" {
		name = "value"
	}
	return name
}

// boundNames is every name body binds, which a prop read beside them may not
// take, and how many times it calls a func of each name.
func boundNames(pkg *ir.Package, body any) (bound map[string]bool, calls map[string]int) {
	bound, calls = map[string]bool{}, map[string]int{}
	for s := range handlerParams(body, map[ir.Symbol]bool{}) {
		bound[s.SymName()] = true
	}
	_ = ir.Walk(body, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			bound[x.ID] = true
			for _, sc := range x.Slots {
				if sc != nil {
					for _, p := range sc.Params {
						bound[p.Name] = true
					}
				}
			}
		case *ir.Call:
			if f := x.Func.In(pkg); f != nil {
				calls[f.Name]++
			}
		case *ir.Ident:
			if v, ok := x.Sym.In(pkg).(*ir.Var); ok && v.IsConst {
				bound[v.Name] = true
			}
		}
		return nil
	})
	return bound, calls
}
