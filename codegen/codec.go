package codegen

import "duckfam.us/sngl/ir"

// The codec intrinsics -- sngl:json's decode and encode, sngl:http's send and
// get -- are answered by each language's own runtime, handed a descriptor of
// the type (ir.PlanCodec). What the call answers is an async.Result, built in
// the program's own types, so each language spells it by translating the IR
// these helpers build around the host names its runtime handed back: the
// language's own struct and enum spelling then names the Result, the Failure
// and the Response, whichever package declared them and however a target
// copied them per instantiation.

// IsCodecCall reports whether c is a call of a codec intrinsic.
func IsCodecCall(pkg *ir.Package, c *ir.Call) bool {
	if c == nil || c.Func.In(pkg) == nil {
		return false
	}
	switch c.Func.In(pkg).Intrinsic {
	case ir.JSONDecodeIntrinsic, ir.JSONEncodeIntrinsic, ir.HTTPSendIntrinsic, ir.HTTPGetIntrinsic:
		return true
	}
	return false
}

// IsLifetimeCall reports whether c calls one of sngl:async's lifetime or
// queue ids, which each language answers from the runtime its codec calls
// use.
func IsLifetimeCall(pkg *ir.Package, c *ir.Call) bool {
	if c == nil || c.Func.In(pkg) == nil {
		return false
	}
	switch c.Func.In(pkg).Intrinsic {
	case "async.begin", "async.end", "async.ended", "async.queueOpen", "async.queueSend", "async.queueClose":
		return true
	}
	return false
}

// LifetimeID is the number of the sngl:async Lifetime an http call is handed,
// as IR, or nil for a call handed none: a language reads it with its own
// spelling of the struct's `_id`.
func LifetimeID(pkg *ir.Package, c *ir.Call) ir.Expr {
	if c == nil || c.Func.In(pkg) == nil || (c.Func.In(pkg).Intrinsic != ir.HTTPSendIntrinsic && c.Func.In(pkg).Intrinsic != ir.HTTPGetIntrinsic && !ir.IsGRPC(c.Func.In(pkg))) {
		return nil
	}
	return HandleID(c.ArgFor("life"))
}

// HandleID is the number a sngl:async Lifetime or Queue holds, as IR: nil for
// none, and for a literal's 0, which async.forever is. Read out of the literal,
// whose type nothing else in the program may name and so nothing declare.
func HandleID(handle ir.Expr) ir.Expr {
	if handle == nil {
		return nil
	}
	if lit, ok := handle.(*ir.StructLit); ok {
		if id := lit.Field("_id"); id != nil {
			if n, ok := id.(*ir.Literal); ok && n.Value == "0" {
				return nil
			}
			return id
		}
	}
	return &ir.Select{Operand: handle, Field: "_id", Type: ir.TypInt}
}

// HostValue is a name the emitted code binds itself, as IR: a language
// renders it as written.
func HostValue(name string, t *ir.Type) *ir.Ident {
	return &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(&Receiver{Name: name, Type: t}), Synthesized: true}
}

// ResultOK is the async.Result of type t holding v.
func ResultOK(t *ir.Type, v ir.Expr) ir.Expr {
	return &ir.StructLit{Type: t, Fields: []ir.FieldInit{{Name: "ok", Value: v}}}
}

// ResultFailed is the async.Result of type t holding a Failure of kind (a
// FailureKind member's name) and message, with no code.
func ResultFailed(pkg *ir.Package, t *ir.Type, kind string, message ir.Expr) ir.Expr {
	ft := ir.MemberPayload(t, "failed")
	f := StructOf(pkg, ft, map[string]ir.Expr{
		"message": message,
		"code":    &ir.Literal{Type: ir.TypString, Value: ""},
	})
	for i, fi := range f.Fields {
		if fi.Name == "kind" {
			f.Fields[i].Value = &ir.Ident{Name: kind, Member: kind, Type: fieldType(ft, "kind")}
		}
	}
	return &ir.StructLit{Type: t, Fields: []ir.FieldInit{{Name: "failed", Value: f}}}
}

// ResultFailedCode is ResultFailed with the Failure's code.
func ResultFailedCode(pkg *ir.Package, t *ir.Type, kind string, message, code ir.Expr) ir.Expr {
	r := ResultFailed(pkg, t, kind, message).(*ir.StructLit)
	f := r.Fields[0].Value.(*ir.StructLit)
	for i := range f.Fields {
		if f.Fields[i].Name == "code" {
			f.Fields[i].Value = code
		}
	}
	return r
}

// StructOf is a literal of struct type t setting each field from vals, in the
// order t declares them.
func StructOf(pkg *ir.Package, t *ir.Type, vals map[string]ir.Expr) *ir.StructLit {
	def, _ := t.Decl.In(pkg).(*ir.StructDef)
	lit := &ir.StructLit{Type: t, Def: ir.RefTo(def)}
	fields, _ := ir.FieldsOf(t)
	for _, f := range fields {
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: f.Name, Value: vals[f.Name]})
	}
	return lit
}

func fieldType(t *ir.Type, name string) *ir.Type {
	fields, _ := ir.FieldsOf(t)
	for _, f := range fields {
		if f.Name == name {
			return f.Type
		}
	}
	return nil
}

// CodecResponse is the Response a request's Result of type t holds, built
// from what the runtime handed back.
func CodecResponse(pkg *ir.Package, t *ir.Type, status, headers, body ir.Expr) ir.Expr {
	return StructOf(pkg, ir.MemberPayload(t, "ok"), map[string]ir.Expr{"status": status, "headers": headers, "body": body})
}

// ResponseFieldTypes are the types of the Response a Result of type t holds:
// its status, headers and body.
func ResponseFieldTypes(t *ir.Type) (status, headers, body *ir.Type) {
	rt := ir.MemberPayload(t, "ok")
	return fieldType(rt, "status"), fieldType(rt, "headers"), fieldType(rt, "body")
}

func ConfirmHook(n *ir.Call) ir.Expr {
	if h := n.ArgFor("hook"); h != nil && !ir.IsNullLiteral(h) {
		return h
	}
	return nil
}

// HTTPHook is what a request call hands sngl:http's answer where the call has
// one: the hook, and the Request it is handed, whose url is the one the
// target spelled with the query, url. Nil where the hook is null, which is
// every build that ships: nothing there provides the answer, and it folds to
// its default (passTestAnswer sets it in a test).
func HTTPHook(pkg *ir.Package, n *ir.Call, url ir.Expr) (hook, req ir.Expr) {
	h := n.ArgFor("hook")
	if h == nil || ir.IsNullLiteral(h) {
		return nil, nil
	}
	ht := h.ExprType()
	if ht == nil || ht.Kind != ir.TypeOption || len(ht.Elems) != 1 || ht.Elems[0].Sig == nil || len(ht.Elems[0].Sig.Params) != 1 {
		return nil, nil
	}
	rt := ht.Elems[0].Sig.Params[0].Type
	fields, _ := ir.FieldsOf(rt)
	typeOf := func(name string) *ir.Type {
		if f := ir.FieldNamed(fields, name); f != nil {
			return f.Type
		}
		return nil
	}
	method := n.ArgFor("method")
	if method == nil {
		method = &ir.Ident{Name: "get", Member: "get", Type: typeOf("method")}
	}
	headers := n.ArgFor("headers")
	if headers == nil {
		headers = &ir.MapLitIR{Type: typeOf("headers")}
	}
	body := n.ArgFor("body")
	if body == nil {
		body = &ir.Literal{Type: ir.TypNull, Value: "null"}
	}
	return h, StructOf(pkg, rt, map[string]ir.Expr{"method": method, "url": url, "headers": headers, "body": body})
}

// NoAnswer begins the message a request fails with where its hook answered
// null.
const NoAnswer = ir.HTTPNoAnswer
