# Scoping, overrides and instances

**One name, one meaning — over the scope the binding has.** A declaration is
package-wide, so two files of one package declaring one name is an error
naming both positions, whichever file loaded first. An import binds into one
file, so two imports claiming one alias, two dot imports lifting one name, or
a declaration taking a name an import alias binds are errors within that file.
Both are `claimTopLevel` in `internal/checker/checker.go`, which measures a
declaration against `pkgDecls` and an import against `topLevel`. The one
exception is shadowing, where only one of the two is written in this package:
a declaration may shadow a dot-imported name, including a built-in.

**A `struct`, `enum`, `unit` or `component` written in a body is scoped to that
body**, and `registerBodyDecl` is where all four register. The declaration
still joins the package collection its kind lands in — `ir.Package.Structs`,
`.Enums`, `.Units`, `.Components` — because that is what a backend emits from,
and only the *name* is body-scoped: it binds through `c.declare` in the scope
`collectComponentDecls` pushed and reaches `claimTopLevel` not at all. So it is
keyed by nothing — the declaration is its identity, and two bodies each writing
`struct Local` declare two incompatible types, the rule that makes two
packages each declaring a `shape` family declare two; a body-local
`component card` likewise shadows a top-level one inside that body and is
undefined outside it. A component body needs the binding in both passes and a
scope cannot span them, so the symbols travel on `ir.Component.BodyDecls` and
`declareBodyDecls` rebinds them in pass2. A unit's *suffix* map stays
package-wide regardless: a suffix is matched on a literal, which hands it no
scope. An **override** may not be written in a body: it merges into a
declaration registered elsewhere in the package, so there is nothing
body-scoped for one to land on.

Two in *one* body is that scope's duplicate and `c.declare` says so. Two in
*different* bodies is correct and the language allows it, but the emitted
namespace is flat — so each kind is asked, in its own terms, what that costs,
and the two answers differ in kind because the collisions do.

- A **type** collides always: every backend emits a type declaration straight
  from `ir.Package.Structs` and none renamed. `passHoistBodyTypes`
  (`internal/lower/body_types.go`) is the answer — the first claimant keeps its
  spelling and the rest become `Local__second`, named for the body they were
  written in. It reserves every top-level name over the whole package first, so
  a top-level declaration wins whatever order registration put the two in, and
  a body-local type is measured against funcs and components too because Go
  gets `type Local struct` beside `func Local()`. Which body a declaration
  belongs to is `BodyOwner` on the three decls, stamped by `registerBodyDecl`.
  Every reference rides on the declaration pointer — a literal's `Def`, an
  annotation's `Decl`, a field type, the element of a `list[Local]`, the host
  spelling each backend derives from `Name` — so setting `Name` reaches all of
  them, a method's `ir.Func.Receiver` included: it is the type of the
  declaration whose member table holds the method, so Go's
  `Local__secondShout`, Kotlin's `fun Local__second.shout` and JS's
  `Local__second_shout` follow the rename rather than landing on a type that
  holds someone else's fields. It was a name written out as a string, which
  each renaming pass had to rewrite by hand. A checker error (`claimBodyType`) stood in
  the gap for as long as #198 was open, so that no program could reach the
  output while it was.
- A **component** collides only inside a recursion cycle, which is why that
  check is narrower and is still a **codegen limitation surfaced in the
  checker**. Every platform sets `InlineComponents=false`, so
  `passNoInlineComponents` substitutes a component that is not in a cycle into
  its caller with its state renamed per call site (`__instN`) and it never
  reaches a backend under its declared name. What survives is a cycle, and two
  surviving declarations of one name emit one host component twice.
  `reportBodyComponentCollisions` asks that after pass2 and of the cycles only
  (`error_component_nested_recursive_collision.sngl`), which is what lets the
  ordinary shadowing and two-bodies cases through. Renaming it the way a type
  is renamed is the remaining half of #198.

What a nested *component* body sees is the body it was written in: its sibling
declarations, and that body's props, vars and funcs. **Capture is lowered as
shared state** (#202) — the nested body reads and writes the owner's own var,
the way a nested func's method does, which is what makes a write from inside it
a write the owner sees. A synthesized prop was the alternative and could not
express the write, since a prop is not a binding.

The **accepted cost** is that two instantiations of one nested component share
the captured var rather than each getting an `__instN` copy of it, exactly as
two calls of a nested func share the model. Its own state is unaffected and
stays per instantiation. `testdata/component_nested_capture_shared.sngl` pins
that, because it is the surprising half.

**`__instN` is counted per name, across two passes.** `passInlinePure`
substitutes a platform override and `passNoInlineComponents` substitutes a user
component, and they rename that component's state into one host namespace —
but each held a counter of its own, both starting at zero, so an owner holding
one of each came out declaring two `hits__inst0`. Kotlin and Go refuse that
outright; html keyed its `state` object twice and silently kept one of the two
counters, with only an esbuild warning to say so. So the two share
`Options.names`, a `renamer` set once by `Lower` and defaulted by `namesOrOwn`
for a unit test that builds a pass's state directly. It counts per name:
`hits__inst0` and `hits__inst1` are the first two copies of a `hits` whatever
was renamed between them. One sequence for every name made each emitted name
depend on how many unrelated instances came before it, so one more anywhere
renumbered everything after it, in the program and in every golden. It also
names the `__pN` a spliced body's parameter takes where it would shadow a name
the call site's code reads (`freshenShadowingParams`): an override's
`func(on) { checked = on; change(on) }` with the call site's `@change { on = !on }` spliced in for the emit was one `on` in every target spelling a local
bare. A local of the spliced body is renamed the same way, since a call site's
`value=&got` beside `async.query`'s `match var got = r` wrote `got = got`
once spliced into a component built at run time
(`cmd/sngl/testdata/spliced_local_shadows_runs.txt`), and a call site's prop
values count among the names it reads. A method the splice hoists onto its owner has its own
parameters freshened too (`freshenMethodParams`): android's input override's
`func commit(v string) { value = v }` bound to `value=&v` became `v = v`
(`cmd/sngl/testdata/node_prop_read_runs.txt`). A trigger's parameters are not,
since they are the event's. `testdata/inst_suffix_one_sequence.txtar` is the fixture.

A *double* suffix is not the symptom and is correct wherever it appears: html's
`timer` override is substituted by one pass and its owner's clone hoisted by the
other, so `handle__inst0__inst1` is one var renamed twice as it travels through
two owners.

A suffix is handed out before anything knows whether a second copy will be made
or what the fold will leave, so most programs were full of `open__inst0` with no
`open` beside it. `lower.SettleNames` runs after the build's second optimize and
gives each surviving copy the name it was written under where nothing else in
the build spells it and the target does not reserve it: the first copy takes the
name, the rest keep their suffix. A package func's own locals are only in the
way of a declaration that func names. `testdata/copy_names_settle.txtar`.

A node the program gave no `#id` is `__nN` while the passes run, and
`SettleNames` then names it for the component it came from, counted from one:
`text1`, `input2`. The name is the one the program wrote at that place
(`Package.NameLoweredID` reads it from the node's site), so an inlined
override's root is `text1` and not the primitive it was replaced by. What hangs
off the id goes with it (`text1_click_handler`, `text1__box`). A generator that
has to tell such an id from a program's own asks `ir.Package.LoweredID`, never
the spelling: a program may well have a `#text1` of its own, which the count
steps over. `testdata/node_names_settle.txtar`. The in-package platform tests
do not run `SettleNames` and still show `__nN`.

A body lifted into a component of its own is named when it is lifted
(`internal/lower/lift_names.go`): the component after the one it was written in
and the node it renders (`detailPageTabs`), a prop after the variable it holds,
an event after the node and what it hears (`signClick`). A prop shares its scope
with what the body already binds, so a capture of an outer `seats` in a body
whose own loop binds `seats` is `seats2`. `testdata/lifted_names.txtar`.

**Which target shows it turns on something unrelated**, and that is worth
knowing before reading `viewReadVars`. It exempts a var only a *handler* touches
from making a component impure — such a var needs neither an updater nor a
setter, so the body may be substituted and the var hoisted. But android declares
its `Button` primitive with `onClick func()` as an ordinary prop, and
`passInlinePure` substitutes `@click` into it *while walking the override's own
body*: by the time the call site asks, the handler is a lambda sitting in `Props`
where a rendered read goes. So one source file gets two verdicts — impure on
android, pure on html — and the purity question is answered by how a target
spells a handler rather than by what the component renders. Skipping a
lambda-valued prop makes the two agree and changes no output in this repository,
which is why it is not done here: it is unpinnable as a change on its own, and
the position where it *would* matter (a stateful override under a reactive `if`)
is one where android's accidental answer is the better of the two.

**A platform override body is a body like any other** (#230): an override *is*
the body its target renders, so "the body it was written in" is well defined
there and every word above applies unchanged. Two things make it work, and both
are about *where* the override is installed. `checkPendingExtensions` checks it
on a copy of the declaration carrying the override's vars, props, body decls,
funcs and method table -- the declaration is usually another package's, which
every check sharing it reads, so it is never written -- and checks the nested
bodies while that copy is installed (`checkOverrideNestedBodies`) rather than
in pass2, which never sees it. And the owner link has to survive to lowering, so `ir.Body` carries
`BodyDecls` beside `Vars` and `Stmts`. A component embeds its `ir.Body`, an
override is an `ir.Override` holding one, and `specializeComp` swaps the body
whole — without the body decls in it
every backend emitted the captured names bare, which
`testdata/component_override_body_capture.txtar` denies on both of its targets.
`ir.BodyOwners` and `ir.CapturesEnclosingState` read the overrides too, because
the checker asks its questions with no target picked; that is what lets the
recursion-cycle report reach an override body, and a `limit` var in
`error_component_override_nested_capture_recursive.sngl` keeps the cycle from
being folded away before it is asked.

**A program's override of a declaration the program wrote is checked after that
declaration's body** (`lateOverrides`, drained by `checkBodyOnce`): an
unannotated `var count = 0` has no type until the body declaring it is read, and
checked first, from `checkPendingExtensions`, a nested body reading `count`
would see none (`component_override_body_capture.txtar`). A library's base is
checked when its package loads, so its overrides stay where they were.

A `func` written there is the third slot of the same shape. It is registered
by `collectExtensionDecls` and desugared onto the component by the same
`registerNestedMethods` an ordinary body uses, so the override's body calls its
own helper and a nested body reaches it through `lookupBodyMethod` — the route
a method takes, since a component-body func is a method on its owner rather
than a name in scope. `ir.Body` carries `Funcs` and `Methods` for it, with the
rest; without them bubbletea emitted
`func (m *outer) Bump()` against a type it never declares, which
`component_override_body_func.txtar` denies.

A method is attached by **receiver**, so the base declaration's table is where
an override's helper would otherwise land and stay — visible to the base body
and to every other target's. Each override body therefore gets its own
`maps.Clone` of that table. It starts from the base's, so a helper the
declaration wrote stays callable from an override that did not rewrite it, and
two *overrides* may each write a `func bump` without one being a redeclaration
of the other: two platform packages implementing one component must not have to
agree on their helpers' names.

What is refused is an override helper **shadowing** one the base body wrote
(`reportOverrideFuncShadows`). That is a codegen limitation surfaced in the
checker, on `reportBodyComponentCollisions`' terms rather than as a language
rule: nothing renames a component method per body, so both would be emitted
under one host identifier. The hoist-and-rename `passHoistBodyTypes` does for
types is where it lifts, and the diagnostic says so
(`error_component_override_body_func_shadows.sngl`).

`ir.BodyFuncs` is what pass2's `compOwnedFuncs` set reads, because the live
`Component.Funcs` is the base declaration's and never names the override's
helper — checked at package scope instead, it reported the
component's own vars as undefined. That set is asked of `c.pendingExtensions`
as well as `pkg.Components`: the base of a program's override of a library
component is not the program's declaration. A target package's overrides are
checked in its load and never reach pass2.

**A helper needs the base reachable by its bare name**, which an override
written through a qualified alias does not have: a component-body func is a
method, and the synthesized receiver type, `AttachMethod` and `lookupBodyMethod`
all resolve the receiver as a bare name. So `component draw.circle[…]` may
declare vars and types but not funcs, and `reportOverrideFuncUnreachableReceiver`
says so where the helper is written. Binding the bare name for the body's
duration is what supporting it would take, and that shadows a same-named
declaration of the program's own for as long as it lasts. `ir.Func.Receiver`
is the declaration now, so the IR can carry such a receiver; what is left is the
checker's attaching and lookup, which still go by the bare name
(`fn.RecvName() == comp.Name`, `AttachMethod`).

`declareEnclosingBody` is the scope half, and `checkBodyOnce` orders an owner's
body check ahead of the bodies it declared — pass1 registers a nested
declaration first, so read in package order an unannotated `var count = 0`
would have no type yet where the nested body names it. The lowering half is
`spliceNestedCaptures` (`internal/lower/nested_capture.go`): a capturing nested
body is substituted into the body that declared it *before* that body is
inlined anywhere, because `expandCall` renames the body it splices and not the
separate declaration a `NodeInst` inside it points at. Left to the main walk,
the nested body arrived after its owner was already spliced away and emitted
the captured names with nothing declaring them. Only the capturing ones move
early; a nested component that reads nothing of its owner is placed at its call
site as before.

Two shapes cannot be spliced, and both are reported rather than emitted:

- A **recursion cycle** — nothing substitutes it, so its surviving render would
  name a var belonging to an instance of its owner.
  `reportBodyComponentCapture` in the checker, beside the collision report
  above and for the same reason
  (`error_component_nested_capture_recursive.sngl`).
- A **reactive `if` or `for`**, or any `for` once the nested component declares
  state of its own — each copy there needs state of its own, which is what the
  main walk's `RuntimeInstance` election gives a *non*-capturing nested
  component, and a capturing one cannot have. Reported by
  `spliceNestedCaptures`, since reactivity is not a fact the checker holds
  (`cmd/sngl/testdata/nested_capture_in_reactive_position.txt`).

**A loop is a loop whatever it iterates.** Under any `for`, a component with
state of its own is a runtime instance (`reactiveCtx.perCopy`), and a `for`
whose body renders from state is a render slot (`collectFromFor`) -- the two
things a loop over state already got. A `const` iterable says how many copies
there are, not that they may share state. Treated otherwise, a component's
vars were hoisted once and every copy wrote the same cell; a lifetime's handle
was overwritten by the second mount, so the first schedule could never be
stopped, which a refusal stood in for (#245); and a reactive `if` inside a
const loop became a render func reading a loop variable only the host loop
bound (`undefined: p`). What still differs is only what has nothing to
reconcile: a stateless component is spliced, and a const loop whose body reads
no state renders as a plain loop -- on html, as markup html's `documentsOf`
unrolls. A window resets the context, because a loop over pages is not a
position a page's body is repeated in. A canvas under a `for` is built at run
time for the same reason -- its surface and draw routine are its owner's one
field and one method -- which `passCanvasInstances` does by synthesizing a
component around it (`testdata/canvas_under_loop.txtar`). So is one under a
branch where it is not painted through its protocol: html's render slot made
the element and nothing drew into it, and fyne's inserted a widget it never
declared. One painted through its protocol stays where its slot made it, held
in a package var a redraw elsewhere reads (`holdAfter`), which C named by the
local's name until a package var's ident won over a local of its name
(`testdata/canvas_under_branch.txtar`). A lifetime is state
in the same sense: a component holding an `effect` or a timer is built per copy
under a `for` (`reactiveCtx.perCopy`) and not substituted there (`isPure`),
since spliced, the copies shared one key and one handle; an override with no
var of its own that holds one -- gtk4's entry, pushing its value from an effect
-- is wrapped per call site by `passImplicitState` so that it is, and so is
one deriving an owned value, which `OwnedState` makes a var and an effect of
(gtk4's `ui.remote`), under any branch as well as a loop: under a `for` every
copy would share one picture, and under an `if` the picture was made where
the owner was built, for a branch not yet shown and from what the branch
guards -- the pokedex's form card read `got.pokemon.url` with `got` still
null. The wrapper holds that state only through the library body it
instantiates, so `perCopy` asks `splicesLibraryState` as well as
`holdsLifetime`, and `isPure` refuses a body that splices such state or
holds an owned var at all: before that, `InlinePure` substituted the wrapper
and the override, and the inliner elected the library component itself a
runtime instance, which nothing builds ("prop url of component remote can
neither be written after construction nor rebuild the instance",
`testdata/gtk4_image_pictures.txtar` and the pokedex example). A shape
with state of its own under a `for` or a reactive `if` in a canvas is
spliced per copy on every target, its cells keyed by the copy as bubbletea
keys every component's (`reactiveCtx.drawn`, `expandPerCopy`): a drawing is
spliced into its canvas's draw routine, so there is nowhere a copy could be
built at run time, and a target keeping instance state left the shape to that
and read the loop variable from a method that never bound it
(`testdata/canvas_for_shape_state.txtar`).

**A target granting `copyInstances` builds a program's component in a loop's
body per copy even when it keeps no state** (gtk4, fyne), where the loop is
redrawn. One over constants (`redrawnLoop`) is drawn once, so its copies are
spliced: an instance would carry setters nothing calls
(`testdata/fyne_loop_copy_instances.txtar`). Spliced, the body is
written into the loop's render slot, and the slot builds every copy afresh
whenever what it iterates changes: Cog Feed's queue of 500 rows was torn down
and built again when pausing moved one row's progress, a quarter of a second
on the main loop. Built per copy, a copy keyed to an element the list still
holds is handed its props, and a setter whose value is unchanged returns.
Both inliners ask `copiable`: `passInlinePure` leaves such a call under a
`for` alone, and `passNoInlineComponents` takes it for an instance where it
would have spliced it, a list's row included, whose loop is the override's.
Only a component keeping nothing qualifies -- no vars, functions, lifetimes or
type parameters, no raise, and no program component it renders that keeps
something. A function passed as a value had no instance to be read from
(`FuzzPipeline` seed 1890), a raise could not reach the `@error` around the
loop (seed 2489), and the Pokédex's `lookup`, which renders a generic
`cached` holding a query, never asked once it was an instance. Those are
spliced as before, and what they render is built per copy where the loop is
(`testdata/gtk4_loop_copy_instances_runs.txtar`).

A loop that holds a component built at run time is a slot too, whatever it
iterates (`bodyNeedsSlot`): the slot is what keeps the list of live instances,
and outside one fyne assigned every copy to the one Model field its id named.
"Built at run time" means a component with a body of its own -- the inliner
marks a *primitive* standing in a reactive position as well, on the
declaration, and counting that made every loop of html elements a slot
(`testdata/const_loop_beside_reactive_loop.txtar`). The slot keeps every
instance its body builds, one under a node of the body as well as one at its
top (`declarativeState.nestedInstance`): a tab's panel under the tabs of an
`if` was built afresh by each render and never destroyed
(`cmd/sngl/testdata/slot_nested_instance_runs.txt`). One under a node is
kept across renders as one at the top is, by position, and appended to the
node built afresh around it. Built afresh itself, a query in it asked again
on every render, so a page whose answers wrote what its slot renders asked
for every name again with each answer and never finished
(`cmd/sngl/testdata/slot_nested_query_kept_runs.txt`).

**A block built at run time that holds a node and calls its method is a
component of its own** (`passHandleBlocks`, after `InlinePure` and before
`NoInlineComponents`). A reactive `if`'s branch, a loop's body or a tab's
panel -- a population of a data component, which its record holds -- is built
at run time on every target keeping an instance's state, and a handler there
calling `ask.refresh()` was the owner's function, with no one instance of the
query to call it on: refused, so the Pokédex wrote each such request in a
component of its own (`asked`). The pass writes that component: the block's
free reads become props and its other handlers events, as
`passSlotChildInstances` lifts a slot child, while a handler calling through a
handle the block holds -- its own or the one an implicit-state wrapper `Wraps`
-- stays with the node, a call through such a handle stays unlifted
(`slotChildSynth.heldHandles`), and a write that handler makes of the owner's
state is raised to the site, which makes it (`relayWrites`): an assignment, a
toggle, or a call mutating its receiver, `log.push(7)`, whose arguments the
raise hands on -- left as it was, `liftValues` made the receiver a prop and
the push wrote the copy. A write of a whole var hands on the value it writes,
held in a local the rest of the handler reads, since the site's write reaches
the block's prop only when the site renders again, on android at its next
recomposition. A write whose place reads what the block binds, `rows[i] = x`, cannot be, nor a call writing through a `ref` argument, and leaves the
block to the refusal (`cmd/sngl/testdata/handle_call_in_built_block_runs.txt`). android's callbacks are prop lambdas, so a node's
callback props count as its handlers. Under a `for`, a component calling
through the handle of a node it renders is built per copy whatever state it
holds itself (`callsOwnNode` in `perCopy`): its state is the wrapper's, so
it was spliced per copy and its call named a handle every copy shared
(`cmd/sngl/testdata/handle_call_in_built_block_runs.txt`,
`handle_call_runtime_instance.txt`).

**A render asked for while it runs runs after it** (`guardRender`): a render
builds its instances, a query's mount runs in the constructor, and a fetch
that answers at once runs the call site's `@load` there. One writing what the
slot renders asked for the render it was inside; re-entered, that render built
the instance afresh, since the list it reuses from is set at its end, until
the stack overflowed (`cmd/sngl/testdata/slot_render_reentered_runs.txt`).
The guard is cleared in a finally (`ir.If.Finally`, a `defer` in Go and
`try`/`finally` in JavaScript and Kotlin): a render that raised -- a prop read
through a function that raises, caught by the handler whose write asked for
the render -- left it set, and every later render of the slot was taken for a
re-entry and drew nothing
(`cmd/sngl/testdata/slot_render_raise_draws_again_runs.txt`). The IR had no
`finally` to say it with; it is a field of `If` beside `Catch`, its condition
the literal true, so the optimizer's fold, which runs after lowering too,
leaves a guarded `if` alone (`If.Guarded`).

**A slot nothing renders again is written as the one render it has**
(`settleSlotRenders`): its nodes made and appended where they are written, with
no list of them, no instance looked up and no guard. The instances it makes are
still held, since a prop's setter and the teardown reach them there. Which slots
these are is known only once every update is injected -- a var nothing writes
drives a slot in the reverse index all the same -- so each body is lowered as
one that runs again, noting which of its statements serve only that, and settled
last by counting its calls (`testdata/slot_rendered_once.txtar`).
A reused instance is handed its function props first: each setter settles
it, and a key written first mounted with the handler the last render handed
over, so an `@load` reading its loop variable wrote under the last key
(`cmd/sngl/testdata/instance_reuse_reads_loop_var_runs.txt`).

**A slot re-renders where it was written.** html renders each into a
`display:contents` wrapper of its own; fyne, gtk4 and win32 render into the container
the slot sits in, so each slot keeps a hidden anchor there
(`codegen.SlotAnchorField`), added by its first render -- which runs while the
container is built, at the slot's position -- and inserts its entries before
it. Appending instead moved a re-rendered slot after every sibling below it
(`testdata/render_slot_in_place.txtar`); gtk4's runtime keeps the anchor
(`sngl_slot_anchor`) and inserts before it (`sngl_box_insert_before`), and
win32's keeps a hidden spacer, which takes no room, among a box's or a
window's children (`sngl_win32_slot_anchor`), where it once appended past
the nodes below the slot (`cmd/sngl/testdata/render_slot_keeps_its_place_runs.txt`). The
slot's var holds a reference on the anchor, which an instance's teardown gives
back by asking for it with no box (`destroyHeld`): each row a rebuilt list
destroyed kept its hidden label alive
(`cmd/sngl/testdata/c_record_gives_back_runs.txt`'s `anchor.sngl`). A child
another box holds is taken out of it, referenced, before it goes in: a render
that builds its container afresh puts each instance it kept into the new one,
and left in the old, the instance's root went with it when GTK freed it
(`sngl_moved_from`; `examples/pokedex`'s tabs, in
`cmd/sngl/testdata/examples_runs.txt`). In
a table part -- a `tbody`, a `tr` -- html writes the anchor as a `template`,
which the parser leaves where it is written where it moves a span out before
the table, and the boot puts the span in its place
(`cmd/sngl/testdata/table_columns_runs.txt`).

**A slot re-renders on what its structure reads**, the `if`'s condition and
the `for`'s iterable, and what its body reads beyond that is patched where it
stands. A call there reads what its callee's `Func.Reads` says and what every
call in the callee's body reads, a lambda's included; a splice adds to a
method's `Reads` the vars it substitutes for the props the method reads
(`withSubstitutedReads`), or a `for var n = rest()` over a prop the caller
hands its var re-rendered on nothing
(`cmd/sngl/testdata/slot_method_reads_prop_runs.txt`). A re-render builds the body afresh, so a slot that re-fired on
everything its body read rebuilt a whole panel under `if details` every time
one label in it changed, and lost what its widgets held that no state
described -- focus, a selection, typed text. So on the three targets that
build instances at run time, `passSlotChildInstances` lifts each top-level
node of a slot body that reads state into a synthesized component
(`liftSlotBodies`, `internal/lower/slot_body_instances.go`): what the subtree
reads becomes a prop, read at the site as the subtree wrote it (`liftValues`) -- a
synthesized var such as the context lowering's `__ctx_locale` stays one, which
html binds on the page rather than on `state` -- and the slot keeps the instances across renders as it
keeps any other. What it reads of an `&` loop's element (`ir.Index.LoopElem`) is
one prop, `jobs[i].n`, and never the list and the index: each prop has a setter
of its own, and a copy kept past a removal was handed the shorter list while it
held its old index (`cmd/sngl/testdata/loop_identity_runs.txt`). An index the
program wrote is still lifted read by read, since it may stand under a test of
its range that the site does not make, and a component handed a list and an
index into it by its caller is still set one prop at a time. passReactivity's `registerSlotBodyDeps` then subscribes such
an instance's props to the vars they read rather than the slot to them, and a
write hands every live instance at the site the new value through its setter
(`liveUpdaters`, a loop over the site's registry). A prop reading something
the slot binds -- a loop variable, a local -- has no one value for every copy
and still re-fires the slot, as does a `#[construct]` prop and anything else
the body renders from; a node reading nothing is left to the rebuild, which
only a structural change triggers. What a function literal in the subtree
binds -- its parameters, its own loops and locals -- goes with it and is no
prop (`handlerParams`): `options.map(func(o) => o.label)` in a looped component
and `rows.map(func(r) => …)` in a tab's panel each made the parameter one,
handed a name the site never declared
(`testdata/slot_child_lambda_param.txtar`,
`cmd/sngl/testdata/slot_child_literal_runs.txt`). A function literal that
writes what the site binds travels whole, as a call reading state does:
lifted read by read, a menu record's `@select { saved += 1 }` wrote the
instance's copy of `saved`, and html's pick ran nothing anyone saw
(`writesFree`, `cmd/sngl/testdata/window_menu_under_if_runs.txt`). A call
that stays, reading what the slot binds, and calls a function of the
component the body is lifted out of calls it through a prop holding it as a
lambda (`funcValue`): the lifted component holds no such function, and html's
grid row called its page's `label(entry)` by a name only the page declares
(`testdata/slot_row_calls_owner_func.sngl`). A node is
not lifted when its subtree holds
a slot insertion, a boundary, a canvas or a window, or declares a handle
something outside it reads. A handle read only inside goes with the node, and
a handler reading it stays with the node too, its writes of the site's state
raised to the site as passHandleBlocks raises them (`handleReaders`,
`relayWrites`): gtk4's `ui.slider` reads its own `#s` in its commit, and
refused, a slider under an `if` rebuilt on every write the slot's body read,
which dropped Cog Feed's seek drags on each player poll
(`testdata/gtk4_slot_slider_lifted.txtar`). A test's read of the handle is
outside, and keeps the node in the slot. bubbletea and android re-render the view anyway and are
untouched (`testdata/slot_body_updates_in_place.txtar`,
`cmd/sngl/testdata/slot_body_updates_in_place_runs.txt`).

**A prop's setter reports a write to an effect keyed on the prop.** passEffect
marks an effect's `@update` written after each write to a var its key reads,
and a prop of a component built at run time is a parameter then, which
nothing writes; `passComponentProps` promotes it to a cell whose setter is its
one write. The effect lowering records each report whose key reads a prop
(`ir.Package.PropReports`), and `settleOnSet` has the setter mark it and
settle. Where the prop's type compares, only a new value marks it, which is
what the interpreter does with a key reading something no write is logged
against. Before this, fyne's setter settled with nothing marked and html's did
not settle, so such an `@update` never ran on a target. An owned derived value
reading a prop is one (`testdata/effect_update_on_prop.txtar`). android has
no setter: a composable is called again with the new value. So it keeps the
value it last saw beside a `DisposableEffect` keyed on the prop, which marks
and settles when the two differ (`emitPropReports`); the first value is the
one the brackets began with and reports nothing. Without it the `@update`
never ran there either, and an owned derived value kept the first value it
made (`testdata/owned_derived_built_once_on_entry.txtar`'s
`testRebuiltOnAWriteWhileShown`).

**Settle hooks.** A function of a library package that writes state does
not call a program's settle: which effect groups a write reaches is the
program's, and a call per group in the function's body had `gtk4.commit` read
differently for every program with an effect. It calls a hook instead,
`__after_<package>_<function>`, before each return and at its end
(`injectSettles`, `settleHook`), whether or not the program has an effect, and
the hook is a function of the build whose body is the settles of the groups
that function's writes reach, or a bare return: a function with an empty
block is one with no body, which no target emits. A second block of one
function -- a lambda's -- takes the name with a count. The hook mutates and
returns nothing, so the optimizer neither inlines nor drops it. After the
second optimize, `lower.DropEmptyFuncs` calls a hook that is one settle as
that settle, and removes one that is only a return, with its calls: most
programs give a hook no body, and hello on win32 had 46 of them. A program's
own function still calls its settles directly. Not yet the same for every
program: a flag an `@update` key sets after the one write it reads
(`markInto`), and the hook of a generic function's instance, whose name
carries the build's `__instN`.

**A package var an effect is keyed on is a prop of an instance built at run
time** (`passEffectOutsideKeys`, just before passEffect). The effect lowering
marks a key's `@update` and settles its scope after each write to what the
key reads, and a write outside the instance -- the page's, another
component's handler, a `settings.kept` load in the page -- named the
instance's flag and settle bare, which the writer does not have and which
stand for however many instances are live. fyne, gtk4 and android did not
build, and html built and ran none of it: no `@update`, no remount, no query
asking again. So each package var a key reads by name becomes a prop,
`__on_<var>`, bound to the var at every site, and the key reads the prop; the
site's `liveUpdaters` and the setter above reach every live copy, and
android's `emitPropReports`. A test's root is left alone, having no site
(`testdata/effect_keyed_on_package_var_runtime_instance.txtar`,
`cmd/sngl/testdata/effect_keyed_on_package_var_runs.txt`, which adds a query).
A key reading the var through a call, `on=current()`, was still marked by bare
name, with the same failures. It now calls a copy of each func on the way,
`<func>__outside`, which takes each package var it reads, through what it
calls too, as a trailing parameter, and is handed the prop; a func calling
another calls that one's copy. A func that is a method, is variadic, writes
the var, or calls one that cannot be copied keeps its call and the old
failure. The interpreter read only the names `on` spelled and ran no
`@update` for such a key anywhere; it follows the calls now
(`cmd/sngl/testdata/effect_keyed_through_call_runs.txt`,
`testdata/effect_update_through_call.sngl`). What decides whether a bracket
is mounted keys it as much as its `on` does -- the condition of an `if`
around it, a `for`'s iterable, a `match`'s subject -- so a package var read
there is handed over as a prop too: `if dex != null { effect(…) }` left the
condition reading `dex`, and a package func's write settled the instance's
group by name, "__effects0_settle is not defined"
(`cmd/sngl/testdata/page_write_through_func_runs.txt`).
The other direction, a write *inside* an instance marking an effect of the
Model, was spelled bare too in a test build rooted at a component, whose vars
and funcs are the Model's: an instance resolves a name against that component
after its own (`ExprCtx.ModelComponent`) and reaches it through `__model`
(`testdata/settings_kept.txtar`'s `testAScopeKeepsItsOwn`, which `t.setContext`
makes an instance).

**An `@update` is owed only the writes made while its bracket ran**, as the
interpreter has it: a bracket mounted after a write starts reading the log
past it. A target's dirty flag outlived the position, so a write while an
`if` was hidden and the branch taken back in the same settle ran the
`@update` of a bracket just begun, and on bubbletea, where the enter function
had just built an owned derived value, built it a second time. A report under
an `if` remembers whether its position described the bracket at the last pass
(`__effectN_absent`) and runs nothing for one it describes only now; the dirty
flag is cleared either way. It starts false: an instance whose only brackets are `@update`s is not settled when it is built, so starting true missed a write made straight after (`effect_update_runs.txt`'s `testGated`). A bracket under a loop stepping into its key keeps its per-copy
queue. One under a loop that does not keeps each copy's key at the last pass
by the copy (`__effectN_keys`, `keysReportBlock`): a copy the last pass
described runs its `@update` on a write to what the key reads, and a copy
entered since was made with its key and is owed nothing. A key naming the
loop's variable reads the list the loop walks, so a write replacing the list
sets a second flag (`__effectN_rekey`, `rekeyBy`) on which only a copy whose
key differs runs: a prop reports only a new value, and after the per-copy
splice the loop variable is the prop
(`testdata/canvas_for_shape_state.txtar`, where replacing the list rekeys
one copy and releases one value). Before this a write to the list reached no
copy at all, and a dirty flag ran every copy. A pass runs its reports before
its enter functions, so the enters read the state the downs and ups do: run
between them, a report writing what a loop reads had an enter see a copy
leave that the downs saw stay, and the next pass began the copy's cells
afresh under its query still running, which then answered stale
(`cmd/sngl/testdata/effect_report_between_enter_and_down_runs.txt`).

**State of a library component nothing reads is not emitted**
(`passUnreadState`, `internal/lower/unread_state.go`, always on). An
`async.query` declares `value`, `pending`, `failure` and a `refresh`, and a
program reads one or two of them; spliced in, the rest were vars every load
wrote and methods nothing called. The pass runs once the inliner has finished,
to a fixpoint: a method nobody calls goes, then a var that is only stored to,
with its stores, and a var nothing writes is its literal. A cell per copy
counts as stored to by its indexed writes, and a two-way prop's write-back
counts as a read, since the target finds the value it shows by it
(`testdata/bubbletea_unread_copy_state.txtar`). It looks only at
what a library component was spliced as (`Var.Library`, `FuncLowering.Library`,
set where the inliner copies them). A program's own unread `var` is left as it
was written, since the person reading the generated code wrote it
(`testdata/unread_state_dropped.txtar`).

**A write inside a two-way prop writes the caller's value** -- `tags.push(x)`,
`tags[0] = x` -- as an assignment of the prop does. Spliced, the prop is the
caller's state and the place is the caller's. Built at run time it is a cell of
the instance's own, or on android a parameter, so `passInstancePlaces` writes a
copy and reports that, after the inliners have settled which components are
built: rewritten before them, a spliced component's `push` became a
replacement, and the caller's `@insert` heard an `@update`. A component built at
run time still reports one, since what crosses is a value.

**The local holding a write stands in for the prop only where nothing else can
write it.** Each write is reported as it is made, and the caller answers before
the next statement, so the prop -- the caller's place, or the instance's cell --
is what the next one reads. passPropBindings holds a written value in a local
for the reads after it all the same, which a control given a one-way value
needs, and a statement that may itself write the prop ends that: a write in a
block it holds, a call of a function of the component that writes one or of a
func value that may, a wait (`writtenUnder`), and an event or a write of another
two-way prop, whose handler or binding may reach the same place
(`writtenByCaller`). A closure never reads the local,
since it may run after a later write. Carried past those, a push after a call of
`addOne` lost what `addOne` pushed, and a push under an `if` changed the local
alone. C lifts a lambda out of the component before passInstancePlaces, so
there the places one writes are reported with the bindings.

On android the parameter holds the old value until the next composition, so a
composable one of whose bodies may read the prop after writing it
(`readAfterWrite`, noted in `Package.HeldProps`) is handed a lambda reading the
bound place beside the value, and shadows the parameter with a `derivedStateOf`
over it (`emitHeldProps`). A prop the caller binds to one of its own two-way
props has that one read live too (`holdForwarded`). A copy whose place its
caller has just removed reads the value it was composed with. A cell of the
composable's own, which this was at first, missed what the caller wrote. Kotlin's generator rebuilds a
`go:` record to write a field and reports a prop's, so one of those takes the
copy only where the block reads the prop again
(`cmd/sngl/testdata/two_way_list_in_place_runs.txt`).

**What a composable remembers reads the props it holds now.** A prop on android
is a parameter, which no snapshot observes, so whatever outlives a composition
captures the props of the one that wrote it: a computed is remembered by the
props it reads (`propsRead`), an `@unmount` that reads a prop, a loop's variable
or a function or handler of the component is held in `rememberUpdatedState`
(`holdUnmount`), and the readers a test build registers are registered again
when a prop they read changes. A computed reading a `#[macro.untracked]` var is
not remembered at all: each composition makes it over the props it holds. A copy told
apart by its position said goodbye to the element it mounted with
(`cmd/sngl/testdata/copy_reads_the_prop_it_holds_runs.txt`).

**A two-way prop the caller leaves unbound is state of the instance**
(`ir.UnboundProps`): a cell that starts from what the call site gave the prop,
or its default, and that the host's reports write, as if the component had
declared a `var` for it. One with no default is required. A plain value on a two-way prop
is *only* where the cell starts (Jonathan's call): after
`checkbox(checked=done)`, a later write to `done` does not reach the box, and
`checked=&done` is the spelling for one that should. So a checkbox nobody binds
keeps what it is clicked to, which before this reported its clicks into nothing.

`passImplicitState` (`internal/lower/implicit_state.go`, always on) says it in
the inliner's vocabulary: it wraps each such node in a component written for
that call site, `__checkbox_state0`, whose `var` is the cell and whose body is
the node bound to it, `checked=&…`. The inliner then does what it does with
any component with a var -- splices it once where it stands, builds it at run
time in a reactive position, keeps a cell per copy under a `for` on bubbletea
-- and no backend is told. One wrapper per call site rather than per
declaration, because the node's `#id` moves inside with it: the handle is what
a test drives the widget through. A read of the prop off the `#id`
(`box.checked`) names the cell, as `k.count` names a var of `counter #k`: it
sits outside the wrapper, so it is left standing until the inliner has
spliced the wrapper, and answered with the copy of the cell that splice made,
by the handle the copy's node carries (`resolveHandleVarReads`). Each copy of
a body has handles of its own, so a body rendered twice reads its own cell in
each (`cmd/sngl/testdata/instance_state_read_runs.txt`). A read of a wrapper
built at run time, beside an input under a reactive `if`, is refused with a
position: the wrapper there is an instance of its own. Bare children stay at
the call site and reach the node through the wrapper's own rest slot. A
two-way prop the call site did bind is the wrapper's own two-way prop, bound to
what the call site bound and through to the node, as an override binds its
base's prop through to a primitive -- `async.query(value=&v)` keeps `pending`
and `failure` and hands `value` on. A generic node's wrapper declares
everything at the types its call site bound (`ir.ComponentBindings`,
`ir.InstantiateExpr` for a default), and is a member of the family it was
bound, or, for a node whose family is a type parameter the call site leaves
to the position -- `async.query`'s `F` -- of the family that position takes
(`wrapperFamily`): with none, a wrapper built at run time holding the query's
effect was a root no pass could type
(`cmd/sngl/testdata/async_query_under_if_in_built_instance_runs.txt`). A
call site in a generic component may bind the node's parameters to its
owner's -- `async.query(fetch=fetch)` in a component over T -- and then the
wrapper is generic in the owner's parameters, instantiated at each of them
(`siteBindings`), so a splice of the owner at its types binds the wrapper's:
declared at the call site's types alone, the query's cell kept its own T,
which no splice reached, and bubbletea declared it `*any`, while html's
wrapper took no family from an F the owner had not bound
(`cmd/sngl/testdata/query_in_generic_component_runs.txt`). One shape is refused, which no `sngl:ui`
component reaches: a call site populating a named slot the node does not
declare.

A `const` component keeps no state, so a two-way prop of one left unbound is a
checker error at the call site (`refuseUnboundConstProps`); a plain value is
no answer, since all it says is where the cell starts. A two-way prop cannot
itself be `const` (`checkConstProp`), so the callee is the only question. The
interpreter keeps the cell natively, on the prop's symbol in the instance's
cached env: `bindProps` binds it on the first mount only, a node's prop shows
the cell, and the override's handler writes it as it would write a bound one.
The interpreter also answers a `#id` read in a view now (`bindHandle`), which it
never did for any prop. `testdata/unbound_prop_state.txtar`,
`cmd/sngl/testdata/unbound_prop_state_runs.txt` and
`testdata/error_unbound_prop_const.sngl` are the three halves. The
optimizer's splice (`inlineComponentCall`) leaves a call with an unbound
two-way prop alone, as it does a component with vars: spliced there, gtk4's
`ui.tabs` folded its `selected` to the default and its tab handler wrote a
name nothing declared (`testdata/select_under_tabs.txtar`).

**A test reaches a `#id` inside a component built at run time**, which the
typed-text half of `slot_body_updates_in_place_runs.txt` needs: on html an
element a program named and built by code carries `data-sngl-id` and the
invoker looks it up when called (`runtimeHandlers`); on fyne and gtk4 the
instance's ctor hands the widget to a Model field `__named_<id>` and the
invoker goes through that, so it reaches whichever instance built it last. A
handler emitted as a closure records the component event it serves as well as
a promoted one (`FuncLowering.ComponentEvent`), or a gtk4 invoker was named for
the GTK signal. That is the first event the override's handler emits that is
not a binding's write-back, which passPropBindings marks on the handler it
synthesizes (`ir.FuncLowering.WriteBack`) -- `Synthesized` is no answer, since
the implicit-state wrapper's forwarding `@change` is synthesized too. html's snapshot writes each control's text and checkedness
onto a copy of the document, since `outerHTML` carries neither.

Giving every unbound input a write-back put a binding where none had been,
and five gaps it had hidden came with it. fyne's `Select.SetSelected` fires
`OnChanged` for the value it already holds, so a re-sync from inside the
callback recursed; a `Setter` names the Go field holding the current value
(`current`) and the write is skipped when it would change nothing. A handler
`passDeclarative` promoted from a branch the post-lowering fold then decided
away -- `listItem`'s checkbox under `if task == Task.none`, whose operands meet
as constants only after the splice -- named a widget nobody built; the shake
drops a promoted handler nothing names (`dropDetachedHandlers`), from every
component's funcs as well as the package's, since a root component keeps its
own. A handler lifted out of a slot body relays its event whole, which on
gtk4 is the widget its signal fired on (see *An event's parameters are its
declaration's*). The shake roots the types an instance's events and a
closure's parameters name. And the test invokers:
fyne's commit sets the entry's text quietly first, as gtk4's does, and
bubbletea's writes the binding back before the handler, as Update does.

**A target that keeps no state of an instance's own splices it instead**, and
that is `Features.InstanceState`, a capability every platform but bubbletea
declares: a record on fyne and gtk4, a factory closure on html, `remember` on
android. bubbletea's model keeps every cell in itself, and a component built at
run time there is a render function with nowhere to put one. So
`passNoInlineComponents` splices a component that has state, holds a lifetime
or declares a function where it is written (`expandPerCopy`) -- a render
function's methods would be the Model's, which cannot read the props it is
handed. A component that only renders one of those is one too
(`keepsState`), since splicing the callee into it gives it the callee's state:
an adapter `openapi:` writes over `async.query` was built at run time, the
query was spliced into its declaration, and every function the declaration
then held was emitted on the Model, a second `__snglTeardown` among them. The
Pokédex did not build on bubbletea wherever no provider handed the adapter a
var of its own (#298,
`cmd/sngl/testdata/bubbletea_stateless_wrapper_built_instance_runs.txt`).
Under a `for` it gives each of the spliced vars one cell per copy
(`perCopyCells`): a map keyed by the loops' indices (`lower.CopyKey`), read as
`cell.get(key, init)` and written through a temporary stored back. Where the
loop has identities the settle deletes a departed copy's cells
(`NodeInst.CopyCells`, `testdata/bubbletea_departed_copy_cells.txtar`); keyed
by position they are bounded by the longest list shown. A sibling reading a
var through the instance's `#id` is keyed by the copy beside it
(`keyAliasesByCopy`, `testdata/bubbletea_handle_read_by_copy.txtar`). A method
of a node the copy renders, called through the node's `#id`, is keyed as a
cell-touching func is (`nodeMethods`): the node is spliced under the same
loops, so its own method takes the key, and a caller is handed it; one whose
clone touches no cell drops it as repointHandleCalls points the call. C lifts
a lambda before the inliner runs, and a method called through a `#id` in one
captures nothing (`analyzeCaptures`): captured, the call reached the handle
through the closure's state, which repointHandleCalls never looked in, and
the closure held a node no scope declared
(`cmd/sngl/testdata/menu_item_calls_its_window_node_runs.txt`). Nor does a
`const`, which is one value wherever it is read: sngl:builtin's `false`, in
an override's condition spliced into a handler, was a field the closure was
initialized from a `false_` nothing declared
(`cmd/sngl/testdata/c_gtk4_radio_disabled_runs.txt`). An
openapi adapter's `refresh` under a `for` called its query's short an
argument on bubbletea (`cmd/sngl/testdata/handle_call_in_spliced_copies_runs.txt`). On every
target a function a splice hoists out of loops takes the loop variables it
reads as parameters (`passLoopVars`), since a prop bound to one is substituted
into it as that variable, and one taken as a value is a lambda passing them
(`testdata/component_func_reads_loop_prop.txtar`). An effect reading a
copy's cells is keyed on the copy (`keyEffectsByCopy`), and its handlers are
handed the key; one keyed `on` something already -- `async.query` in a card
per row -- is keyed on the pair `{copy, on}`, and each handler reads both
halves into locals where it starts, since a mount that waits writes its cells
after the wait, when the settle may have handed a later copy's mount another
key (`testdata/async_query_loop.sngl`,
`cmd/sngl/testdata/async_query_bubbletea_runs.txt`). A loop variable a handler
reads -- a call site's `@load(got) { seen[w] = got }` under `for var w` -- is
bound where it starts, by walking the loop's iterable to the index the key
holds (`loopVarsFrom`); the handler runs from the settle, outside the loop, and
the read was refused
(`cmd/sngl/testdata/instance_reuse_reads_loop_var_runs.txt`). So is a prop
bound to one, which the splice substitutes into the effect's handlers as the
loop variable: an effect whose handlers read one is keyed by the copy whether
or not it touches a cell (`handlersReadLoops`), where `settings.kept(name = row.id)` under a `for` was refused as reading the loop variable. An `@unmount`
runs once the list no longer holds its copy, so it reads what a recorder kept
instead (`loopRecorders`): an effect ahead of it, keyed on the copy and what
the `@unmount` reads through the loop variables, whose `@mount` stores those
values by the copy, the last the copy was rendered with. Walking the list there
found nothing for a removed row, and indexed past the end of it under `for var &`. A key paired with the copy steps into the loop through its `on` half
(`copyPairOn`), so a write to one row's key runs that row's `@update` alone,
not every row's
(`cmd/sngl/testdata/component_effect_reads_loop_prop_runs.txt`). A timer under a loop is then a schedule per copy, which
bubbletea keeps keyed the same way and routes through Update
(`codegen.CollectLoopTimers`, `bubbletea/timers.go`); it used to be
collected by nobody and never ran. A timer under no loop is the same
schedule with one copy, keyed `""`: sync runs after every Update and asks the
gate -- the timer's `enabled` ANDed with every `if` around it -- as an
expression. It used to be armed from Init and gated by a Model field only when
the gate was a bare state read, so a timer under an `if` ran while the branch
was off, and one a gate did stop was never armed again
(`bubbletea/timer_gate_run_test.go`). A recursion is never spliced, so state
inside one -- the recursive component's own vars or lifetime, a stateful
component written in its body, or a canvas it renders -- has nowhere to live
there and is refused with a position, and so is a function of the recursive
component that reads its props, which would be the Model's
(`refuseStateInCycles`, `refuseCanvasInCycles`,
`cmd/sngl/testdata/bubbletea_recursive_state_refused.txt`,
`bubbletea_recursive_func_refused.txt`);
it used to reach the Model as a field nothing declared, or the view as an
empty string.

**A method spliced into a component is that component's** (`rehomeReceiver`):
it reads the state the splice renamed onto the component, and a call of it
is made on the component's instance. Kept a method of the component spliced,
a test build rooted at `main` called `b.reset()` as `badge.reset__inst1()`,
on the component itself, which passNoImplicitRecv hands a method as its
receiver and C writes as no value. Spliced into the package body, it loses
its receiver instead (`dropReceiver`), and so does every method of the root
placement lifts into the package (`liftRoot`), whose state is the package's
(`cmd/sngl/testdata/test_reach_review_runs.txt`'s sitecall on C).

**A spliced instance starts again each time its position is taken**, as one a
target builds there does and as the interpreter's `evictUnreached` has it.
Spliced, its vars are its owner's and were set once, in `New()`, so on
bubbletea a counter at 1 when its `if` left was 1 when the branch came back,
and an owned var released at the leave was released again at the next one.
`restartOnEntry` writes the instance an `effect` marked `ir.NodeInst.Enter`
whose `@mount` assigns each var its initializer, and declares the var from
its type's zero instead, since an initializer run twice makes an owned value
twice. Under loops it is keyed on the copy, and the copy's cells are written
through. passEffect lowers it to one function (`lowerEnter`) that rebuilds the
position from its frames and runs the assignments inside it, for each key it
did not describe at the last pass, where a loop's variables are in scope: a
prop bound to one, `child(n=x)`, is read where the copy is. It runs ahead of
every other bracket of the scope, so the owned-state effect, a derived
value's key and a user's `@mount` all read the fresh values. Its writes are
neither marked nor settled after: the settle that ran it is already running,
and a mark would report a write to a lifetime just beginning. A `for` copy
needed this as much as a branch: its cells are a map nothing removes from, so
a row that left and came back kept its state. A component that renders
nothing is spliced under a reactive `if` on every target, not only bubbletea,
and kept its state on all of them; it gets the same effect. A target that
brackets lifetimes itself (android) never runs the settle `lowerEnter` builds,
so there the effect stays a native bracket, a `DisposableEffect` whose
`@mount` assigns the initializers; spliced ahead of the instance's own
brackets, it runs before them, as Compose runs a composition's effects in
order. Without it android counted the mounts, as bubbletea had
(`testdata/bubbletea_state_leaves_with_branch.txtar`,
`testdata/renders_nothing_state_leaves_with_branch.txtar`).

**The interpreter mounts a `for` copy or a scoped population in a snapshot
of the scope around it** (`forStmt`, `slotInst`, `entryInst`), where the loop's
variables and the population's parameters are bound. What the mount writes to
a binding that scope holds is carried back once the copy has mounted
(`writeBackMountCopies`), as a handler's writes are when it returns
(`runHandler`), and the next copy's snapshot is taken after that. Nothing
carried it before: a var initializer whose action counts in a package var left the count
at 0, and every copy got the first value. A copy's own state is its
component's scope, cached by the copy's path, which no snapshot holds, so it
stays per copy (`testdata/for_copy_initializer_writes_package.sngl`).

**A bubbles model a loop renders is one per copy** (`bubbletea/loopwidget.go`):
a map keyed as a cell of the copy is, each model built the first time View
renders it and set from the copy's cell -- read off the write-back handler's
`cell.get` -- whenever the two differ. Update walks the loop as View counts it
to the copy the slot's cursor names, hands it the message, and runs its
write-back, `@input` and `@change` there with the loop's variables bound; the
focus sync focuses that copy and blurs the rest. It used to be one model field
for every copy: each row showed and edited one text, the write-back wrote
whichever var the first handler assigned, and a handler reading the loop
variable did not compile (`bubbletea/loop_widget_run_test.go`). Only a model
whose value bubbletea sets is set from its cell (`copyTakesValue`): a table's
`selected` cell, which passImplicitState gives it, is no value a `tui.Table`
takes, and handing it to the accessor anyway did not compile
(the string-cell `ui.table`'s script, removed with it).

**A loop's focus stops are the focusable nodes it renders**, not its
iterations. bubbletea's `passFocusOrder` makes the outermost `for` holding one
a single slot whose cursor is an ordinal over those nodes, nested loops and
taken branches included: the view counts them as it renders (`__focusPosN`),
`__focusLoopN_len` counts them for Tab, and Update's case for a key walks the
loop the same way and runs the handler of the node the cursor names
(`bubbletea/focus.go`), except where each element renders exactly one stop,
always: the cursor is then the element's index, and the case reads it from the
list (`testdata/bubbletea_loop_key.txtar`). So a component that renders one, in a reactive
position or under a `for`, is spliced rather than built at run time, as one with
state is (`rendersFocusStop`, `testdata/bubbletea_focus_component_under_for.txtar`).
The cursor was the iteration index, so two buttons in
one iteration -- a spliced card and the child handed to it -- were one stop
with two `case` arms, and a nested loop's buttons were unreachable
(`bubbletea/focus_run_test.go`). Content handed to a recursion is rendered
once per level but is **one stop**, counted where the content is written: the
slot func numbers its stops from where it was declared, so every copy is
marked together and Enter runs the handler as written. That handler runs where
no slot argument is bound, so a focusable node there whose handler, or a
branch around it, reads one is refused (`refuseFocusReadingSlotArgs`,
`bubbletea/focus_recursion_run_test.go`,
`cmd/sngl/testdata/bubbletea_focus_reads_slot_argument.txt`). **A stop
that draws nothing is passed over.** passFocusOrder asks of each stop what
says it is drawn -- the branches around it and its `Focus` record's `enabled`
(`style.display != none` in every bubbletea override), and of a loop slot
that the branches around the loop are taken and it renders a stop -- and
where any stop may not be, builds
`__focusShown`: Tab steps again while the stop reached is not shown, at most
once per other stop, and New and every Update end by settling focus off a stop
that stopped being shown, telling the widgets only when it moved, since a
textinput's Focus restarts its blink. A lone stop has no other to move to, so
nothing steps or settles for it (`testdata/bubbletea_lone_stop.txtar`). A stop under a branch not taken was a
stop with nothing drawn, and Enter there ran a hidden button's handler. The
pass runs before NoTernary, so a condition is still an expression over state
rather than a temp the view declared; one naming a loop's variable or a local
is left out (`bubbletea/focus_run_test.go`'s
`TestFocusPassesOverStopsNotDrawn`). A box displayed none is a branch around
what it holds, its `fit` record's `hidden` read as the condition (`fitHidden`,
through the `fitOf` call the optimizer leaves standing where an argument is a
ternary), and a stop a loop renders is one only while its own record is
enabled and no box between it and the loop hides it: passFocusOrder puts that
condition on the node (`__focusCounted`), and the loop's count, the view's
ordinal and Update's walks each number the stop only while it holds. Before,
both were stops with nothing drawn (`TestFocusPassesOverHiddenStopsInLoopsAndBoxes`).
A loop slot asked only its length was drawn on every page: Tab on the
Pokédex's detail page reached the list's cards, and Enter opened Bulbasaur
(`click_run_test.go`'s `TestTabStaysOnThePageDrawn`). The walk handing a
looped widget its keys numbered every tab's stops where the view numbered the
shown tab's, so a click on the Moves tab's select pressed a stop of the
Evolution tab (`TestATabbedSelectTakesItsValue`). A canvas under a loop is the same shape: its
drawing reads the iteration's variables, so it is written inline as the
rasterizer View hands tui rather than as a `_canvasDrawN` method, with a
surface and a kitty image ID per copy, and the transmit reaches each copy
through the same walk (`bubbletea/viewwalk.go`,
`testdata/bubbletea_canvas_in_loop.txtar`).

**A stop Tab passes over is still a stop.** A `Focus` record's `tab` is the
control's `focusable`; `enabled` says whether the node is a stop at all, and
`tab` only whether Tab reaches it, since a click presses a stop either way
(`bubbletea/clicks.go`). passFocusOrder folds `tab` into the stop's shown
condition -- a literal `false` makes the stop never shown, and a loop slot
never shown where every stop it renders reads so; a `tab` naming a loop's
variable is left out, as `enabled` is, and that copy is reached -- so Tab and
settle pass over it, and the view draws a stop focused only while
`__focusShown` holds. Each key's activation case takes its key only while the
stop is shown, or while a click or a test's invoker is pressing it
(`__pressing`): a calculator whose keys are all `focusable=false` left focus
on its first key, unshown, and Enter there pressed `C`
(`bubbletea/click_run_test.go`).

**A click presses the stop under it.** Each stop's rendered block is wrapped
in a mark (`tui.Clicks`): two escape sequences no measure counts, carrying the
stop's slot, its ordinal in a loop slot and the key that presses it. The view
scans the marks out once it is whole, keeping each block's box, before an
overlay is composited -- compositing draws cells and drops what a terminal is
not sent -- and then each open overlay's box where it lands, which covers what
was found under it. Update answers a left click by moving focus to the stop
and sending that key through itself (`__press`), the route a key pressed on
the stop takes, so the copy a loop renders reads its own variables and an
overlay's freeze holds a click as it holds a key; a stop Tab passes over gives
focus back after. A text field has no key, and a click only focuses it.

**A record has a `__root` only where a render names it.** It is the box a slot
at the top of the body renders into; a body whose top is one node binds that
node as the record's Root instead. The reactivity pass gives every owner the
var while it still may meet such a slot, and `dropUnusedRoots` takes it back
from each no render reached: kept, gtk4 leaked one GtkBox per instance built
-- never parented, never sunk, never unreferenced -- which the ASan check in
design/ownership.md counted in the hundreds over a pokedex run, and fyne built
a VBox per instance and dropped it (`testdata/gtk4_instance_root_box.txtar`,
`testdata/fyne_instance_root_box.txtar`).

**An instance reaches the page through what holds it.** A fyne or gtk4 record
holds its Model (`__model`), and a name its component does not declare -- the
page's state, widgets and funcs -- is spelled through it
(`ExprCtx.OuterReceiver`, `golang.PageNodes`); spelled through the record, it
named a field no record has. A call of a page method is spelled so too
(`recvFor`), and a page node an instance names is a field of the Model, not a
local of its build (`lowerNodeEscape` files a use of a node the record never
creates under the page). So a write of page state in an instance's handler
re-fires the page's slots reading it: passReactivity builds every body's
render slots, and rewrites its reactive structures into calls of them, before
it injects any update, since a component's body is walked before the package
body's and the handler's re-fire was dropped for want of the slot's function
or its parent; and a test build's root is the page there, not another
component whose slots the writer cannot name. html renders the page's slots
at their anchors, from a factory too (`rewriteSlotCallsToAnchors`), and
Kotlin writes a map entry in a field of a state struct by copying the path
back to the state, as a field write is (`AssignText`), since an entry
assigned in place recomposed nothing
(`cmd/sngl/testdata/instance_writes_page_state_runs.txt`). An
instance built inside the page's first build holds its first settle until the
build ends, as a component's own first settle runs after its body: a mount
answering at once patched a node the build had not made yet
(`cmd/sngl/testdata/instance_mount_during_first_build_runs.txt`). fyne's
generator holds them (`golang.HoldMountsDuring`); on gtk4 and win32, in Go
and in C, passPlacement does (`heldMounts`), settling them after the page's own and siblings in the order
the page places them, as the interpreter mounts them. A child built inside
another instance is not a sibling: the interpreter mounts the row first, and
these targets the child, which finishes building first. Each
constructor takes a ticket and waits in a map of its record's type, since no
language holds two types in one list, and a record destroyed while it waits
leaves the map, since C has given its memory back
(`cmd/sngl/testdata/instance_mount_writes_named_node_runs.txt`). On android the page's state is a class,
`MainScreenState`: an app's process holds one (`SnglProcess`) and a test
makes its own. A composable other than MainScreen is handed none, so where
one reads page state (`sharedPageState`), or calls a package function that
does, with every function that one calls (`composedCallees`), the class sets
the file's `lateinit var state` to itself as it is made: a call is no read
by name, and `var fd = open()` called a function nothing declared beside the
composable (`testdata/android_instance_calls_page_func_app.txtar`,
`testdata/android_instance_calls_page_func.txtar`). What the class does not
hold lives as long as an activity's composition, not the process: the vars
of a component composed on its own (its composable's `remember`ed locals)
start again when the activity is recreated, while the page's state does
not; a nav stack's controller (`rememberNavController`) is saved across a
configuration change and starts again in a new activity, and the class
holds the one an activity made until the next replaces it. A function reading the page's state is a member of the class
(`stateScopedFuncs`); what the function binds itself is no read of the
page's, or `display(name string)` beside a page's `name` became a member a
composable built on its own called through a `state` it does not have
(`cmd/sngl/testdata/pure_func_param_named_like_state_runs.txt`), and a write
is respelled `state.<name>` only for a var the package or a component
declares, or a function's local named like the page's var was written as the
page's (`kotlin_local_named_like_state_runs.txt`). The class
is written through a context requiring its imports of the file
(`KtIRContext.Unrewritten`,
`cmd/sngl/testdata/i18n_test_state_class_runs.txt`). A composable built on
its own that reads the page's state reads the class the test made, which the
file holds (`lateinit var state`) and each new one replaces
(`cmd/sngl/testdata/instance_reads_page_state_runs.txt`). The other direction, a write to page state reaching
every live instance reading it, goes through what holds each one too
(`internal/lower/page_refresh.go`). A write's own updates name only the
nodes of the scope that wrote it and of the page (`reachable` in
passReactivity): a component's nodes and panel instances are fields of its
record, which a write elsewhere named through its own record or the Model,
and fyne and gtk4 did not build
(`cmd/sngl/testdata/page_state_other_instance_runs.txt`,
`testdata/page_write_kept_instance.txtar`). So each component built at run
time that reads a page var `v`, in its own body or through an instance it
holds, carries a refresh for it, `__set___page_<v>`: a setter with no prop
behind it, reached through UpdateComponent as a prop's is, which runs the
updates a write of `v` in its own body would and hands the call on to every
instance it holds that has one -- those its slots' registries keep, and one
at a position of its own, a recursion's, by its handle. The page's
`__refreshPage_<v>` starts it from the page's own, the root component's in a
build rooted at one, and every write of `v` calls it after its own updates.
The root is the page there and holds nothing of its own: filed as a holder
too, its instances had one the refresh never reached, so `reaches` said no,
and a package func, which may run anywhere and so is held to no scope,
re-fired an instance's render slot by a name only the instance has; a reader
the refresh reaches is now left to it whoever writes
(`cmd/sngl/testdata/page_write_through_func_runs.txt`).
The instance reads `v` where it stands, so a handler of its own sees what was
written, and what a registry holds is what is reached: an instance destroyed
has left it. A row's own state survives, being patched rather than rebuilt
(`cmd/sngl/testdata/page_write_reaches_instance_runs.txt`). A writer that is
itself such an instance runs none of its own updates beside the refresh,
which reaches it as it reaches every other reader (`pageRefresh.reaches`):
it updated each of its readers twice, once by its write's own updates and
once through the page (`testdata/page_write_by_reader_once.txtar`).

**An html instance is a closure, and its body is laid out the way the page's
markup is.** Its component's own `func`s are closures beside its vars, called
bare with no receiver (`ExprCtx.ClosureMethods`); spelled the page's way they
were `function bump(this)`, which esbuild refuses. And each render slot whose
first render the body writes gets a `display:contents` anchor at that
position (`factorySlotAnchors`), as the page's markup gives one: rendered
into the bare parent, a re-render had nothing to insert before and moved the
slot's nodes past every sibling written after it
(`cmd/sngl/testdata/runtime_instance_html_runs.txt`).

An owner's `func` is reached too, and by a different route: a component-body
`func` is a method with `Receiver == owner.Name` rather than a name in scope,
so `lookupBodyMethod` walks the owner chain where `inferIdent` used to ask
`currentComponent` alone. The lowering needed nothing — `renameIdents` already
repoints `Call.Func`, so the owner's per-instance clone is what the spliced
body calls. `CapturesEnclosingState` counts every func for that reason, while
`declareEnclosingBody` still declares only the receiverless ones: declaring a
method by bare name would shadow it.

**A `func` written inside another function body is hoisted, not closed over,
and the checker's `nested` set says which declarations that is.** Nothing after the check asks: a hoisted func is an ordinary member of what it joined. It joins the enclosing
component, window or package — what a backend emits from — while the name it
was written under is the body's, which leaves two things to reconcile
(`internal/checker/nested_funcs.go`).

- **One declaration, whatever a body is read.** `preCheckComponentMethods`
  reads a component method's signature and `checkComponentBody` then checks it
  authoritatively, so `checkStmt` sees the same `*ast.FuncDef` twice and used
  to hoist an `ir.Func` each time: `method Model.innerF already declared` on
  bubbletea, two `fun innerF` in one android file, and on html a second
  `function innerF` that silently won. `checker.nestedFuncs` keys the
  declaration by its AST node. Every loop that checks or declares an owner's
  funcs a second time in that owner's scope skips one, because that is not the
  scope its source sits in.
- **An emitted name of its own.** Two bodies may each write `func helper` and
  mean two functions, into a flat namespace. `renameNestedFuncs` gives each
  `<body>__<name>` at the end of the check, once no scope holds a written
  name; three levels compose because it runs in declaration order. Renaming is
  available to a func because a call site holds the declaration,
  `ir.Call.Func`, and not the name. The names it
  avoids are every kind that shares the emitted namespace — structs, enums,
  units, components and funcs — because `struct step__mark` beside a `mark`
  nested in `step` is Go's `Step__mark redeclared in this block`, and a
  redeclaration parses, so `format.Source` passed it through.
  `orderNestedFuncs` then puts each ahead of the body that declared it — the
  hoist appends, and android emits an owner's funcs as local `fun`s inside one
  composable, where a local function may not be referenced above its
  declaration.

What one may **reach** follows from the hoist rather than from where it is
written. Its siblings and itself are hoisted into the same namespace, so a
sibling call and recursion are ordinary calls (`checker.nestedScope`, one per
body, chained on that body's outer scope). The enclosing function's params and
locals are not: the call that held them has returned, and nothing about a hoist
captures them. So the body is checked against the scope its enclosing function
was *entered* from, and naming one is a positioned error carrying `captureHint`
rather than a bare `undefined` — closing over them is a closure conversion and
is not what this is. Two of one name in one body is that body's duplicate, from
`c.declare` like any other binding.

A func at the root of a **window** body reaches the same code and is none of
this: it belongs to the window's container, the way a component-body func
belongs to the component, and it keeps the name it was written under. Counting it in `nested` as "hoisted" is
what renamed `examples/todo`'s `status`.

Bare component resolution is `checker.lookupComponentInScope` — the lexical
chain, like every other identifier. `ir.SymbolTable.LookupRootComponent` is
the other question: a name qualified by a package, and an override's target.

An `import` outside the root of a file is an error at the import. That is a
**policy** and not a structural impossibility: the parser still produces the
node and `checkStmt` refuses it at one site, so relaxing it JS-style — a
body-level import binding in the body's scope — is deleting that check and
wiring a scope. Which is why the diagnostic says where an import may be
written rather than that a nested one means nothing. Before the check it
parsed and was discarded, which told a program only that the *use* of its
alias was undefined.
