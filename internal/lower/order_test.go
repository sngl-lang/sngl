package lower

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPassOrderConstraints(t *testing.T) {
	at := make(map[string]int, len(passes))
	for i, p := range passes {
		at[p.name] = i
	}
	for _, c := range orderConstraints {
		i, ok := at[c.Earlier]
		if !ok {
			t.Errorf("constraint names no such pass %q\n\tconstraint: %s", c.Earlier, c)
			continue
		}
		j, ok := at[c.Later]
		if !ok {
			t.Errorf("constraint names no such pass %q\n\tconstraint: %s", c.Later, c)
			continue
		}
		if i >= j {
			t.Errorf("pass order violates a stated requirement:\n\t%s must run before %s\n\tbecause: %s\n\tregistry has %s at %d and %s at %d",
				c.Earlier, c.Later, c.Why, c.Earlier, i, c.Later, j)
		}
	}
}

func TestPassRegistryIsWellFormed(t *testing.T) {
	seen := make(map[string]bool, len(passes))
	for i, p := range passes {
		if p.name == "" {
			t.Errorf("passes[%d] has no name", i)
		}
		if seen[p.name] {
			t.Errorf("duplicate pass name %q", p.name)
		}
		seen[p.name] = true
		if p.apply == nil {
			t.Errorf("passes[%d] (%s) has nil apply", i, p.name)
		}
		if p.enabled == nil {
			t.Errorf("passes[%d] (%s) has nil enabled", i, p.name)
		}
	}
}

// alwaysOn is the passes that answer for every target, so no capability gates
// them. It is a set and not an order: what it states is that a pass cannot
// quietly acquire a gate, or quietly lose one, without someone saying so.
var alwaysOn = []string{
	// A substitution's anonymous struct names no declaration on any target.
	"AnonStructs",
	// A program naming sngl:async is refused on a target with no answer for
	// it, and every target is asked -- what differs is the answer.
	"AssertOperands", "AsyncCapable",
	// A function a call site hands a component's prop waits as it does,
	// wherever the component is built.
	"AsyncProps",
	"BoundaryFailed",
	// Once every raise is resolved a boundary holds nothing, on any target.
	"BoundaryPassthrough",
	// No target declares a method on an int.
	"BuiltinMethods",
	// A C call's argument crosses the one way C takes it, on every target.
	"CMarshal",
	"CRefCalls",
	"CSE",
	// Every emitted function takes every parameter it declares.
	"CallDefaults",
	// An owned value a statement may not make is a statement of its own on
	// every target, since ReleaseTemps releases what a statement borrows.
	"ConditionalTemps",
	// A copy of a node a test indexes carries its key on every target.
	"CopyKeys",
	// A call through a name the inliner bound to a declared function.
	"DirectCalls",
	// An effect's reports are lowered on every target; one that brackets a
	// lifetime itself keeps the node with its @mount and @unmount.
	"Effect",
	// A write outside an instance built at run time reaches its keyed effects
	// on every target that builds one.
	"EffectOutsideKeys",
	// A payload enum's selector read is the member test or the payload on
	// every target.
	"EnumReads",
	// A raise is a raise on every target, and the catch it unwinds to is a block
	// every language renders.
	"ErrorCatch",
	// Where a raise lands is the render tree's answer, not a target's.
	"ErrorScope",
	// A test raises an event the target overrides through that override,
	// on every target.
	"EventTriggers",
	// A write held in a local only the write reads is put back, whatever
	// the target.
	"FoldWrites",
	"ForElse",
	"ForeignPrimitive",
	// A function writing a prop through the handle it is handed is inlined
	// on every target: no target writes a prop through a handle.
	// Read off InstanceState inside the pass: a block a target builds at run
	// time holds the node its handler calls on every target that builds one.
	"HandleBlocks",
	"HandleParams",
	"HeardEvents",
	"HoistBodyTypes",
	"HoistState",
	// An unbound two-way prop is state of the instance on every target.
	"ImplicitState",
	"IndexedIter",
	"InlinePure",
	"InstancePlaces",
	"IterKind",
	// A helper a `sngl:` package declares and an emitted body calls has to be
	// in pkg.Funcs for any target, because that is what every backend emits
	// from.
	"LibFuncs",
	// Every target keeps a copy's state under its identity, so two copies of
	// one are told apart on every target.
	"LoopIdentity",
	// A match a target cannot emit as one is the if chain on every target;
	// which matches those are is what Matches and ViewMatches decide.
	"Match",
	"MatchLate",
	// Every language's codec reads the type at the call, which a generic
	// emitted once does not know.
	"MonomorphizeCodecs",
	// Which bindings are written is a fact about the finished bodies, and
	// every target has a backend that may care -- Kotlin copies on binding
	// unless this says the binding is never written.
	"MutatedVars",
	// A stack the target does not answer is plain UI on every target: all of
	// them on one without Navigation, and on one with it the stacks in a
	// surface other than the document (html's dialogs), which the pass finds
	// by the package rather than by a capability.
	// No target emits a native's declaration for its name to reach.
	"NativeValues",
	"Navigation",
	// What a page is read as a value is the same on every target; only what
	// shows it differs (passNavigation, or the target's own codegen).
	"NavigationValues",
	// A prop read off a `#id` is answered by what the *tree* says the node's
	// primitive keeps, so every target runs the pass and the declaration
	// decides what it does.
	"NodePropReads",
	// An owned value a component holds is released on every target.
	"OwnedState",
	// Every target spells a written place more than once.
	"PlaceOnce",
	"PlatformExtensionBody",
	"PropBindings",
	// A temp a splice held an event's argument in, which a later pass left
	// unread, is settled on every target: Go refuses a local nothing reads.
	"PruneHeld",
	// No target reaches a receiver no parameter names.
	"ReceiverParam",
	// Every runtime takes an i18n call's arguments as a map, whatever the
	// target.
	"RecordArgs",
	"RecursionDepth",
	"RefLoop",
	// A by-reference parameter is copy-in, copy-out on every target.
	"RefParams",
	// An owned value a statement borrows is released on every target.
	"ReleaseTemps",
	// A render's raise reaches the boundary around it on every target,
	// whether it renders inside the handler that asked or after it.
	"RenderCatch",
	// What a target reserves is read off its marks, and a target reserving
	// nothing renames nothing; there is no capability to hold.
	"ReservedNames",
	"ReservedNodeIDs",
	// A slot's `.empty` has no spelling on any target, spliced or not.
	"SlotEmptyProps",
	"SpreadOnce",
	"StampUsage",
	// No test reaches the network unless it says so, on any target.
	"TestAnswer",
	"TestInstanceReach",
	// Where a test mounts what it takes is the test's answer, not a
	// target's.
	"TestMount",
	"TestReach",
	"TestRefOwner",
	// A test's root has no call site on any target, so nothing hears it.
	"TestRootEvents",
	// A context nothing provides is folded to its default on every target: the
	// ones that lower contexts to state, and the ones that keep them.
	"UnprovidedContext",
	// State of a library component nothing in the program reads is read by no
	// host either.
	"UnreadState",
	// A struct, list or map is a value on every target, and no host copies
	// all three on a store.
	"ValueCopy",
	"ViewForElse",
}

func TestAlwaysOnPasses(t *testing.T) {
	// NoLowering is the target that claims everything and asks for nothing, so
	// what survives the filter is exactly the ungated set -- which states both
	// halves at once: a pass missing here has grown a gate, and an extra one
	// has lost its.
	//
	// It used to be the empty Features, back when empty meant "no pass
	// requested". Under the polarity that is now every pass.
	got := slices.Clone(EnabledPasses(NoLowering()))
	slices.Sort(got)
	if !slices.Equal(got, alwaysOn) {
		t.Errorf("EnabledPasses(NoLowering()) = %v\nwant %v", got, alwaysOn)
	}
}

// soleGate is what each capability asks for on its own: the passes
// EnabledPasses adds when that Features field is the only one differing from a
// target that claims everything. Most rows are the one pass named after the
// field; the rows that are not are where a capability's cost is more than its
// name says, and each carries why.
//
// The pass names still read "No…" where the field no longer does. A pass name
// is what `dump --list` prints and what a fixture header asks for, so it
// outlived the record its gate was named after.
//
// This is the other half of what the old filtered list said, and no ordering
// constraint can say it -- a gate is what a pass asks of a target, not what it
// asks of another pass. Unlike that list it is indexed by capability rather
// than by position, so a row is wrong only when the gate it names changed.
var soleGate = map[string][]string{
	"Toggle":        {"NoToggle"},
	"Ternary":       {"NoTernary"},
	"Lambda":        {"NoLambda"},
	"Ref":           {"NoRef"},
	"Unit":          {"NoUnit"},
	"Enum":          {"NoEnum"},
	"AsyncReactive": {"NoAsyncReactive"},
	"Computed":      {"NoComputed"},
	"ListLambdas":   {"NoListLambdas"},
	"AsyncCalls":    {"NoAsyncCalls", "OffLoopWrites"},

	// Both context flags request the context rewrites: a target asking for
	// either a component receiver or a threaded stdlib param needs the runtime
	// context rewrite (Context), and the compile-time one (ConstContext) that
	// folds and specializes a `component const` ahead of it. Each pass reads the
	// flags itself to decide how far to go.
	"StructComponents":   {"ConstContext", "Context"},
	"StdlibContextParam": {"ConstContext", "Context"},

	// hasInstanceRuntime reads Reactivity and nothing else, so a target that
	// keeps its reactivity gets none of the instance machinery.
	"Reactivity": {"CanvasInstances", "ComponentProps", "InstanceBodies", "InstanceEvents", "InstanceSlots", "NoReactivity", "Settle", "SlotChildInstances"},

	// NodeEscape has no flag of its own: the escape analysis only has
	// something to analyze once the tree is flat.
	"Declarative": {"NoDeclarative", "NodeEscape"},

	"InlineComponents": {"NoInlineComponents"},
	"ImplicitRecv":     {"NoImplicitRecv"},
	"StructSpread":     {"NoStructSpread"},
	"GenericFuncs":     {"Monomorphize", "MonomorphizeEnums"},
	"FocusOrder":       {"FocusOrder"},
	"Canvas":           {"Canvas", "CanvasPaint"},
	"Placement":        {"Placement"},

	// Gates nothing. It is the one capability the lowering never reads: the
	// build asks it, to decide whether a constant view loop is unrolled.
	"ViewStatements": nil,

	// Gates no pass either, though the lowering reads it: passNoInlineComponents
	// asks it whether a component with state of its own is built at run time or
	// spliced with a cell per copy.
	"InstanceState": nil,

	// Gates no pass: passNoInlineComponents asks it whether a generic
	// component built at run time is emitted once or copied per
	// instantiation where it is elected.
	"GenericComponents": nil,

	// Read by passMatch rather than gating it: each says which matches the
	// target emits as one, and the pass writes the rest as the chain.
	"Match":           nil,
	"MatchValue":      nil,
	"ViewMatch":       nil,
	"OptionMatch":     nil,
	"EnumOptionMatch": nil,

	"StringBuilders": {"StringBuilders"},
	"EntryWrites":    {"EntryWrites"},
	"UnreadLocals":   {"UnreadLocals"},
	// Read inside passNoInlineComponents, where a test's trigger that
	// reaches no override is refused or kept.
	"ValueTriggers": nil,

	// The pass and the field are named for opposite sides of the same fact:
	// ReactiveCanvas is the redraw the platform wants, CanvasReactivity is the
	// pass that injects it. Effects is the same shape inverted -- withholding
	// it is what asks for the pass.
	"ReactiveCanvas": {"CanvasReactivity", "CanvasRedraw"},
	// Read by passEffect rather than gating it: with it, only the reports are
	// lowered and the node is left for the platform's own bracket.
	"Effects": {},
	// Read by passNavigation and the composition rather than gating either:
	// with it, only the stacks in a surface other than the document are
	// lowered.
	"Navigation":      nil,
	"NavigationHrefs": {"NavigationHrefs"},

	// Alone it turns on nothing: retaining a slot child buys the placement
	// match and nothing else, so it is only ever asked alongside an instance
	// runtime. See TestASlotChildNeedsBothCapabilities.
	"InsertBefore": nil,
	// Chooses what a placement calls, where one is made.
	"PlaceSlot": nil,
	// Read by the test-reach repoint passNoInlineComponents makes, which is no
	// pass of its own.

	// Gates no pass: passInlinePure and passNoInlineComponents read it to
	// build a component in a loop's body per copy rather than splice it.
	"CopyInstances": nil,

	// NoReactivity reads it to choose where a reactive `if` among spans
	// renders; it turns no pass on.
	"InlineSlots": nil,

	// Also gates nothing: the offload pass is asked for by NoAsyncCalls and
	// reads this itself to choose between the rewrite and refusing the
	// program, so a target that can post back still needs the first flag.
	"AsyncPost": nil,

	// Nor this one. passAsyncCapable runs for every target and reads both
	// async flags to decide which half of the build to name in its refusal,
	// so neither turns a pass on.
	"AsyncSpawn": nil,

	// Turns OffLoopWrites off, which runs only with AsyncCalls withheld.
	"WorkOnLoop": nil,

	// Nor this: passCMarshal runs for every target and reads it to choose
	// between converting a C call's arguments and declining the program.
	"CCalls": nil,
}

func gatedPasses(c Features) []string {
	always := make(map[string]bool, len(alwaysOn))
	for _, n := range alwaysOn {
		always[n] = true
	}
	var out []string
	for _, n := range EnabledPasses(c) {
		if !always[n] {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// TestEachCapabilityGatesItsPasses walks the Features fields themselves, so a
// new capability with no row here fails rather than passing unexamined.
//
// Each field is *flipped* from what NoLowering holds rather than set true,
// which is what makes one driver serve three kinds of field: a capability is
// true there and withdrawing it asks for a pass, while a want or a grant is
// false there and setting it does. Under the old record every field read the
// same way round and setting one on the zero value was enough.
func TestEachCapabilityGatesItsPasses(t *testing.T) {
	rt := reflect.TypeFor[Features]()
	for i := range rt.NumField() {
		f := rt.Field(i)
		if f.Type.Kind() != reflect.Bool {
			continue // Reserved: a set of names, which gates nothing
		}
		want, ok := soleGate[f.Name]
		if !ok {
			t.Errorf("Features.%s gates no passes here; add a row to soleGate saying what it asks for", f.Name)
			continue
		}
		base := NoLowering()
		v := reflect.ValueOf(&base).Elem()
		v.Field(i).SetBool(!v.Field(i).Bool())
		t.Run(f.Name, func(t *testing.T) {
			if got := gatedPasses(base); !slices.Equal(got, want) {
				t.Errorf("flipping Features.%s enables %v; want %v", f.Name, got, want)
			}
		})
	}
}

// TestASlotChildNeedsBothCapabilities is the one gate two flags answer for:
// a container that can only append tears its children down every render, so
// there is no identity for a retained slot child to be asked about.
func TestASlotChildNeedsBothCapabilities(t *testing.T) {
	want := []string{"CanvasInstances", "ComponentProps", "InstanceBodies", "InstanceEvents", "InstanceSlots", "NoReactivity", "Settle", "SlotChildInstances"}
	if got := gatedPasses(withInsertBefore("reactivity")); !slices.Equal(got, want) {
		t.Errorf("gated passes = %v; want %v", got, want)
	}
	alone := NoLowering()
	alone.InsertBefore = true
	if got := gatedPasses(alone); len(got) != 0 {
		t.Errorf("InsertBefore alone enables %v; want nothing", got)
	}
}

// TestEveryPassIsNamedBySomeGate is the other half of what the old full-order
// list caught. That list noticed a pass disappearing because it wrote every
// name down in order; this notices it because every pass is either always on
// or asked for by a capability, and both halves are stated. A pass named
// nowhere is one whose removal no test would report.
func TestEveryPassIsNamedBySomeGate(t *testing.T) {
	named := make(map[string]bool, len(passes))
	for _, n := range alwaysOn {
		named[n] = true
	}
	for _, ns := range soleGate {
		for _, n := range ns {
			named[n] = true
		}
	}
	named["SlotChildInstances"] = true // TestASlotChildNeedsBothCapabilities
	for _, p := range passes {
		if !named[p.name] {
			t.Errorf("no test names pass %q: it is not in alwaysOn and no capability row asks for it, so deleting it would be silent", p.name)
		}
	}
}

// TestEveryDeclaredPassIsRegistered reads the package's own source for
// `var passX = pass{name: "..."}` and requires each to be in the registry.
//
// This is the half of the old full-order list worth keeping: it caught a pass
// dropping out of `passes` while its file stayed put, which is a silent change
// of what every target compiles. Derived from the source rather than written
// down, so adding a pass needs no edit here.
func TestEveryDeclaredPassIsRegistered(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatalf("parse package source: %v", err)
	}
	registered := make(map[string]bool, len(passes))
	for _, p := range passes {
		registered[p.name] = true
	}
	declared := 0
	for _, pkg := range pkgs {
		for path, file := range pkg.Files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			for _, d := range file.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
						continue
					}
					lit, ok := vs.Values[0].(*ast.CompositeLit)
					if !ok {
						continue
					}
					if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "pass" {
						continue
					}
					declared++
					name := passNameField(t, lit)
					if !registered[name] {
						t.Errorf("%s declares a pass named %q that %s does not register",
							path, name, "passes")
					}
				}
			}
		}
	}
	if declared != len(passes) {
		t.Errorf("source declares %d passes; registry holds %d", declared, len(passes))
	}
}

func passNameField(t *testing.T, lit *ast.CompositeLit) string {
	t.Helper()
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); !ok || id.Name != "name" {
			continue
		}
		bl, ok := kv.Value.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			t.Fatalf("pass name is not a string literal at %v", kv.Value)
		}
		s, err := strconv.Unquote(bl.Value)
		if err != nil {
			t.Fatalf("pass name %s: %v", bl.Value, err)
		}
		return s
	}
	t.Fatal("pass literal has no name field")
	return ""
}
