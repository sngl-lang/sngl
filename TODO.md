# Generated-code readability

A review of what `sngl generate` writes for each `examples/` program on html,
fyne, bubbletea, gtk4, win32 and android. Goal: generated code a person can
read. Everything here lands in one MR. Locations are where the review traced
each finding; items marked *verified* were confirmed against the source, the
rest are from reading the output and need confirming before the fix.

Not covered: pokedex on win32 (needs `--target`), bookshelf on html (html
cannot query a database yet).

## Bugs

Each gets a fixture that fails before the fix.

- [X] **html: `function String(v)` shadows the global `String`** (*verified*).
  `codegen/platform/html/html.go:2627` emits it inside the IIFE;
  `codegen/lang/javascript/intrinsics.go:105` emits `String.fromCodePoint`, which then
  throws a TypeError. Rename the helper or drop it for a bare `String(x)`. It also captures
  the bundled i18n runtime's `String(val)`.
- [X] **Go: `list.map` evaluates its source twice** (*verified*).
  `codegen/lang/golang/intrinsics.go:207` writes `a[0]` into both `len(…)` and `range`;
  bind `__src :=` first as `list.reverse` does. Pokedex builds one options list four times
  in a setter (`__child23Instance.Set__p5`).
- [X] **gtk4: `ui.input` never commits on blur** (*verified*). `lib/ui/form.sngl:79`
  says `@change` fires on blur or Enter; the override at `lib/platform/gtk4/gtk4.sngl:4723`
  commits only in `@activate`. Add a focus-leave controller that commits when edited, as
  win32's `@leave` does.
- [X] **bubbletea: production input handlers call `_ = m.View()`**. `drawAfterUpdate`
  (`codegen/platform/bubbletea/post.go:174`) is called unconditionally from
  `compiler_ir.go:1540-1905`, so each keystroke renders the view an extra time, and resets
  `__clicks` mid-Update. Decide whether a non-test build needs it; gate on tests if not.
- [X] **win32: `boxLookOf` is not folded.** `lib/platform/win32/style.sngl:123` (a `var`
  plus an `if`) stays a runtime `BoxLookOf(Style{…})` call; gtk4's single-expression
  version folds to a `Look{…}` literal. 28 of 30 calls in showcase are all-literal. This is
  a fold gap in `internal/optimize` for a const func with a block body: fix it there, with
  a `FOLD` fixture, rather than rewriting the SNGL.
- [X] **fyne: an unused `__root` container in every instance constructor.** 60
  constructors, 6 use it (`codegen/platform/fyne/instance.go:424-430`). Gate on
  `codegen.RootSlotRenders`, as gtk4 does (`gtk4_instance_root_box.txtar`).
- [X] **fyne (suspected): a reused checkbox row keeps the previous item's check** when
  bookshelf's `found` shifts. Rows are reused by position and `Set__start_checked` only
  stores the prop. Check against the interpreter first.

## 1. Export nothing a macro does not name

Generated code has no API. Nothing is exported unless a macro gives it an export name;
every synthesized name stays unexported, and none of the predictable-name scaffolding
from early iterations remains.

- [X] Drop the per-var getters/setters on the Go targets: fyne `Name()`/`SetName()`,
  `Edited__inst0()`, `SetVisible__inst0()` (`codegen/platform/fyne/model_emit.go:135`);
  bubbletea's getter, `SetX`, `SetXCmd` and `setXMsg` per var, 574 getters and 297 setter
  pairs in pokedex (`codegen/platform/bubbletea/compiler_ir.go:~1020-1068`). This also
  removes the bug where those setters skip widget refresh, memo invalidation, effect settle
  and focus settle.
- [X] Unexport `Commit__inst0`, `Greeting__inst0`, `BoxLookOf`, `LookOf`, `CssOf`, `PxOf`
  and every other generated function on gtk4, win32, bubbletea and fyne.
- [X] Unexport the struct and enum types (`BoxLook`) of a `go.library`, with
  `#[go.export("Todo")]` naming one a host writes. In a `package main`, which nothing can
  import, they keep the capital: lower case met a variable of the same name in a third of
  the goldens' packages.
- [X] Make android's `MainScreenState` `internal`, and with it its members: it exposed
  `edited__inst0`, `value__inst3`, `commit__inst0`,
  `__after_sngl_platform_android_commit__inst0`.
- [X] `#[go.export("Name")]` names an export: a func takes the name, a var gets a getter
  and a setter.

### Names a reader can follow

Unexported names can still say what they are.

- [X] Name a node after its `#id`, else its component (`text1`, `input1`), not `__nN`.
- [X] Add `__instN` only on a real collision (`Options.names`, `passInlinePure`,
  `passNoInlineComponents`).
- [X] Name lifted slot children after their component and node (`detailPageTabs`) and their
  props after the variable each captures (`__p5` is `names`).
- [X] Replace hash-suffixed names: `__anon_id_elem_c6a818` (173 uses in fyne pokedex),
  `__anon_key_n_a1dba7`, `Cache__list_NamedKeep__list_Named_1`.
- [X] Name result-struct fields after their outputs, not `Out3`/`Out4` from a global
  counter (`_measureWidget__result`).
- [X] c: settle the name of an anonymous struct only a library declares
  (`s_http____anon_e3b0c4`), which the build's struct list does not hold.
- [X] html: declare `$N` in numeric order, not string order (`$10` before `$2`).

## 2. Shake the SNGL standard library harder

The platform runtimes stay SNGL that is converted to the target when reached and shaken
when not; a native runtime package is the last resort. Today the shaking leaves most of it
in: 2854 of hello/gtk4's 3117 lines (164 of 190 decls) are identical across every gtk4
output, 2890 of 3278 across win32, about 250 of 543 in hello/bubbletea, 256 of 415 in
hello/android.

- [X] Find why reach keeps code a program cannot run. On gtk4, `_boxPut`'s generic
  dispatch reached tabs, menu and image code for a program with none of them: each case
  reads a state held on the widget, and a read of a state nothing hands C is now null
  (`internal/optimize/held.go`).
- [X] The same for a kind told another way: gtk4's grid and label layouts, chosen by a field
  of `_LookState` no program without them sets, and win32's `_layOut`, `_measure`,
  `_boxProc` and `_line`, whose kinds are numbers (`internal/optimize/stored.go`). Hello
  went from 2,131 lines to 1,585 on gtk4 and from 2,580 to 1,437 on win32. Two stay: the
  GTK type tests in `_slotHost`, which no value the program holds answers, and gtk4's flex
  layout, which a child GTK finds expanding may need.
- [X] Emit the Go entry forwarders (`snglEntryMain` → `_main` → `_appRun` plus 10
  `snglEntry*` for hold, present, step, reset and capture) only for test, snapshot and
  library builds (`codegen/lang/golang/program.go:127-140`), about 160–195 lines per gtk4
  program.
- [X] android: write `_snglFloatStr`/`_snglSplit` only when called
  (`codegen/platform/android/compiler_ir.go:955-960`); shake the style runtime the same
  way.
- [X] html: stop disabling tree-shaking for compiler helpers (`jsbundle.go:63` keeps
  unused SNGL source deliberately; helpers are not that). Split `_snglCanvasWatch` out of
  the const it shares with `_snglCanvasDraw` (`canvas.go:169-190`), and set
  `_snglCSSText`'s flag after folding, not during a translation later folded away
  (`stylewrite.go:161`).
- [X] html i18n: keep only the exports used (`html/i18n.go:51` hard-codes all 14;
  hello-i18n uses 2), import through the bundle instead of the
  `globalThis.__SNGL_I18N_MANIFEST__` bridge, and drop the esbuild CommonJS shim.
- [X] html: emit a render slot only when something re-renders it. 10 of showcase's 12 are
  rendered once, at init (slot 10 builds a static `<span>AB</span>` in JS with an empty
  click listener).

## 3. Generic abstractions in the language generators (needs design)

The same code is written once per use. Fixing it needs a language generator that knows how
to emit a generic abstraction; settle that design before implementing.
The proposal is `design/generics.md`, with the order of work.

- [X] bubbletea wrote three `__effectN_enter` functions per spliced query, one per group of
  its cells, under the same conditions: 3,490 lines of pokedex. Those at one position are
  joined (`internal/lower/effect.go` `joinEnters`), which took 2,358 lines off it.
- [ ] Every `async.query` use gets its own copy: 58 `__effectN_*` sets, about 14.6k lines
  (40%) of bubbletea pokedex; 9 `__query_state5__X_list_Named` types (3184 lines) on fyne;
  9 composables and 16 `SnglResult__X` sealed classes on android; 3 identical 262-line
  `__cf___asked_stateN` in html (`internal/lower/implicit_state.go:342`, per-copy splicing
  per `design/instances.md:632`).
- [ ] Generic components are monomorphized on Go and Kotlin, both of which have generics;
  html already claims `genericComponents`.
- [X] html's render-slot reconciler is inlined in full per slot and factory: 45% of
  showcase, 77% of a pokedex page. Placing is one function per kind of container. Its
  `indexOf` removal check is still quadratic (`slot_placement.go`, `callListIndexOf`).
- [X] html `__identifiedN` (about 18 lines) is repeated per loop
  (`internal/lower/loop_identity.go:67/177`). Loops over one type by one identity share it.
- [ ] Render-slot guard and reverse-destroy loop repeat in all 48 fyne slots
  (`internal/lower/reactivity.go:2222-2258`).
- [ ] The reuse and create branches of a slot each emit every handler closure and prop
  expression: 2294 lines in fyne pokedex. Bind each value to a local before the `if`
  (`internal/lower/slot_instances.go:~520`, `deepCloneExpr(p.Value)`).
- [ ] Lifted slot children turn page vars into props the instance already reaches through
  `__model`, then push them through `Set__page_*` too: `__child13` takes 21 props and 29
  handlers (`slot_child_instances.go`).
- [ ] Copy-on-store writes nested deep-copy IIFEs inline per element, including for a local
  nothing writes (1025 lines in fyne pokedex). Skip the copy when neither side is written
  afterwards, and emit one named copy helper per type
  (`internal/lower/value_copy.go`, `codegen/lang/golang/valuecopy.go`).

## 4. No constant work at run time; nothing unreachable left

A value fixed at compile time is folded, and logic nothing reaches is shaken.

- [X] Constant `Style` literals are rebuilt every frame on bubbletea (139 `BoxLook(Style{…})`
  calls in showcase `View()`, inside `for` loops too) and every recomposition on android
  (68 in showcase). Fold `boxLook`/`styleModifier` of a literal (`boxLook` is a `const func`, `lib/platform/bubbletea/style.sngl:148`).
- [X] android: `flexed(m, null, _)` → `m` (`lib/platform/android/style.sngl:218`); omit
  default `TextStyle` arguments.
- [X] android: 40 of 60 `__merge_Style` calls merge two literals, 20 with an empty
  `Style()`. Rerun `internal/lower/flatten_struct_spread.go` after inlining, and drop a
  merge with `Style()`.
- [X] A pure, argument-less function returning a constant becomes one package-level value,
  not a literal spliced in at each call: calculator's `rows()` (20 `Key`s) appears 5 times
  on bubbletea and twice on android, rebuilt in `View` and in handlers.
- [X] JSON codecs are rebuilt per request: 21 `&sngljson.Codec{}` per call in Go
  (`codegen/lang/golang/codec.go`), one 12,129-character line in Kotlin
  (`codegen/lang/kotlin/codec.go:122`). Emit one package-level codec per type with shared
  sub-codecs, written over several lines. Move the HTTP failure mapping copied into all 14
  call funcs into `pkg/go/snglhttp`.
- [X] Kotlin compiles its int/float parse `Regex` per call, inline, four times in
  calculator (`codegen/lang/kotlin/intrinsics.go:59,63`). JS inlines an 8-line
  `float.parse` IIFE four times (`codegen/lang/javascript/intrinsics.go:95`). Emit each as
  one helper, written when used.
- [X] JS converts int to float with `parseFloat(x)`; it is the identity
  (`codegen/lang/javascript/numeric.go:129`). Calculator's canvas does it 8 times per
  digit cell per redraw.
- [X] Every async request deep-copies the whole bubbletea Model via `snapshotRef()`; 38 of
  40 bodies never read it (`codegen/lang/golang/ircontext.go:2261-2275`). Snapshot only
  when the body reads `m`, ideally only the fields it reads. Write `go func(){…}()`, not
  `go f()()`.
- [X] html route mode: each pokedex page is an 826KB Go string literal, three of them 99.9%
  identical, copied per request by `__w.Write([]byte(lit))`
  (`codegen/lang/golang/http.go:493`). Share the script, use `io.WriteString`, drop the
  unused `Form`/`Mon` param structs (`http.go:147`).
- [X] Dead `Destroy` guard in the create branch repeats the `if`'s own condition: 52 sites
  on fyne, 14 in html showcase (`internal/lower/slot_instances.go:589-603`, `discard`'s
  `has()` equals `reusable()` with no construct props).
- [X] android: `refresh__inst3`…`refresh__inst11` are never called; `value`, `pending`,
  `failure` in each query copy are written and never read; an unreachable `return` follows
  an exhaustive `when`.
- [X] android: `DisposableEffect(key(...)) { val __snglEffectKey = key(...)` builds the key
  twice (`codegen/platform/android/effect_ir.go:35,45`). Remove the double
  `state.state__inst0.pending()` call too.
- [X] Per-copy keys are `fmt.Sprint(index)`, computed about 5 times per iteration and
  matched by linear search; cells for removed rows are never deleted
  (`lower.CopyKey`, `internal/lower/per_copy.go:894`). Computed once,
  and a removed row's cells deleted. They stay text: effect paths, the focus cursor, loop
  widgets and a test's reads index by the same key, and a list with identities has text ones.
- [X] fyne: `insertBefore` and `placeSlot` are done; `copyInstances` is not. Claim it in `#[gen.can]`
  (`lib/platform/fyne/fyne.sngl:41`).
- [X] bubbletea: a key handler rebuilds every row's view text to find the focused item and
  discards it (`_ = __lt0`); index it directly (`focus.go:122`, `loopwidget.go:209`).
- [X] html: a timer reruns a whole `__renderSlot6` reconcile for one unconditional instance
  instead of calling its setter.
- [X] Setters for props compared by value return early. One taking a list or a function
  can't: the instance holds the caller's own list, which a write in place changes too.

## 5. Lowering leftovers

- [X] Drop an empty settle hook and its call sites once the build has filled the bodies:
  46 in hello/win32, 11 with no caller, some in `_measure`; 8 on gtk4;
  `__after_…_commit__inst0() { return }` on fyne and android
  (`internal/lower/effect.go:1951-2005`, `settleHook`).
- [X] Empty handlers like `window1_closed_handler` go too, where attaching one means nothing.
- [X] Copy-propagate `__held_*` alias chains (`var a2 = got; var a1 = a2; var a = a1`):
  158 in android pokedex (`internal/lower/inline_pure.go:1475`).
- [X] Write a per-copy cell directly instead of read, overwrite and store: 490 sites in
  bubbletea pokedex (`internal/lower/per_copy.go:1003-1018`).
- [X] Ternaries become `__ltN` temp chains; spliced const funcs leave 12-line nests
  (`side(s.margin, s.marginY, s.marginTop)` in fyne `LookOf`, `internal/lower/ternary.go`).
  `cmp.Or` has `??`'s semantics for Go option pointers.
- [X] Inline a plain-expression lambda instead of an IIFE per element: 38 sites in fyne;
  JS `stop()` becomes `(() => { e.preventDefault(); })();`.
- [X] Go `map.get` with the zero default is a closure, 1104 in bubbletea pokedex; emit
  `m[k]` (`codegen/lang/golang/intrinsics.go:224-227`).
- [X] Go `fmt.Sprint` around a string, 578 in pokedex (`codegen/platform/bubbletea/view_ir.go:846,1656,1659`,
  `markup.go:323`).
- [ ] An unset enum is the string `"unset"`, so every `Style` literal spells out 11 of them
  (1611 in showcase on bubbletea). Make unset the target's zero value. Spell out no
  zero-valued field (`Fill: color.NRGBA{}`), and drop zero assignments after `&T{}`.
- [X] Use `!drawsBox(s)` instead of bubbletea's 50-field `s == blank` closure
  (`lib/platform/bubbletea/style.sngl:146`).
- [X] JS: no empty `;` statements. Callers append `;` to every line `EvalStmt` returns,
  including `if (…) {` and `}`: 14% of calculator's lines (`html.go:3503,3810`,
  `codegen/lang/javascript/ircontext.go:1159`, `html/canvas.go:100`,
  `html/factory.go:355`).
- [X] `else { if` → `else if` (`codegen/irwalk/irwalk.go:306`); a `switch` for bubbletea's
  `__focusStepNext`; a loop for `__focusNext`; `len(m.todos)`, not a counting `for range`;
  no `if m.__focusID == 0 { m.__focusID = 0 }`; one `syncFocus()`, not the five-line
  focus/blur block after every focus change (30 sites in showcase).
- [X] No redundant parentheses (`(("Hello, " + m.name) + "!")`, `(*(x))`, 162 on gtk4).
- [X] No `_ = x` silencers (382 in bubbletea pokedex; `_ = os.Stderr`; `var cmd tea.Cmd; _ = cmd`).
- [X] win32: one comma-ok map lookup, not an IIFE test followed by a second lookup
  (`if !func() bool { _, __ok := m._ctls[w]; … }()`).
- [X] gtk4: call `_isWidget` instead of inlining `GTypeCheckInstanceIsA(…)` 30 times; a
  held-state lookup without an IIFE (45 sites). `cgo.CGtkOrientation(0)` then a set to
  `1` stays: naming it wants constants cgogen does not write, and one construction wants
  a widget's create to take props.
- [X] Kotlin: one indentation (tabs inside 4-space composables, 927 lines in pokedex);
  empty lambdas not at column 0. Every emitted file goes through `kotlin.Format`.
- [X] Kotlin: no `!!` after a
  null test (`ircontext.go:1819`, 207 in pokedex); `val` where nothing reassigns
  (`compiler_ir.go:915`); `21u`/`12f` literals; no cast after an `is` that smart-casts; no
  `.copy()` on a call's result that is the caller's alone (`internal/lower/value_copy.go`
  `returnsFresh`). A method returning a local it copied from its receiver is still copied.
- [X] Go: `[]Todo{{…}}`, not `[]Todo{Todo{…}}`.
- [X] i18n: don't pass the key twice; pass no map for a message without arguments; hoist the
  locale (`codegen/lang/golang/golang.go:58-64`, `codegen/lang/javascript/ircontext.go:1260`).
- [X] JS: target ES2022 so static class fields stay `static named = …`
  (`jsbundle.go:59`, `i18n.go:64`); drop `/* @__PURE__ */` noise where it isn't needed.
- [X] Ctrl-C in bubbletea: `if m.visible { m.visible = false }; if !m.visible { return Quit }`
  is just quit.

## 6. Bind nothing the program does not use

- [X] gtk4: every window installs a key controller whose handler makes six cgo calls per
  keypress and discards them, in a program with no `@key` (`gtk4.sngl:3418-3420`,
  forwarded from `ui.app` at `:95`). Bind `@key` only when the caller does, or mark
  `_rtKeyHeard`/`_rtKeyHeld` pure so an unbound event's arguments drop.
- [X] Don't write an input's value back into the widget that just produced it. On gtk4 it is about 50 lines of effect machinery per
  `:value` (`gtk4.sngl:4747`).
- [X] An effect no loop repeats is a flag and its key rather than lists of them, and a scope
  nothing settles again settles without a guard or a loop.
- [X] gtk4/win32: read the entry's text once per keystroke, not twice. A commit still
  reads it, since a handler may have put the value back while the field shows the edit.
- [X] A derived expression (`"Hello, " + name + "!"`) is written at every write site; emit
  it once as an update function called from each.
- [X] android: no `FocusRequester` and `LaunchedEffect` for `snglAutofocus(false)`. The
  override's own `edited` stays: a test's `change` commits past the field, and clears it.
- [ ] **Needs a decision.** A listener for an event the program left unbound: html's
  `change`, `keydown` and `blur` on every input with their mark and commit helpers,
  android's `snglFocusReport`, gtk4's `_rtOnLeave`. Dropping one needs the override to
  know the event is unbound, and the specification says a body cannot ask. Either a mark
  saying a call handed only empty functions does nothing, which the build drops, or a
  library-only question.
- [X] html: render a static text node in the markup, not empty and then filled by
  `__sngl_init`; set `id` or `data-sngl-id`, not both, and look up by `getElementById`;
  no unused `visible__inst0` in `state`.
- [X] html: unrolled loop copies each carry their own handlers and a 170-character style
  (calculator: 20 × click + mousedown, 30 style attributes with 9 distinct values). One
  delegated listener and a class per distinct style.
- [X] canvas: don't set `lineCap="butt"`/`lineJoin="miter"`, the defaults.
- [X] android: drop `ui-tooling-preview` (no `@Preview`), the per-file
  `@OptIn(ExperimentalMaterial3Api::class)` where nothing needs it, and the second
  `SnglProcess.context` assignment and `SnglProcess.start`.
