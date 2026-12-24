package html

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/internal/optimize"
	"duckfam.us/sngl/ir"
)

// minTabled is how many copies of a handler are worth a table of the constants
// they differ in.
const minTabled = 3

// handlerArg is a constant a handler hands a function: the name it takes in a
// table and the JS it is.
type handlerArg struct {
	name, js string
}

// placeholder stands for the argument in a template. No JavaScript the
// generator writes holds a control character, so nothing else spells it.
func (a handlerArg) placeholder() string { return "\x01" + a.name + "\x01" }

// templated is block with each constant it hands a program's function read
// from a name instead, and those constants in order: two copies an unrolled
// loop made share the block, differing in the constants alone.
func (g *htmlGen) templated(block []ir.Stmt) ([]ir.Stmt, []handlerArg) {
	eachConst := func(stmts []ir.Stmt, visit func(p *ir.Param, a *ir.CallArg)) {
		_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
			call, ok := e.(*ir.Call)
			if !ok {
				return nil
			}
			fn := call.Func.In(g.pkg)
			if fn == nil || fn.Intrinsic != "" || len(fn.Block) == 0 {
				return nil
			}
			for i := range call.Args {
				a := &call.Args[i]
				var p *ir.Param
				if a.Name != "" {
					p = ir.ParamNamed(fn.Params, a.Name)
				} else if i < len(fn.Params) {
					p = fn.Params[i]
				}
				if p != nil && a.Value != nil && a.Value.ExprType() != nil && optimize.IsLiteralTree(g.pkg, a.Value) {
					visit(p, a)
				}
			}
			return nil
		})
	}
	found := false
	eachConst(block, func(*ir.Param, *ir.CallArg) { found = true })
	if !found {
		return nil, nil
	}
	block = ir.CloneStmtsSharingDecls(block)
	var args []handlerArg
	used := map[string]int{"$el": 1}
	eachConst(block, func(p *ir.Param, a *ir.CallArg) {
		name := "$" + p.Name
		if used[name]++; used[name] > 1 {
			name = fmt.Sprintf("%s_%d", name, used[name])
		}
		arg := handlerArg{name: name, js: g.exprToJS(a.Value)}
		args = append(args, arg)
		local := &ir.Param{Name: arg.placeholder(), Type: a.Value.ExprType()}
		a.Value = &ir.Ident{Name: local.Name, Type: local.Type, Sym: ir.SymRef(local)}
	})
	return block, args
}

// handlerGroup is handlers one listener serves, differing in args alone.
type handlerGroup struct {
	handlers []eventHandler
	tabled   bool
}

// groupHandlers gathers the handlers that run the same code, each group where
// its first stood. No two listen for one event on one element, so nothing
// tells the order they are added in.
func (g *htmlGen) groupHandlers() []*handlerGroup {
	key := func(h eventHandler, body string) string {
		return fmt.Sprintf("%s\x00%t\x00%t\x00%s\x00%s", h.event, h.hasParam, h.isAsync, body, strings.Join(g.reactiveUpdaterCalls(h.mutated), "\n"))
	}
	alike := map[string]int{}
	for _, h := range g.handlers {
		if len(h.args) > 0 {
			alike[key(h, h.template)]++
		}
	}
	var out []*handlerGroup
	byKey := map[string]*handlerGroup{}
	for _, h := range g.handlers {
		k, tabled := key(h, h.body), false
		if t := key(h, h.template); len(h.args) > 0 && alike[t] >= minTabled {
			k, tabled = "\x00"+t, true
		}
		group := byKey[k]
		if group == nil {
			group = &handlerGroup{tabled: tabled}
			byKey[k] = group
			out = append(out, group)
		}
		group.handlers = append(group.handlers, h)
	}
	return out
}

func (g *htmlGen) emitHandlers(b *strings.Builder) {
	for _, group := range g.groupHandlers() {
		h := group.handlers[0]
		body, varying := h.body, []int(nil)
		if group.tabled {
			body = h.template
			for i, a := range h.args {
				if slices.ContainsFunc(group.handlers, func(o eventHandler) bool { return o.args[i].js != a.js }) {
					varying = append(varying, i)
					body = strings.ReplaceAll(body, a.placeholder(), a.name)
				} else {
					body = strings.ReplaceAll(body, a.placeholder(), a.js)
				}
			}
		}
		on := h.elemID
		if len(group.handlers) > 1 {
			on = "$el"
			names := []string{on}
			for _, i := range varying {
				names = append(names, h.args[i].name)
			}
			rows := make([]string, len(group.handlers))
			for r, h := range group.handlers {
				row := []string{h.elemID}
				for _, i := range varying {
					row = append(row, h.args[i].js)
				}
				rows[r] = strings.Join(row, ", ")
			}
			if len(varying) > 0 {
				fmt.Fprintf(b, "for (const [%s] of [\n  [%s]\n]) {\n", strings.Join(names, ", "), strings.Join(rows, "],\n  ["))
			} else {
				fmt.Fprintf(b, "for (const %s of [%s]) {\n", on, strings.Join(rows, ", "))
			}
		}
		lines := append([]string{body}, g.reactiveUpdaterCalls(h.mutated)...)
		if g.preview {
			lines = append(lines, "__sngl_sync_state();")
		}
		keyword := "function"
		if h.isAsync {
			keyword = "async function"
		}
		param := ""
		if h.hasParam {
			param = "e"
		}
		fmt.Fprintf(b, "%s.addEventListener(\"%s\", %s(%s) {\n  %s\n});\n", on, h.event, keyword, param, strings.Join(lines, "\n  "))
		if len(group.handlers) > 1 {
			b.WriteString("}\n")
		}
	}
}
