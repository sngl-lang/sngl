package ir

import (
	"slices"
	"strconv"
	"strings"
)

// IntrinsicDef describes a function that must be natively implemented by
// codegen backends. The IR only tracks signatures — implementations are
// registered by each language/platform via the codegen registry.
type IntrinsicDef struct {
	Name   string   // PascalCase identifier, e.g. "string.indexOf"
	Params []*Param // parameter signatures
	Return *Type    // return type
	// TypeParams names the type variables Params and Return are written
	// against, in the order Instantiate binds them.
	TypeParams []string
	// Purity is the declaration's: PurityPure for a `const func`, the
	// intrinsic mark's `readonly` or `mutates` flag, and PurityUnknown for one
	// that says neither -- which is not pure.
	Purity Purity
	// MutatesReceiver marks an intrinsic whose first parameter (the receiver)
	// is mutated in place by the native implementation. Reactivity treats a
	// statement-level call as a write to the receiver var, and backends emit
	// an in-place mutation. It returns nothing (markIntrinsic).
	MutatesReceiver bool
	// BuildOnly says no target emits the id: the build's evaluator answers
	// every call, and one it cannot is an error.
	BuildOnly bool
	// Pkg is the library package the declaration lives in -- how a caller asks
	// about a group of intrinsics without matching id spellings.
	Pkg string
	// DeclaredAs is how the declaration is spelled (`list.push`, `tr`), which
	// with Pkg identifies it: RegisterIntrinsic panics on a second declaration
	// of one id, and this is what tells that from the same one re-registered.
	DeclaredAs string
	// Permissions are what the declaration's #[android.permission] marks
	// say, and what a target package restating the id says beside them: the
	// call reaches that target's answer, so it needs what that answer does.
	Permissions []string
	// Receiver is the type a method declaration is attached to, nil for a
	// free function: what a pass synthesizing a call of it names.
	Receiver *Type
}

// Instantiate binds d's type parameters, in TypeParams order. An unbound one
// stays a type variable, so a caller that only needs the arity can pass
// nothing.
func (d IntrinsicDef) Instantiate(args ...*Type) ([]*Param, *Type) {
	if len(d.TypeParams) == 0 || len(args) == 0 {
		return d.Params, d.Return
	}
	bindings := make(map[string]*Type, len(d.TypeParams))
	for i, name := range d.TypeParams {
		if i < len(args) && args[i] != nil {
			bindings[name] = args[i]
		}
	}
	sig := (&FuncSig{Params: d.Params, Return: d.Return}).Substitute(bindings)
	return sig.Params, sig.Return
}

// IntrinsicMethod is the declaration a pass names when it synthesizes a call
// of a generic built-in's intrinsic method, `xs.push(v)`: receiver recv, the
// operand the call is made on, with the parameters and result instantiated at
// recv's element types. ret is the result where no library has registered the
// intrinsic -- IR built by hand, which declares nothing to instantiate.
func IntrinsicMethod(name, id string, recv, ret *Type) *Func {
	fn := &Func{Name: name, Receiver: recv, Intrinsic: id, Return: ret}
	if def := LookupIntrinsic(id); def != nil {
		fn.Purity = def.Purity
		if recv != nil {
			fn.Params, fn.Return = def.Instantiate(recv.Elems...)
		}
	}
	return fn
}

// The node operations: the protocol between the lowering passes that flatten a
// visual tree into imperative statements and the platforms that rebuild it.
//
// They are ids stamped on a synthesized Func rather than declarations in a
// library package, because no program calls them. Nothing in SNGL can name
// them, no language registers an emitter for them, and the only consumer is
// codegen.WalkLowered, which matches on the id and dispatches to a method of
// IntrinsicTranslator — a platform interface.
//
// The four component ops are one contract, and are declared together rather
// than as each becomes reachable: a platform living outside this repository
// implements IntrinsicTranslator, so an op added later is a breaking change to
// everyone who already shipped one.
//
// An instance is a record, not a widget. CreateComponent yields the record --
// the state a component's own `var`s need when the instance cannot be inlined,
// which is every instance under a dynamic `for` or in a recursive cycle --
// and ComponentRoot is how the tree gets the node back out of it.
const (
	NodeOpCreateNode       = "CreateNode"
	NodeOpCreateComponent  = "CreateComponent"
	NodeOpComponentRoot    = "ComponentRoot"
	NodeOpUpdateComponent  = "UpdateComponent"
	NodeOpDestroyComponent = "DestroyComponent"
	NodeOpAppendChild      = "AppendChild"
	NodeOpRemoveChild      = "RemoveChild"
	NodeOpAttachHandler    = "AttachHandler"
	// NodeOpDetachHandler undoes one AttachHandler. Needed the moment a node
	// outlives the render that built it: a retained node keeps the handler it
	// was given, and that handler closed over the iteration it was built in,
	// so re-pointing it means taking the old one off first. Every host that
	// can attach can detach, so this is not optional the way InsertBefore is.
	NodeOpDetachHandler = "DetachHandler"
	// NodeOpInsertBefore puts a child at a position rather than at the end.
	// The one optional operation: a keyed reconciliation that inserts in the
	// middle needs it, and a toolkit whose container only appends cannot
	// answer it. A platform says it can by declaring the capability, and
	// lowering emits the op only where one does -- so a target without it
	// keeps the rebuild it has always done, correct and less direct.
	NodeOpInsertBefore = "InsertBefore"
	// NodeOpPlaceSlot gives a render slot's parent the entries the slot now
	// holds, in order: PlaceSlot(parent, prev, next). Emitted only for a
	// platform declaring the capability that places them itself.
	NodeOpPlaceSlot = "PlaceSlot"
	// NodeOpSlotAnchor keeps a render slot's anchor, the hidden node its
	// entries go before: SlotAnchor(parent, anchor) writes the slot's var
	// anchor with the platform's #[gen.protocol(anchor)], which hands back
	// the one it holds while that is still the parent's. Emitted only for a
	// platform declaring the op, which asks for placement, so placement
	// answers every one and no codegen walk meets it: it is no member of
	// NodeOps.
	NodeOpSlotAnchor = "SlotAnchor"
)

// ComponentSetter is the function an instance carries for one prop it can
// absorb, and what UpdateComponent's prop name resolves to.
//
// Part of the op protocol rather than any one backend's naming, because the
// lowering that synthesizes the function and the platforms that emit a call to
// it are four places that must agree on one string.
func ComponentSetter(prop string) string { return "__set_" + prop }

// InstancePlaceName is the handle a component instance written at a fixed
// position is placed through: whatever its root node is a child of.
//
// A reactive slot needs no such name -- it renders into the parent its
// renderer is handed -- but a fixed position is not rendered, so nothing
// carries the parent to the one thing that comes back to it: an instance
// destroyed and rebuilt because a #[construct] prop of it changed. The name is
// part of the op protocol for the same reason ComponentSetter is: the lowering
// that emits InsertBefore against it and the platform that binds it must agree
// on one string.
//
// What it resolves to is the platform's answer. On html it is the
// `display:contents` anchor the instance's root was appended into, which is
// the position whether or not the surrounding flow has a container.
func InstancePlaceName(id string) string { return id + "__pos" }

const (
	rebuiltInfix  = "__re"
	replacedInfix = "__prev"
)

// RebuiltInstanceName is the nth instance built to stand where the instance id
// does, and ReplacedInstanceName the one it takes the place of.
func RebuiltInstanceName(id string, n int) string  { return id + rebuiltInfix + strconv.Itoa(n) }
func ReplacedInstanceName(id string, n int) string { return id + replacedInfix + strconv.Itoa(n) }

// StandsFor is the id of the instance whose root is bound as root: the
// instance's own, or the one it is built to replace. It is "" for the root of
// an instance on its way out.
func StandsFor(root string) string {
	id := strings.TrimSuffix(root, InstanceRootSuffix)
	for _, infix := range []string{rebuiltInfix, replacedInfix} {
		if i := strings.LastIndex(id, infix); i > 0 {
			if _, err := strconv.Atoi(id[i+len(infix):]); err == nil {
				if infix == replacedInfix {
					return ""
				}
				return id[:i]
			}
		}
	}
	return id
}

// InstancePlacesRead is every InstancePlaceName a handler of pkg reads.
func InstancePlacesRead(pkg *Package) map[string]bool {
	out := map[string]bool{}
	if pkg == nil || !pkg.PlacesInstances {
		return out
	}
	_ = Walk(pkg, func(n Node) error {
		if id, ok := n.(*Ident); ok && id.IsElementRef && strings.HasSuffix(id.Name, InstancePlaceName("")) {
			out[id.Name] = true
		}
		return nil
	})
	return out
}

// SlotVarPrefix names the accumulator a reactive slot keeps: the nodes it
// attached last render, so the next one can take those back. Minted by
// passReactivity, matched by every platform's slot machinery, and by the
// intrinsic walker to tell a `list.push` onto one from a push onto anything
// else -- an instance registry's, notably, which is a different list with the
// same shape and must not be emitted as a slot append.
const SlotVarPrefix = "__slot"

// IsSlotVarName reports whether name is a slot accumulator's.
func IsSlotVarName(name string) bool { return strings.HasPrefix(name, SlotVarPrefix) }

// NodeOps is every node operation, for the passes that build a call per op.
var NodeOps = []string{
	NodeOpCreateNode,
	NodeOpCreateComponent,
	NodeOpComponentRoot,
	NodeOpUpdateComponent,
	NodeOpDestroyComponent,
	NodeOpAppendChild,
	NodeOpRemoveChild,
	NodeOpAttachHandler,
	NodeOpDetachHandler,
	NodeOpInsertBefore,
	NodeOpPlaceSlot,
}

// IsNodeOpCall reports whether c is one of the node operations.
//
// A node op is a synthesized Func with an empty body, so every test for "a
// bodyless call" answers yes to one -- which is how a flattened instance body
// reached html's static renderer as a tag named `AppendChild`.
func IsNodeOpCall(c *Call) bool {
	if c == nil || c.Func.Raw == nil {
		return false
	}
	return slices.Contains(NodeOps, c.Func.Raw.Intrinsic)
}

// IsI18nCall reports whether c targets an i18n stdlib entry point. The mark on
// the declaration answers for both shapes — the wrapper a program writes and
// the primitive left after NoContext and InlinePure collapse it — so "package
// uses i18n" is correct whichever passes have run, and stays correct when the
// program imports the package under an alias.
func IsI18nCall(c *Call) bool {
	if c == nil || c.Func.Raw == nil {
		return false
	}
	return IsI18nIntrinsic(c.Func.Raw.Intrinsic)
}

// IsI18nIntrinsic reports whether an intrinsic id is one sngl:i18n declares.
// Empty name returns false (most user funcs carry no Intrinsic tag).
//
// The declaring package, not the id's spelling: the ids all happen to begin
// "i18n.", and matching that identifies a built-in by its name.
func IsI18nIntrinsic(name string) bool {
	def := LookupIntrinsic(name)
	return def != nil && def.Pkg == I18nPkg
}

const I18nPkg = "sngl:i18n"

// IsI18nPluralKey reports whether id reads one of i18n's predeclared
// PluralKey constants — a CLDR category (zero, one, two, few, many, other).
// Plural-map literals carry these as reads that survive lowering, so both
// usage detection and the JS/Kotlin backends have to recognize them.
//
// The read's *type* is what identifies it, never the alias it was named
// through: `t.one` under `import t "sngl:i18n"` is one, and so is a bare
// `one` under a dot import.
func IsI18nPluralKey(id *Ident) bool {
	if id == nil {
		return false
	}
	v, ok := id.Sym.Raw.(*Var)
	if !ok || !v.IsConst || v.Init != nil {
		return false
	}
	switch v.Name {
	case "zero", "one", "two", "few", "many", "other":
	default:
		return false
	}
	return isPluralKeyType(v.Type)
}

func isPluralKeyType(t *Type) bool {
	if t == nil || t.Kind != TypeStruct {
		return false
	}
	sd, ok := t.Decl.Raw.(*StructDef)
	return ok && sd.Name == pluralKeyTypeName
}

// The one name left: PluralKey is a lib/i18n declaration, not something a
// program spells, so it does not vary with how the import is written.
const pluralKeyTypeName = "PluralKey"
