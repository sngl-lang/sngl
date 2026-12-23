package golang

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// Go reaches C through cgo: a C name is `C.` and the name, `void *` is
// `unsafe.Pointer`, and a conversion is a Go conversion or cgo's own
// `C.CString`.
var _ codegen.CInterop = (*GoIRContext)(nil)

// cgoNames is cgo's name for each C type C spells in more than one word.
var cgoNames = map[string]string{
	"signed char":        "schar",
	"unsigned char":      "uchar",
	"unsigned short":     "ushort",
	"unsigned int":       "uint",
	"unsigned":           "uint",
	"unsigned long":      "ulong",
	"long long":          "longlong",
	"unsigned long long": "ulonglong",
}

// CTypeToGo is t as cgo spells it, with no import beside it: `*C.cairo_t`,
// `C.int`, `unsafe.Pointer`. const is C's alone; cgo drops it.
func CTypeToGo(t *ir.CType) string {
	if t.Name == "void" && t.Ptr > 0 {
		return strings.Repeat("*", t.Ptr-1) + "unsafe.Pointer"
	}
	name := t.Name
	if n, ok := cgoNames[name]; ok {
		name = n
	}
	return strings.Repeat("*", t.Ptr) + "C." + name
}

// CType is t as cgo spells it, requiring `unsafe` where the spelling names it.
func (gc *GoIRContext) CType(t *ir.CType) string {
	s := CTypeToGo(t)
	if strings.Contains(s, "unsafe.") {
		gc.RequireImport("unsafe")
	}
	return s
}

// CConvert is x as cgo writes it: a string is copied with `C.CString`, or
// encoded by cbind.UTF16 into Go memory valid for the call, a number
// converted to its C type, and a pointer converted through
// `unsafe.Pointer`, since cgo converts no C pointer to another. A chain of
// pointer casts is the last of them, and none where the value is that
// already.
func (gc *GoIRContext) CConvert(x *ir.CConvert) string {
	switch x.Kind {
	case ir.CConvertCallback:
		// The closure: CCall makes it the context, and hands C the
		// dispatcher for its type in its place.
		return gc.EvalExpr(x.Operand)
	case ir.CConvertContext, ir.CConvertRelease:
		return "nil"
	case ir.CConvertHeld:
		// The value: CCall registers it, and hands C the context finding it.
		return gc.EvalExpr(x.Operand)
	case ir.CConvertStruct:
		return gc.cValueIn(x.Type, nil, gc.EvalExpr(x.Operand))
	}
	operand := gc.EvalExpr(x.Operand)
	switch x.Kind {
	case ir.CConvertString:
		return "C.CString(" + operand + ")"
	case ir.CConvertNumber:
		return gc.castType(x) + "(" + operand + ")"
	case ir.CConvertUTF16:
		gc.RequireImport("duckfam.us/sngl/pkg/go/cbind")
		gc.RequireImport("unsafe")
		return "(" + gc.CType(x.To) + ")(unsafe.Pointer(cbind.UTF16(" + operand + ")))"
	}
	// A number made a pointer -- a WM_NOTIFY's LPARAM the NMHDR it points
	// to -- is C's to make, through the integer type it is (CShims).
	if x.Via.In(gc.Ctx.Pkg) != nil && x.Via.In(gc.Ctx.Pkg).CCastFromInt() {
		v := "C." + shimName(x.Via.In(gc.Ctx.Pkg)) + "(" + gc.CType(&ir.CType{Name: x.Via.In(gc.Ctx.Pkg).CIntOf()}) + "(" + operand + "))"
		if t := gc.castType(x); t != gc.CType(x.To) {
			gc.RequireImport("unsafe")
			v = "(" + t + ")(unsafe.Pointer(" + v + "))"
		}
		return v
	}
	from := x.Operand
	for {
		in, ok := from.(*ir.CConvert)
		if !ok || !gc.pointerCast(in) {
			break
		}
		from = in.Operand
	}
	if from != x.Operand {
		operand = gc.EvalExpr(from)
	}
	if gc.sameCPointer(from.ExprType(), x) {
		return operand
	}
	gc.RequireImport("unsafe")
	if x.To.IsVoidPointer() {
		return "unsafe.Pointer(" + operand + ")"
	}
	if !ir.CTypeOf(from.ExprType()).IsVoidPointer() {
		operand = "unsafe.Pointer(" + operand + ")"
	}
	return "(" + gc.castType(x) + ")(" + operand + ")"
}

// pointerCast reports whether x makes one pointer of another, a typedef
// declared as a pointer (`gpointer`) among them.
func (gc *GoIRContext) pointerCast(x *ir.CConvert) bool {
	if via := x.Via.In(gc.Ctx.Pkg); via != nil && via.CCastFromInt() {
		return false
	}
	if x.Kind == ir.CConvertPointer {
		return true
	}
	sd, ok := x.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef)
	return ok && x.Kind == ir.CConvertNumber && sd.Foreign.CPointer
}

// sameCPointer reports whether t is already the Go type x converts to: one
// C pointer, spelled by one package's cgo.
func (gc *GoIRContext) sameCPointer(t *ir.Type, x *ir.CConvert) bool {
	ct := ir.CTypeOf(t)
	if ct == nil || ct.Ptr == 0 || ct.Ptr != x.To.Ptr || ct.Name != x.To.Name || gc.calls() == ir.CCallsPurego {
		return false
	}
	return strings.Contains(gc.goType(t), "C.") == strings.Contains(gc.castType(x), "C.")
}

// castType is the type x converts to as Go spells it: the wrapper package's
// where the struct declaring it has one (`cgo.PGtkLabel`), since a program
// calling C through wrappers has no `C` of its own, and cgo's otherwise.
func (gc *GoIRContext) castType(x *ir.CConvert) string {
	if sd, ok := x.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok && x.Type.Kind == ir.TypeStruct && gc.Wrapping == "" && wrapper(&sd.Foreign, gc.calls()) != nil {
		return gc.goType(x.Type)
	}
	return gc.CType(x.To)
}

// CCall is c, a call of a C function, with its arguments rendered. A C
// function's number comes back as cgo's type for it, which a Go int or
// float64 is not assignable from, so it is converted back, and a C struct
// field by field: the arguments went the other way in lower.CMarshal.
//
// A callback crosses as the dispatcher cgo exports for its type (ccallback.go)
// and the closure as the context, registered for as long as the callback is
// held: for the call, until C calls the release a `#[c.release]` parameter is
// handed, or for the rest of the program where the parameter is `#[retains]`.
//
// A `ref` C fills is a C temp the call is handed the address of, which the
// call hands back as lower.RefParams made it: the one value, or the record of
// the result and each one.
func (gc *GoIRContext) CCall(c *ir.Call, args []string) string {
	fn := c.Func.In(gc.Ctx.Pkg)
	if gc.calls() == ir.CCallsPurego {
		return gc.puregoCall(fn, args)
	}
	off := len(args) - len(fn.Params)
	if off < 0 {
		return gc.cCall(fn, args)
	}
	args = slices.Clone(args)
	// A handle the program holds as a wrapper package's type -- calling a
	// function no wrapper covers directly -- is that package's cgo pointer,
	// which the program's own cgo takes through unsafe.Pointer.
	if gc.Wrapping == "" && gc.calls() == ir.CCallsWrapper {
		for i, p := range fn.Params {
			sd, ok := p.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef)
			if !ok || p.Type.Kind != ir.TypeStruct || sd.IsCStruct() || sd.Foreign.C == nil || wrapper(&sd.Foreign, gc.calls()) == nil {
				continue
			}
			gc.RequireImport("unsafe")
			// A typedef whose declaration says nothing of a pointer is a
			// number (GLib's gboolean, which a gir: class's boolean set by
			// name crossed as, cmd/sngl/testdata/gtk4_prop_by_name_runs.txt)
			// or a pointer (Win32's HWND, cmd/sngl/testdata/
			// c_win32_interop_runs.txt), which Go converts alike only as
			// what each is: its bits, the two packages' one C type.
			if sd.Foreign.C.Ptr == 0 && !sd.Foreign.CPointer {
				ct := gc.CType(sd.Foreign.C)
				args[off+i] = "func(v " + gc.goType(p.Type) + ") " + ct + " { return *(*" + ct + ")(unsafe.Pointer(&v)) }(" + args[off+i] + ")"
				continue
			}
			args[off+i] = "(" + gc.CType(sd.Foreign.C) + ")(unsafe.Pointer(" + args[off+i] + "))"
		}
	}
	// An option of a pointer handle is the pointer to C, NULL for none, as
	// one C answers is (cCall); Go's is a pointer to it, which the program's
	// own cgo hands C what it points to. A wrapper package's takes the option
	// and does so itself (cgogen).
	if gc.Wrapping == "" {
		for i, p := range fn.Params {
			if !optionOfPointer(gc.Ctx.Pkg, p.Type) || p.CAlias.IsCHeld() || args[off+i] == "nil" {
				continue
			}
			gc.RequireImport("unsafe")
			t := gc.CType(ir.CTypeOf(p.Type.Elems[0]))
			args[off+i] = "func() " + t + " { if p := " + args[off+i] + "; p != nil { return (" + t + ")(unsafe.Pointer(*p)) }; return nil }()"
		}
	}
	// A pointer handed for a function pointer C may be handed NULL for --
	// GLib's GDestroyNotify, written `#[c.type("GDestroyNotify")] notify
	// option[c.pointer]` -- crosses at the typedef #[c.type] names: cgo
	// holds a function pointer as `*[0]byte`, which no data pointer is.
	for i, p := range fn.Params {
		if !cFuncPointer(gc.Ctx.Pkg, p) || args[off+i] == "nil" {
			continue
		}
		gc.RequireImport("unsafe")
		args[off+i] = "(" + gc.CType(p.CFuncType) + ")(unsafe.Pointer(" + args[off+i] + "))"
	}
	var body []string
	var outs []string
	for i, p := range fn.Params {
		if p.Type == nil || p.Type.Kind != ir.TypeRef {
			continue
		}
		tmp := fmt.Sprintf("__snglOut%d", i)
		elem := p.Type.Elems[0]
		// A string C stores and hands over (#[c.frees]): C is handed a
		// pointer to NULL to fill.
		if elem.Kind == ir.TypeString {
			body = append(body, tmp+" := (*C.char)(nil)")
			args[off+i] = "&" + tmp
			outs = append(outs, gc.cStringOut(tmp, p.CFrees, false))
			continue
		}
		// An option of a pointer handle C stores one through -- GLib's
		// GError ** -- is handed a pointer to NULL, as GLib asks of an
		// error, and what C stored is the option, a pointer to the pointer
		// as one C answers is (cCall).
		if ir.IsCPointerOption(elem) {
			ct, t := gc.CType(ir.CTypeOf(elem.Elems[0])), gc.pointerOptionElem(elem)
			body = append(body, tmp+" := ("+ct+")(nil)")
			args[off+i] = "&" + tmp
			v := "p"
			if t != ct {
				gc.RequireImport("unsafe")
				v = "(" + t + ")(unsafe.Pointer(p))"
			}
			outs = append(outs, "func(p "+ct+") *"+t+" { if p == nil { return nil }; v := "+v+"; return &v }("+tmp+")")
			continue
		}
		// A struct holding a string keeps it, which is not read back:
		// the value handed in, read once.
		if cStructPins(gc.Ctx.Pkg, elem) {
			in := fmt.Sprintf("__snglIn%d", i)
			body = append(body, in+" := "+args[off+i], tmp+" := "+gc.cValueIn(elem, p.CAlias, in))
			args[off+i] = "&" + tmp
			outs = append(outs, gc.cValueOut(elem, p.CAlias, tmp, in))
			continue
		}
		body = append(body, tmp+" := "+gc.cValueIn(elem, p.CAlias, args[off+i]))
		args[off+i] = "&" + tmp
		outs = append(outs, gc.cValueOut(elem, p.CAlias, tmp))
	}
	// What a C struct's string fields point to is pinned for the call.
	if slices.ContainsFunc(fn.Params, func(p *ir.Param) bool {
		t := p.Type
		if t != nil && t.Kind == ir.TypeRef {
			t = t.Elems[0]
		}
		return cStructPins(gc.Ctx.Pkg, t)
	}) {
		gc.RequireImport("duckfam.us/sngl/pkg/go/cbind")
		body = append([]string{"var " + pinsName + " cbind.Pins", "defer " + pinsName + ".Unpin()"}, body...)
	}
	// A callback C calls with no context is the function cgo exports for
	// the program's function the argument names (cstatic.go).
	for i, p := range fn.Params {
		if !p.CStatic {
			continue
		}
		if gc.Wrapping != "" {
			args[off+i] = staticArg(WrapperStaticName(fn, p), p, args[off+i])
			continue
		}
		callee := ir.StaticCallee(gc.Ctx.Pkg, c.Args[off+i].Value)
		if callee == nil {
			panic(fmt.Sprintf("calling %s, whose static callback %s is handed no function of a package", fn.Foreign.Name, p.Name))
		}
		args[off+i] = staticArg(staticName(callee), p, args[off+i])
	}
	cb := slices.IndexFunc(fn.Params, func(p *ir.Param) bool {
		return !p.CompilerPassed() && !p.CStatic && p.Type != nil && p.Type.Kind == ir.TypeFunc
	})
	ctx := slices.IndexFunc(fn.Params, func(p *ir.Param) bool { return p.CContext })
	rel := slices.IndexFunc(fn.Params, func(p *ir.Param) bool { return p.CRelease })
	if cb >= 0 && ctx >= 0 {
		closure := args[off+cb]
		args[off+cb] = callbackName(fn.Params[cb].Type.Sig) + "Ptr()"
		// A context the C function spells otherwise than `void *` -- GLib's
		// gpointer -- is a type of cgo's own.
		asContext := func(v string) string {
			if t := ir.CTypeOf(fn.Params[ctx].Type); !t.IsVoidPointer() {
				return gc.CType(t) + "(" + v + ")"
			}
			return v
		}
		// A function pointer is cgo's *[0]byte, which any C function
		// pointer type is assignable from: GClosureNotify takes it as it is.
		if rel >= 0 {
			args[off+rel] = "snglReleasePtr()"
		}
		if rel >= 0 || fn.Params[cb].Transfer == ir.TransferRetains {
			args[off+ctx] = asContext("snglContext(" + closure + ")")
		} else {
			args[off+ctx] = asContext("__snglCtx")
			body = append([]string{"__snglCtx := snglContext(" + closure + ")", "defer snglRelease(__snglCtx)"}, body...)
		}
	}
	// A held value is registered as a closure is, until C calls the
	// release, and crosses as the context finding it: a pointer typedef
	// #[c.type] names, GLib's gpointer, is a type of cgo's own.
	if held := slices.IndexFunc(fn.Params, func(p *ir.Param) bool { return p.CAlias.IsCHeld() }); held >= 0 && rel >= 0 {
		v := "snglContext(" + args[off+held] + ")"
		if t := fn.Params[held].CFuncType; t != nil {
			v = gc.CType(t) + "(" + v + ")"
		}
		args[off+held] = v
		args[off+rel] = "snglReleasePtr()"
	}
	call := gc.cCall(fn, args)
	if len(body) == 0 {
		return call
	}
	void := fn.Return == nil || fn.Return.Kind == ir.TypeVoid
	var ret string
	switch {
	case len(outs) == 0 && void:
		body = append(body, call)
	case len(outs) == 0:
		ret = call
	case void && len(outs) == 1:
		body = append(body, call)
		ret = outs[0]
	default:
		// The record lower.RefParams declared: the result, then each out.
		def, _ := c.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef)
		var fields []string
		k := 0
		for _, f := range def.Fields {
			if f.Name == "result" {
				body = append(body, "__snglResult := "+call)
				fields = append(fields, ExportName(f.Name)+": __snglResult")
				continue
			}
			fields = append(fields, ExportName(f.Name)+": "+outs[k])
			k++
		}
		if void {
			body = append(body, call)
		}
		ret = gc.goType(c.Type) + "{" + strings.Join(fields, ", ") + "}"
	}
	if ret == "" {
		return "func() { " + strings.Join(body, "; ") + " }()"
	}
	return "func() " + gc.goType(c.Type) + " { " + strings.Join(body, "; ") + "; return " + ret + " }()"
}

func (gc *GoIRContext) cCall(fn *ir.Func, args []string) string {
	name := fn.Foreign.Name
	if shimmedCall(fn) {
		name = shimName(fn)
	}
	call := "C." + name + "(" + strings.Join(args, ", ") + ")"
	if fn.Return != nil {
		switch fn.Return.Kind {
		case ir.TypeInt:
			call = "int(" + call + ")"
		case ir.TypeFloat:
			call = "float64(" + call + ")"
		case ir.TypeBool:
			call = "(" + call + " != 0)"
		case ir.TypeString:
			// The C function keeps what it returns, but where it hands it
			// over (#[c.frees]); the copy is Go's.
			call = gc.cStringOut(call, fn.CFrees, false)
		case ir.TypeStruct:
			if ir.CStructOf(gc.Ctx.Pkg, fn.Return) != nil {
				call = gc.cValueOut(fn.Return, nil, call)
			}
			// A handle a wrapper package spells is its pointer, not the
			// program's own cgo's: a class no wrapper covers, called
			// directly, makes a node the program holds as the wrapper's
			// Widget.
			if sd, ok := fn.Return.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok && gc.Wrapping == "" && !sd.IsCStruct() && wrapper(&sd.Foreign, gc.calls()) != nil {
				gc.RequireImport("unsafe")
				call = "(" + gc.goType(fn.Return) + ")(unsafe.Pointer(" + call + "))"
			}
		case ir.TypeOption:
			if elem := fn.Return.Elems[0]; elem.Kind == ir.TypeString && fn.ReturnCAlias == nil {
				call = gc.cStringOut(call, fn.CFrees, true)
				break
			}
			// A pointer C answers NULL for: Go's option of it is a pointer
			// to the pointer, nil for NULL. A typedef of one (GLib's
			// gpointer) is a pointer where its declaration says so.
			if !fn.ReturnCAlias.IsCHeld() && optionOfPointer(gc.Ctx.Pkg, fn.Return) {
				t := gc.pointerOptionElem(fn.Return)
				call = "func() *" + t + " { p := (" + t + ")(" + call + "); if p == nil { return nil }; return &p }()"
			}
			// What a held parameter registered, found by the pointer C
			// answers: as it is in a wrapper, which cannot name the
			// program's type, and asserted back to it in the program.
			if fn.ReturnCAlias.IsCHeld() {
				gc.RequireImport("unsafe")
				call = "snglClosure(unsafe.Pointer(" + call + "))"
				if gc.Wrapping == "" {
					call = gc.heldOut(fn.Return, call)
				}
			}
		}
	}
	return call
}

// pointerOptionElem is how Go spells the pointer opt, an option of a pointer
// handle, holds, as castType spells a conversion to it: cgo's pointer, which
// a wrapper package's handle type aliases, and the wrapper's type where the
// program holds one.
func (gc *GoIRContext) pointerOptionElem(opt *ir.Type) string {
	elem := opt.Elems[0]
	if sd, ok := elem.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok && gc.Wrapping == "" && wrapper(&sd.Foreign, gc.calls()) != nil {
		return gc.goType(elem)
	}
	return gc.CType(ir.CTypeOf(elem))
}

// cStringOut is v, a `char *` C answered or stored, as the string Go copies
// it to: an option of one is nil where v is NULL. Where frees names the C
// function freeing it (#[c.frees]), v is handed to it once copied, through
// the function freeing it but NULL (freeName).
func (gc *GoIRContext) cStringOut(v, frees string, option bool) string {
	free := ""
	if frees != "" {
		gc.RequireImport("unsafe")
		free = "defer C." + freeName(frees) + "(unsafe.Pointer(p)); "
	}
	if option {
		return "func(p *C.char) *string { if p == nil { return nil }; " + free + "s := C.GoString(p); return &s }(" + v + ")"
	}
	if free == "" {
		return "C.GoString(" + v + ")"
	}
	return "func(p *C.char) string { " + free + "return C.GoString(p) }(" + v + ")"
}

// optionOfPointer reports whether t is an option of a handle whose C type is
// a pointer: written with a `*`, or a typedef its declaration says is one.
func optionOfPointer(pkg *ir.Package, t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeOption || len(t.Elems) != 1 {
		return false
	}
	elem := t.Elems[0]
	ct := ir.CTypeOf(elem)
	return ct != nil && ir.CStructOf(pkg, elem) == nil && (ct.Ptr > 0 || cPointer(pkg, elem))
}

// cFuncPointer reports whether p is a pointer, or an option of one, handed
// where C takes the function-pointer typedef its #[c.type] names: no
// callback, release or held value, which cross as their own.
func cFuncPointer(pkg *ir.Package, p *ir.Param) bool {
	if p.CFuncType == nil || p.CompilerPassed() || p.CStatic || p.CAlias.IsCHeld() || p.CIntPointer() {
		return false
	}
	t := p.Type
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		t = t.Elems[0]
	}
	ct := ir.CTypeOf(t)
	return ct != nil && ir.CStructOf(pkg, t) == nil && (ct.Ptr > 0 || cPointer(pkg, t))
}

// cPointer reports whether t's declaration says its C type is a typedef of
// a pointer (`#[c.native(…, pointer)]`).
func cPointer(pkg *ir.Package, t *ir.Type) bool {
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	return ok && sd.Foreign.CPointer
}

// heldOut is v, the value a C function answering opt, an
// `option[c.held[T]]`, registered, as the option it is: nil where C answered
// NULL or a pointer finding nothing of T's.
func (gc *GoIRContext) heldOut(opt *ir.Type, v string) string {
	t := gc.goType(opt.Elems[0])
	return "func(h any) *" + t + " { if v, ok := h.(" + t + "); ok { return &v }; return nil }(" + v + ")"
}

// cScalar is the C type a SNGL scalar t crosses as, written with alias where
// the declaration names one: a bool is C's `int`, as c.cbool makes one.
func cScalar(t *ir.Type, alias *ir.Alias) *ir.CType {
	if alias != nil && alias.C != nil {
		return alias.C
	}
	if t.Kind == ir.TypeFloat {
		return &ir.CType{Name: "double"}
	}
	return &ir.CType{Name: "int"}
}

// cValueIn is v, a SNGL scalar or C struct of type t, as the C value it
// crosses as: a struct field by field, through a function so v is read once.
//
// A string field points to a copy pinned for the call (cbind.Pins, which
// the call declares as pinsName: cStructPins), stored through
// unsafe.Pointer, since Go spells the field's own pointer type -- LVITEMW's
// LPWSTR -- only as cgo names it. A handle field is the handle.
func (gc *GoIRContext) cValueIn(t *ir.Type, alias *ir.Alias, v string) string {
	if sd := ir.CStructOf(gc.Ctx.Pkg, t); sd != nil {
		ct := gc.CType(sd.Foreign.C)
		if cStructPins(gc.Ctx.Pkg, t) {
			gc.RequireImport("unsafe")
			var body strings.Builder
			body.WriteString("var c " + ct)
			for _, f := range sd.Fields {
				fv := "v." + ExportName(f.Name)
				switch {
				case f.Type.Kind == ir.TypeString && f.CAlias != nil && f.CAlias.C != nil:
					body.WriteString("; *(*unsafe.Pointer)(unsafe.Pointer(&c." + f.Name + ")) = unsafe.Pointer(" + pinsName + ".UTF16(" + fv + "))")
				case f.Type.Kind == ir.TypeString:
					body.WriteString("; *(*unsafe.Pointer)(unsafe.Pointer(&c." + f.Name + ")) = unsafe.Pointer(" + pinsName + ".CString(" + fv + "))")
				default:
					body.WriteString("; c." + f.Name + " = " + gc.cValueIn(f.Type, f.CAlias, fv))
				}
			}
			return "func(v " + gc.goType(t) + ") " + ct + " { " + body.String() + "; return c }(" + v + ")"
		}
		var fields []string
		for _, f := range sd.Fields {
			fields = append(fields, f.Name+": "+gc.cValueIn(f.Type, f.CAlias, "v."+ExportName(f.Name)))
		}
		return "func(v " + gc.goType(t) + ") " + ct + " { return " + ct + "{" + strings.Join(fields, ", ") + "} }(" + v + ")"
	}
	// An option of a `*` handle is NULL for none; Go's is a pointer to it.
	if ir.IsCPointerOption(t) {
		p := gc.pointerOptionElem(t)
		return "func(p *" + p + ") " + p + " { if p == nil { return nil }; return *p }(" + v + ")"
	}
	if ir.CTypeOf(t) != nil {
		return v
	}
	ct := gc.CType(cScalar(t, alias))
	if t.Kind == ir.TypeBool {
		return "func(b bool) " + ct + " { if b { return 1 }; return 0 }(" + v + ")"
	}
	return ct + "(" + v + ")"
}

// cValueOut is v, a C value, as the SNGL scalar or C struct of type t it
// crosses back as. A string field is not read back: it is the one orig,
// the value the program handed C, holds.
func (gc *GoIRContext) cValueOut(t *ir.Type, alias *ir.Alias, v string, orig ...string) string {
	if sd := ir.CStructOf(gc.Ctx.Pkg, t); sd != nil {
		var fields []string
		keep := len(orig) > 0 && cStructPins(gc.Ctx.Pkg, t)
		for _, f := range sd.Fields {
			switch {
			case keep && f.Type.Kind == ir.TypeString:
				fields = append(fields, ExportName(f.Name)+": o."+ExportName(f.Name))
			case keep && cStructPins(gc.Ctx.Pkg, f.Type):
				fields = append(fields, ExportName(f.Name)+": "+gc.cValueOut(f.Type, f.CAlias, "c."+f.Name, "o."+ExportName(f.Name)))
			default:
				fields = append(fields, ExportName(f.Name)+": "+gc.cValueOut(f.Type, f.CAlias, "c."+f.Name))
			}
		}
		if keep {
			return "func(c " + gc.CType(sd.Foreign.C) + ", o " + gc.goType(t) + ") " + gc.goType(t) + " { return " + gc.goType(t) + "{" + strings.Join(fields, ", ") + "} }(" + v + ", " + orig[0] + ")"
		}
		return "func(c " + gc.CType(sd.Foreign.C) + ") " + gc.goType(t) + " { return " + gc.goType(t) + "{" + strings.Join(fields, ", ") + "} }(" + v + ")"
	}
	if ir.IsCPointerOption(t) {
		p := gc.pointerOptionElem(t)
		return "func(p " + p + ") *" + p + " { if p == nil { return nil }; return &p }(" + v + ")"
	}
	if ir.CTypeOf(t) != nil {
		return v
	}
	switch t.Kind {
	case ir.TypeBool:
		return "(" + v + " != 0)"
	case ir.TypeFloat:
		return "float64(" + v + ")"
	}
	return "int(" + v + ")"
}

// pinsName is the cbind.Pins a call handing C a struct holding a string
// declares, which its conversion pins the string's copy with (cValueIn).
const pinsName = "__snglPins"

// cStructPins reports whether t is a C struct holding a string, itself or
// in a C struct it holds: one a call pins a copy of for C (cValueIn).
func cStructPins(pkg *ir.Package, t *ir.Type) bool {
	sd := ir.CStructOf(pkg, t)
	return sd != nil && slices.ContainsFunc(sd.Fields, func(f *ir.StructField) bool {
		return f.Type.Kind == ir.TypeString || cStructPins(pkg, f.Type)
	})
}

// wrapper is the Go wrapper of a C declaration f describes, which `sngl tool
// cgogen` marks beside its C spelling (design/win32.md), or nil where it has
// none, or in a build calling C otherwise than through wrappers
// (ir.Package.CCalls). Go calls the wrapper and spells the type as the
// wrapper package's, and lower.CMarshal converts nothing for it.
func wrapper(f *ir.Foreign, calls ir.CCalls) *ir.Foreign {
	if f.Scheme != "c" || calls != ir.CCallsWrapper {
		return nil
	}
	return f.In("go")
}

// spelling is how Go names the declaration f describes: its wrapper where it
// has one, and f otherwise.
func spelling(f *ir.Foreign, calls ir.CCalls) *ir.Foreign {
	if g := wrapper(f, calls); g != nil {
		return g
	}
	return f
}
