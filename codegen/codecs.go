package codegen

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// Codecs are the descriptors a build's codec calls hand their runtime, which a
// language declares once each rather than build at every call.
type Codecs struct {
	// Groups are the structs and enums the calls reach, each after what it
	// refers to; those that reach each other are one group.
	Groups []CodecGroup
	// Response is the async.Result an http call answers, nil where the build
	// makes none.
	Response *ir.Type
}

type CodecGroup struct {
	Nodes []*ir.Codec
	// Recursive says a node reaches itself, so none can be written whole
	// before all are declared.
	Recursive bool
}

// CodecsOf collects what pkg's calls reach, its tests' included.
func CodecsOf(pkg *ir.Package) Codecs {
	var out Codecs
	plan := &ir.CodecPlan{}
	_ = ir.WalkExprs(pkg, func(e ir.Expr) error {
		c, ok := e.(*ir.Call)
		if !ok || !IsCodecCall(pkg, c) {
			return nil
		}
		if IsHTTPCall(pkg, c) {
			out.Response = c.Type
		}
		if t, format, ok := ir.CodecCall(c); ok && t != nil && !t.HasTypeParam() && !EmptyQuery(t, format) {
			plan.Add(t, format)
		}
		return nil
	})
	out.Groups = codecGroups(plan.Named)
	// A declaration the build copied is reached as itself and as its copy.
	type key struct {
		name  string
		query bool
	}
	declared := map[key]bool{}
	out.Groups = slices.DeleteFunc(out.Groups, func(g CodecGroup) bool {
		k := key{CodecName(pkg, g.Nodes[0]), g.Nodes[0].Format == ir.CodecQuery}
		dup := declared[k]
		for _, n := range g.Nodes {
			declared[key{CodecName(pkg, n), n.Format == ir.CodecQuery}] = true
		}
		return dup
	})
	return out
}

// IsHTTPCall reports whether c is http.send or http.get.
func IsHTTPCall(pkg *ir.Package, c *ir.Call) bool {
	fn := c.Func.In(pkg)
	return fn != nil && (fn.Intrinsic == ir.HTTPSendIntrinsic || fn.Intrinsic == ir.HTTPGetIntrinsic)
}

// EmptyQuery reports whether t is a query that writes nothing.
func EmptyQuery(t *ir.Type, format ir.CodecFormat) bool {
	return format == ir.CodecQuery && len(ir.PlanCodec(t, format).Root.Fields) == 0
}

// codecGroups is nodes' strongly connected components, by Tarjan's algorithm.
func codecGroups(nodes []*ir.Codec) []CodecGroup {
	var (
		groups []CodecGroup
		stack  []*ir.Codec
		index  = map[*ir.Codec]int{}
		low    = map[*ir.Codec]int{}
		visit  func(*ir.Codec)
	)
	visit = func(n *ir.Codec) {
		at := len(index) + 1
		index[n], low[n] = at, at
		stack = append(stack, n)
		self := false
		for _, f := range n.Fields {
			to := f.Codec
			for to.Elem != nil {
				to = to.Elem
			}
			if to.Kind != ir.CodecStruct && to.Kind != ir.CodecEnum {
				continue
			}
			self = self || to == n
			if index[to] == 0 {
				visit(to)
				low[n] = min(low[n], low[to])
			} else if slices.Contains(stack, to) {
				low[n] = min(low[n], index[to])
			}
		}
		if low[n] == index[n] {
			from := slices.Index(stack, n)
			group := slices.Clone(stack[from:])
			stack = stack[:from]
			groups = append(groups, CodecGroup{Nodes: group, Recursive: self || len(group) > 1})
		}
	}
	for _, n := range nodes {
		if index[n] == 0 {
			visit(n)
		}
	}
	return groups
}

// CodecName is what the descriptor of n, a struct or an enum, is named after.
// One written both as JSON and as a query has two, which a language keeps apart
// by n.Format.
func CodecName(pkg *ir.Package, n *ir.Codec) string {
	return codecTypeName(pkg, n.Type)
}

func codecTypeName(pkg *ir.Package, t *ir.Type) string {
	name := t.String()
	if decl := t.Decl.In(pkg); decl != nil {
		name = decl.SymName()
		if ed, ok := decl.(*ir.EnumDef); ok && name == "" {
			name = inlineEnumName(ed)
		}
	} else if len(t.Elems) > 0 {
		name, _, _ = strings.Cut(name, "[")
	}
	name = strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, name)
	// Only a language that keeps generic declarations has arguments here, and
	// `$` is in no name a program writes.
	for _, e := range t.Elems {
		name += "$" + codecTypeName(pkg, e)
	}
	return name
}

// inlineEnumName names an enum written in type position after its members, and
// after what they are written as where that is something else.
func inlineEnumName(ed *ir.EnumDef) string {
	name, wires, renamed := "Enum", "", false
	for _, m := range ed.Members {
		name += strings.ToUpper(m.Name[:1]) + m.Name[1:]
		wires += strconv.Quote(m.WireName())
		renamed = renamed || m.WireName() != m.Name
	}
	if renamed {
		sum := sha256.Sum256([]byte(wires))
		name += "_" + hex.EncodeToString(sum[:])[:6]
	}
	return name
}
