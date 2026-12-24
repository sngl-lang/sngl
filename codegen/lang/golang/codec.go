package golang

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

const (
	jsonRuntime  = "duckfam.us/sngl/pkg/go/sngljson"
	httpRuntime  = "duckfam.us/sngl/pkg/go/snglhttp"
	asyncRuntime = "duckfam.us/sngl/pkg/go/snglasync"
)

func init() {
	codegen.DeclareLangImplements(langGo, ir.JSONDecodeIntrinsic, ir.JSONEncodeIntrinsic, ir.HTTPSendIntrinsic, ir.HTTPGetIntrinsic)
	regImp("http.pathEscape", []string{jsonRuntime}, func(a []string) string { return "sngljson.Escape(" + a[0] + ")" })
}

// codecCall renders a call of json.decode, json.encode, http.send or
// http.get: a call into pkg/go/sngljson or pkg/go/snglhttp handed a
// descriptor of the type, which reads and writes the program's own Go types
// by reflection, and the async.Result built from what it handed back.
func (gc *GoIRContext) codecCall(n *ir.Call) (string, bool) {
	if !codegen.IsCodecCall(gc.Ctx.Pkg, n) {
		return "", false
	}
	t, format, _ := ir.CodecCall(n)
	// The type is spelled at the call, and a date is a time.Time.
	if t.Any(func(x *ir.Type) bool { return ir.IsDateStruct(x) || ir.IsDateTimeStruct(x) }) {
		gc.RequireImport("time")
	}
	arg := func(name string) string {
		if a := n.ArgFor(name); a != nil {
			return gc.EvalExpr(a)
		}
		return ""
	}
	rt := typeToGo(n.Type, gc.site())
	str := ir.TypString
	switch n.Func.In(gc.Ctx.Pkg).Intrinsic {
	case ir.JSONEncodeIntrinsic:
		gc.RequireImport(jsonRuntime)
		return fmt.Sprintf("sngljson.Encode[%s](%s, %s)", typeToGo(t, gc.site()), arg("value"), goCodecNode(gc.Ctx.Pkg, ir.PlanCodec(t, format).Root)), true
	case ir.JSONDecodeIntrinsic:
		gc.RequireImport(jsonRuntime)
		var b strings.Builder
		fmt.Fprintf(&b, "func() %s { __snglV, __snglMsg := sngljson.Decode[%s](%s, %s); ", rt, typeToGo(t, gc.site()), arg("text"), goCodecNode(gc.Ctx.Pkg, ir.PlanCodec(t, format).Root))
		fmt.Fprintf(&b, "if __snglMsg != \"\" { return %s }; ", gc.EvalExpr(codegen.ResultFailed(gc.Ctx.Pkg, n.Type, "decode", codegen.HostValue("__snglMsg", str))))
		fmt.Fprintf(&b, "return %s }()", gc.EvalExpr(codegen.ResultOK(n.Type, codegen.HostValue("__snglV", t))))
		return b.String(), true
	}
	gc.RequireImport(httpRuntime)
	method := `"GET"`
	if n.Func.In(gc.Ctx.Pkg).Intrinsic == ir.HTTPSendIntrinsic {
		method = arg("method")
	}
	url := arg("url")
	// A query with no fields writes nothing, and is read only so that a
	// binding passAsyncOffload made of it is used.
	keep := ""
	if t != nil && !codegen.EmptyQuery(t, format) {
		// Only a query writes through sngljson: a request with none is
		// snglhttp's alone, and Go refuses an import nothing uses.
		gc.RequireImport(jsonRuntime)
		url = fmt.Sprintf("sngljson.WithQuery(%s, sngljson.Query(%s, %s))", url, arg("query"), goCodecNode(gc.Ctx.Pkg, ir.PlanCodec(t, format).Root))
	} else if _, ok := n.ArgFor("query").(*ir.Ident); ok {
		keep = "_ = " + arg("query") + "; "
	}
	headers, body := arg("headers"), arg("body")
	if headers == "" {
		headers = "nil"
	}
	if body == "" {
		body = "nil"
	}
	ctx := "context.Background()"
	if id := codegen.LifetimeID(gc.Ctx.Pkg, n); id != nil {
		gc.RequireImport(asyncRuntime)
		ctx = "snglasync.Context(" + gc.EvalExpr(id) + ")"
	} else {
		gc.RequireImport("context")
	}
	// A test's answer, where one is set, answers in the network's place.
	answer := ""
	if hook, req := codegen.HTTPHook(gc.Ctx.Pkg, n, codegen.HostValue("__snglURL", str)); hook != nil {
		got := codegen.HostValue("(*__snglA)", ir.MemberPayload(n.Type, "ok"))
		none := codegen.HostValue(strconv.Quote(codegen.NoAnswer)+" + __snglURL", str)
		// A lifetime already ended answers `cancelled`, as the network does.
		ended := ""
		if id := codegen.LifetimeID(gc.Ctx.Pkg, n); id != nil {
			ended = fmt.Sprintf("if snglasync.Ended(%s) { return %s }; ", gc.EvalExpr(id), gc.EvalExpr(codegen.ResultFailed(gc.Ctx.Pkg, n.Type, "cancelled", codegen.HostValue(`"cancelled"`, str))))
		}
		answer = fmt.Sprintf("__snglURL := %s; if __snglH := %s; __snglH != nil { %s__snglA := (*__snglH)(%s); if __snglA == nil { return %s }; return %s }; ",
			url, gc.EvalExpr(hook), ended, gc.EvalExpr(req), gc.EvalExpr(codegen.ResultFailed(gc.Ctx.Pkg, n.Type, "transport", none)), gc.EvalExpr(codegen.ResultOK(n.Type, got)))
		url = "__snglURL"
	}
	send := fmt.Sprintf("snglResponse(snglhttp.Send(%s, %s, %s, %s, %s))", ctx, method, url, headers, body)
	if keep == "" && answer == "" {
		return send, true
	}
	return fmt.Sprintf("func() %s { %s%sreturn %s }()", rt, keep, answer, send), true
}

// emitCodecs declares each codec the build's calls hand sngljson, and the
// func that makes a request's Result of what snglhttp answered.
func emitCodecs(pkg *ir.Package, c codegen.Codecs) string {
	var b strings.Builder
	for _, g := range c.Groups {
		if !g.Recursive {
			fmt.Fprintf(&b, "var %s = %s\n\n", goCodecName(pkg, g.Nodes[0]), goCodecLit(pkg, g.Nodes[0], true))
			continue
		}
		// Go refuses a var whose initializer reaches itself, so the group is
		// made in one.
		names := make([]string, len(g.Nodes))
		types := make([]string, len(g.Nodes))
		for i, n := range g.Nodes {
			names[i], types[i] = goCodecName(pkg, n), "*sngljson.Codec"
		}
		fmt.Fprintf(&b, "var %s = func() (%s) {\n", strings.Join(names, ", "), strings.Join(types, ", "))
		for i, n := range g.Nodes {
			fmt.Fprintf(&b, "%s := %s\n", names[i], goCodecLit(pkg, n, false))
		}
		for i, n := range g.Nodes {
			fmt.Fprintf(&b, "%s.Fields = %s\n", names[i], goCodecFields(pkg, n))
		}
		fmt.Fprintf(&b, "return %s\n}()\n\n", strings.Join(names, ", "))
	}
	if c.Response != nil {
		gc := NewIRContext(codegen.NewExprCtx(pkg))
		t := c.Response
		st, ht, bt := codegen.ResponseFieldTypes(t)
		msg := codegen.HostValue("f.Message", ir.TypString)
		failed := func(kind string) string { return gc.EvalExpr(codegen.ResultFailed(pkg, t, kind, msg)) }
		ok := codegen.CodecResponse(pkg, t, codegen.HostValue("r.Status", st), codegen.HostValue("r.Headers", ht), codegen.HostValue("r.Body", bt))
		fmt.Fprintf(&b, "func snglResponse(r snglhttp.Response, f *snglhttp.Failure) %s {\nswitch {\ncase f == nil:\nreturn %s\ncase f.Cancelled:\nreturn %s\ncase f.Timeout:\nreturn %s\n}\nreturn %s\n}\n\n",
			typeToGo(t, gc.site()), gc.EvalExpr(codegen.ResultOK(t, ok)), failed("cancelled"), failed("timeout"), failed("transport"))
	}
	return b.String()
}

func goCodecName(pkg *ir.Package, n *ir.Codec) string {
	prefix := "snglCodec"
	if n.Format == ir.CodecQuery {
		prefix = "snglQuery"
	}
	return prefix + ExportName(codegen.CodecName(pkg, n))
}

// goCodecLit spells n's own codec, a struct's with its fields where asked.
func goCodecLit(pkg *ir.Package, n *ir.Codec, fields bool) string {
	if n.Kind == ir.CodecEnum {
		wires := make([]string, len(n.Members))
		names := make([]string, len(n.Members))
		for i, m := range n.Members {
			wires[i], names[i] = strconv.Quote(m.WireName()), strconv.Quote(m.Name)
		}
		return fmt.Sprintf("&sngljson.Codec{\nKind: sngljson.Enum,\nWires: []string{%s},\nNames: []string{%s},\n}", strings.Join(wires, ", "), strings.Join(names, ", "))
	}
	if !fields {
		return "&sngljson.Codec{Kind: sngljson.Struct}"
	}
	return "&sngljson.Codec{Kind: sngljson.Struct, Fields: " + goCodecFields(pkg, n) + "}"
}

func goCodecFields(pkg *ir.Package, n *ir.Codec) string {
	if len(n.Fields) == 0 {
		return "nil"
	}
	var b strings.Builder
	b.WriteString("[]sngljson.Field{\n")
	for _, f := range n.Fields {
		fmt.Fprintf(&b, "{Wire: %s, Codec: %s},\n", strconv.Quote(f.Wire), goCodecNode(pkg, f.Codec))
	}
	b.WriteString("}")
	return b.String()
}

// goCodecNode refers to c's codec: a struct's and an enum's by the name it is
// declared under.
func goCodecNode(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecStruct, ir.CodecEnum:
		return goCodecName(pkg, c)
	case ir.CodecOption, ir.CodecList, ir.CodecMap:
		return fmt.Sprintf("sngljson.%sOf(%s)", goCodecKind[c.Kind], goCodecNode(pkg, c.Elem))
	}
	return fmt.Sprintf("sngljson.%sCodec", goCodecKind[c.Kind])
}

var goCodecKind = map[ir.CodecKind]string{
	ir.CodecBool:     "Bool",
	ir.CodecInt:      "Int",
	ir.CodecFloat:    "Float",
	ir.CodecString:   "String",
	ir.CodecDate:     "Date",
	ir.CodecDatetime: "Datetime",
	ir.CodecOption:   "Option",
	ir.CodecList:     "List",
	ir.CodecMap:      "Map",
}
