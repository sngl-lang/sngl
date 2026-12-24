package c

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// compute renders async.compute as a call of a function of its own, which
// hands sngl_compute the arguments and room for the answer.
func (c *Context) compute(n *ir.Call) string {
	if len(n.Args) == 0 {
		return c.fail("async.compute of nothing")
	}
	c.file.works, c.file.computes = true, true
	name := "sngl_compute_" + strconv.Itoa(c.file.ncomputes)
	c.file.ncomputes++
	rt := c.typeName(n.Type)
	call := &ir.Call{Callee: n.Args[0].Value, Type: n.Type}
	var fields, params, inits, args, locals []string
	for i, a := range n.Args[1:] {
		t := a.Value.ExprType()
		field := "a" + strconv.Itoa(i)
		fields = append(fields, fmt.Sprintf("\t%s %s;\n", c.typeName(t), field))
		params = append(params, c.typeName(t)+" "+field)
		inits = append(inits, "."+field+" = "+field)
		locals = append(locals, fmt.Sprintf("\t%s %s = c->%s;\n", c.typeName(t), field, field))
		args = append(args, c.EvalExpr(a.Value))
		call.Args = append(call.Args, ir.CallArg{Value: codegen.HostValue(field, t)})
	}
	sig := strings.Join(params, ", ")
	if sig == "" {
		sig = "void"
		inits = []string{"0"}
	}
	body := c.EvalExpr(call)
	c.file.protos = append(c.file.protos, fmt.Sprintf("static %s %s(%s);", rt, name, sig))
	c.file.helper(name, fmt.Sprintf(`struct %[1]s_ctx {
%[2]s	%[3]s out;
};
static void %[1]s_run(void *p) {
	struct %[1]s_ctx *c = p;
%[7]s	c->out = %[4]s;
}
static %[3]s %[1]s(%[5]s) {
	struct %[1]s_ctx c = {%[6]s};
	sngl_compute(%[1]s_run, &c);
	return c.out;
}
`, name, strings.Join(fields, ""), rt, body, sig, strings.Join(inits, ", "), strings.Join(locals, "")))
	return name + "(" + strings.Join(args, ", ") + ")"
}
