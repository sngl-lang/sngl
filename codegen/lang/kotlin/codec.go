package kotlin

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// The runtime behind the codec intrinsics is SnglCodec, a class android
// writes beside MainScreen.kt in the program's own package
// (codegen/platform/android/codec.kt) when the program reaches one; so the
// emitted code names it bare.

func init() {
	codegen.DeclareLangImplements(langKt, ir.JSONDecodeIntrinsic, ir.JSONEncodeIntrinsic, ir.HTTPSendIntrinsic, ir.HTTPGetIntrinsic)
	codegen.RegisterIntrinsic(langKt, "http.pathEscape", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.escape(" + tr(args[0]) + ")", nil
	})
	// A lifetime and a queue are the numbers SnglCodec holds them by.
	codegen.RegisterIntrinsic(langKt, "async.begin", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.begin()", nil
	})
	codegen.RegisterIntrinsic(langKt, "async.end", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.end(" + tr(args[0]) + ")", nil
	})
	codegen.RegisterIntrinsic(langKt, "async.ended", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.ended(" + tr(args[0]) + ")", nil
	})
	codegen.RegisterIntrinsic(langKt, "async.queueOpen", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.queueOpen()", nil
	})
	codegen.RegisterIntrinsic(langKt, "async.queueSend", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.queueSend(" + tr(args[0]) + ", " + tr(args[1]) + ")", nil
	})
	codegen.RegisterIntrinsic(langKt, "async.queueClose", func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "SnglCodec.queueClose(" + tr(args[0]) + ")", nil
	})
}

// UsesCodec reports whether pkg calls a codec intrinsic anywhere, tests
// included, pathEscape, a lifetime id, a gRPC method, a sngl:sql
// statement, Alert.confirm or async.compute: what makes android write SnglCodec.
func UsesCodec(pkg *ir.Package) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && (codegen.IsCodecCall(pkg, c) || codegen.IsLifetimeCall(pkg, c) || c.Func.In(pkg) != nil && (c.Func.In(pkg).Intrinsic == "http.pathEscape" || c.Func.In(pkg).Intrinsic == ir.AlertConfirmID || c.Func.In(pkg).Intrinsic == ir.AsyncComputeIntrinsic) || ir.IsGRPC(c.Func.In(pkg)) || ir.IsSQL(c.Func.In(pkg))) {
			found = true
		}
		return nil
	})
	return found
}

// codecCall renders a call of a codec intrinsic over SnglCodec. A request is
// a call of a suspend function, made where its caller waits for it.
func (kc *KtIRContext) codecCall(n *ir.Call) (string, bool) {
	if !codegen.IsCodecCall(kc.Ctx.Pkg, n) {
		return "", false
	}
	t, format, _ := ir.CodecCall(n)
	arg := func(name string) string {
		if a := n.ArgFor(name); a != nil {
			return kc.EvalExpr(a)
		}
		return "null"
	}
	str := ir.TypString
	switch n.Func.In(kc.Ctx.Pkg).Intrinsic {
	case ir.JSONEncodeIntrinsic:
		return fmt.Sprintf("SnglCodec.encode(%s, %s)", arg("value"), ktCodec(kc.Ctx.Pkg, ir.PlanCodec(t, format))), true
	case ir.JSONDecodeIntrinsic:
		failed := kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "decode", codegen.HostValue("__r.error!!", str)))
		ok := kc.EvalExpr(codegen.ResultOK(n.Type, codegen.HostValue("__r.value", t)))
		return fmt.Sprintf("run { val __r = SnglCodec.decode(%s, %s); if (__r.error != null) %s else %s }", arg("text"), ktCodec(kc.Ctx.Pkg, ir.PlanCodec(t, format)), failed, ok), true
	}
	method := `"get"`
	if n.Func.In(kc.Ctx.Pkg).Intrinsic == ir.HTTPSendIntrinsic {
		method = arg("method") + ".toString()"
	}
	url := arg("url")
	if t != nil && len(ir.PlanCodec(t, format).Root.Fields) > 0 {
		url = fmt.Sprintf("SnglCodec.withQuery(%s, %s, %s)", url, arg("query"), ktCodec(kc.Ctx.Pkg, ir.PlanCodec(t, format)))
	}
	headers := arg("headers")
	if n.ArgFor("headers") == nil {
		headers = "emptyMap()"
	}
	life := "0"
	if id := codegen.LifetimeID(kc.Ctx.Pkg, n); id != nil {
		life = kc.EvalExpr(id)
	}
	// A test's answer, where one is set, answers in the network's place.
	hook, req := codegen.HTTPHook(kc.Ctx.Pkg, n, codegen.HostValue("__u", str))
	sendURL := url
	if hook != nil {
		sendURL = "__u"
	}
	st, ht, bt := codegen.ResponseFieldTypes(n.Type)
	msg := codegen.HostValue("__r.message", str)
	resp := codegen.CodecResponse(kc.Ctx.Pkg, n.Type, codegen.HostValue("__r.status", st), codegen.HostValue("__r.headers", ht), codegen.HostValue("__r.body", bt))
	call := fmt.Sprintf("run { val __r = SnglCodec.send(%s, %s, %s, %s, %s); if (__r.failed) (if (__r.cancelled) %s else if (__r.timeout) %s else %s) else %s }",
		method, sendURL, headers, arg("body"), life,
		kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "cancelled", msg)), kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "timeout", msg)), kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "transport", msg)),
		kc.EvalExpr(codegen.ResultOK(n.Type, resp)))
	if hook != nil {
		none := codegen.HostValue(Quote(codegen.NoAnswer)+" + __u", str)
		got := codegen.HostValue("__a", ir.MemberPayload(n.Type, "ok"))
		// A lifetime already ended answers `cancelled`, as the network does.
		cancelled := kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "cancelled", codegen.HostValue(`"cancelled"`, str)))
		call = fmt.Sprintf("run { val __u = %s; val __h = %s; if (__h != null) { if (SnglCodec.ended(%s)) %s else { val __a = __h(%s); if (__a == null) %s else %s } } else %s }",
			url, kc.EvalExpr(hook), life, cancelled, kc.EvalExpr(req), kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "transport", none)), kc.EvalExpr(codegen.ResultOK(n.Type, got)), call)
	}
	return call, true
}

// ktCodec spells a codec plan as a SnglCodec: an expression, or a block
// declaring each struct and enum first where the plan names any, so a type
// that holds itself points back at its own. A struct carries how to build
// one from its fields' values and how to read them back, which is what
// Kotlin, having no reflection here, cannot find out for itself. Every codec
// is typed by its value (SnglCodec<T>), so neither holds a cast: a field is
// `a.at(i)`, typed by the constructor parameter it is passed to. Each was
// `a[i] as T`, which Kotlin cannot check for a List<T> or a Map, and warned
// about at every such field.
func ktCodec(pkg *ir.Package, p *ir.CodecPlan) string {
	if len(p.Named) == 0 {
		return ktCodecNode(pkg, p.Root)
	}
	var b strings.Builder
	b.WriteString("run { ")
	for _, n := range p.Named {
		kind := "STRUCT"
		if n.Kind == ir.CodecEnum {
			kind = "ENUM"
		}
		fmt.Fprintf(&b, "val c%d = SnglCodec<%s>(SnglCodec.%s); ", n.ID, IRTypeToKt(pkg, n.Type), kind)
	}
	for _, n := range p.Named {
		if n.Kind == ir.CodecEnum {
			wires := make([]string, len(n.Members))
			values := make([]string, len(n.Members))
			for i, m := range n.Members {
				wires[i] = Quote(m.WireName())
				values[i] = EnumName(n.Type.Decl.In(pkg)) + "." + EnumEntry(m.Name)
			}
			fmt.Fprintf(&b, "c%d.wires = listOf(%s); c%d.values = listOf(%s); ", n.ID, strings.Join(wires, ", "), n.ID, strings.Join(values, ", "))
			continue
		}
		cls := IRTypeToKt(pkg, n.Type)
		fields := make([]string, len(n.Fields))
		args := make([]string, len(n.Fields))
		reads := make([]string, len(n.Fields))
		for i, f := range n.Fields {
			fields[i] = fmt.Sprintf("SnglCodecField(%s, %s)", Quote(f.Wire), ktCodecNode(pkg, f.Codec))
			args[i] = fmt.Sprintf("%s = a.at(%d)", SafeIdent(f.Name), i)
			reads[i] = "v." + SafeIdent(f.Name)
		}
		fmt.Fprintf(&b, "c%d.fields = listOf(%s); ", n.ID, strings.Join(fields, ", "))
		fmt.Fprintf(&b, "c%d.make = { a -> %s(%s) }; ", n.ID, cls, strings.Join(args, ", "))
		fmt.Fprintf(&b, "c%d.read = { v -> listOf<Any?>(%s) }; ", n.ID, strings.Join(reads, ", "))
	}
	fmt.Fprintf(&b, "%s }", ktCodecNode(pkg, p.Root))
	return b.String()
}

func ktCodecNode(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecStruct, ir.CodecEnum:
		return "c" + strconv.Itoa(c.ID)
	case ir.CodecOption:
		return "SnglCodec.option(" + ktCodecNode(pkg, c.Elem) + ")"
	case ir.CodecList:
		return "SnglCodec.list(" + ktCodecNode(pkg, c.Elem) + ")"
	case ir.CodecMap:
		return "SnglCodec.map(" + ktCodecNode(pkg, c.Elem) + ")"
	}
	return "SnglCodec." + ktCodecScalar(pkg, c) + "()"
}

// ktCodecScalar names the factory of a scalar's codec: one per Kotlin type,
// since each integer width reads and writes its own type.
func ktCodecScalar(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecBool:
		return "bool"
	case ir.CodecInt:
		return strings.ToLower(ktIntType(c.Type))
	case ir.CodecFloat:
		if IRTypeToKt(pkg, c.Type) == "Float" {
			return "float32"
		}
		return "float"
	case ir.CodecDate:
		return "date"
	case ir.CodecDatetime:
		return "datetime"
	}
	return "string"
}
