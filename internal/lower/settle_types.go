package lower

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// maxAnonFields is how many of an anonymous struct's fields its name lists.
const maxAnonFields = 3

// settleTypes names each type the lowering declared for a reader: an anonymous
// struct after its fields (`IdElem`), the one copy of a generic after the
// generic, and any other in one word, `Choice__record__string` being
// `ChoiceRecordString`.
//
// The names they are made under are longer because the checker and several
// passes each make them and have to agree without asking one another.
//
// It answers with a name made of others, a generic's copy at an anonymous
// struct, as the settled names spell it.
func settleTypes(pkg *ir.Package, names *spelled) func(string) string {
	for i, sd := range pkg.Structs {
		pkg.Structs[i] = ir.Of(pkg, sd)
	}
	for i, ed := range pkg.Enums {
		pkg.Enums[i] = ir.Of(pkg, ed)
	}
	merges := map[string]func() string{}
	for i, sd := range pkg.MergeStructs {
		sd = ir.Of(pkg, sd)
		pkg.MergeStructs[i] = sd
		merges[mergeName(sd)] = func() string { return mergeName(sd) }
	}
	for i, set := range pkg.MergeSets {
		set.Struct = ir.Of(pkg, set.Struct)
		pkg.MergeSets[i] = set
		merges[ir.MergeSetName(set)] = func() string { return ir.MergeSetName(set) }
	}
	copies := map[ir.Symbol]int{}
	for _, sd := range pkg.Structs {
		copies[sd]++
		if sd.InstanceOf != nil {
			copies[sd.InstanceOf]++
		}
	}
	for _, ed := range pkg.Enums {
		copies[ed]++
		if ed.InstanceOf != nil {
			copies[ed.InstanceOf]++
		}
	}
	free := func(name string) bool {
		if names.taken[name] {
			return false
		}
		for _, f := range names.funcs {
			if f.names[name] {
				return false
			}
		}
		return true
	}
	settled := map[string]string{}
	settle := func(old string, wanted ...string) string {
		if name, ok := settled[old]; ok {
			return name
		}
		name := old
		for i := 0; i < len(wanted) && name == old; i++ {
			if free(wanted[i]) {
				name = wanted[i]
			}
		}
		last := wanted[len(wanted)-1]
		for n := 2; name == old; n++ {
			if s := last + strconv.Itoa(n); free(s) {
				name = s
			}
		}
		names.taken[name] = true
		settled[old] = name
		return name
	}
	for _, sd := range pkg.Structs {
		if sd.Anon && !sd.Frozen {
			sd.Name = settle(sd.Name, anonName(sd))
		}
	}
	// Longest first, one hashed name being the head of another it is numbered
	// from.
	anons := slices.SortedFunc(maps.Keys(settled), func(a, b string) int {
		return cmp.Or(len(b)-len(a), strings.Compare(a, b))
	})
	var pairs []string
	for _, old := range anons {
		pairs = append(pairs, old, "_"+settled[old])
	}
	expand := strings.NewReplacer(pairs...).Replace
	for _, sd := range pkg.Structs {
		if sd.Foreign.Name != "" || sd.Frozen || sd.Anon {
			continue
		}
		switch orig := sd.InstanceOf; {
		case orig != nil && copies[orig] == 1:
			sd.Name = settle(sd.Name, oneWord(orig.Name), oneWord(expand(sd.Name)))
		case orig != nil || sd.AST == nil && strings.Contains(sd.Name, "__"):
			sd.Name = settle(sd.Name, oneWord(expand(sd.Name)))
		}
	}
	for _, ed := range pkg.Enums {
		switch orig := ed.InstanceOf; {
		case ed.Foreign.Name != "" || ed.Frozen || orig == nil:
		case copies[orig] == 1:
			ed.Name = settle(ed.Name, oneWord(orig.Name), oneWord(expand(ed.Name)))
		default:
			ed.Name = settle(ed.Name, oneWord(expand(ed.Name)))
		}
	}
	renameMerges(pkg, merges)
	return expand
}

// renameMerges has each call of a merge helper name it as the backend, which
// writes one per struct, now will.
func renameMerges(pkg *ir.Package, merges map[string]func() string) {
	if len(merges) == 0 {
		return
	}
	seen := map[*ir.Func]bool{}
	ir.WalkExprs(pkg, func(e ir.Expr) error {
		call, ok := e.(*ir.Call)
		if !ok {
			return nil
		}
		fn := call.Func.In(pkg)
		if fn == nil || !fn.Synthesized || seen[fn] {
			return nil
		}
		seen[fn] = true
		if name := merges[fn.Name]; name != nil {
			fn.Name = name()
		}
		return nil
	})
}

// mergeName is the helper that spreads one value of sd over another.
func mergeName(sd *ir.StructDef) string { return "__merge_" + sd.Name }

func anonName(sd *ir.StructDef) string {
	if len(sd.Fields) == 0 {
		return "Empty"
	}
	var b strings.Builder
	for _, f := range sd.Fields[:min(len(sd.Fields), maxAnonFields)] {
		b.WriteString(oneWord(f.Name))
	}
	return b.String()
}

// oneWord is name with each part an underscore divides capitalized and joined.
func oneWord(name string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(name, "_") {
		b.WriteString(upperFirst(part))
	}
	return b.String()
}

// oneWordFunc is oneWord for a func, whose case and leading underscore say
// whether its package exports it.
func oneWordFunc(name string) string {
	head := strings.TrimLeft(name, "_")
	first, rest, _ := strings.Cut(head, "_")
	return name[:len(name)-len(head)] + first + oneWord(rest)
}
