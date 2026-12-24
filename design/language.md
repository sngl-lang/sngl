# Language rules

What each construct means is `docs/reference/specification.md`'s; each
section here is how the compiler holds it.

## The const prefix

The spec's *The const prefix*.

`ConstDecl` is left-factored on `kw_const` (a name, `(`, `func` or `component`
follows), `StructBodyDecl` and `EnumBodyItem` take `kw_const FuncDecl`, and
`Param` takes `kw_const ident [Type]`. The flag is `Const` on `ast.FuncDef`,
`ast.ComponentDecl` and `ast.Param`, and on `ir.Func`, `ir.Component`,
`ir.Param`, `ir.Prop`, `ir.SlotDecl` and `ir.Override` (an override's own).

**`ir.IsConst` asks the declaration, never the inference.** A call is a
constant because `Func.Const` says so; `Func.Purity` is still inferred for
every function and still drives the optimizer, and promises a caller nothing.
A read of a `const` `*ir.Param` is a constant. That is the whole change to
the one test, so `const(…)`, a const initializer, a context default and a
const argument all move together.

The checker rules (`constparams.go`, `constfuncs.go`, `constcomponents.go`)
run after the purity fixpoint, where `const(…)` assertions are judged:

- An argument bound to a const param or prop is recorded where it is bound
  (`deferConstArg`, including a spread and a default) and judged by
  `runConstArgChecks`. A component body is read twice, so the pre-pass
  truncates the list with the diagnostics, and the judge dedupes. A loop
  variable is refused, except for a component that only declares
  (`loopConst`, `ir.DeclaresOnly`), where one over a constant is a constant
  (`ir.IsConstIn`): the build reads those nodes an iteration at a time and
  generates nothing for them, while any other component's code would hold a
  const prop with no one value (`testdata/error_const_prop_loop.sngl`).
- A bodied `const func` may read its params, locals and consts and call only
  const funcs (`checkConstFuncs`). A **bodyless** one is trusted and made
  `PurityPure` in `buildFunc`: nothing says what a host does. `pure` is gone
  from `#[foreign]`; the Go importer's `//sngl:pure`, the TypeScript pure tag
  and `file:` set `Const`.
- A const render (`renderCheck`) walks props, bindings, keys, `if`/`for`
  heads, slot-insertion args and context values, and skips handlers and
  lambdas. It allows contexts — a prop an ancestor supplies — and flags any
  non-const `*ir.Var` and any non-const call. It skips an argument bound to a
  const prop, which the argument check already reports at the same place.
- `const` on a base binds every override, reported at the override
  (`checkOverrideConst`). **Every component a target package declares must
  be const** (`checkTargetComponentsConst`); an empty `{}` component (a build
  node) and a primitive are exempt. This replaces what `passInlinePure`'s
  strict mode found at lowering with no position, so its impure-wrapper branch
  is now unreachable from a checked program. **An override need not be**: one
  that does not say `const` is a body like a program's, and may hold state its
  render reads -- android's `ui.select` keeps whether its menu is open in a
  `var`. The lowering already answers that for a library body as for a
  program's: spliced once, one cell per copy under a `for` or a reactive `if`
  (`testdata/override_holds_state.txtar`). An override that does say `const`
  is held to the render rule, which is why most of `lib/platform/*` still
  writes it.

**The library says `const` where it means it.** There is no default-pure rule
any more: a bodied library func is seeded pure for its own fixpoint, and a
bodyless one is pure only when it is `const func`. So the builtin methods,
`sngl:seq`, `sngl:ui/draw`'s geometry and the target helpers that build a host
value are marked, and a side-effecting native (a draw call, a timer,
`error.raise`, `async.start`) is not — it used to be pure by default.

**A function that returns a value may not mutate** (`checkValueFuncWrites`,
`internal/checker/value_writes.go`), so no target's evaluation order shows in
the program's state (#328: `slots[at] = bump()` wrote one slot on html and
another on the interpreter). It was the rule of the first design and was
documented as a compile error, but nothing checked it, and the documents that
said so were dropped while `Purity` went on describing three kinds.

`Purity` cannot answer it: `PurityMutates` is also a host's effect, which a
value function may have. The check asks for the *writes* a body makes outside
itself, each with the symbol it is reached through, so a caller can answer
what a callee cannot: a `ref` parameter is judged by what the call hands it,
and an action parameter by the action. A function kept to its own locals
through `set(&x, 4)` or `s.add(1)` is therefore no writer. A value function is
taken at its word where it is called, so a write is reported once, at the
function nearest to it. A native writes the `ref`s it is handed and runs the
functions, unless it is const or `readonly`.

**A target's package is the host**, so its functions are natives to the rule
and exempt from it: win32's constructors answer the window they record in
`_ctls`, and a window procedure answers C. A program's callback a host wants
an answer from -- a `GSourceFunc`, a `#[kt.override]` func answering a bool --
is held to it unless its func says `#[macro.untracked]`, which the error on a
`#[kt.override]` func suggests (`testdata/error_value_func_writes.sngl`,
`error_value_method_writes.sngl`, `value_func_effects.sngl`,
`android_kt_override_untracked.txtar`). The mark on a func (`Func.Untracked`)
is read by the rule and by nothing else: its writes are state's, redraw as any
write does, and give it `PurityMutates`. Nothing orders a marked call within a
statement; the order is the author's.

**An untracked var is storage** (`ir.Var.Untracked`, `#[macro.untracked]` on a
var). One field says it for every target: `collectReactiveVars` leaves it out,
so no pass writes an updater, a key or a memo for it, and a splice's copy of
the var carries it. `programVars` is the set with it in, for a pass that asks
something else: what an off-loop write must post to the UI thread, what a slot
lifted into an instance must be handed, which branch may not be decided at
build time. Writing one sets `Func.WritesUntracked` and not `PurityMutates`,
and raises a pure function to read-only, so nothing folds, merges or inlines a
call of it (`cmd/sngl/testdata/untracked_runs.txt`, twice).

What shows one is as it was last drawn. html, fyne, gtk4 and win32 get that from
having no updater. On Compose the var is a plain property of the state class, or
a `SnglUntracked` cell `remember`ed by a component composed on its own, and a
computed over one is read each time rather than by `derivedStateOf`, which would
keep its first answer (`testdata/untracked.txtar`, `untracked_view.txtar`). The
interpreter mounts the whole view after everything that runs, so it holds what
an expression over one evaluated to until state is next written
(`internal/interp/held.go`). Bubble Tea redraws the frame after every message
and has nowhere to hold it, so it declines a view that shows one
(`ir.ViewUntracked`); a function a view calls that writes the var itself, a
cache, is not showing it. A test's or a program's read of such a prop through an
`#id` is answered with the prop's expression on a compiled target, which would
read the var now, so it is declined (`declineUntrackedRead`); a test asks a
func the view calls what it answered instead (`untracked_runs.txt`, drawn).

Refused at check are the places that would have to follow a write
(`checkUntrackedInViews`, `testdata/error_untracked.sngl`): an effect's `on`, a
two-way binding -- a Compose field shows what its state holds, so typing in one
showed nothing -- and a `&` loop in a view.

**Inferred purity counts a call it knows nothing about.** An undeclared
native's `Purity` is `PurityUnknown`, which ranks *below* pure, so
`calledEffects` used to let it through: a function whose body only calls
one came out pure, and passCSE merged `roll() + roll()` into one roll
(`testdata/cse_unknown_native_not_shared.txtar`). Such a call now counts as
read-only -- the host may answer differently each time, and it has no way to
name a program's state to write it. That also stopped the optimizer inlining
an async computed into the prop that reads it, which is what had hidden a
`NoAsyncReactive` ordering bug: it hoisted the call into an async `__hoist_0`
before lowering the computed to a plain read, leaving `await` outside an
`async` function. Named computeds are lowered first now
(`testdata/generate_async_computed_lowered.txtar`).

**A write into a local that holds a value is not a mutation.** Purity asks who
else could see the write. A struct, a list and a map are values, so `var look = lookOf(s)` is the call's own whatever built it, at any depth of field and
element (`ir.HoldsValue`); only a write that passes through a `ref` or a host
object reaches a caller. Purity used to take only a literal as fresh, so a
const func that adjusted a copy ranked as mutating, never folded, and every
win32 `Style` literal was translated at run time
(`testdata/optimize_local_copy_write_fold.sngl`).

A library base is deliberately **not** marked `const`: it would bind every
override, a program's own included, and a program override whose render reads
its state is legitimate (it is kept as an instance).

**Lowering and codegen.** `passInlinePure` substitutes a const component
(`constSubstitutable`) unless it has funcs, or has a var and sits under a
`for` — a hoisted var there would be one cell for every copy. A const prop gets
no setter and is never rebuilt (`propIsConst`). After the optimizer, an
argument bound to a const param or prop is folded owned to a literal tree
(`optimize.foldConstArg`, before the call is inlined), and one that does not
fold is a build error at the argument; one still naming a const param is left
for the call site that substitutes it, and one naming a loop variable for the
lowering, which drops the node. fyne's `spec` and bubbletea's
`Layout.join`, `Widget.model`, `Widget.binds` and `Styled.events` are const
descriptors, and their decoders panic on anything but a literal instead of
reading it as empty. **`const` never removes a reactive feature**: a prop is
marked only when it is a descriptor no program has a reason to change while it
runs, and a codegen that reads a value prop only as a literal today is a gap,
not a contract.

**A bodyless func's block is not a body.** `ir.Normalize` appends `return <zero>` to a signature, and a trusted-pure native then folded to that zero
(`<span>0</span>` for `add(1, 2)`). The optimizer asks `hasWrittenBody` before
it folds, interprets or inlines a body; the old `pure` + `native` pair had the
same hole. `cmd/sngl/testdata/const_arg_unfoldable.txt` is both halves.

## Component syntax

The spec's *Components*: `{}` is an empty body that renders nothing, and no
block at all is a signature whose render comes from elsewhere.

`reportBodylessComponents` requires that of a signature rather than assuming
it — the counterpart of the rule `checkFuncBody` applies to a bodyless func.
Without it a bodyless declaration renders nothing, silently, on every target
that has no override for it. An **override** may not be bodyless for the same
reason from the other side: an override *is* the body a target renders, so one
with no body would satisfy the base's rule while rendering nothing. It is
refused in `addOverrideBody` *after* the override key is reserved, so the base
is not reported a second time for a supplier that was written and rejected.

Two limits on that rule, both deliberate and both load-bearing for #213:

- **One override satisfies it for every target**, because a program is checked
  without knowing which target a build picks. This is the func rule's existing
  semantics rather than a new hole, and
  `testdata/bodyless_component_override.txtar` pins what it costs: two targets,
  where the one with no override renders nothing at all.
- The diagnostic names only the override, because a program can write neither
  `#[intrinsic]` nor `#[builtin]` — both live in `sngl:internal/marks`.

A **library** declaration is asked the same question by
`reportBodylessLibComponents`, and asked it **per target**: by then the build's
targets are resolved, so an override for one is not an answer for another.
`hasOverrideFor` mirrors `ir.pick` — the platform's override answers first and
the language's is the fallback, which is what lets one
`sngl:language/go` implementation serve fyne and bubbletea while gtk4 and
android override on the platform axis. It runs at the very end of
`CheckPackage`, because a lib package loads on import *or* when
`mergeTargetExtensions` resolves an override's base, and both can happen after
`newChecker`.

It is also asked **only of what the program renders**. A gap matters where it
is reached, and importing a package is not reaching every declaration in it: a
program that imports `sngl:ui/draw` for `Point` and draws nothing asks its
target for no shapes, and a new platform implements what its users write rather
than the whole of `lib/` before the first program builds.
`reachedLibComponents` is that set — seeded from the program's own bodies and
closed to a fixed point through the body each target will actually build, an
override's where it has one. Ungated, a stub platform in a test about output
props was asked for seven shapes.

Two consequences worth knowing before touching `lib/`:

- A bodyless `lib/` component the program renders, with no implementation for
  the target being built, is a **build failure**, which is the mechanism that
  stops an implementation gap being skipped in a switch.
- An override's **parameter list** selects what its body reads, and no list
  is `()`, as for any other parameter list. It is read by `overrideSelection` for a component and `selectFuncParams`
  for a function, both through `selectEntry`: each entry names one of the
  base's props, slots or `@events` (a function's parameters), once, and may
  restate a type only where it matches. What it does not list is not in the
  body's scope. Parens with nothing in them *and no target index* are
  android's marker for a component its own codegen reads by name.

The distinction has to survive the checker, so it is `ir.Component.Bodyless`
rather than `AST.Body.IsDefined()` — that reports whether a block came from
*source*, so everything `ir.Convert` rebuilds looks bodyless, and reading it
as "has a body" made `sngl dump --stage checked` print every empty-bodied
component back as a signature.

**A prop with no default is required, whichever package declares it.** A
library prop used to be optional because it was a library's, which is a rule
about where a declaration lives. What is left is about what a declaration is
(`ir.Component.RendersFromDeclaration`): a primitive a platform emits, a
wildcard element, a builtin node, a build-target node and a canvas are read
straight off their node by a target, which takes an omitted prop as *absent*
-- html writes no `checked` on an element that named none, and a build option
left out is not an option set to its zero -- so their props are not required
and their defaults are not filled in. Every other component's omitted props
take their written default at the call site, except a bodyless one's, whose
override reads the declaration's defaults itself. `Prop.DefaultWritten` is what
makes a prop optional, because `Default` is only checked with its component's
body and a call checked first would see none.

## Two-way props

A component parameter list has no form of its own: a two-way prop is
`value ref[T]`, and an event a `func` (below). `:name T` and `@name(…)` said
the same things a second way, and the prefix changed what a call meant when it
was left out: `checkbox(checked=item.done)` seeded a cell nothing else saw.

A two-way prop's `Type` is that `ref[T]` (`ir.Prop.TwoWay`, `Prop.Holds` for
the `T`), and a call site's binding is an argument whose value is `&x`
(`ir.Arg.Bound`; `Arg.Read` is the value either way). `passPropBindings` is
where both end: the binding becomes a handler writing the place, the prop the
plain `T` it holds, and the component's writes an event of the prop's name,
marked `Prop.Report`, so no later pass or backend meets a reference. The
handler writes a **copy** of the place: sharing the node's own identifier, a
recursion handing its prop down had the inner handler's target renamed with
the outer level's (`cmd/sngl/testdata/recursion_two_way_runs.txt`).

A body reads the prop as the `T` (`Param.TwoWay`,
`internal/checker/refcoerce.go`): naming it is `&` of what it holds
(`refToProp`), and `*` takes that `&` away again (`derefExpr`), so `*value`
reaches the IR as the plain read and `value` as what a binding or a `ref`
parameter is handed. A null test narrows `*value`, whose key is the prop's
(`narrowSpelling` prints the `*`), and `ir.Convert` writes the `*` back. The
variable of `for var &x = xs` is a `ref[T]` the same way
(`testdata/ref_props.sngl`, `testdata/error_ref_prop.sngl`).

`const` heads a parameter's type without being part of it: `ast.Param` holds it
beside the type, so a `T` inferred from a `const int` parameter is `int`, and
the grammar has no place for it inside one.

## Event syntax

An event is a `func` parameter with no result that a caller may leave out,
`pick func(index int, label string) = null`. That form, which `null` alone
says since no func type holds it, is an `ir.Prop` like any other, told apart by
`Prop.IsEvent`: `Component.Events` is those, `Component.ValueProps` the rest, and
`EventNamed` and `PropNamed` look a name up in each. A no-result `func` prop
**with no default** is required and is no event, as android's `onClick func()`
is. `@name { … }` is an `ir.Arg` holding a func literal for either, and an
event's is marked `Arg.Event` (`ir.Handle`): `NodeInst.Handlers` is those,
`NodeInst.ValueProps` the rest, and `Handler` and `PropArg` look a name up in
each, since a two-way prop's binding and the handler of its report share one
name in `NodeInst.Props`. A boundary's and a call's `@error` is the `ir.Func`
itself, whose address is what a resolved raise and a catch block name. Calling an event is a call: the statement
`ir.Raise` builds, an `ir.CallStmt` whose callee is the event's own
`ir.Param` (`Param.Event`), which `ir.Raised` finds. A pass that treats a
parameter as a value the body reads -- substitution by name, a lift's captures --
leaves that one alone, since the site declaring the event answers it, and a
two-way prop's report shares the prop's name.

Null given for a function is a function that does nothing, which each target
spells as one (`ir.IsNullToFuncConv`) and the interpreter holds as one
(`LambdaValue.null`), so a call needs no guard and Kotlin's function types stay
non-nullable. Nothing can then tell the two apart, and the checker refuses the
comparison (`refuseCompare`), an event's included, where a target would have
answered false and the interpreter true. An `option[func(…)]` is what may be
missing, and holding a null function it is not null
(`testdata/func_null_call.sngl`, `testdata/error_func_null_compare.sngl`).

Two functions are refused by the same check, and so are two values that hold
one (`checker.incomparable`): Go compiles no such `==`, JavaScript and Kotlin
would compare identity, and the interpreter answered false
(`testdata/error_func_compare.sngl`). A map is refused with them: Go compiles
no `==` of two, and JavaScript's was identity. A list does compare, so this
asks less than `ir.RebuildIncomparable` does of an effect's `on` or a map's key.

A test calls a required `func` prop, `c.a.done(5)`, as a call of the read
`c.a.done`, which passNodePropReads answers with what the call site gave. A
method given by name has no spelling as a value read off an instance, so that
call becomes the method's (`callGivenMethod`).

`ast.Param.EventType` answers the same question of the
source, for the tools that read no IR. `ir.Convert` names a parameter a pass
left unnamed `v<i>`.

`@` marks a handler and nothing else: `@click` in a declaration's list, or an
override's, is a parse error (`testdata/error_event_type_shorthand.sngl`).

A handler binds **by position**, the way a func literal does, and its
parameters take their types from the declaration it implements, as a
lambda's take theirs from the func type it is handed, so it may write names
alone or annotate them. It may leave trailing
parameters unbound; binding more than the event passes, or annotating
one with a type other than its position's, is a positioned error
(`bindParams`). An emit supplies every declared parameter
(`checkEmitArgs`). `name=fn` is a handler that calls `fn` with everything the
event passes (`handlerByName`), and is how a platform override re-fires its
host widget's event, `Entry(input=input)`. On a primitive that handler binds
nothing and its emit carries no arguments, which each backend reads as "what
the host reported" (`testdata/event_func_props.sngl`,
`cmd/sngl/testdata/event_func_props_runs.txt`). An event used as a callback (`eventAsFunc`) takes the event's
parameters exactly.

**An event's parameters are what it carries; there are no payload structs.**
`sngl:ui` declares each event as a function declares its parameters:
`@change(checked bool)` on a checkbox, `@input(value string)` on an input,
`@change(value option[time.date])` on a datepicker, `@click()` carrying
nothing. A struct handed to a handler whole stays where the value *is* one:
a boundary's `@error(e error)`, a user event whose author chose one. A host
widget's own event is declared the host's way and read by the override that
wraps it, which hands on the parameters the `sngl:ui` event declares (see
*An event's parameters are its declaration's*). A parameter list reaches a
backend through a *user* component's event, where passInlinePure substitutes
it and passInstanceEvents turns it into a func-typed prop with that
signature; `testdata/event_params.txtar` and
`testdata/event_params_instance.txtar` are the two routes, and
`testdata/ui_event_params.txtar` is the library's events on every target.

**An event's arguments are values, and so is a prop a handler reads.** A
splice puts the call site's argument expression wherever the body reads the
prop (`substituteParams`), and the call site's handler wherever the body
raises the event (`bindEventParams`), which bound each parameter to the emit's
argument expression. In the rendered tree that is the same read; in a handler
it is a read when the event fires, after the handler's own writes and after
whatever moved the state since the copy was drawn. The Cog Feed's queue row
raised `play(index)` with `index = queue[i].index`, and Compose's `onPlay` read
`queue[i].index` when pressed, between a refill of the queue in place and the
recomposition it asked for: another row's index, or past the end.

Two rules hold it now. A call site is not spliced where an event the body
raises carries a prop the site binds to an expression that may read otherwise
later (`ir.ReadsLiveLater`): passInlinePure leaves a program's component an
instance, and the optimizer's `inlineComponentCall` leaves it to the lowering.
What may not read otherwise (`ir.ReadsAlike`) is literals, constants, pure
calls of them and lambdas, and nothing else. Each exception tried was a hole:
a component's prop is the caller's expression once that component is spliced,
or the caller's list (`list(rows=items)` handing its row `rows[i].n`); a loop
variable aliases its list's element where records are references (`it.n` on
html read the element the handler had just written); a local of the raising
function may alias one the same way. Only an emit's arguments are asked. Every
read in a handler was asked at first, and a drawing's `@draw` is a handler, so
`testdata/component_browser_paint.txtar` lost its `#d` to an instance; every
read in a raising handler was asked next, and the Pokédex's `cached`, which
writes its cache under its `key` before it raises `load`, became an instance
under `lookup` that never kept the habitat's names on html. A two-way prop is
the caller's own place and is not asked.

And `bindEventParams` binds every argument that is not alike to a temp
declared where the event is raised, and the handler's parameter is that temp
wherever the handler names it, a write included. One exception is proved
rather than reasoned about operand order: a scalar parameter or local of the
function raising the event that nothing in that function stores to but its
declaration, a lambda's body included (`sealedScalars`), is the same value at
the emit and at every read, whenever a closure runs. That the spliced handler
cannot name it was not enough: a closure the raising function made can write
it when the handler calls it, and a closure the handler keeps reads it after
the raising function wrote it (`closure.sngl`). An argument reading only
those and constants is substituted -- a write-back's `name = v` -- unless the
handler writes its parameter. The temps are named `__held_<param>`, apart from the `__e` a
target catches into. A temp a later splice stops reading -- a forwarded
`error(e)` held once, and then spliced with a handler that ignores its
parameter -- is settled the same way by `pruneHeld` at the end of
passInlinePure and passNoInlineComponents. Folding after the lowering can
take a temp's last read as well, by folding away the lambda it was handed to,
and leaves a chain where one held temp only names the next (`var a2 = got; var a1 = a2`), so `lower.SettleTemps` settles both once more after the build's
second optimize. It also reads a held struct of names as those names, which is what
a second wrapper's hold of the first's leaves (`ui.app`'s key over
`ui.window`'s), and moves a held function to the one place that calls it.
`lower.SpliceCalledLambdas` then writes a function called where it stands as
its statements, with a guard's early `return` as the branch it skips
(`called_callback_spliced.txtar`); html asks the same of a loop's element
callback, which it only has once it has unrolled the loop. Substituted, the argument was
read again at each read: after the handler's own writes, once per read for one
that does something (`pick(bump())`), and as the place a write to the
parameter stored to (`at = 5` wrote `items[0].n`). A temp nothing reads is
dropped where its argument is pure, and otherwise still evaluated once: a bare
call as a statement of its own, anything else declared and read back into
itself, since Go refuses a local nothing reads. An earlier version substituted
where the handler read the parameter "before it writes anything", and each
refinement of that was a hole, since the targets order a statement's operands
differently (Go evaluates `bump()` before the index in `slots[at] = bump()`,
JavaScript after). A value function writes no state since #328, so what is left
of that is a host's effect and an action the handler runs first. A payload built in place is held field by field, or whole
where it spreads or the handler writes it. A library wrapper is still spliced
in strict mode whatever it reads, and passNoInlineComponents still splices a
program's component outside a reactive position; on the Go targets and html a
write renders again before the handler goes on, so there a prop the handler
reads after its own write is the redrawn value either way
A `ui.list` row and a `ui.table` cell are slot content like any other: a
row raising its component's event with `e.n` or `items[i].n` holds it where
it is raised (`rows.sngl`)
(`cmd/sngl/testdata/event_args_drawn_value_runs.txt`,
`testdata/event_args_drawn_value.txtar`).

**An override asks whether an event is bound.** What a platform does only to
report an event -- html's `change`, `keydown` and `blur` listeners with the
note that a text was edited, android's focus report, gtk4's leave controller --
was written on every input, bound or not. `events.heard(change)`
(`lib/internal/events`) is a `const func` over the event's own name, importable
only from library source, so a program's body still cannot ask. The compiler
answers where the override is spliced (`answerHeard`, `internal/lower/heard.go`):
a handler that does nothing but raise its component's own event passes the
question on to that component's caller. A component built at run time has one
body for every instance, so `passHeardEvents` answers yes where any instance
binds the event. The interpreter answers yes always, which only ever does more.
A guarded report must still leave the value set when a test fires the event:
an override whose listener did both has a `commit` method and a trigger
(`func ui.textarea.change[gtk4]`) that calls it
(`testdata/input_change_unheard.txtar`,
`cmd/sngl/testdata/input_change_unheard_runs.txt`).

**A test fires an event as the program would.** `c.box.change(true)`,
`c.f.input(value="x")`, `c.b.click()`: a trigger's arguments bind to the
event's parameters as an emit's do, positionally or by name, all of them.
`c.row[1].change(true)` names one of the nodes a loop rendered under one
id, and `c.cell[1][0].click()` one nested loops rendered, by the index into
each loop, outermost first (`codegen.EventTrigger.Path`). No target could turn
a path into a position among all the copies without knowing how many each
earlier iteration rendered, so each copy carries its **key** instead:
`passCopyKeys` writes it into `ir.CopyProp` (`__copy`) on every copy of an id
a test indexes (`ir.IndexedRefIDs`) -- the loop indices joined by `/`,
`"1/0"`, a single loop's being the bare index (`ir.CopyKey`) -- and hands a
component built at run time the key of the copy it stands in through a prop of
the same name, which its own copies' keys extend. An ordinary prop, so an
instance a slot keeps and moves is handed its new key by its setter. Each
language's test lowerer calls the invoker's `At` variant
(`codegen.InvokerAt`) with the key first, and each target finds the copy that
carries it: html writes it as `data-sngl-copy`, in markup and at run time, and
queries for it; fyne and gtk4 keep a map per id (`__copies_<id>`), put there
by each write of the key and left in `Destroy`; bubbletea walks the loop as
View counts it to the copy's focus ordinal, beside the key the walk computes;
android sets it as a `SnglCopy` semantics property beside the test tag, read
where the modifier is built. The key is an addition: the plain invoker stays,
since an id one test indexes may be written once elsewhere, and a node
written once may sit under a loop after lowering (a tab's panel on
bubbletea). A component built at run time is handed a key only where one of
its instances is rendered under a loop. Adding an index to a loop over a list the checker wrapped as a
sequence walks the list (`loopIndex`), and a loop over a pull sequence keeps
the counter `passIndexedIter` puts beside it in every view walk.
`testdata/indexed_trigger.txtar` and `indexed_trigger_nested.txtar` are the
code, and `cmd/sngl/testdata/indexed_trigger_runs.txt` and
`indexed_trigger_nested_runs.txt` run them on all six.

## Loop forms

The spec's *The for statement*: one head, whose type says whether the loop
walks an iterable, tests a condition, or has no head at all. The grammar does
not distinguish the forms.

`ir.For.IterKind` is that classification, stamped late by `passIterKind` from
`ir.DeriveIterKind`; each language's `ForHead` emits a per-kind template. A
condition or headless loop carries no iterable, so `ir.For.Iter` is the
condition or nil.

The last two are **imperative-only** — function, handler, timer — and so are
`break` and `continue`. A view body's loop says how many copies of its body
the rendered tree holds: a list gives that a length and a counted sequence a
number, and a condition gives neither, so there is nothing for a mutation
model to diff and nothing for a static renderer to write down. **A map over
the first head is imperative-only for the same reason applied to order**: it
says how many copies, and in no defined order, so two renders of one map may
lay the body out differently and neither a diff nor a static page has anything
to hold. Imposing an order instead buys a per-platform contingency at every
backend — a key type the host cannot sort, a host map that happens to be
insertion-ordered so the bug appears only on the other targets. The checker
refuses all five in a view body with a positioned error (`checkHeadlessFor`,
`checkViewMapFor`, `requireLoop`), which keeps codegen to the imperative paths
that route through `ForHead`. A map whose map-ness the head has erased is out
of reach: `map[K, V]` is not assignable to `iter[T]`. `c.funcDepth == 0` is what "in a view body" means; `c.loopDepth` is
what an escape requires one of, and it resets at every imperative-body
boundary (`enterFuncBody`) so a lambda cannot break a loop it was written
inside.

A head expression may not begin with `{`: that brace is the body's. `CondPrimary`
in `internal/parser/sngl.ebnf` is `StatementPrimary` minus `AnonStructLit` for
exactly that reason — with the head optional, `lbrace` in `FIRST(CondExpr)` is
a predict conflict against the `StmtBlock` that follows. So a map or
anonymous-struct literal in an `if`/`for` head is written parenthesized. The
tree-sitter grammar says the same thing by preferring the headless `for`
alternative at a higher dynamic precedence.

**`else` means the body never ran** (the spec's *The else block*). In an
imperative body `passForElse` states that as a flag: `__ranN := false`
before the loop, set as the body's first statement, tested by an `if` after
it. Every backend already emits those three statements, so no language grows a
case — before the pass, `codegen/irwalk` read a loop's head and body and
nothing else, and an imperative for-else compiled with the else silently
dropped.

A view body's for-else is `passViewForElse`, and the two cannot share a
desugaring: a flag is a statement, and a view body on a target with no host
language has nowhere to put one. So the emptiness question is asked of the
iterable instead — `if <iterable is empty> { ELSE } else { for … { BODY } }`,
built by `ir.EmptyTest` — and asked again on every render rather than stored.
That leaves the checker two requirements the loop itself does not have
(`checkViewForElse`): the head must be *measurable* (a list or map reports a
length, a `sngl:seq` range is compared against its bounds; a pull sequence
answers only by consuming an element) and it must survive a *second*
evaluation, since it is now written once and read twice. Both are positioned
errors. The pass runs early, well before `passReactivity`, so the `if` reaches
that pass as an ordinary view conditional and a reactive iterable makes it a
render slot — which is what re-asks the question when the list changes.
Leaving the else to the platform emitters was the previous answer and only
bubbletea implemented it; fyne, gtk4, android and html's static site each
emitted the loop and nothing at all, silently, since the interpreter honors
`Else` itself and `sngl test` passed everywhere.

Which blocks each pass rewrites is `blocks.go`'s answer: `imperativeBlocks`
for `passForElse`, shared with `passCSE`, and `viewBlocks` — its complement —
for `passViewForElse`. The first is the declared imperative
roots *and every lambda body in the package*, the latter from `ir.Walk`. The
lambdas are what reach a handler on android, where a handler body is a lambda
given as a prop's value by then rather than an event's handler — a hand-written
descent through the view finds nothing there, which is why a pure call made
twice in an android click handler went unshared until both passes were put on
the one walk.

**A walk over a view asks `ir.ViewBlocks`; a walk over everything is
`ir.Walk`.** A pass that descends a view -- where a node, a page or a surface
stands -- reads a statement's blocks from `ir.ViewBlocks` (a node's children
and each population of its slots, a slot insertion's fallback and its entries'
populations, and `ir.TransparentBlocks`: an `if`'s and a `for`'s body and else,
a match's arms, a boundary's content and fallback, a provider's content), or `ir.WalkView` for
a plain visit, and handles a statement's own handlers itself. A pass that
wants every expression -- props, handlers, lambdas, slot arguments -- is
`ir.Walk`/`ir.Rewrite`/`ir.RewriteExprs`. A hand-written switch over the
statement kinds is how each of these walks went wrong, one member at a time,
and the members missed were always the same few: a slot entry's population, a
boundary's fallback and own handler, a provider, a for's else. Each was a
silent loss reachable from a program -- a for-else's else, a `value=&`
binding's write-back, a `var`'s hoist, a function the fallback calls, a prop
the fallback reads (`view_for_else_slot_entry`, `prop_binding_in_slot_population`,
`view_block_state_slot_entry`, `boundary_fallback_keeps_what_it_names`,
`boundary_fallback_reads_prop`). A walk that numbers what it synthesizes
iterates slots by `ir.SlotNames`, never the map.

**A call site's `#id` replaces the one an override gave its root node, and
takes its reads with it.** `ir.AttachNodeID` moves the call site's id and
handle onto the node a spliced body renders, and repoints every read of the
handle the body had named that node by: gtk4's datepicker override names its
calendar `#cal` for the effect that selects the bound date, and with a call
site's `#d` the effect read a `m.cal` nothing built
(`cmd/sngl/testdata/datepicker_change_runs.txt`).

**A clone owns what its subtree aliases.** A boundary's handler is the
boundary's code, so both inliners' clones copy it with the content, and
`ir.RepointHandler` carries the catch blocks and resolved raises in the copy to
it -- shared, every window's `@error` was the first window's
(`window_error_handler_per_window`). A `CanvasRedrawStmt` in a copy that names
a canvas the copy holds names that canvas's copy (the optimizer's
`cloneStmts`), catch blocks' handlers included: an html document is a clone,
and a redraw naming the original repainted nothing
(`canvas_redraw_from_handler`).

`blocks.go` is not the only such enumeration, and a pass picks one of three
depending on what it needs a handle to. A pass rewriting a *statement list in
place* takes `blocks.go`'s pointers; a pass rewriting statements and leaf
expressions together takes `walk.go`'s `walkPackage` (`passTernary`,
`passIndexedIter`, `passNoRef`, `NoDeclarative`'s id scan); a pass wanting the
*functions* a target may enter takes `async_offload.go`'s `offloadableFuncs`.
The three enumerate the same owners and each used to say so in its own code,
which is what let one of them forget a case the other two had. **A window used
to own timers** — a lowering pass lifted each schedule onto whichever owner held
the node, and the inliner has by then put a top-level component's timer in the
window — and `walkWindow` and `offloadableFuncs` both walked a window's vars,
funcs and body and not its timers. Nothing in source puts a timer there, so
both gaps opened only after that pass ran and were invisible to every fixture
written before it: a ternary in a `@tick` panicked the Go emitter, a
two-variable `sngl:seq` loop there emitted `for i, x := range` over a pull
sequence, and a `#[go.async]` call there ran on fyne's drawing thread.
`testdata/timer_tick_lowered.txtar` and `testdata/timer_tick_async_offload.txtar`
pin the three. Neither list exists any more: a timer primitive stays in the
tree it was written in, so a tick is the `@tick` handler of an ordinary node and
is reached wherever a node's handlers are.

Two of the three now *ask* `ir.Owner` rather than restating it. `blocks.go`
and `offloadableFuncs` both iterate `ir.Owners(pkg)` -- the package and each
component, since a window is an ordinary node of whatever renders it -- so
what an owner holds reaches them because the enumeration says so and not
because each remembered to. Each used to have a *second*, thinner copy of a
window arm beside the owners loop, and `blocks.go`'s passed nil timers and
skipped the window's `@error` outright.

What *was* reachable is the case neither copy had: **the handlers on a package
var**, which a component's vars had in both and the package's in neither, so a
`for … else` in the `@change` of a top-level `var` reached `passForElse` not at
all. A var takes no handler any more (`testdata/error_var_handler.sngl`); an
effect's `@update` is a node's handler and is reached where every node's is.

Both orders are load-bearing and neither is this file's any more.
`passCSE` and `passForElse` name their temps `__cseN`/`__ranN` off `blocks.go`'s
order, and `passAsyncOffload` names `__async_offN` off `offloadableFuncs`', so
each keeps the order it had: the declared funcs across every owner before any
handler. `walk.go`'s `walkPackage` is the one left: it walks the package's
funcs, its components and `pkg.Body` by hand, where the owners would give it
all three.

**A lambda body is the fourth kind of block**, and it is the one none of these
reaches by walking declarations: it hangs off an *expression*. `blocks.go`
collects them with an `ir.Walk` for exactly that reason, and `offloadableFuncs`
leaves them out on purpose — a lambda is a value, and what calls it is the code
it was handed to. `walkPackage` is where it bit, twice, and in the same
position both times. `passTernary` and `passIndexedIter` each make the `expr`
hook a no-op because a const-context expression — an initializer, a prop
default — has no statement list to hoist into. True of the expression; false of
a lambda body inside it, which is an ordinary statement list. So
`var ys = xs.map(func(x int) => c ? a : b)` panicked every Go emitter with
"ir.Ternary reached Go codegen", and a two-variable `sngl:seq` loop written
there came out as `for i, v := range slices.Values(...)`, which no Go compiler
accepts. Both hooks now descend to lambda bodies and hoist nothing into the
initializer, so the reason they are no-ops survives.
`testdata/ternary_in_lambda_initializer.txtar` and
`testdata/indexed_iter_in_lambda_initializer.txtar` pin the pair; `passNoRef`,
the third, already had an `*ir.Lambda` arm in its rewriter. A third position
came from `passNoListLambdas`, which makes `xs.map(func(x) => …)` a loop calling
the literal in place: the literal is then a call's `Callee`, which
`transformExpr` never visited, so a ternary or a match in it reached the Go
emitters from a test body or a prop
(`cmd/sngl/testdata/list_lambda_branch_runs.txt`). Most literals are no longer
called at all: the pass writes the body in the loop, each value it returns
pushed, so an element costs no closure and reads as the loop someone would
write. One holding a lambda of its own, assigning its parameter or returning
from a loop inside it still is a call. A list built outside a statement list is
the same loop, written by Go's `simplify` in the closure that holds it
(`testdata/go_mapped_elements.txtar`). The loop the pass makes of a call
in a ternary's branch, a match's arm or the right side of `&&` or `||` is
written in that branch, its value a temp each branch sets: ahead of the
expression, `b != null ? b.items.map(f) : []` read `b.items` with `b` null
(`cmd/sngl/testdata/list_lambda_conditional_runs.txt`).

That was latent in a second place until a timer became an effect: the tick is
then a closure handed to a host scheduler, so the same defects came back on
fyne through an `ir.Lambda` instead of through the window list a timer then had.
`offloadableFuncs` leaves a lambda out for the reason above, with one
exception -- the lambdas handed to a call that **says it schedules**. What
calls an ordinary lambda is code the pass can read, and `xs.map(f)` wants the
blocking f rather than a goroutine per element; but a host scheduler calls its
callback from the loop it owns, which is the thread the target draws on.

**Which a declaration says with `schedules`**, the third `NativeFlag` beside
`fails` and `method`. It is a flag rather than something read off the call, for
the reason nothing about a `#[foreign]` declaration is ever inferred: its SNGL
body describes the identifier and does not implement it, so nothing in the
program says when the host runs an argument -- and "the callee is a native"
would be wrong in the other direction too, giving a goroutine to a native that
runs its callback inline. A scheduler whose declaration forgets the flag gets
the *old* bug rather than a new one: the callback is not an entry point and a
blocking call in it stays on the drawing thread, which
`testdata/timer_tick_async_offload.txtar` denies on both Go platforms.

**Constructing a closure is not calling it**, which is the coloring half of
the same change. `ir.ExprHasAsyncCall` read through an `ir.Lambda` into its
body, so `handle = every(d, func(){ …blocking… })` was an async statement and
the function holding it was colored async -- for a body that hands work over
and blocks on nothing. On Go that reached `passAsyncOffload`, which refuses a
blocking call inside the `if` an effect's `_up` wraps its mount in; on
JavaScript it spread `async` from the arrow up through the settle. The closure's
own `ir.Func` is colored in its own right, which is what makes the descent
redundant as well as wrong.

**A condition loop's null test narrows its body until the body assigns
it.** `checkHeadlessFor` hands what `n != null` establishes to the body's
block (`checker.untilAssigned`), and `checkBlockScoped` holds it from the
body's start to the first statement of the body itself that assigns the
tested path (`assignsNarrowed`): that statement's value is read narrowed --
`n = n.next` -- and nothing after it is. The region `validateNarrowings`
judges is the statements before it, so a write nested in a block there --
an `if` assigning `n` before `continue` -- is the branch's error it is
anywhere, rather than a narrowing ending on one path. The same block loop
narrows what follows an `if` one of whose branches always leaves
(`narrowingsAfter`, `blockLeaves`: a last `return`, `break` or `continue`,
or an `if` or `match` ending so every way) to the end of the block, by the
facts the branch that falls through would have, with the rest of the block
as its region. Both reuse `pushNarrowings` and its soundness check: a read
is the `ir.Conversion` a branch's is, so no backend learned anything
(`testdata/option_narrow_after_leave.sngl`, `error_narrow_after_leave.sngl`,
`option_narrow_after_leave_runs.txtar` on C, Go, Kotlin and JavaScript). A
raise is not leaving: the spec has a raise in an expression answer its
type's zero and go on. The ports of the gtk4 runtime walked a widget's
children by recursion, and nested every read under `if x != null`, for want
of these.

### A copy's identity

A view loop matched its copies by position, so a list that dropped an element
from its middle handed every later copy the state and the lifetimes of the one
before it: the Pokédex kept its list of species to ask for append-only, since
each request after one that left was ended and asked again. A `key=` prop on
the body's node was the old answer, and named the identity at every node
rather than once for the element's type.

`ir.For.Identity` is the identity now: the checker sets it on a view loop
(`loopIdentity`) to the element's `key()`, or to the element where it is a
scalar or an enum carrying no payload, in either case as the string its format
writes, since every target keeps a copy's state in a map keyed by string. An
expression on the loop rather than a decl pointer, so every walk, clone and
rename the loop's variables go through reaches it, and the reach analyses keep
a `key` method nothing else calls. A pass that rebuilds a loop around new
statements carries it over (`positionBlock`, `shape_draw`, the slot render), and
one that replaces the loop's variables rewrites it with the body: an element
bound with `&` still has its type's `key()`, which `passRefLoop` left reading
the variable it had replaced with `list[idx]`. It walks its indices from there
on, so a splice that gives a body's loops their identities
(`bindLoopIdentities`) leaves it alone.

`lower.CopyIdentity(loops)` is the copy's key as its state and lifetimes know
it: each loop's identity, or its index where it has none, joined by
`IdentitySep` (`\x1f`, since an identity is a string the program wrote and
may hold the `/` a test's path is joined by). `lower.CopyKey` stays the
position, which is what a test's `c.row[1]` and the copy props a test finds a
node by count. What each target keys by identity:

- the interpreter's mounted path (`iterations` in `view.go`), whose duplicate
  identities are suffixed `~n`;
- a component built at run time under a keyed loop: `keyLoopInstances` gives
  its site the loops' identity as its `NodeInst.Key`, which puts the slot's
  registry in its keyed mode, whose duplicate identities `claimKey` suffixes;
- bubbletea's cells per copy (`perCopyCells`), its loop widgets and timers, and
  the copy key a handler is handed, found again by scanning the loop for the
  element whose identity it is (`loopVarsFrom`) -- and a test's read of a cell
  computes the identity of the copy at its index (`cellRead`);
- an effect's paths and keys under a loop (`copyPaths`, `keysReportBlock`);
- Compose's `key(…)` around each copy's body.

Copies sharing one identity are told apart by their order among themselves.
The interpreter and an instance slot count them as they render, but bubbletea's
cells and an effect's paths key by the identity alone, and two copies of `"a"`
were one: the Pokédex asks again for a species by pushing its slug a second
time, and the second copy never asked. `passLoopIdentity` has a keyed loop over
a list walk records instead, `{id, elem}`, which a function it declares
(`__identifiedN`) builds in one pass, suffixing the second and later of one
identity `#1`, `#2`; the element is `rec.elem` and the identity `rec.id`. An
identity's own `#`s are doubled first, so no suffix spells another element's:
undoubled, `["a", "a", "a#1"]` handed out `a#1` twice, and the interpreter,
which suffixed `~1`, collided on other lists than the targets did
(`interp.iterationID`). Built
from the iterable, every walk that evaluates the head -- a settle's rebuilt
loops, a handler's scan, a test's read -- sees the identities the render did.
Loops over one type of element by one identity share one
(`testdata/loop_identity_shared.txtar`). A loop over constants
is keyed by position instead: nothing reorders it, so no records are built. The function is an ordinary one, not synthesized, since fyne and gtk4 emit a
synthesized package func as a render slot's.

An instance a slot keeps under a node of its body (`nestedInstance`) is kept
whether or not it is keyed: the keep skipped a keyed one, which nothing wrote
before a loop keyed its copies, and the Pokédex's move requests under its table
were built afresh on every render, each asking again and each answer rendering
again, until the test agent held gigabytes.

`testdata/loop_identity.sngl` is the language,
`testdata/error_loop_identity.sngl` the key a target cannot keep, and
`cmd/sngl/testdata/loop_identity_runs.txt` every target. A Kotlin test's
mutating call on state, `c.names.remove(0)`, now waits for the composition as
an assignment does, and an instance's test registration is removed only while
it is the copy's own: a copy a keyed loop moved registers under the name the
leaving copy disposes.

## Match

`match [subject] { arms }` is a statement and an expression, and an arm takes
the form of its position, as a function body does: `pattern { … }` where a
statement goes, `pattern => value` where a value goes, and the checker refuses
the other (the grammar takes both everywhere). A pattern is a constant -- an
enum member written bare, a literal, a `const`, `null` -- compared with `==`;
commas join patterns, `else` is the last arm, and nothing falls through. A
headless `match { cond => … }` tests `bool` conditions in order.

**`match var v = subject` names the subject for the arms** (`ast.Match.Bind`,
`matchBind` in `internal/checker/match.go`), as Go's type switch does: in an
arm whose one pattern is a member carrying a payload, `v` is that payload; in
every other arm it is the subject, narrowed to its element where the subject
is an option and the arm cannot be taken on `null` (`subjectBind`). In a block
run imperatively `v` is a local ahead of the block, declared only where the
arm names it, since Go refuses one unused; anywhere else -- a view, a match
expression -- each read of `v` is the read off the subject in place, which
may then not be written (`matchBinds`). Nothing after the checker sees the
name (`testdata/match_var.sngl`, `cmd/sngl/testdata/match_var_runs.txt`).

**Every match is exhaustive**: each enum member, `true` and `false`, and
`null` for an option, or an `else`. An `else` beside full coverage is allowed
and is what effective SNGL recommends for a match that should survive the enum
growing a member.

**The IR keeps it**: the checker (`internal/checker/match.go`) makes an
`ir.Match` statement or an `ir.MatchExpr` value, each an `ir.MatchArms` -- the
subject (nil when headless), the arms' patterns as checked, an arm's block or
value, and `Exhaustive` when the last arm is taken unasked. Three helpers say
what it means as the constructs it replaces: `Chain` (the if/else-if chain),
`TernaryChain` and `Taken(i)`, the condition under which arm i is the one
taken, which a walk carrying an `if`'s condition down its branches carries
down an arm. `ir.TransparentBlocks` lists the arms, so every walk asking what
a view's blocks hold asks a match's; a hand-written switch over the statement
kinds has a `*ir.Match` case beside its `*ir.If`. The interpreter runs it
itself (`interp/match.go`, the subject evaluated once), and the optimizer
folds one whose subject the build knows to the arm it takes (`foldMatchArms`,
consteval's `evalExpr`).

**`passMatch` writes the chain wherever the target cannot emit a match**
(`internal/lower/match.go`), first in the pipeline and again before NoTernary
(`MatchLate`), for one a pass between carried out of an imperative body. Five
capabilities decide it, and a target that has heard of none gets the chain:
`matches` (a statement, in a function, a handler or a lambda), `matchValues`
(an expression there), `viewMatches` (both in a view body or an initializer)
`optionMatches` (a subject that is an option) and `enumOptionMatches` (an
option of an enum whose members carry nothing). Go, Kotlin and JavaScript
declare `matches`; Go and Kotlin `matchValues`, Go's being a switch assigning a
temp that passTernary writes (`liftMatch`, marked `Match.FromValue` as the if a
ternary becomes is `If.FromTernary`; `ir.ComputesValue` asks either), and
JavaScript, which has no switch expression, withholds it; android and
bubbletea declare `viewMatches`, and html, whose script is JavaScript,
takes back `matches` and withdraws the other three. Only Kotlin
declares `optionMatches`: its `when` takes `null ->` beside the element's
values, where Go's switch would compare an option's pointer. Go declares
`enumOptionMatches`, holding such an option as a string (`BareOption`), and
html keeps it, a JavaScript `switch` comparing null as `===` does. Whatever is
declared, two shapes are the chain on every target: a subject a host's switch
compares differently from `==` (`MatchArms.Switchable`: anything but a bool, a
number, a string or an enum, or an option of one where the language declares
`optionMatches`), and a test function's, which each language's test lowering
writes out. An arm that breaks out of a loop around the match
(`Match.BreaksOut`) names the loop: the late run labels it (`For.Label`,
`Break.Label`, `labelLoops`, after every inliner has copied what it copies),
which Go and JavaScript write as `__loopN:` and `break __loopN`, since their
switch takes a bare break as its own, and Kotlin as a bare break, since its
`when` takes none. Where the subject is a `__matchN` the checker bound just
ahead and the match is kept, the binding is undone (`unbindSubjects`): a
switch evaluates its subject once. Each language renders one through
`irwalk.Renderer`'s `Match` and `MatchExpr` -- a `switch` with the arm taken
unasked as its `default`, a `when` whose exhaustive last arm keeps its
patterns so Kotlin checks it too, a JavaScript headless match written as the
chain -- android's composable writes a `when` (`renderWhen`), and bubbletea's
View a `switch` (`renderMatch`, through `GoIRContext.SwitchHead` and
`SwitchCase`), as does every walk Update and the test surface make of the
view: focus order, loop widgets, presence, overlays. A walk that only descends
reads `ir.TransparentBlocks`; one carrying a condition down carries
`MatchArms.Taken(i)`, and one reading what a match evaluates reads
`MatchArms.Heads`.

**The subject is evaluated once wherever a statement can hold it.** A subject
that calls anything is bound to `__matchN` ahead of the statement, in an
imperative block (`preludeFor`, set per statement by `checkBlockScoped`) and in
an expression body, which is the one statement `return …` (`bodyPrelude`). `N`
counts from zero in each outermost body and on through the lambdas inside it
(`scopeMatchSeq`): a library package is checked by whichever program imports it
first, and a count kept for the whole check gave `settings.load` one name in
`settings_kept` run alone and another in a full run. A
position evaluated only some of the time -- the right of `&&`/`||`, a ternary's
branch, a match's own arms, a condition loop's head -- has no such place
(`noPrelude`), and neither has a view body: there the subject is read again per
arm tested, and `reportImpureMatchSubjects` refuses one with a host effect,
after the purity fixed point. Binding ahead of the statement evaluates the
subject before the rest of the statement, as a spread's operand is.
`testdata/match.sngl`, `match_fold.sngl`, `error_match.sngl`,
`error_match_impure_subject.sngl`, `match.txtar`, `match_native.txtar`,
`cmd/sngl/testdata/match_runs.txt`, `match_native_runs.txt` and
`match_roundtrip.txt`.

## Payload enums

**An enum member may carry a type, its payload**, and a value of such an
enum holds exactly one member and that member's payload:
`enum Result[T any] { ok T, failed Failure }`. An enum takes type parameters
as a struct does (`EnumDecl = kw_enum [ ident ] [ TypeParamList ] …`,
`EnumMember = ident [ Type ] [ assign Expr ]`), and a member with a payload
takes no `= value`. An enum whose members carry nothing is every enum there
was before and every target emits it as it always has; `ir.PayloadEnum` is
the question "does this one carry anything", and `ir.MemberPayload` the
payload's type at a value's type arguments. A top-level enum's payloads
resolve after every type's shell, as a struct's fields do
(`resolveEnumBody`).

**A comma list shares a type as a struct's fields do**: `a, b int` is
`a int, b int`. It used to be an atom `a` beside `b int`, the one place a list
of names did not. The builder resolves it (`shareEnumPayloads`), giving each
name the one type node and marking all but the owner `SharesPayload`, which
the checker reads to resolve it once. A list
that mixes atoms and types is a parse error, so the formatter, which writes a
body holding both across lines, never prints an atom into a list that would
give it a type (`TestFormatEnumSharedPayload`,
`testdata/enum_shared_payload.sngl`).

The IR spells what a program does with one in constructs every walk already
reaches (`ir/enums.go`), so no pass learned a node:

- **Construction is a struct literal naming one member**, `Result[int]{ok=2}`
  or `{ok=2}` where the type is expected: an `ir.StructLit` of the enum's
  type with one field and no `Def` (`inferEnumLit`, `ir.EnumLitMember`). A
  member with no payload is its `Ident`, `Shape.empty`, as it always was.
  Naming two, none, an unknown member or one with no payload is a positioned
  error.
- **`r.ok` is an `ir.Select` typed `option[payload]`**, present only where r
  holds the member, so the null test that narrows any option narrows it. A
  member with no payload reads as a `bool`, `ir.EnumIs`. A payload that is
  itself an option is refused a selector (Kotlin and JavaScript have no
  option of an option) and is matched instead; the read is refused as an
  assignment target.
- **Whether r holds a member is `enum.is(r, "ok")` and the payload
  `enum.payload(r, "ok")`**, two compiler-synthesized intrinsics
  (`EnumIsIntrinsic`, `EnumPayloadIntrinsic`) each language and the
  interpreter answer. The always-on `passEnumReads` writes a selector's null
  test as the first and a narrowed read as the second, so what a target
  meets of the selector is only a read whose option is used as one.
- **A match over one is headless**: `match var v = r { ok { … } failed { … } }`
  is checked (`checkMemberMatch`) into arms each taken on `enum.is` of the
  subject, so `Chain`, `TernaryChain`, `Taken` and every target's rendering
  of a headless match serve it unchanged. `v` is the payload in an arm whose
  one pattern names a member carrying one (see *Match*). Exhaustive as every
  match is.
- **The zero is the first member's, with its payload's zero** (`ZeroExpr`).
- **`==` compares member and payload**, and is refused where a payload does
  not compare alike on every target (`ir.RebuildIncomparable`, which an
  effect's key asks too). An option compares there by presence and then by
  element (`optionCompare` in `internal/lower/rebuildcompare.go`), never with
  its own `==`, which on Go compares two pointers
  (`testdata/effect_key_option.txtar`). A payload enum has no string form: `string(r)` and
  `"{r}"` are refused unless it declares `string()`.

Each target: **Go** a struct of an unexported `tag int` (the member's
position, so the struct's zero is the first member's) and an exported field
per payload member, compared with `==`; a selector is an inline function
returning the payload's address. **JavaScript** `{tag, value}`, the tag the
member's name, compared by an expression written out from the type
(`jsEqualExpr`). **Kotlin** a sealed class of a `data class` per payload
member holding `value` and a `data object` per atom, a payload naming a
type the member's own name shadows inside the class (`loan Loan`) held
through a `typealias` (`testdata/grpc_android.txtar`), a `mutableStateOf` and a
local of one given the sealed type. **C** a struct of `int64_t tag` and a
field per payload member, as Go's, compared and copied by tag through
functions the file defines (`codegen/lang/c/enums.go`). **The interpreter**
an `interp.EnumValue`, which the optimizer writes back as the literal naming
its member where it folds a call returning one (`irFromValue`); a literal of
one folded whole arrives as an `interp.Struct`, and its member's type is the
member's payload (`ir.MemberPayload`), which no struct declares as a field:
looked up as one, the zero return after a match over an
`async.Result[list[T]]` came back an untyped `[]`, Go's `[]any{}`
(`testdata/result_list_zero_return.txtar`). **Kotlin** declares a local
holding an option with its type, since one starting with a value infers the
value's, which a later `null` does not fit.
Go and Kotlin copy a generic enum per instantiation, a library's into the
program, on each side of the struct pass (`monomorphizeEnums`). A payload is
a use of its type for the shake, and a library struct one carries is promoted
as a field's is (`promoteForeignStructs`): `async.Result[http.Response]` held
or handed where nothing held a `Response` left Go's `Result__Response` naming
an undeclared `Response` and `Failure`
(`cmd/sngl/testdata/async_result_payload_struct_runs.txt`).
`testdata/enum_payload.sngl`, `error_enum_payload.sngl`,
`error_enum_payload_value.sngl`, `enum_payload.txtar` and
`cmd/sngl/testdata/enum_payload_runs.txt`.

**Async is inferred, never written.** A function is async when its body
waits for an async call (`ir.Func.IsAsync`), and a func-typed slot -- a var,
a parameter, a component's prop -- is colored async when points-to says an
async function may flow into it (`colorAsyncSlots`, stamping
`FuncSig.Color`), and so is a struct's function field where the check
declaring the struct has not ended; a library struct's is frozen by then,
and `codegen.CommonAnalysis.AsyncFields` carries the program's answer for it
(`testdata/android_func_field_zero_struct_payload.txtar` for the field's
default, `cmd/sngl/testdata/sql_runs.txt` for a library one). The color travels with the type, so a call through the
slot waits (`ir.CallsAsyncValue`) after a lowering has moved it somewhere
points-to never saw, as an instance built at run time does with its props
(`testdata/funcvar_prop_async.txtar`). The one refusal is rule 3: a function
that waits, handed to a callback a native or an intrinsic calls and uses the
result of, `xs.map(fetch)`, since the host would read the wait rather than
the answer (`refuseAsyncIntoHostCallbacks`,
`testdata/error_async_into_host_callback.sngl`).

## Queries

**`async.query` is a request bracketed by the tree** (`lib/async/query.sngl`):
asked when its node mounts and whenever `on` changes, abandoned when the node
unmounts. It is ordinary SNGL over `effect` -- no mark, no intrinsic, no pass
-- holding three two-way props a call site binds or leaves to the instance
(`value`, `pending`, `failure`), firing `@load` and `@fail`, with `refresh()`
re-keying the effect on a counter beside `on`. `fetch` answers
`async.Result[T]`, the payload enum `{ ok T, failed Failure }`; a failure is a
value, never a raise, and `Failure` is `kind` (`async.FailureKind`), `message`
and the adapter's own `code`. **The latest attempt wins**: each mount numbers
its attempt, an unmount bumps the number, and an answer whose number is stale,
or whose key is not the query's `on` and refresh count as the answer arrives,
writes nothing. The number alone leaned on the unmount having run first,
which nothing orders against an answer: android's comes at the next
recomposition, so a request answering between an answer that moved `on` and
that recomposition still counted as the latest. The Pokédex marked the form
it had just asked for as the one that failed, and never asked for it
(`cmd/sngl/testdata/async_query_stale_key_runs.txt`).
**A request belongs to a `Lifetime`** (`lib/async/async.sngl`), which a
program begins and ends itself, as JavaScript's `AbortController`: the
query's mount begins one, hands it to `fetch` beside the key, and its unmount
ends it, so a fetch that hands it on to `http.get` stops the request for a
key the query no longer wants, which answers `cancelled` and is dropped as
any stale answer is. It is a struct holding the number each runtime keeps
the lifetime by, so a copy is the same lifetime: `pkg/go/snglasync` for Go
and the interpreter (a `context` per lifetime, which `snglhttp.Send` takes),
an `AbortController` per number in the JavaScript codec helper, and
SnglCodec's table of each request's disconnect on android. It is explicit
rather than threaded: a context binds a function value where it is taken,
which for `fetch=lookup` is the component body and no mount. The interpreter
makes a request where it is called, so it has none in flight to stop
(`cmd/sngl/testdata/async_lifetime_cancels_runs.txt`).
A mount of another key clears `failure` before it asks, and a `refresh`
keeps it until its answer: a page showed the last key's failure beside the
spinner of the next, so the Pokédex kept, per request, the key that failed
and mounted the request only while it was not that one
(`testdata/async_query.sngl`'s `testAnotherKeyClearsTheFailure`).

The general things it needed, each of its own:

- **An effect's handler is started, not awaited**: `startOf` in the effect
  lowering writes the `async.start` a program would. The call stands in the
  literal it is handed, so it colors nothing async, and a mount runs to
  its first wait and the settle goes on. Awaited, the settle held every other
  bracket and the next key's mount until a request answered, so a stale answer
  landed first and an unmounted query's answer landed at all
  (`testdata/component_async_query.txtar`, run in Chromium, fails all three of
  its tests without it).
- **A handler that waits binds its key at entry** (`handlerFunc`): the
  parameter is otherwise read from the bracket's key var, which a settle
  overwrites with the next lifetime's while the mount waits, and html read
  that one after the wait
  (`cmd/sngl/testdata/async_query_stale_key_runs.txt`).
- **A blocking call's arguments are read on the drawing thread**
  (`offloadState.bindArgs`): passAsyncOffload binds each argument of the first
  waiting statement's waiting calls to an `__async_argN` ahead of the
  goroutine, which read `m.__effect0_key` -- what the next settle overwrites --
  off the thread that owns it (`testdata/async_query_go.txtar`).
- **What follows a wait is a closure, wherever the wait stands**
  (`offloadState.transform`). A wait in an `if` or `match` head or in a branch,
  a second after statements of its own, and a void function a handler calls are
  each split, what follows bound to a local (`__async_thenN`) where two paths
  end in it, and a function's `__then` copy taking what its caller does next.
  Such a function used to run whole on the goroutine: a race on fyne and
  gtk4, and on bubbletea its writes went to the snapshot and were lost. A
  `&&` or `||` becomes nested branches (`choose`) rather than a local the
  closures share, since C's closures hold a local by value; one of the
  program's own written across a wait is boxed there (`boxAcrossWaits`). A
  loop that waits, and a block that catches what it raises, has no place to
  split at and runs whole (`startWhole`), what follows it posted after. A
  parameter written across a wait becomes
  such a local first (`localParams`,
  `cmd/sngl/testdata/dialog_confirm_parameter_written_runs.txt`). The instance
  a component's method takes is never bound to a temp: it is the Model itself
  (`cmd/sngl/testdata/dialog_confirm_method_answer_runs.txt`). A C function with a `#[c.release]`
  parameter calls what it is handed later, from the loop, so a wait in a
  C timer's tick is split as one behind Go's `schedules` is.
- **A function that waits, answers and writes hands its answer on**
  (`answersToSplit`, `answerCall`). One that only waits runs whole on its
  caller's goroutine; an untracked one may also write state, which is lost
  there on bubbletea and a race on fyne and gtk4. Its `__then` copy is a void
  function taking what to do with the answer. Posting the writes instead was not enough: `n += 1` before
  `confirm("{n}")` asked with the old `n`. One that may raise runs whole,
  as a function called through a value does
  (`cmd/sngl/testdata/dialog_confirm_answer_writes_runs.txt`).
- **A function called through a value runs whole, and hands the drawing thread
  what it does between waits** (`runOffLoop`, `runOnLoop`). Its type leaves no
  room for what follows it, so its caller waits on the goroutine. Each run of
  its statements that touches the program's state is an `async.run`: a closure
  the drawing thread runs while the goroutine blocks (`snglasync.Run`, over
  what the platform's post calls). A later read sees the write, and no
  read is off the thread that owns it. The drawing thread never waits for the
  goroutine, so the two cannot deadlock. A local read after such a closure is
  declared ahead of it, a `return`, `break` or `continue` in it sets a flag the
  goroutine acts on, and what it raises is raised again on the goroutine. A
  test's body holds the drawing thread, so the agent claims it
  (`snglasync.Loop`) and a run asked for there is a plain call. A program that
  ends with one posted leaves its goroutine blocked, which ends with the
  process. The `__off` copy of a named function does the same, as does a void
  function called where its raise is caught, which used to write bubbletea's
  snapshot. The writes were posted at first, without waiting: a function
  reading its own write read the old value, and declining those refused a
  refresh that sets a list and then its length
  (`cmd/sngl/testdata/async_func_value_reads_its_writes_runs.txt`,
  `cmd/sngl/testdata/async_caught_raise_writes_runs.txt`). The checker colors
  the literal or the name itself where the slot it fills waits
  (`colorAsyncSlots`): C's lifted literal split itself and Kotlin's opened a
  coroutine of its own, so neither was waited for
  (`cmd/sngl/testdata/dialog_confirm_func_value_runs.txt`).
- **A pure statement after a wait stays where the wait was** (`staysOff`) where
  it reads only what was made there, on the way to another wait or where it
  calls a function with a body. It went back to the drawing thread to compute,
  and to a second goroutine for the next request
  (`testdata/async_pure_stays_off.txtar`).
- **What a request reads may be gone by the time it reads it** (`snglasync.Go`).
  Its first reads are posted, so a page opened and closed again before the
  drawing thread is idle left them reading through a guard, `about != null`,
  that no longer held, and the program died. The goroutine is started under the
  lifetimes its requests are handed (`offloadState.lives`), so what reads need
  not be handed one itself. Once every one has ended, a Go fault in a read ends
  the goroutine and not the program, while a raise still reaches its handler.
  A test's leftover request is dropped the same way by the next one, which
  starts from fresh state. Work started under no lifetime, or `async.forever`,
  has neither
  (`cmd/sngl/testdata/query_left_before_it_asks_runs.txt`).
- **Where a wait can hide is one walk** (`ir.StmtWaits`), which each question
  about waiting asks with its own test of a call. The offload's own copy of
  that switch left out an assignment's target, so `votes[ask()] += 1` stood on
  the drawing thread waiting for the answer the drawing thread had to give,
  and the program froze.
- **What a written place is indexed by is bound first** (`passPlaceOnce`)
  where reading it waits or writes, since a target spells such a place more
  than once and asked each time. The place itself is never bound: a list
  pushed onto through a local is a copy on Go, and the push was lost
  (`waitLifter.call`, `cmd/sngl/testdata/async_wait_in_place_runs.txt`,
  `cmd/sngl/testdata/async_push_what_is_waited_for_runs.txt`).
- **An `@error` handler that waits runs after the call** (`hearAfter`), which
  leaves it a flag and the fields of the error it reads: a handler runs where
  the raise is caught, which is no place to split.
- **A copy's literals are its own.** `runOffLoop` finds what runs on a
  goroutine before `copyOf` clones a body, so a clone settles what it holds
  itself (`awaitedIn`, `testdata/async_then_copy_on_loop.txtar`). A literal of
  `save__then` wrote the state and the widgets from its goroutine.
- **`sngl test` cannot show either fault**: a test holds the drawing thread
  and answers in the user's place. `cmd/sngl/testdata/async_real_program_runs.txt`
  drives a built program on its own loop under the race detector.
- **C hands nothing back** (`#[gen.can(workOnLoop)]`). The work a wait is moved
  to is on the loop's own thread, on a stack of its own (`sngl_work.c`), so
  such a body touches the state where it stands.
- **A waiting call may stand in any expression** (`waitLifter`): each is bound
  to a local, with what the expression evaluates before it, and one in a
  ternary's or a `match`'s arm makes the arm a branch
  (`cmd/sngl/testdata/dialog_confirm_answer_in_expression_runs.txt`).
- **A goroutine makes the call and reads nothing else** (`liftOutOfState`):
  `last = names[key()]` moved whole off the loop raced with a handler writing
  `names`, so a waiting call standing in an expression that reads state is
  bound ahead of it (`testdata/async_index_on_loop.txtar`).
- **A function kept in a container is waited for through its class**
  (`internal/checker/held_funcs.go`). A list's `*Type` is rebuilt at each
  literal, copy and loop, so points-to never tied `for var f = stored` to what
  `stored` was given, and `f()` read as a call that does not wait: a Go program
  froze on its drawing thread, or went on before the answer, and html showed a
  promise. Everything that holds a function without being a func-typed slot --
  a list, map, option, struct field, payload, generic struct's value, event,
  context -- is joined by union-find with whatever it is given to or taken
  from, and one waiting function colors every function type of its class. What
  a call through a value passes is joined to the functions points-to says it
  may reach, solved again until that adds none, and to every function value of
  its type only where points-to can say nothing; a call through a field counts
  what any value of the struct was given there (`heldField`), a copy of a whole
  struct leaving points-to nothing to follow. Joining is coarser than
  points-to and never crosses to an unrelated list of the same type, so nothing
  changes for a program that keeps no waiting function, and a view may still
  call from the others (`testdata/held_func_in_view.sngl`). A function of the
  class that does not wait is called from a goroutine like the rest, so it has
  an `__off` copy handing its writes over (`touchesOff`); Kotlin wraps it in a
  lambda, taking no plain reference for a `suspend` type inside a generic
  (`cmd/sngl/testdata/async_held_func_runs.txt`). A view calling one that waits
  is refused whatever it waits for
  (`testdata/error_held_func_in_view.sngl`).
- **An instance built at run time has entry points too** (`handedToInstance`,
  `schedulesItsCallback`): it attaches its handlers with `lower.AttachHandler`
  and holds none for the view walk to find, so a `confirm` in the handler of a
  row a `for` draws ran on the drawing thread and froze fyne. What such a call
  reads out of state is bound before the goroutine starts, and a later wait
  that reads any starts one of its own (`startsFromState`).
- **A view cannot ask** (`refuseAsyncEffectsInViews`): a call both async and
  mutating is refused wherever a view evaluates it (`ir.WalkView`,
  `ir.RenderCalls`) or a var starts from it, through any function or function
  value it reaches (`testdata/error_dialog_confirm_in_view_reached.sngl`).
  Points-to has no call site, so a parameter is each function any caller hands
  it, and the error names the function taking it
  (`testdata/error_dialog_confirm_in_view_handed.sngl`). Zero-parameter ones were accepted and drew
  the stub's answer (`testdata/error_dialog_confirm_in_view.sngl`).
- **A function literal called where it stands waits where its function does**
  (`ir.CallsAsyncValue`): an adapter's `fetch=func(k K) => call(k)` is
  substituted into the mount as `(lambda)(key)`, which was neither awaited nor
  offloaded. And rule 2 of `checkAsyncRules` does not read a lambda handed to a
  prop as a call made by the render. Points-to binds no library component's
  prop, so `fetch`'s signature is never colored: it is every check's
  declaration, and the call through it is a direct or a literal call by the
  time it is emitted. A literal the checker saw only as a prop's argument
  carries no flag, so one called where it stands waits as its body does too:
  `fetch=func(k) => fetch()` in a component given `fetch=func() => lookup(w)`
  typed the query's fetch as one that does not wait, and Kotlin called a
  suspend function from a lambda that is not one
  (`cmd/sngl/testdata/fetch_lambda_through_prop_runs.txt`).
- **A query built at run time waits as its fetch does** (`passAsyncProps`): a
  query written straight under a `for` is the instance itself, so `fetch`
  stays its prop, which nothing colored. A func-typed prop of a component
  built at run time is typed as a function that waits wherever a call site
  hands it one, before passEffect colors the mount; html read the Promise
  its fetch returned as the answer, fyne and gtk4 fetched on the drawing
  thread, and android's composable took a suspend function as a plain one;
  Kotlin spells a function type that waits `suspend`. The value the call goes
  through is bound ahead of the goroutine with the arguments, since a setter
  writes it (`testdata/async_query_fetch_prop.txtar`,
  `cmd/sngl/testdata/async_query_fetch_prop_runs.txt`).
- **An effect whose key reads a node mounts again wherever the node is
  built** (`remountOnBuild`): a call after the node lets go of the keys the
  bracket holds, unmounting them, and the next settle mounts it. A render
  that builds the node afresh frees the old one, and the new one may be handed
  its address, so a key holding the node compared equal: gtk4's select offered
  a rebuilt drop-down nothing. Such a bracket settles on any write to its
  owner's state, which is what may build the node again
  (`cmd/sngl/testdata/select_rebuilt_slot_runs.txt`).
- **A torn-down scope settles nothing** (`effectGroup.torn`): the teardown
  sets the flag before it ends any bracket, and a settle after it returns. An
  answer reaching a destroyed instance is stale, but a stale answer still
  settles when another bracket keys on what it writes, and that settle found
  the brackets the teardown had let go of wanted and mounted them again: a
  second request, and a render into the box the destroy had freed, which
  crashed gtk4 (`cmd/sngl/testdata/async_query_destroyed_instance_runs.txt`).
- **A bracket no loop repeats is a flag, not a list** (`singleHalves`): there
  is one or none, so what runs is `__effectN_live` and the key it runs under.
  The key is still read once a pass into `__effectN_next`, ahead of every
  handler, because an unmount or another bracket's mount may write it and the
  interpreter describes the whole tree before it begins anything; it is a local
  where no handler runs first. A constant key is written where the handler
  reads it. An `@update` keeps the list form, since its report reads the key
  var (`testdata/effect_one_bracket.txtar`).
- **A scope nothing settles again has no guard** (`effectGroup.called`): where
  no write and no prop's setter calls the settle, it begins what the scope
  describes and that is all (`testdata/effect_settled_once.txtar`). The guard is
  kept for any other, even one whose handlers write nothing: a native may raise
  an event as it runs, as setting an entry's text does, and that handler's
  settle is what the guard holds back.
- **A bracket under a `for` is its copy's** (`copyPaths`): beside the keys a
  settle describes, the lowering keeps the loops' indices of the copy each is
  the bracket of, and matches the last pass's to this one's by that, as the
  interpreter's mounted path does. By place in the list, a copy whose `if`
  turned false moved every copy after it, and each was ended and begun again:
  the Pokédex asked again for every species after one that answered, a test
  of choosing another dex took seconds on bubbletea, and the example wrote
  its requests out under no `if` to get around it
  (`cmd/sngl/testdata/effect_copy_dropped_by_if_runs.txt`).

- **A `go.select` waits** (`selectArms`). It is an async native, so the loop
  around it runs whole on a goroutine and each arm's body is handed to the
  drawing thread, its `return` leaving the goroutine as one written there does.
  fyne's timer is one, and names no thread.

On bubbletea the mount's tail is posted back through Update like any other
(see the bubbletea platform), so a fetch that waits runs there too
(`testdata/async_query_bubbletea.txtar`,
`cmd/sngl/testdata/async_query_bubbletea_runs.txt`), and so does a query in a
component built per copy of a loop, its effect keyed on the copy and its own
key together (see *Runtime instances* in `design/instances.md`). Kotlin declares no async
native, so on android a fetch answers at once. The interpreter runs `fetch` at
mount, so a test reads the answer as there (`testdata/async_query.sngl`,
and `async_query_loop.sngl` for a query per copy of a loop).

## Contexts

**A context is declared `component var name [Type] = default`** (parsed as
`ast.ContextDecl`, registered by `registerRootContextDecl`), not by
instantiating a builtin: the keyword form left-factors on `kw_component` with
the ordinary component, the builder branching on the `var`/`const` token after
it (`buildContextDecl`). The provider (`name(value) { … }`) and the read (a
bare `name`) are unchanged.

**A `component const` is a compile-time context, whose reads fold.** Its
default and every provider's value must be a constant (`ir.IsConst`, checked by
`registerRootContextDecl` and `buildContextProvider`), and `t.setContext` may
not name one -- it has no run-time value (`refuseSetContextName`). `passConstContext`
(`internal/lower/const_context.go`), which runs before `passContext` and takes
the const contexts off `pkg.Contexts`, substitutes each read with the active
value and **specializes** a component or function reached under two distinct
values once per value, as `passMonomorphize` does per type argument. It walks
the program twice in one order (`constSpec.order`): the first walk changes
nothing and finds the distinct tuples each declaration is reached under, keyed
by `ir.DynScope.Key`; the second lowers a declaration reached under one tuple in
place, and copies only one reached under two or more, from a copy taken before
its first lowering, repointing call sites. Copying every reached declaration
before its first lowering, as the pass first did, copied the whole of every
platform library that reads `host`, which has one value per build. The
reachability (`computeReachability`) is the runtime pass's, and what each
context holds where -- a provider's value, a slot's -- is the scoped walk's, as
it is the runtime pass's. A read then being a constant, the post-lower optimizer
folds `if host == gtk4.host` and drops the dead branch; the interpreter, which
runs no post-lower optimizer, evaluates the substituted comparison to the same
answer. A const read that outlived the pass is caught by `passContext`'s
`reportSurvivingReads` (`testdata/context_const_specialize.txtar`,
`testdata/context_const_method.txtar`, `testdata/context_const.sngl`).

A context is **dynamically scoped**: a read answers the nearest provider the
*running* code is under, and where none is, the default. That includes a read
inside a function — `func show() => "{depth}"` called under `depth(5) { … }`
reads 5 and called outside it reads the default — whether the call is in a
view body, a handler, an effect, another function or the function itself, and
a component's method is a function like any other. A handler runs under the
providers it was written beneath, though it fires after they have unwound.

`passContext` (`internal/lower/context.go`) states it. Every function that
transitively reads a context (`contextFuncs`, reachability to a fixed point)
takes `__ctx_<name>` as a hidden parameter (`__ctx_<name>_2` for the second of
one name, as `http.answer` and `dialog.answer` are), and every call passes the value
active where it is written — a provider's, the caller's own parameter, the
component's entry value, or the default at a root. A test function is a root
and is not threaded: the harness calls it with the parameters it declares, and
`t.setContext` acts as a provider over the statements after it. A host's
call (an android `#[kt.override]`) is the other caller the pass never sees;
the parameter says which context it carries (`Param.Context`) so the
platform hands the value itself where its class provides the context, and
declines the override otherwise, the activity's raising default excepted
(`design/nodes.md`, the activity as a context). The optimizer
does not interpret such a function before the pass (`readsContext`), since its
interpreter would answer the default; after, the call folds from its argument.

**The scoped walk says what a context holds; the passes do not track it.**
`ir.WalkScoped` and `ir.RewriteScoped` hand their callback an `ir.DynScope`
and push it at each binder -- a provider over its children, a component's slot
over the content written into it, `t.setContext` over what follows it in the
test -- so `passContext` and `passConstContext` keep no map of their own and
re-walk no subtree under a new one (`design/architecture.md`, `ir/` under
*Key Internal Packages*). Reachability asks it too: a read is the scanned body's own unless a
provider in that body binds its context. The scan it replaced pruned the whole
subtree under a provider, so `tone("b") { text("{depth}") }` was no reader of
`depth`, and its read survived the pass
(`testdata/context_read_under_other_provider.txtar`).

**A function value is bound where it is taken.** `var f = show` and a lambda
are what the program holds, and a call through one cannot know which function
it holds, so it has nothing to pass: `funcValueUnder` wraps a named function
taken as a value in a lambda passing the values active there -- its
parameters named afresh (`__ctxArgN`), since spliced into a component with a
prop named like one the lambda read the prop for its argument
(`cmd/sngl/testdata/context_func_value_param_runs.txt`) -- and a lambda's
body is lowered where it is written. The interpreter agrees by capturing the
providers when a `LambdaValue` is made. Passing the invoker's values
instead would need every function type to carry the contexts, which a host
callback cannot supply. So **taking a function is reading what it reads**:
`callsIn` counts an `ir.Ident` naming a function as an edge beside a call,
or a component that takes one (an adapter's `fetch=lookup`) under a provider
its caller wrote was no reader of the context, was handed no value, and bound
the default (`testdata/context_func_value_under_provider.txtar`).

**Where it is taken says which provider, not which value.** The lambda reads the
component's own `__ctx_<name>`, so what a test sets or a provider's state becomes
after it is made is what the next call reads, as a direct call would. A language
without lambdas has to keep that read: `passLambda` leaves a lambda reading a
context, itself or through a function it calls (`readsContext`), for the target
to lift, as it does one that emits. Lifted before `passContext`, its state held a
copy, and a function in a list asked for `http.answer` after a test had set one
answered from the default. The interpreter keeps with a scope's values where they came from
(`contextSource`) and asks again at the call. One made in a called function
keeps what the call was given, a hidden parameter, except where a target inlined
the function and so made it in the handler, which is why the spec promises neither
(`cmd/sngl/testdata/context_func_value_held_runs.txt`,
`testdata/context_held_func_reads_now.sngl`).

**An effect handler with no statements is a function that returns**
(`handlerFunc`): still declared, since `@update {}` decides which handler a
write reaches, but an empty body is a signature to the Go emitter, which wrote
no method for the call the effect makes, and the Go targets did not build
(`cmd/sngl/testdata/effect_empty_handler_runs.txt`).

**Slot content stands under the providers its component wraps the slot in.**
The content is the caller's, so the lowering hands it the provider's value as
the callee wrote it (the root scope's slot table, `ir.computeSlotEnvs`, which
the scoped walk binds over the content, rewriting each value under the
caller's scope, where the callee was entered) -- a read of the callee's var or prop
in the caller's content. The splice binds those reads as it binds the callee's
own body, by symbol, after putting the content in the slot
(`calleeReadsInContent`): it had renamed the var and bound the prop in the
body only, so `tone(picked) { content }` left the content reading a `picked`
the caller never declared, and the Go targets did not build
(`cmd/sngl/testdata/context_slot_provider_reads_callee_state_runs.txt`).

**A provider wraps the slot through every component it is handed on to.** A
component that inserts its slot into the slot of one it calls -- `ui.vbox { content }`, `wrap { content }` -- puts the content under what that one wraps
its own slot in, so `collectSlotEnv` crosses a call to read its callee's table
(`computeSlotEnvs` builds each once, a component nesting its own slot in itself
read as providing nothing), each value rewritten into the outer component's
terms: a prop it reads becomes the argument the call passes. It had looked only
at the providers written in the component's own body, so `outer { said }` with
`outer` putting its slot in `wrap` read the tone its caller stood under on every
target but the interpreter
(`cmd/sngl/testdata/context_slot_nested_provider_runs.txt`), and android's
content of a vbox in a component read its caller's flexShare
(`cmd/sngl/testdata/android_flex_slot_in_instance_runs.txt`). A test's read
of a node there stands under the same providers (`slotProviders`, read through
each call's `#id` in turn).

**The table has an entry for every component a node renders, listed by the
package or not.** A builtin node its target overrides is composed through a
copy of its declaration with the mark off (`composeOverriddenBuiltins`), which
`pkg.Components` does not list, and the table was built for the listed
components alone. So what a program wrote in `ui.app` stood under nothing its
override wraps the slot in: android's is `activity { ui.window { content } }`,
the activity providing itself as `android.host` around its slot, and every
read of it in the app's content was the default -- which raises -- while the
same content in an `android.app` the program wrote read the activity.
`computeSlotEnvs` builds an entry for each component a walk of the bodies
meets, the package's own body included, since that is where the root is
(`testdata/android_host_read.txtar`,
`cmd/sngl/testdata/android_host_read.txt`, one component under both roots
held to one generated file).

**A provided value goes into a spliced body after its props are bound.** A
call site passing a rereadable value has it read in place of the hidden var
(`providedContextVars`), and the value is the provider's expression. Put in
before the props, which bind by name, a `style` it read became the spliced
component's `style`: android's hbox provides a flex closure chosen by its own
`alignItems`, and each child chose by the child's
(`testdata/android_flex_aligned.txtar`).

**A context a directory or scheme package declares is part of what it
exports** (`mergePkgInto`), as a library's is: `p.server(v) { … }` provides
it and `t.setContext(p.server, v)` sets it
(`cmd/sngl/testdata/context_from_directory_package_runs.txt`).

The interpreter is dynamic by construction — a provider pushes onto the scope
for its subtree — so what it has to carry explicitly is what runs after the
mount: a mounted node and an effect keep the values they were mounted under
(`Node.Context`, `MountedEffect.Context`) and a handler runs under them
(`underContext`).
`testdata/context_read_in_user_func.txtar` and
`cmd/sngl/testdata/context_read_in_user_func.txt` are the two halves.

**A context's type is its default's**: the checker reads the default
(`registerRootContextDecl`) and holds every provider's value to it. A default
whose type says too little -- `null`, `[]` -- states it between the name and
`=`, `component var who option[User] = null`: the written type is the context's
and the default is held to it (`ir.Context.TypeArgs` holds the written type,
which `ir.Convert` prints back as the annotation).
`t.setContext[V any](ctx V, value V)` takes any context and a value of its type,
and a first argument that is not a context is a positioned error
(`refuseSetContextName`), where it used to fail only when the test ran
(`error_test_set_context_not_a_context.sngl`,
`cmd/sngl/testdata/set_context_typed_runs.txt`). That needed a general fix:
a `sngl:` method whose first parameter is a bare type parameter took its
operand as that parameter, since every operand fits one, so such a parameter
receives the operand only where it is marked the receiver (`receivesOperand`).

## A function named as a value

The checker writes the call an elided one stands for, so an `ir.Ident` whose
sym is a function and whose type is a func is always the function, and no
emitter asks where it is read. Each target spells it as its declaration was
emitted: Go a method value, Kotlin `::f`, or a lambda reading the property a
computed is (`KtIRContext.funcReference`), and JavaScript the name, or for a
component's function, which takes the instance's state first, an arrow handing
it over (`JsIRContext.boundMethod`). The interpreter, html and android each
called a computed instead, storing its result where the function was wanted
(`cmd/sngl/testdata/func_named_as_value_runs.txt`).

## Formatting an interpolated field

**A field is its value's `format`, checked as a call** (`interpolateFormat`):
`{x}` and `{x, a, b}` are `x.format()` and `x.format(a, b)`, built as a
`SelectExpr`/`CallExpr` over the already-checked operand and handed to
`inferMethodCallOn`, so arguments, names and defaults are a call's. The parser
keeps a field written with arguments as an `ast.FormatExpr` (`InterpField` in
the grammar) and a bare one as the expression. `string(x)` is no cast but the
same call, whatever x is (`inferBuiltinConversion` hands it to
`interpolateFormat`). A payload-free enum and a unit have a format the
compiler declares (`ir.NewDefaultFormat`, a Conversion of the value), held on
the declaration's `Format` rather than in its member table so that one the
program declares is found first and is no duplicate; `ir.ResolveMethod` asks
it last. `null` has none, being no value of any type. Every builtin type's `format` is
declared in `sngl:builtin` or `sngl:time`, written over `_text`, marked
`#[_builtin(text)]` and found by that mark: the checker makes a call of it the
`ir.Conversion` to string that every target already spells
(`textConversion`), since `string(x)` in a format's own body would be the
format again. `sngl:time` cannot see an unexported `sngl:builtin` name, and a
date's format returns the date, which coerces to its canonical string
(`testdata/format_options.sngl`, `error_format.sngl`).

**A library helper over a host's own calls is called, not spliced**
(`wrapsNatives`, `internal/optimize/inline.go`): three or more native calls
and C casts in a pure body say less at each site than its name does, and gtk4
wrote `GTypeCheckInstanceIsA(…)` at thirty of them. A struct literal or a
constant among the arguments still splices, since the body folds over one,
which html's `css` and android's modifiers depend on
(`testdata/gtk4_named_casts.txtar`).

**A builtin's method reaches a target only by being inlined**: no output
declares a method on an int, and `passLibFuncs` promotes plain helpers, not
methods. So each builtin `format` reads every parameter once and leaves the
deciding to plain helpers (`_intText`, `_padded`, `_placesText`), and the
inliner settles a conditional its constant arguments decide before counting
reads (`settledBranches`) -- with its defaults `int.format(n)` is `_text(n)`,
which is why no golden moved for a bare `{n}`. `appendFormat` is a statement,
which `inlineCall` never sees, so `inlineCallStmt` splices a builtin method
whose body is one call, and `*&b` folds to `b` once the `ref[builder]`
argument meets the body's deref. Both bind arguments the way
`passCallDefaults` reads them: in parameter order, a named argument for its
own parameter (`callSubs`); a positional binding gave `{n, width=3}`'s 3 to
`base`.

**A string with a field whose type declares `appendFormat` is written by one
builder** (`buildInterpolation`), and any other stays the `+` chain, which
every target joins in one allocation. The decision is the checker's because
the optimizer inlines a program's pure `format` before lowering sees it. The
builder is a package function, `__fmtN`, taking what the string reads as
arguments: a view or a var initializer holds no statements, and arguments keep
what the string reads visible to reactivity. Its body is AST checked against
those parameters (`checkFormatBuilder`), the builder type taken from
appendFormat's own `out` parameter rather than by name. An appender must take
format's parameters after the builder, by name and type, or the field falls
back to its format. A component body is checked twice, so the function is
memoized per string (`formatBuilders`). JavaScript gets `+=` through
`passStringBuilders` (`testdata/format_builder.txtar`).

**A pipeline that lowers without optimizing still reaches a builtin method**,
which `passBuiltinMethods` answers before `StringBuilders` and `CallDefaults`
see it -- gtk4's and android's integration tests lower unoptimized, and
emitted `d.format(10, 0, " ")` on a Go int. It inlines what it can as the
optimizer would, arguments substituted and conditionals they settle taken
(`inlineSettled`), so `string(d)` is `d.toString()` there too; and what is left
it makes a function of the package, `__int_format`. Promoting alone put
`_intText`'s conditional in android's go-lib, whose Go emitter takes none. And
`ir.Convert` prints a type's method called on a value as `n.format()`: printed
`int.format(n)`, it read back as the static call, whose argument the checker
names, and `dump --stage checked` stopped reading back as itself
(`cmd/sngl/testdata/event_params_roundtrip.txt`).

**A container's format forwards what it does not declare to its element's**,
through a parameter typed `_formatArgs[T]` (`#[_builtin(formatArgs)]`): the
arguments T's format takes after its receiver, one field per parameter. It is
a type rather than a mark on the function so that forwarding is a value the
body passes on, and so that the requirement is in the signature: where T
declares no format, `_formatArgs[T]` has no fields to make and the call is
refused, so `list[Point].format` exists only where `Point.format` does. The
checker fills it at every call, from the named arguments the callee declares
no parameter for (`bindArgs`, `formatArgsLit`), bound as a call of T's format
binds them, a nested `_formatArgs` taking what is left in turn; the parameter's
name begins with `_`, so no call can name it, and the arguments are flat:
`{xs, sep="; ", base=16}`. A name the container declares is the container's.
The body hands it to `_format(x, args)` or `_appendFormat(x, out, args)`
(`formatWith`, `appendFormatWith`), which are `x.format(…)` with the fields
for arguments once T is bound (`ir.FormatCall`, which `ir.BoundCall` asks
along with a call of a constraint's function, design/types.md): the interpreter asks with the
running frame's bindings, the optimizer once the inliner has spliced the body
at the call's types, and `passBuiltinMethods` in the copies it makes. A type
with format and no appendFormat is appended as `out.add(x.format(…))`, since
format is the one a type must declare. A list has no `join`: format with `sep` is
the one way a list becomes a string, so none reaches one by a target's own
conversion. The intrinsic format is written over is `_join`, on the strings
the items' formats made, and the optimizer drops the `map` a list of strings
makes of itself (`identityMap`).
The LSP resolves such an argument to
the element format's parameter (`indexer.argParam`, `ir.FormatArgDecl`,
`testdata/lsp_definition/format.sngl`).

**A generic builtin's method the optimizer leaves is copied at its call's
types** by `passBuiltinMethods` (`__list_appendFormat__list_int`), its `this`
the first parameter, rather than left to `ReceiverParam` and `Monomorphize`:
JavaScript keeps generic functions whole, and a `_format` in one has no type
to resolve against. Each `_formatArgs[X]` left is then the anonymous struct of
X's format's parameters, which `passAnonStructs` declares. The inliner
substitutes the receiver's bindings into a generic method's body as it splices
it (`ir.InstantiateExpr`, which owns the lambdas it copies), or `list.format`'s
`func(x T)` reached Go with T in it; and it takes the receiver from a call's
`ReceiverArg`, since the checker leaves defaults unwritten
(`testdata/format_list.txtar`, `internal/lower/testdata/builtin_methods_format_list.txtar`).
