package javascript

import (
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// ComputeHelper is the Helpers flag a call of async.compute sets, for the
// platform to write ComputeHelperJS.
const ComputeHelper = "_snglCompute"

// ComputeHelperJS runs f over args in a worker made from f's source and that
// of the functions it calls, so a page needs no file beside it. A bundler may
// have renamed them, and each one's source says the names it has now. A page
// whose policy allows no such worker answers on its own thread.
const ComputeHelperJS = `function _snglCompute(f, fns, args) {
	const src = fns.map(String).join("\n") + "\nonmessage = (e) => { try { postMessage({ value: (" + f + ")(...e.data) }); } catch (err) { postMessage({ error: String(err && err.message || err) }); } };";
	const url = URL.createObjectURL(new Blob([src], { type: "text/javascript" }));
	return new Promise((resolve, reject) => {
		const here = () => { try { resolve(f(...args)); } catch (err) { reject(err); } };
		let w;
		try { w = new Worker(url); } catch { URL.revokeObjectURL(url); here(); return; }
		const done = () => { w.terminate(); URL.revokeObjectURL(url); };
		w.onmessage = (e) => { done(); if ("error" in e.data) reject(new Error(e.data.error)); else resolve(e.data.value); };
		w.onerror = (e) => { e.preventDefault(); done(); here(); };
		w.postMessage(args);
	});
}`

func init() {
	codegen.DeclareLangImplements(langJS, lower.AsyncComputeIntrinsic)
}

func (jc *JsIRContext) computeCall(n *ir.Call) (string, bool) {
	if fn := n.Func.In(jc.Ctx.Pkg); fn == nil || fn.Intrinsic != lower.AsyncComputeIntrinsic || len(n.Args) == 0 {
		return "", false
	}
	if jc.Ctx.Helpers != nil {
		jc.Ctx.Helpers[ComputeHelper] = true
	}
	var fns []string
	seen := map[*ir.Func]bool{}
	var reach func(root any)
	reach = func(root any) {
		_ = ir.Walk(root, func(m ir.Node) error {
			var fn *ir.Func
			switch x := m.(type) {
			case *ir.Call:
				fn = x.Func.In(jc.Ctx.Pkg)
			case *ir.Ident:
				fn, _ = x.Sym.In(jc.Ctx.Pkg).(*ir.Func)
			}
			if fn == nil || seen[fn] || len(fn.Block) == 0 {
				return nil
			}
			seen[fn] = true
			fns = append(fns, fn.Name)
			reach(fn.Block)
			return nil
		})
	}
	reach(n.Args[0].Value)
	args := make([]string, len(n.Args)-1)
	for i, a := range n.Args[1:] {
		args[i] = jc.EvalExpr(a.Value)
	}
	return "await _snglCompute(" + jc.EvalExpr(n.Args[0].Value) + ", [" + strings.Join(fns, ", ") + "], [" + strings.Join(args, ", ") + "])", true
}
