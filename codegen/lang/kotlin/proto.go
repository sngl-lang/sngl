package kotlin

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// sngl:grpc's call is written as code, as Go's is: a writer and a reader per
// message a call reaches over the program's own classes, and a number and a
// member lookup per enum, in SnglProto, which android writes beside
// MainScreen.kt with the transport, SnglGrpc
// (codegen/platform/android/grpc.kt).

func init() {
	codegen.DeclareLangImplements(langKt, ir.GRPCCallIntrinsic, ir.GRPCStreamIntrinsic)
}

// UsesGRPC reports whether pkg calls a gRPC method anywhere, tests included.
func UsesGRPC(pkg *ir.Package) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && ir.IsGRPC(c.Func.In(pkg)) {
			found = true
		}
		return nil
	})
	return found
}

// ProtoHelpers is SnglProto's source: the helpers of every message and enum
// pkg's calls reach, each once, in pkg (the Kotlin package).
func ProtoHelpers(pkg *ir.Package, ktPkg string) string {
	var nodes []*ir.Codec
	seen := map[string]bool{}
	add := func(t *ir.Type) {
		if t == nil || t.HasTypeParam() {
			return
		}
		for _, n := range ir.PlanCodec(t, ir.CodecProto).Named {
			if k := protoName(pkg, n); !seen[k] {
				seen[k] = true
				nodes = append(nodes, n)
			}
		}
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok {
			if req, resp, ok := ir.ProtoCall(c); ok {
				add(req)
				add(resp)
			}
		}
		return nil
	})
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\n", ktPkg)
	b.WriteString("@Suppress(\"UNUSED_PARAMETER\", \"NAME_SHADOWING\", \"UNUSED_VARIABLE\", \"RedundantExplicitType\")\nobject SnglProto {\n")
	b.WriteString("    fun write(write: (SnglPbWriter) -> Unit): ByteArray = SnglPbWriter().also(write).bytes()\n\n")
	b.WriteString("    fun <T> decode(read: () -> T): SnglPbDecoded<T> = try {\n        SnglPbDecoded(read(), null)\n    } catch (e: SnglPbFail) {\n        SnglPbDecoded(null, e.message)\n    }\n")
	for _, n := range nodes {
		switch n.Kind {
		case ir.CodecOneof:
		case ir.CodecEnum:
			emitKtProtoEnum(pkg, &b, n)
		default:
			emitKtProtoWriter(pkg, &b, n)
			emitKtProtoReader(pkg, &b, n)
		}
	}
	b.WriteString("}\n")
	return b.String()
}

// grpcCall renders a call of grpc.call: the request written by its message's
// writer, carried by SnglGrpc, and the response read by its reader, as the
// async.Result the call answers.
func (kc *KtIRContext) grpcCall(n *ir.Call) (string, bool) {
	req, resp, ok := ir.ProtoCall(n)
	if !ok || req == nil {
		return "", false
	}
	arg := func(name string) string {
		if a := n.ArgFor(name); a != nil {
			return kc.EvalExpr(a)
		}
		return `""`
	}
	life := "0"
	if id := codegen.LifetimeID(kc.Ctx.Pkg, n); id != nil {
		life = kc.EvalExpr(id)
	}
	str := ir.TypString
	reqNode := ir.PlanCodec(req, ir.CodecProto).Root
	respNode := ir.PlanCodec(resp, ir.CodecProto).Root
	failed := kc.EvalExpr(codegen.ResultFailedCode(kc.Ctx.Pkg, n.Type, "server", codegen.HostValue("__g.message", str), codegen.HostValue("__g.code.toString()", str)))
	if n.Func.In(kc.Ctx.Pkg).Intrinsic == ir.GRPCStreamIntrinsic {
		undecoded := kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "decode", codegen.HostValue("__p!!", str)))
		got := kc.EvalExpr(codegen.ResultOK(n.Type, codegen.HostValue("__n", ir.TypInt)))
		queue := kc.EvalExpr(&ir.Select{Operand: n.ArgFor("requests"), Field: "_id", Type: ir.TypInt})
		return fmt.Sprintf("run { val __e = %s; var __n = 0; var __p: String? = null; val __g = SnglGrpc.stream(%s, %s, %s, { __r -> SnglProto.write { SnglProto.write%s(it, __r as %s) } }, %s) { __b -> val __d = SnglProto.decode { SnglProto.read%s(SnglPbReader(__b), \"$\") }; if (__d.error != null) { __p = __d.error; false } else { __n++; __e(__d.value!!); true } }; if (__p != null) %s else if (__g.code != 0) %s else %s }",
			arg("each"), arg("server"), arg("method"), queue, protoName(kc.Ctx.Pkg, reqNode), IRTypeToKt(kc.Ctx.Pkg, req), life, protoName(kc.Ctx.Pkg, respNode), undecoded, failed, got), true
	}
	undecoded := kc.EvalExpr(codegen.ResultFailed(kc.Ctx.Pkg, n.Type, "decode", codegen.HostValue("__d.error", str)))
	got := kc.EvalExpr(codegen.ResultOK(n.Type, codegen.HostValue("__d.value!!", resp)))
	return fmt.Sprintf("run { val __g = SnglGrpc.call(%s, %s, SnglProto.write { SnglProto.write%s(it, %s) }, %s); if (__g.code != 0) %s else { val __d = SnglProto.decode { SnglProto.read%s(SnglPbReader(__g.body), \"$\") }; if (__d.error != null) %s else %s } }",
		arg("server"), arg("method"), protoName(kc.Ctx.Pkg, reqNode), arg("request"), life, failed, protoName(kc.Ctx.Pkg, respNode), undecoded, got), true
}

// protoName is what a message's or an enum's helpers are named after.
func protoName(pkg *ir.Package, n *ir.Codec) string {
	name := IRTypeToKt(pkg, n.Type)
	if ed, ok := n.Type.Decl.In(pkg).(*ir.EnumDef); ok {
		name = EnumName(ed)
	}
	var b strings.Builder
	for _, r := range name {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func emitKtProtoEnum(pkg *ir.Package, b *strings.Builder, n *ir.Codec) {
	name, cls := protoName(pkg, n), EnumName(n.Type.Decl.In(pkg))
	fmt.Fprintf(b, "\n    fun num%s(v: %s): Long = when (v) {\n", name, cls)
	for i, m := range n.Members {
		fmt.Fprintf(b, "        %s.%s -> %dL\n", cls, EnumEntry(m.Name), m.ProtoNumber(i))
	}
	b.WriteString("    }\n")
	fmt.Fprintf(b, "\n    fun member%s(x: Long, path: String): %s = when (x.toInt()) {\n", name, cls)
	seen := map[int]bool{}
	for i, m := range n.Members {
		num := m.ProtoNumber(i)
		if seen[num] {
			continue
		}
		seen[num] = true
		fmt.Fprintf(b, "        %d -> %s.%s\n", num, cls, EnumEntry(m.Name))
	}
	b.WriteString("        else -> throw SnglPbFail(path + \": no member numbered \" + x.toInt())\n    }\n")
}

// ktWireType is the wire type a value of kind is written as.
func ktWireType(kind ir.ProtoKind) int {
	switch kind {
	case ir.ProtoMessage, ir.ProtoString, ir.ProtoBytes:
		return 2
	case ir.ProtoFloat, ir.ProtoFixed32, ir.ProtoSfixed32:
		return 5
	case ir.ProtoDouble, ir.ProtoFixed64, ir.ProtoSfixed64:
		return 1
	}
	return 0
}

func emitKtProtoWriter(pkg *ir.Package, b *strings.Builder, n *ir.Codec) {
	fmt.Fprintf(b, "\n    fun write%s(w: SnglPbWriter, m: %s) {\n", protoName(pkg, n), IRTypeToKt(pkg, n.Type))
	for _, f := range n.Fields {
		field := "m." + SafeIdent(f.Name)
		c := f.Codec
		switch c.Kind {
		case ir.CodecOption:
			fmt.Fprintf(b, "        %s?.let { x -> %s }\n", field, ktAppend(pkg, "w", f.Number, f.Proto, "x", c.Elem))
		case ir.CodecList:
			if ktWireType(f.Proto) != 2 {
				fmt.Fprintf(b, "        if (%s.isNotEmpty()) {\n            w.tag(%d, 2)\n            w.sub { p -> for (v in %s) %s }\n        }\n", field, f.Number, field, ktAppendValue(pkg, "p", f.Proto, "v", c.Elem))
			} else {
				fmt.Fprintf(b, "        for (v in %s) { %s }\n", field, ktAppend(pkg, "w", f.Number, f.Proto, "v", c.Elem))
			}
		case ir.CodecMap:
			fmt.Fprintf(b, "        for (k in %s.keys.sorted()) {\n            w.tag(%d, 2)\n            w.sub { e -> e.tag(1, 2); e.string(k); %s }\n        }\n", field, f.Number, ktAppend(pkg, "e", 2, f.Proto, field+".getValue(k)", c.Elem))
		case ir.CodecStruct:
			fmt.Fprintf(b, "        %s\n", ktAppend(pkg, "w", f.Number, f.Proto, field, c))
		case ir.CodecOneof:
			fmt.Fprintf(b, "        when (val o = %s) {\n", field)
			for _, mem := range c.Fields {
				if mem.Codec != nil {
					fmt.Fprintf(b, "            is %s -> { %s }\n", enumVariant(pkg, c.Type, mem.Name), ktAppend(pkg, "w", mem.Number, mem.Proto, "o.value", mem.Codec))
				}
			}
			b.WriteString("            else -> {}\n        }\n")
		default:
			fmt.Fprintf(b, "        if (%s != %s) { %s }\n", field, ktProtoZero(pkg, c), ktAppend(pkg, "w", f.Number, f.Proto, field, c))
		}
	}
	b.WriteString("    }\n")
}

// ktAppend is the statements writing one record: the tag, and v written as
// kind.
func ktAppend(pkg *ir.Package, w string, num int, kind ir.ProtoKind, v string, c *ir.Codec) string {
	return fmt.Sprintf("%s.tag(%d, %d); %s", w, num, ktWireType(kind), ktAppendValue(pkg, w, kind, v, c))
}

// ktAppendValue writes v as kind, untagged.
func ktAppendValue(pkg *ir.Package, w string, kind ir.ProtoKind, v string, c *ir.Codec) string {
	switch kind {
	case ir.ProtoMessage:
		return fmt.Sprintf("%s.sub { s -> write%s(s, %s) }", w, protoName(pkg, c), v)
	case ir.ProtoString:
		return fmt.Sprintf("%s.string(%s)", w, v)
	case ir.ProtoBytes:
		return fmt.Sprintf("%s.base64(%s)", w, v)
	case ir.ProtoBool:
		return fmt.Sprintf("%s.varint(if (%s) 1L else 0L)", w, v)
	case ir.ProtoEnum:
		return fmt.Sprintf("%s.varint(num%s(%s))", w, protoName(pkg, c), v)
	case ir.ProtoFloat:
		return fmt.Sprintf("%s.fixed32(%s.toFloat().toRawBits())", w, v)
	case ir.ProtoDouble:
		return fmt.Sprintf("%s.fixed64(%s.toDouble().toRawBits())", w, v)
	case ir.ProtoInt32:
		return fmt.Sprintf("%s.varint(%s.toLong().toInt().toLong())", w, v)
	case ir.ProtoUint32:
		return fmt.Sprintf("%s.varint(%s.toLong() and 0xffffffffL)", w, v)
	case ir.ProtoSint32:
		return fmt.Sprintf("%s.zigzag32(%s.toLong().toInt())", w, v)
	case ir.ProtoSint64:
		return fmt.Sprintf("%s.zigzag64(%s.toLong())", w, v)
	case ir.ProtoFixed32, ir.ProtoSfixed32:
		return fmt.Sprintf("%s.fixed32(%s.toLong().toInt())", w, v)
	case ir.ProtoFixed64, ir.ProtoSfixed64:
		return fmt.Sprintf("%s.fixed64(%s.toLong())", w, v)
	}
	return fmt.Sprintf("%s.varint(%s.toLong())", w, v)
}

// ktProtoZero is proto3's zero for a scalar, typed as the field is: a field
// holding it is not written.
func ktProtoZero(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecBool:
		return "false"
	case ir.CodecString:
		return `""`
	case ir.CodecFloat:
		if IRTypeToKt(pkg, c.Type) == "Float" {
			return "0.0f"
		}
		return "0.0"
	case ir.CodecInt:
		switch ktIntType(c.Type) {
		case "Long":
			return "0L"
		case "Int":
			return "0"
		case "UInt":
			return "0u"
		case "ULong":
			return "0uL"
		}
		return "0" + ktFromLong(ktIntType(c.Type))
	case ir.CodecEnum:
		cls := EnumName(c.Type.Decl.In(pkg))
		for i, m := range c.Members {
			if m.ProtoNumber(i) == 0 {
				return cls + "." + EnumEntry(m.Name)
			}
		}
		return cls + "." + EnumEntry(c.Members[0].Name)
	}
	return "null"
}

// ktFromLong converts a Long to the Kotlin integer type kt.
func ktFromLong(kt string) string {
	if kt == "Long" {
		return ""
	}
	return ".to" + kt + "()"
}

// ktNarrow is the Long a value read as kind holds, checked to fit kt where
// kt is narrower than the wire: a value that does not is a decode failure,
// as sngl:json's is, never a different number.
func ktNarrow(read string, kind ir.ProtoKind, kt, at string) string {
	lo, hi := "", ""
	switch kt {
	case "Int":
		lo, hi = "Int.MIN_VALUE.toLong()", "Int.MAX_VALUE.toLong()"
	case "Short":
		lo, hi = "Short.MIN_VALUE.toLong()", "Short.MAX_VALUE.toLong()"
	case "Byte":
		lo, hi = "Byte.MIN_VALUE.toLong()", "Byte.MAX_VALUE.toLong()"
	case "UInt":
		lo, hi = "0L", "0xffffffffL"
	case "UShort":
		lo, hi = "0L", "0xffffL"
	case "UByte":
		lo, hi = "0L", "0xffL"
	}
	switch {
	case lo == "":
		return read + ktFromLong(kt)
	case kind == ir.ProtoInt32 || kind == ir.ProtoSint32 || kind == ir.ProtoSfixed32:
		if kt == "Int" {
			return read + ".toInt()"
		}
	case kind == ir.ProtoUint32 || kind == ir.ProtoFixed32:
		if kt == "UInt" {
			return read + ".toUInt()"
		}
	}
	return fmt.Sprintf("SnglPbReader.narrow(%s, %s, %s, %s)%s", read, lo, hi, at, ktFromLong(kt))
}

// ktProtoStart is what a field of c holds before any record of it is read.
func ktProtoStart(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecOption:
		return "null"
	case ir.CodecList:
		return "ArrayList()"
	case ir.CodecMap:
		return "LinkedHashMap()"
	case ir.CodecStruct:
		return "read" + protoName(pkg, c) + "(SnglPbReader(ByteArray(0)), path)"
	case ir.CodecOneof:
		return enumVariant(pkg, c.Type, c.Fields[0].Name)
	}
	return ktProtoZero(pkg, c)
}

// ktLocalType is the type of the local a field is read into: a list or a
// map the reader adds to.
func ktLocalType(pkg *ir.Package, c *ir.Codec) string {
	switch c.Kind {
	case ir.CodecList:
		return "ArrayList<" + IRTypeToKt(pkg, c.Elem.Type) + ">"
	case ir.CodecMap:
		return "LinkedHashMap<String, " + IRTypeToKt(pkg, c.Elem.Type) + ">"
	}
	return IRTypeToKt(pkg, c.Type)
}

func emitKtProtoReader(pkg *ir.Package, b *strings.Builder, n *ir.Codec) {
	fmt.Fprintf(b, "\n    fun read%s(r: SnglPbReader, path: String): %s {\n", protoName(pkg, n), IRTypeToKt(pkg, n.Type))
	for i, f := range n.Fields {
		fmt.Fprintf(b, "        var f%d: %s = %s\n", i, ktLocalType(pkg, f.Codec), ktProtoStart(pkg, f.Codec))
	}
	b.WriteString("        while (r.more()) {\n            val t = r.tag(path)\n            when ((t ushr 3).toInt()) {\n")
	for i, f := range n.Fields {
		local := "f" + strconv.Itoa(i)
		at := `path + ".` + f.Name + `"`
		c := f.Codec
		switch c.Kind {
		case ir.CodecOneof:
			for _, mem := range c.Fields {
				if mem.Codec == nil {
					continue
				}
				mat := `path + ".` + f.Name + "." + mem.Name + `"`
				fmt.Fprintf(b, "                %d -> { r.want(t, %d, %s, %q); %s = %s(%s) }\n", mem.Number, ktWireType(mem.Proto), mat, mem.Proto, local, enumVariant(pkg, c.Type, mem.Name), ktReadValue(pkg, "r", mem.Proto, mem.Codec, mat))
			}
			continue
		case ir.CodecList:
			if wt := ktWireType(f.Proto); wt != 2 {
				fmt.Fprintf(b, "                %d -> if ((t and 7L).toInt() == 2) { val p = r.sub(); while (p.more()) %s.add(%s) } else { r.want(t, %d, %s, %q); %s.add(%s) }\n",
					f.Number, local, ktReadValue(pkg, "p", f.Proto, c.Elem, at), wt, at, f.Proto, local, ktReadValue(pkg, "r", f.Proto, c.Elem, at))
			} else {
				fmt.Fprintf(b, "                %d -> { r.want(t, 2, %s, %q); %s.add(%s) }\n", f.Number, at, f.Proto, local, ktReadValue(pkg, "r", f.Proto, c.Elem, at))
			}
		case ir.CodecMap:
			fmt.Fprintf(b, "                %d -> {\n                    r.want(t, 2, %s, \"map\")\n                    val e = r.sub()\n                    var k = \"\"\n                    var v: %s = %s\n", f.Number, at, IRTypeToKt(pkg, c.Elem.Type), ktProtoStart(pkg, c.Elem))
			b.WriteString("                    while (e.more()) {\n                        val et = e.tag(path)\n                        when ((et ushr 3).toInt()) {\n")
			fmt.Fprintf(b, "                            1 -> { e.want(et, 2, %s, \"string\"); k = e.string() }\n", at)
			fmt.Fprintf(b, "                            2 -> { e.want(et, %d, %s, %q); v = %s }\n", ktWireType(f.Proto), at, f.Proto, ktReadValue(pkg, "e", f.Proto, c.Elem, at))
			fmt.Fprintf(b, "                            else -> e.skip(et, %s)\n                        }\n                    }\n                    %s[k] = v\n                }\n", at, local)
		case ir.CodecOption:
			fmt.Fprintf(b, "                %d -> { r.want(t, %d, %s, %q); %s = %s }\n", f.Number, ktWireType(f.Proto), at, f.Proto, local, ktReadValue(pkg, "r", f.Proto, c.Elem, at))
		default:
			fmt.Fprintf(b, "                %d -> { r.want(t, %d, %s, %q); %s = %s }\n", f.Number, ktWireType(f.Proto), at, f.Proto, local, ktReadValue(pkg, "r", f.Proto, c, at))
		}
	}
	b.WriteString("                else -> r.skip(t, path)\n            }\n        }\n")
	args := make([]string, len(n.Fields))
	for i, f := range n.Fields {
		args[i] = fmt.Sprintf("%s = f%d", SafeIdent(f.Name), i)
	}
	fmt.Fprintf(b, "        return %s(%s)\n    }\n", IRTypeToKt(pkg, n.Type), strings.Join(args, ", "))
}

// ktReadValue reads one value of kind from r, as the Kotlin type c is.
func ktReadValue(pkg *ir.Package, r string, kind ir.ProtoKind, c *ir.Codec, at string) string {
	wrap := func(read string) string {
		return fmt.Sprintf("try { %s } catch (e: SnglPbFail) { throw SnglPbFail(%s + \": want %s\") }", read, at, kind)
	}
	num := func(read string) string {
		if c.Kind != ir.CodecInt {
			return read
		}
		return ktNarrow(read, kind, ktIntType(c.Type), at)
	}
	switch kind {
	case ir.ProtoMessage:
		return fmt.Sprintf("read%s(%s, %s)", protoName(pkg, c), wrap(r+".sub()"), at)
	case ir.ProtoEnum:
		return fmt.Sprintf("member%s(%s, %s)", protoName(pkg, c), wrap(r+".varint()"), at)
	case ir.ProtoString:
		return wrap(r + ".string()")
	case ir.ProtoBytes:
		return wrap(r + ".base64()")
	case ir.ProtoBool:
		return "(" + wrap(r+".varint()") + " != 0L)"
	case ir.ProtoFloat:
		if IRTypeToKt(pkg, c.Type) == "Float" {
			return "Float.fromBits(" + wrap(r+".fixed32()") + ")"
		}
		return "Float.fromBits(" + wrap(r+".fixed32()") + ").toDouble()"
	case ir.ProtoDouble:
		if IRTypeToKt(pkg, c.Type) == "Float" {
			return "Double.fromBits(" + wrap(r+".fixed64()") + ").toFloat()"
		}
		return "Double.fromBits(" + wrap(r+".fixed64()") + ")"
	case ir.ProtoInt32:
		return num("(" + wrap(r+".varint()") + ".toInt().toLong())")
	case ir.ProtoUint32:
		return num("(" + wrap(r+".varint()") + " and 0xffffffffL)")
	case ir.ProtoSint32:
		return num("(" + wrap(r+".zigzag32()") + ".toLong())")
	case ir.ProtoSint64:
		return num("(" + wrap(r+".zigzag64()") + ")")
	case ir.ProtoFixed32:
		return num("(" + wrap(r+".fixed32()") + ".toLong() and 0xffffffffL)")
	case ir.ProtoSfixed32:
		return num("(" + wrap(r+".fixed32()") + ".toLong())")
	case ir.ProtoFixed64, ir.ProtoSfixed64:
		return num("(" + wrap(r+".fixed64()") + ")")
	}
	return num("(" + wrap(r+".varint()") + ")")
}
