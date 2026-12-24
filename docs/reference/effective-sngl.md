---
title: Effective SNGL
order: 60
description: Comprehensive guide to writing idiomatic SNGL
---

## Introduction

SNGL is a declarative UI language that compiles to native code across multiple platforms -- HTML/JS, Go TUI (Bubbletea), Android (Compose), and desktop (Fyne and GTK4). You write UI once in `.sngl` files; the compiler generates reactive, platform-specific output with no runtime overhead.

## File Structure

Every `.sngl` file is a flat list of top-level declarations. Order does not matter -- a declaration may reference any other top-level name in its package regardless of where it appears.

### A program is its windows

A program is the windows written at the root of its files. There is no entry-point component and no `main`: a `ui.window` at the root of a file is what the build opens.

```sngl
import ui "sngl:ui"

ui.app(title="Hello") {
    ui.text(value="Hello, SNGL")
}
```

A window's body is where the state that window uses lives, beside the tree that reads it:

```sngl
import ui "sngl:ui"

ui.app(title="Counter") {
    var count = 0
    ui.hbox(style={gap=8px}) {
        ui.button(text="+", @click { count += 1 })
        ui.text(value="Count: {count}")
    }
}
```

A package with no window is a library: it declares structs, enums, functions and components for other packages to import. A file of components on its own type-checks perfectly well; it just has nowhere to draw until something puts it in a window.

A program's pages -- the destinations a user moves between -- are the pages of a `nav.stack` in one window, and the window around the stack is the chrome every page shares. Give each page an `#id` and an `href`; on `html` every page is a document or a route served at its href, and a stack starts at the page at `/`, or its first:

```sngl
import ui "sngl:ui"
import nav "sngl:ui/nav"

ui.app(title="App - {pages.current.title}") {
    ui.vbox {
        nav.stack #pages {
            nav.page #home(href="/", title="Home") {
                ui.text(value="Welcome")
            }
            nav.page #about(href="/about", title="About") {
                ui.text(value="About this app")
            }
        }
        ui.button(text="About", @click { pages.go(about) })
    }
}
```

`ui.app` is one window. A second window is a second surface, which a desktop target opens beside the first and html shows as a `<dialog>` in the first one's page; a program with more than one writes them in a `ui.surface` component a host holds (see Targets).

### Imports

Standard library packages are imported under an alias and used qualified. The alias is the package's last path segment: `sngl:ui` is `ui`, `sngl:time` is `time`, `sngl:ui/draw` is `draw`.

```sngl
import ui "sngl:ui"
import seq "sngl:seq"

ui.app {
    for var i = seq.count(3) {
        ui.text(value="row {i}")
    }
}
```

Qualify every name. A dot import (`import . "sngl:ui"`) is legal, but it makes a reader guess where each bare name came from, and a name the file declares silently shadows the imported one. The one package you never import is `sngl:builtin`: `int`, `string`, `color`, `list`, `map`, `option`, `host`, `effect`, `context`, `boundary` and `error` are always in scope.

A directory import pulls in another package of your project by path, bound under its last segment:

<!-- SNGL-top
-- shared/lib.sngl --
struct Widget { name string = "" }
-->

```sngl
import ui "sngl:ui"
import "shared"

ui.app {
    var w shared.Widget
    ui.text(value=w.name)
}
```

Scheme imports pull in declarations from host-language packages. A `go:` import is callable on a Go target:

```sngl
import ui "sngl:ui"
import "go:strings"

ui.app {
    var name = "gizmo"
    ui.text(value=strings.ToUpper(name))
}
```

### Targets

`ui.app` is built for the platform `--platform` names. A program that wants more says what it builds: each root of a file is an artifact, holding the host that runs in it, holding the windows. Build options are props of the node that declares them, and a root's `#id` is the name `--target` builds it by:

```sngl
import android "sngl:platform/android"
import bubbletea "sngl:platform/bubbletea"
import go "sngl:language/go"
import html "sngl:platform/html"
import ui "sngl:ui"

component Shell ui.surface {
    ui.window(title="Shell") {
        ui.text(value="One source, three builds.")
    }
}

html.site #web(minify=true) {
    Shell
}

go.main #tui(name="shell") {
    bubbletea.program {
        Shell
    }
}

android.app #phone(package="com.example.shell") {
    Shell
}
```

`html.site` is a static site with inline JavaScript, and `android.app` an Android app in Kotlin; each is artifact and host in one. A `go.main` holds `bubbletea.program`, `fyne.app`, `gtk4.app`, or `html.server`, a Go HTTP server; a `c.main` holds `gtk4.app` or `win32.app`. Go a program of your own links is a `go.library`, which names its `package` and has no `main`.

### Folding a host function at build time

A function imported through a scheme can be marked so the compiler *runs* it
while building and freezes the result into the output as a literal. An
unmarked function is left as a call for the target to make at runtime. The
importer declares a marked function `const func`, which is also what lets a
call to it with constant arguments stand in a `const` initializer.

In Go the marker is a `//sngl:pure` line in the doc comment. In JavaScript and
TypeScript it is a tag in the declaration's doc comment, and six spellings are
accepted:

| Marker                                             | Origin           | Promises         |
|----------------------------------------------------|------------------|------------------|
| `@sngl-pure`                                       | SNGL             | deterministic    |
| `@__NO_SIDE_EFFECTS__` (or `#__NO_SIDE_EFFECTS__`) | Rollup, esbuild  | side-effect-free |
| `@nosideeffects`                                   | Closure Compiler | side-effect-free |
| `@__PURE__` (or `#__PURE__`)                       | Rollup, esbuild  | side-effect-free |

```ts
/** @sngl-pure */
export function slugify(s: string): string {
    return s.toLowerCase().split(" ").join("-");
}
```

A marker must stand alone on its own line of the comment, so a mention of one
in prose does not opt a function in. Matching is case-sensitive.

**Reach for `@sngl-pure` in code you own.** It says the thing folding actually
requires — that the function returns the same value every time — and it changes
nothing about how any bundler treats the declaration.

The other five were defined to mean *side-effect-free*, which is a weaker
promise: `Date.now()`, `Math.random()`, `process.env.TZ` and
`Intl.DateTimeFormat().resolvedOptions()` all have no side effects and none of
them is deterministic. A function marked that way is taken at its word, so if
the word is weaker than the library meant, the build freezes one moment's
answer into the output and nothing downstream can tell it from a correct one.
They are accepted because a package in `node_modules` cannot be annotated by
the person compiling it, and honoring only `@sngl-pure` would mean no
dependency could ever fold.

A marked function has to be runnable during the build: `go:` folding needs
the Go toolchain and `js:` folding needs `node`. When the tool is missing,
the value falls back to a runtime call on a target that can make one, and the
build fails on a target that cannot.

Any `node` will do. The compiler compiles the module and everything it imports
itself, so TypeScript is already gone by the time node sees it — a `.ts` with
an enum folds, and node's own type stripping never comes into it.

The function's declared return type is what makes the value well-typed, and it
has to say: a Go `[]any` or a TypeScript `any[]` names no SNGL type, so the
importer marks a function returning one unusable rather than handing the
program a value it could not type. A `go:` value is written back as
`import("go:path/to/pkg").Type{…}`, the declaration the importer built for its
runtime type, which is not source you can write — only the reader the compiler
points at a folded value accepts an import in expression position.

A folded value crosses as SNGL source, and a class can choose its own form with
a `[Symbol.for("sngl.marshal")]()` method returning that source; for a class
you did not write and so cannot add a method to, `globalThis.__SNGL_CONSTEVAL__.register(Ctor, fn)`
registers the same thing from outside.

### Top-level declarations

The declarations a file holds are `import`, `struct`, `enum`, `unit`, `const`, `var`, `func`, `component`, and the roots the program builds. There is no `style`, `timer` or `test` declaration: a reusable style is a `ui.Style` constant, a timer is a `time.timer` node placed in a body, and a test is an ordinary function taking a `test.Test` receiver.

## Types

### Primitives

`bool`, `int`, `float`, `string` work as expected. Every value has a type a program can name: there is no type that accepts anything. A declaration names its type or takes it from its initializer, and a host type SNGL has no spelling for is an opaque native struct.

### Special types

`color` is built in and has hex literal syntax (`#ff0000`). `sngl:time` provides `time.date`, `time.time` and `time.datetime`, which are *string-representable*: each converts to and from `string`, so a validated string literal is a valid value (`var d time.date = "2024-01-15"`).

`time.duration` and `ui.measurement` are unit types, not string-representable ones: their values are written as unit literals (`5s`, `12px`), and a string is not a duration.

### Collections

`list[T]` is an ordered, typed collection, and `map[K, V]` a keyed one:

<!-- SNGL-component -->

```sngl
var names list[string] = []
var scores = [100, 95, 87]
var ages map[string, int] = {"ada"=36, "alan"=41}
```

### Optional types

`option[T]` wraps a value of type `T` that may be null. `null` is the default value for option types and is **only** valid for option types (not bare structs or primitives):

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
-->

```sngl
var name option[string]
var count option[int] = 5
var todo option[Todo] = null
```

Check for presence with `== null` / `!= null`. Concrete values of `T` are implicitly assignable to `option[T]`.

### Structs

Structs are value types. They cannot be null. Fields have zero-value defaults when not specified:

```sngl
struct Todo {
    text string = ""
    done bool = false
}
```

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
-->

```sngl
var todo Todo
var todo2 = Todo{text="Buy eggs", done=false}
```

Accessing and mutating fields uses dot notation: `todo.text`, `todo.done = true`.

### Enums

Named enums declare a fixed set of members:

```sngl
enum Status { active, inactive, pending }
```

Inline enums skip the top-level declaration when you need a one-off constraint:

<!-- SNGL-component -->

```sngl
var mode enum { light, dark } = light
```

A member is written bare where the expected type makes it unambiguous, and qualified as `Status.active` otherwise. A string is not an enum value: `= "light"` is a type error.

### Unit types

Units declare named suffixes with optional conversion factors. The standard library declares the two you will use most, `time.duration` and `ui.measurement`:

<!-- SNGL-nocheck -->

```sngl
unit duration { ms int, s = 1000ms, m = 60s, h = 60m }
unit measurement { px, em, rem = 16em, vw, vh, pct }
```

Same-base additions normalize automatically (`1s + 500ms` becomes `1500ms`). Different-base additions produce compound values (`16px + 2em`). Scalar multiplication and division work as expected (`3px * 2` is `6px`).

A base may name the type it counts in, and is a `float` where it names none. `duration` counts whole milliseconds, so `1.5s` is `1500ms`, `1.5ms` is an error, a quotient truncates (`1s / 7` is `142ms`), and it is scaled by an `int` only. Name a sized type where the width matters: `unit bytes { b uint64, kb = 1024b }` counts past 2^53 on every target, which an `int` does not. For a fraction of one, multiply before dividing: `d * 3 / 2` rather than `d * 1.5`.

### Type inference

Types are inferred from initializers. Explicit types are needed when the initializer is ambiguous or absent:

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
enum Status { active, inactive, pending }
-->

```sngl
var count = 0
var name = "World"
var bg = #ff0000
var timeout time.duration = 5s
var todos list[Todo] = []
var status Status = active
```

The rule: if the right side is an empty list, a zero-value struct, a bare enum member, or a unit literal, annotate the type so it resolves. A suffix belongs to the unit that declares it, and the annotation is what says which unit `5s` means. Otherwise, let inference do its job.

### Function types

Function types use `func(ParamTypes) ReturnType` syntax. Omit the return type for void:

<!-- SNGL-component -->

```sngl
var handler func() = null
var transform func(string) string = null
var callback func(string) int = null
```

`null` here is a function that does nothing, so calling one is always safe and comparing one with `null` is an error. Declare `option[func()]` where the program must ask whether there is one. Two functions are not compared either, nor two structs or lists holding them: compare a name or an id kept beside the function.

## Type Conversions

### Explicit conversions

`int(x)`, `float(x)`, and `bool(x)` are the cast forms, and they accept **primitive operands only** — struct, func, component, list and option values are rejected. `string(x)` is not a cast: it is `x.format()`, the same text `"{x}"` holds, so it works for any type that declares `format` and passes it no options.

<!-- SNGL-component -->

```sngl
func _a() => string(42)
func _b() => string(3.14)
func _c() => string(true)
func _d() => int.parse("42").or(0)
func _e() => int(3.14)
func _f() => float(42)
func _g() => float.parse("3.14").or(0.0)
```

Allow-lists per target:

| Target  | Accepts                                            |
|---------|----------------------------------------------------|
| `int`   | `int`, `float`, `bool`, `enum`, single-base `unit` |
| `float` | `int`, `float`, `bool`, `enum`, single-base `unit` |
| `bool`  | `bool`                                             |

A string is parsed, not cast: `int.parse(s)` and `float.parse(s)` answer `null` where `s` writes no number, and `.or(0)` gives the default. Text a user typed is read this way, since no cast can say what `"abc"` is as a number.

A cast of a unit reads its magnitude in the unit's base: `int(1500ms)` is `1500`. A multi-base unit such as `measurement` has no single number, so `int(m)` is refused; read one base with `m.px` instead.

### Implicit conversions

Narrow list — most type changes are rejected and require an explicit cast.

| From              | To            | When                                                        |
|-------------------|---------------|-------------------------------------------------------------|
| `int`             | `float`       | Anywhere a `float` is expected (auto-promotion)             |
| `int` literal `0` | any unit type | Typed zero: `var t time.duration = 0`                       |
| `string`          | string-repr.  | Assignment: `var d time.date = "2024-01-15"` (validated)    |
| string-repr.      | `string`      | Assignment: `var s string = myDate`                         |
| `T`               | `option[T]`   | Assignment: `var x option[int] = 5`                         |
| `null`            | `option[T]`   | Assignment: `var x option[int] = null`                      |
| `null`            | `func(...)`   | Assignment; calling it yields the return type's zero value  |
| `func() T`        | `T`           | A zero-arg function passed as an argument, prop or `{expr}` |

`float` → `int` is **not** implicit — write `int(x)` to discard the fractional part. Non-zero `int` → unit is **not** implicit — use unit literals (`5s`) or multiply (`n * 1s`).

### Disallowed conversions

These are compile errors:

| Conversion                                   | Error                                            |
|----------------------------------------------|--------------------------------------------------|
| `null` → struct                              | `cannot initialize T with null`                  |
| struct → `int()` / `float()` / `bool()`      | `cannot convert` — define a method instead       |
| `string()` of a type without `format`        | `cannot format` — declare `format`               |
| list/option → `int()` / `float()` / `bool()` | `cannot convert` — define a method instead       |
| func/component → cast                        | `cannot convert` — define a method instead       |
| non-zero `int` → unit                        | `cannot initialize` / `cannot pass`              |
| string → enum                                | `cannot initialize` — write the member           |
| wrong type → component param                 | `does not match`                                 |
| bad string literal → string-repr. type       | format-specific error (e.g. invalid date, color) |

### String interpolation

Each `{expr}` field is the string its value's `format` method writes, and arguments after a comma are that method's: `{x, a, b}` is `x.format(a, b)`, checked like any call, so named arguments and defaults work. `int` takes `base`, `width` and `pad`; `float` takes `places`; a list joins its elements' formats with `sep` (`, `, no brackets) and an option writes its value's or `none` (empty), and any named argument either does not declare goes to the element: `{prices, sep=" / ", places=2}`. An enum without payloads and a unit format by name and magnitude unless they declare their own; every other builtin type has no options. A zero-arg function is called first, and `string(x)` is the same call as `"{x}"`. For any other type — struct, component, etc. — declare `format`; a type without one is a compile error:

<!-- SNGL-component -->

```sngl
struct Point {
    x int = 0
    y int = 0
}
func Point.format(p Point, sep string = ",") => "({p.x}{sep}{p.y})"
var count = 255
var ratio = 0.4567
var origin = Point{x=0, y=0}
func label() => "count={count, base=16, width=4, pad="0"}, ratio={ratio, places=2}, origin={origin, sep="; "}"
```

Removing `Point.format` makes the `{origin}` interpolation a compile error, not a silent `{...}` render.

A type that builds its text a piece at a time can also declare `appendFormat`, which puts the same text on the end of a builder. A string with such a field is then written with one builder instead of a `+` chain, and the field appends straight onto it:

<!-- SNGL-component -->

```sngl
struct Path {
    parts list[string] = []
}
func Path.format(p Path) => p.parts.format("/")
func Path.appendFormat(p Path, out ref[builder]) {
    for var i, part = p.parts {
        if i > 0 {
            out.add("/")
        }
        out.add(part)
    }
}
var path = Path{parts=["usr", "lib"]}
func where() => "at /{path}"
```

Declare `format` always; `appendFormat` is optional, and takes `format`'s parameters after the builder.

Interpolation is `{expr}`. A `$` before the brace is a literal dollar sign, not part of the syntax.

## State

### var -- mutable reactive state

`var` declares mutable state that triggers UI updates when changed. Group related vars:

<!-- SNGL-component -->

```sngl
var (
    count = 0
    name = "World"
    active = true
)
```

### Where state lives

Declare state in the window or component that uses it. A `var` in a component body belongs to each instance of that component; a `var` in a window body is scoped to that window's body and stored by what holds the window -- the package, or the component that renders it. That keeps each piece of state next to the only code that reads and writes it, and a component that owns its state is one you can test on its own.

A top-level `var` is package state, and its meaning depends on the target: on a target whose windows share one process (Bubbletea, Fyne, GTK4) every window reads the same cell, while on `html` each page is a separate document with its own copy. Reach for it when that sharing is really what you want, not as the default place to put things.

When a parent and child both need a value, keep it in the parent and hand it down -- as a prop to read it, or through a bidirectional binding (see below) to let the child change it.

### const -- compile-time values

`const` declares immutable values evaluated at compile time. Use them for configuration and magic numbers:

<!-- SNGL-component -->

```sngl
const (
    MAX_ITEMS = 100
    DEFAULT_NAME = "unnamed"
    RATIO float = 1.5
)
const SINGLE = 42
```

Constants cannot reference `var` values. For `pi` and `tau`, import `sngl:math` rather than declaring your own.

### Derived state with zero-arg functions

Zero-arg functions serve as derived state -- they re-evaluate when what they read changes, and they are read-only:

<!-- SNGL-component -->

```sngl
var count = 0
func doubled() => count * 2
func label() => "Count: {count}"
```

Zero-arg functions are auto-invoked when referenced without `()`: `ui.text(value=label)` calls `label()` implicitly.

### Reacting to a change

An `effect` keyed on a value reports each write to what `on` reads. `@update` runs after the handler that wrote it, once however many writes it made, and is handed the value as it now is:

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
func saveTodos(items list[Todo]) {}
-->

```sngl
var todos list[Todo] = []
effect(on=todos, @update(t) {
    saveTodos(t)
})
```

A write is a write wherever it lands: a push, a field of an element written through `for var &todo = todos`, a replacement of the whole list. `@update` does not run when the effect mounts -- the value it would be handed is the one the program started with.

A list says how it changed, too: `@insert(at, item)`, `@set(at, item)`, `@remove(at, item)` and `@clear` each run for their own change, in the order the changes were made and before `@update`. A write none of them describes -- a replacement, or a change the effect has no handler for -- reaches `@update`, so an effect handling every change event and `@update` sees every write exactly once:

<!-- SNGL-component
func send(at int, item string) {}
func resync(xs list[string]) {}
-->

```sngl
var lines list[string] = []
effect(
    on = lines,
    @insert(at, item) { send(at, item) },
    @update(xs) { resync(xs) },
)
```

Prefer derived state to an effect wherever the answer is a function of other state: a zero-arg function cannot fall out of date, while a handler copying one var into another can. Keep `@update` for side effects -- saving, logging, starting a request.

### Gotchas

Structs cannot be null (`var todo Todo = null` is a compile error; use `var todo Todo` or `var todo option[Todo] = null` for nullable). Empty lists need an explicit type (`var items list[string] = []`) because the compiler cannot infer `T` from `[]`.

A view body describes a tree; nothing runs it top to bottom. An assignment written directly in one is a compile error -- put it in a handler, a function, or an effect's `@mount`.

## Functions

### Expression form

For single-expression functions, the body follows the parameter list directly:

```sngl
func add(a int, b int) => a + b
func greet(name string) => "Hello, {name}!"
```

An expression-bodied function cannot carry a return type annotation; its type is always inferred.

### Block form

For multi-step logic, use a body with `return`, and annotate the return type:

```sngl
func clamp(val int, lo int, hi int) int {
    var clamped = val < lo ? lo : val
    var result = clamped > hi ? hi : clamped
    return result
}
```

There is no `->` form: `func f() -> int` does not parse.

### Action functions

A function with no return value is an action. It can mutate the state in scope where it is declared, and is typically called from event handlers:

<!-- SNGL-component -->

```sngl
var count = 0
func reset() {
    count = 0
}
func increment(n int) {
    count += n
}
```

Declare an action where its state lives: inside the component or window whose vars it writes, or at the top level when it writes package state.

The two kinds are kept apart: a function that returns a value may not write state, directly or through an action it calls. Where you want both, write an action and read the state after it:

<!-- SNGL-component -->

```sngl
var last = 0
var ids list[int] = []
func issue() {
    last += 1
}
func add() {
    issue()
    ids.push(last)
}
```

What a function builds is its own to write, so a function may fill a local list and return it.

`#[macro.untracked]` is the way out, and it goes on one of two things. On a var, it says the var is bookkeeping no view follows: a cache, a counter that hands out ids, a handle kept for later. Any function may write it, and a write redraws nothing, so keep what a view shows in an ordinary var. On a function, it lets the function answer a value and write state that does redraw, which is what a host callback such as `onKeyUp` needs:

<!-- SNGL-component -->

```sngl
#[macro.untracked]
var issued = 0
func next() int {
    issued += 1
    return issued
}
```

Prefer the mark on the var. A marked function's writes land where the target evaluates the call, so call one in a statement of its own and never as an index beside what it writes.

### Type methods

Attach a function to a type with a dotted name. The first parameter is the receiver:

```sngl
func int.double(x int) => x * 2
func string.shout(s string) => "{s}!"
```

Call with either syntax:

<!-- SNGL-component
func int.double(x int) => x * 2
func string.shout(s string) => "{s}!"
-->

```sngl
func _a() => int.double(5)
func _b() => 5.double()
func _c() => "hello".shout()
```

A struct's methods may also be written inside its body, where the receiver is `this`:

```sngl
struct Point {
    x int = 0
    y int = 0
    func sum() => this.x + this.y
}
```

Type methods work on primitives (`int`, `float`, `string`, `bool`, `color`, `list`) and user-defined structs.

### Generic functions

Generic collection functions are declared as methods on the receiver, so the
element type binds from the value they are called on:

<!-- SNGL-nocheck -->

```sngl
func list[T].push(this ref[list[T]], item T)
func list[T].reverse(this list[T]) list[T]
func list[T comparable].indexOf(this list[T], item T) int
func list[T].filter(this list[T], pred func(T) bool) list[T]
func list[T].map[U any](this list[T], fn func(T) U) list[U]
```

`push` writes the list it is called on, so its receiver is a `ref` and it is
called on a place: `xs.push(3)`, never `xs.reverse().push(3)`.

Type parameters are inferred at call sites, so you rarely write `[T]` when
calling a generic method. A method-level parameter such as `map`'s `U`
is inferred from the lambda's return type, and the lambda's own parameter type
is inferred from the receiver's element type:

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
-->

```sngl
var todos = [Todo{text="a", done=true}, Todo{text="b", done=false}]
func active() => todos.filter(func(t) => !t.done)
func labels() => todos.map(func(t) => t.text)
```

A generic declaration of your own names a constraint for each type parameter,
`any` when it says nothing about the type. A method restates its receiver's
parameters by name alone, since the type already constrains them:

```sngl
struct Pair[A any, B any] {
    first  A
    second B
}

func Pair[A, B].left(this Pair[A, B]) => this.first

func firstOr[T any](xs list[T], fallback T) T {
    if xs.length == 0 {
        return fallback
    }
    return xs[0]
}
```

Write the arguments where nothing else says them: a function whose type
parameter appears only in its result, called where nothing expects a type,
`var xs = empty[int]()`, or a literal of a generic struct, `Box[int]{value=3}`.
They go in brackets after the name, bind the leading parameters, and leave the
rest to inference.

When a generic body needs to read a field, say which: `fieldsOf` an anonymous
struct is any type with at least those fields, at those types, so a named
struct satisfies it as readily as a literal does.

<!-- SNGL-component
struct User { name string; age int = 0 }
-->

```sngl
func nameOf[T fieldsOf[struct {
    name string
}]](v T) => v.name

func names() => [nameOf(User{name="ann"}), nameOf({name="anon"})]
```

A field of a constraint may name another type parameter, and the argument's
own field is what binds it, so a function can say "a type whose `value` is
some T" and return that T:

```sngl
func valueOf[T any, U fieldsOf[struct {
    value T
}]](u U) => u.value
```

An anonymous struct in a signature may name a type parameter too, which is how
a function takes or returns a record of some `T` without declaring a generic
struct for it. The argument's field binds `T`, and the result is the same type
as an anonymous struct written with the bound type:

```sngl
func pairOf[T any](a T, b T) struct {
    first  T
    second T
} {
    return {first=a, second=b}
}

func firstOf[T any](p struct {
    first  T
    second T
}) => p.first
```

`[T anyStruct]` takes any struct and says nothing about its fields, which is
what a function handing its argument to something that reads fields by name
wants: `i18n.format` takes its arguments that way. A constraint's field takes
no default -- a constraint says what a type has, not what it starts with.

When it needs to call a method, `methodsOf` an anonymous struct of bodyless
functions asks for a method fitting each, whatever else the type is:

```sngl
func hex[T methodsOf[struct {
    const func format(base int) string
}]](v T) => v.format(16)
```

A constraint written more than once deserves a name. An alias gives it one,
as it gives a type one, with the keyword of what it names, and may take
parameters of its own:

```sngl
struct Formattable = methodsOf[struct {
    const func format() string
}]

struct Keyed[K any] = fieldsOf[struct {
    key K
}]

func show[T Formattable](v T) => "<{v}>"

func keyOf[K any, T Keyed[K]](v T) => v.key
```

`any` is only a constraint: `var x any` is an error, since every value has a
type you can name. Nor is the constraint optional: a bracket
holding a bare name after a declaration's name is the target an override is
for, so `func firstOr[T]` is an override for a target called `T`, and the
error says to write `T any`.

### Lambdas

Inline functions for filtering and mapping. A lambda is written `func(x) => expr`. The `func` keyword is required -- a bare `(x) => expr` does not parse --
but the parameter type is inferred from the function type the position
expects, so `filter` binds `t` to the list's element type, as in the example
above.

A declared function type is a position like any other, so the same inference
applies when a lambda is assigned to one. Write the parameter type explicitly
where there is nothing to infer from, or where it reads better:

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
-->

```sngl
var byDone func(t Todo) bool = func(t) => t.done
var isEmpty = func(s string) => s == ""
```

## Components

### Declaration

A component groups params, state, functions, and visual nodes. Its return position names the family it belongs to -- `ui.node` for a widget:

```sngl
import ui "sngl:ui"

component Counter(label = "", start = 0) ui.node {
    var count = start
    ui.hbox {
        ui.text(value="{label}: {count}")
        ui.button(text="+", @click { count += 1 })
    }
}

ui.app {
    Counter(label="Clicks", start=10)
}
```

A component renders only where something instantiates it: in a window, or in another component that is.

### Params

Params are the component's public API. They are declared in parentheses after the component name and accept values from parent components:

```sngl
import ui "sngl:ui"

component MyWidget(label = "default", count int, size enum { small, medium, large } = medium) ui.node {
    ui.text(value=label)
}
```

A param without a default is required: every call site has to pass it. Parents pass params as named arguments:

<!-- SNGL-component
component Counter(label = "", start = 0) ui.node { ui.text(value=label) }
-->

```sngl
Counter(label="Clicks", start=10)
Counter()
```

Imported components are qualified by their package's alias (e.g., `widgets.Counter(label="Imported")`).

### Slots

A component that wraps content declares a slot: a parameter whose type is a component type. `...component ui.node` is the rest slot, which receives the children written bare at the call site; name it for what it holds:

```sngl
import ui "sngl:ui"

component Card(title string, content ...component ui.node) ui.node {
    ui.vbox(style={gap=8px, padding=12px}) {
        ui.text(value=title, style={fontWeight=bold})
        content
    }
}

ui.app {
    Card(title="Settings") {
        ui.text(value="Dark mode")
        ui.text(value="Notifications")
    }
}
```

A named slot is populated by name with a nested `component`. Its type says how often the body inserts it: bare is exactly once, `option[…]` at most once, `list[…]` any number of times -- and a node in the population reads the same way through the node it fills. A slot may also hand its population arguments, declared in its parameter list and bound by position:

```sngl
import ui "sngl:ui"

component Panel(title string, header option[component ui.node], content ...component ui.node) ui.node {
    ui.vbox {
        header
        ui.text(value=title)
        content
    }
}

component Rows(items list[string], row list[component(item string, index int) ui.node]) ui.node {
    ui.vbox {
        for var i, item = items {
            row(item, i)
        }
    }
}

ui.app {
    Panel(title="Account") {
        component header {
            ui.text(value="Signed in")
        }
        ui.text(value="Body")
    }
    Rows(items=["a", "b"]) {
        component row(item, i) {
            ui.text(value="{i}: {item}")
        }
    }
}
```

There is no `slot` keyword and no magic `children` name: a slot is an ordinary parameter, and the whole of a component's API is its parameter list.

### Stdlib components

`sngl:ui` provides layout (`vbox`, `hbox`, `stack`, `scroll`, `spacer`, `divider`, `splitview`, `card`), input (`button`, `iconButton`, `input`, `textarea`, `checkbox`, `radio`, `toggle`, `slider`, `select`, `datepicker`), display (`text`, `image`, `badge`, `chip`, `avatar`, `progress`, `spinner`, `table`, `tree`), navigation (`link`, `tabs`, `menu`, `menubar`, `toolbar`), and overlay (`modal`, `drawer`, `tooltip`, `popover`) components. Drawing lives in `sngl:ui/draw` and rich text in `sngl:ui/markup`. `sngl doc sngl:ui` lists every component with its props and events.

## Visual Nodes

### Syntax

Visual nodes are component instances rendered as UI elements:

<!-- SNGL-component -->

```sngl
ui.text(value="hello", style={fontSize=24px})
```

Both `()` and `{}` are optional:

<!-- SNGL-component -->

```sngl
ui.spacer
ui.text(value="Hello")
ui.vbox { ui.text(value="Hi") }
```

### Params

Params are typed values defined by the component's declaration. The compiler validates param names and types:

<!-- SNGL-component
var count = 0
var name = ""
-->

```sngl
ui.button(text="Submit", disabled=count <= 0)
ui.input(value=name, placeholder="Enter name", type=email)
ui.image(alt="Profile", fit=cover) {
    ui.remote(url="https://example.com/photo.png")
}
```

### Events

Events use the `@` prefix and contain mutation statements:

<!-- SNGL-component -->

```sngl
var count = 0
var name = ""
ui.button(text="+", @click { count += 1 })
ui.input(value=name, @input(text) { name = text })
```

A handler body may hold several statements, one per line:

<!-- SNGL-component
struct Todo { text string = ""; done bool = false }
-->

```sngl
var (
    newTodo = ""
    todos list[Todo] = []
)
ui.button(text="Add", @click {
    todos.push(Todo{text=newTodo, done=false})
    newTodo = ""
})
```

Available events depend on the component (check its declaration with `sngl doc`). An event is declared as the function it calls -- `input func(value string) = null` -- and a handler names the ones it reads, by position: `@input(text) { ... text }`. There is no ambient `event` identifier.

### Two-way bindings

Input components like `input` and `checkbox` support **two-way bindings**: hand the prop a reference to a variable, `&name`, and what the component writes lands in the variable without a manually written event handler.

Instead of manually wiring an event:

<!-- SNGL-component -->

```sngl
var name = ""
ui.input(value=name, @input(text) { name = text })
```

Bind it:

<!-- SNGL-component -->

```sngl
var name = ""
ui.input(value=&name)
```

Your own components do the same with a `ref` parameter. In the body, `*count` is the value, read or written, and a field, a method and an interpolation go through the reference without the `*`:

```sngl
import ui "sngl:ui"

component Stepper(count ref[int] = 0) ui.node {
    ui.button(text="+", @click { *count += 1 })
    ui.text(value="{count}")
}

ui.app {
    var steps = 0
    Stepper(count=&steps)
    ui.text(value="Steps: {steps}")
}
```

When the child assigns `*count += 1`, the parent variable `steps` updates. A component hands its own reference on by name, `Stepper(count=count)`.

A `ref` parameter with no default is required. A two-way prop the caller leaves unbound is state of the instance, as if the component had declared a `var` for it. An unbound checkbox keeps what it is clicked to. A plain value is only where that state starts: after `ui.checkbox(checked=done)`, a later write to `done` does not reach the box, so bind it with `checked=&done` when it should. Read the state off the node's `#id`, where it is a reference too:

<!-- SNGL-component -->

```sngl
ui.checkbox #remember(label="Remember me")
ui.text(value=*remember.checked ? "remembered" : "forgotten")
```

A `const` component keeps no state of its own, so a two-way prop of one must be bound.

### Inline styles

Apply styles directly on any node:

<!-- SNGL-component -->

```sngl
ui.vbox(style={padding=16px, gap=12px})
ui.text(value="hello", style={color=#007700, fontSize=24px, fontWeight=bold})
```

### Conditional rendering

Use `if`, with `else` and `else if` as you would expect:

<!-- SNGL-component -->

```sngl
var count = 0
if count == 0 {
    ui.text(value="Empty", style={color=#777777})
} else if count > 10 {
    ui.text(value="Full", style={color=#CC0000})
} else {
    ui.text(value="{count} items")
}
```

A map or anonymous-struct literal in an `if` or `for` head has to be parenthesized, because the brace after the head opens the body.

### Matching

When the branches test one value against constants, `match` says so once.
Where a statement goes, each arm is a block; where a value goes, each arm is
`=> value`:

<!-- SNGL-component
enum Status { active, inactive, pending }
-->

```sngl
var status Status = Status.pending

match status {
    active { ui.text(value="Running") }
    inactive, pending { ui.text(value="Stopped") }
}

ui.text(value=match status {
    active => "on"
    else => "off"
})
```

A match must cover every case: each member of an enum, both values of a
`bool`, `null` for an option. Anything else needs an `else`, and so does a
headless `match { cond => … }`, whose arms are conditions tested in order.

**Write `else` when a match should keep compiling as the enum grows.** Listing
every member, and nothing else, makes a new member an error at every match
that does not handle it, which is what you want inside the package that owns
the enum. A match over an enum another package owns -- or one you publish for
others to extend -- reads better with an `else`, for the reason a struct
literal names its fields: the declaration can grow without breaking the code
that uses it.

### Iteration

`for var x = xs` walks a list; `for var i, x = xs` also binds the index, which always comes first:

<!-- SNGL-component
struct Todo { id int = 0; text string = "" }
-->

```sngl
var items = ["a", "b", "c"]
var todos = [Todo{id=1, text="Write docs"}, Todo{id=2, text="Fix bug"}]
for var item = items {
    ui.text(value=item)
}
for var idx, todo = todos {
    ui.text(value="{idx}: {todo.text}")
}
```

Each copy of a loop's body keeps its state and its effects for as long as the
list holds its element. A string, a number or an enum is its own element;
a struct says what makes it the same element by declaring `key`, which a loop
over it then reads:

```sngl
struct Todo {
    id   int
    text string

    const func key() => id
}
```

Key by something that belongs to the element, like an id. A struct with no
`key` is matched by position, as is an element bound with `&`, whose copy a
write would otherwise make another: a row inserted ahead of the others hands
each of them the state of the row before it.

`var` is what makes the head a declaration. Without it the loop binds nothing
and what follows `for` is the iterable itself, which is the form to reach for
when the body never names the element:

<!-- SNGL-component -->

```sngl
import ui "sngl:ui"
import seq "sngl:seq"
for seq.count(3) {
    ui.text(value="•")
}
```

A map is walked with `for var k, v = m`, but only in imperative code -- a function, handler or timer. A map has no defined order, so in a view body two renders could lay the same map out differently; build a list from it in a handler and loop over that.

### Counting loops

There is nothing to iterate when the numbers are the point, so `sngl:seq`
produces them: `count(n)` runs a loop n times, `range(start, end)` counts
between two bounds, and `step(start, end, by)` counts by something other than
one — negative to count down. The end bound is exclusive in all three.

<!-- SNGL-component -->

```sngl
import ui "sngl:ui"
import seq "sngl:seq"
var n = 4
for var i = seq.range(1, n) {
    ui.text(value="row {i}")
}
for var d = seq.step(10, 0, -2) {
    ui.text(value="{d}")
}
```

A sequence written directly in a loop head becomes the host's own counting
loop. Assigned to a variable or passed to a function it is an ordinary
`iter[int]` — a sequence the loop pulls from, not a list of numbers — so
neither spelling allocates one. Reach for `sngl:seq` rather than building a
list of numbers to loop over.

### Loops that walk nothing

The loops above work in a view body, where a loop says how many copies of
its body the tree holds. In a function, a handler or a timer there is no tree,
and two more forms are available: a condition to test before each iteration,
and no head at all.

<!-- SNGL-component -->

```sngl
func firstMultiple(of int, atLeast int) int {
    var i = of
    for {
        if i >= atLeast {
            break
        }
        i = i + of
    }
    return i
}

func countDigits(n int) int {
    var left = n
    var digits = 0
    for left > 0 {
        left = left / 10
        digits = digits + 1
    }
    return digits
}
ui.text(value="{firstMultiple(3, 10)} in {countDigits(120)} digits")
```

`break` ends the innermost loop and `continue` ends the current iteration of
it. A `for { }` with *no* break never falls out of the bottom, so a function
can end inside one — `for { … return … }` is a complete body on its own.
`firstMultiple` breaks, so the `return i` after its loop is reached, and
required.

Neither form declares a variable — there is no element to bind — and neither
may be written in a view body, where a loop says how many copies of its body
the tree holds and a condition cannot say that. Nor may `break` or `continue`:
a view body's loop is a template stamped once per element, not a statement
stream.

### for...else

The `else` block renders when the list is empty. It works with both `for var item = list` and `for var index, item = list`:

<!-- SNGL-component -->

```sngl
var items list[string] = []
for var item = items {
    ui.text(value=item)
} else {
    ui.text(value="No items yet")
}
```

Generally the `else` runs when **the body never ran**, which is what "the list
was empty" is a case of. A condition loop reads the same way — its `else` runs
when the condition was false the first time it was asked — and a `break` never
triggers it, since a loop cannot break out of a body that never ran.
`for { } else { }` is an error: the body always runs, so the block would be
unreachable.

In a view body the loop's head has to be something whose emptiness can be
asked without consuming it -- a list or a `sngl:seq` range -- and that can be
evaluated twice, since the view asks whether it is empty before walking it.

### Element refs

Tag a node with `#id` to name it. A test reads its props and fires its events through that name (see Testing):

<!-- SNGL-component -->

```sngl
var count = 0
ui.button #inc(text="+", @click { count += 1 })
ui.text #display(value="Count: {count}")
```

A ref names the node, not a cell. A prop is what the tree says it is for as long as the node is rendered, so assigning to one (`display.value = "…"`) is a compile error: change the state the prop reads instead. A node also may not read its own `#id` in its own arguments.

## Events and Mutations

### Assignment operators

`=`, `+=`, `-=`, `*=`, `/=`, `%=` work on vars and struct fields:

<!-- SNGL-component -->

```sngl
var count = 0
var label = ""
ui.button(text="+5", @click { count += 5 })
ui.button(text="tag", @click { label += " tagged" })
```

### Toggle

`!!` flips a boolean in place:

<!-- SNGL-component -->

```sngl
var active = true
ui.button(text="Toggle", @click { active!! })
```

### List mutations

`push`, `insert`, `remove`, `clear`, `sort` and `sortBy` change a list in place, and so does assigning through an index; observers are notified as they would be for any assignment. `filter`, `map`, `reverse` and `slice` return a new list and leave the receiver alone:

<!-- SNGL-component -->

```sngl
var items = [1, 2, 3]
ui.button(text="Add", @click { items.push(4) })
ui.button(text="Remove first", @click { items.remove(0) })
ui.button(text="Evens", @click { items = items.filter(func(x) => x % 2 == 0) })
ui.button(text="Sort", @click { items.sort() })
ui.button(text="Largest first", @click { items.sortBy(func(a, b) => a > b) })
```

`push` returns nothing, so `items = items.push(4)` is an error rather than a second way to say the same thing.

`sort()` orders by `<`, so only a list of numbers, strings or a single-base unit has it; any other list, a list of structs, says how with `sortBy`, whose function is true where its first argument goes ahead of its second: `moves.sortBy(func(a, b) => a.level < b.level)`. Both are stable, so moves of one level keep the order they came in.

### Component events

A component notifies its parent through an event. An event is a
`func` parameter with no result, `= null` where a caller may leave it out:
`save func() = null` passes nothing, `moved func(x int, y int) = null` two
values. Firing it is an ordinary call, which does nothing where nobody handles
it. The handler binds what is passed by position, `@moved(x, y) { … }`, and a
component that wraps another hands its own event on by name,
`ui.input(change=change)`:

```sngl
import ui "sngl:ui"

component SaveButton(label = "Save", save func() = null) ui.node {
    ui.button(text=label, @click { save() })
}

ui.app {
    var status = ""
    SaveButton(@save { status = "saved" })
    ui.text(value=status)
}
```

### Gotchas

Mutations belong in event handlers, action functions, timer ticks and effect handlers. A view body, a prop expression and a derived-state function describe what is rendered and should only read.

## Lifetimes

### Timers

`time.timer` fires `@tick` every `interval` while `enabled` is true. It is a node, placed in the body whose state it drives, and it renders nothing:

```sngl
import ui "sngl:ui"
import time "sngl:time"

ui.app {
    var (
        progress float = 0
        running = true
    )
    time.timer(interval=100ms, enabled=running, @tick {
        progress += 0.1
    })
    ui.text(value=string(progress))
    ui.button(text="Stop", @click { running = false })
}
```

Toggling `enabled` is the idiomatic way to start and stop a timer; `enabled` defaults to `true`. The timer is cleaned up when the body it sits in leaves the tree, so a timer inside an `if` runs only while that branch is shown.

### Effects

`effect` brackets a lifetime: `@mount` runs when the node enters the tree and `@unmount` when it leaves. Use it for anything the program has to set up and later give back -- a subscription, a request, a host resource. `on` keys the effect: when its value changes, the old lifetime ends and a new one begins, and each handler receives the value its own lifetime was keyed on:

```sngl
import ui "sngl:ui"

component Room(name string) ui.node {
    var log list[string] = []
    effect(on=name, @mount(r) { log.push("join {r}") }, @unmount(r) { log.push("leave {r}") })
    ui.text(value=log.format(", "))
}

ui.app {
    var room = "lobby"
    ui.input(value=&room)
    Room(name=room)
}
```

What a handler reads does not subscribe it: an effect runs again only when `on` changes. If it should restart when some value changes, put that value in `on`.

An effect that should run on every write rather than when its key changes handles `@update` (see Reacting to a change). A key that does not compare -- a list, a struct holding one -- may only report: `@mount` and `@unmount` need a key that says when it is a different one.

### Error boundaries

`boundary` catches an error raised beneath it. `@error` reports it, and a `failed` slot replaces the content from then on; a boundary needs at least one of the two:

```sngl
import ui "sngl:ui"

ui.app {
    var message = ""
    boundary(@error(e) { message = e.message }) {
        ui.button(text="Fail", @click { error.raise("boom", "demo") })
    }
    ui.text(value=message)
}
```

### Contexts

A `context` supplies a value to everything beneath a point in the tree without threading it through every prop. `component var name = default` declares one, and `name(value) { ... }` overrides it for a subtree:

```sngl
import ui "sngl:ui"

component var theme = "light"

component Badge ui.node {
    ui.text(value="theme: {theme}")
}

ui.app {
    Badge()
    theme("dark") {
        Badge()
    }
}
```

### Owned values

Most values are copied and forgotten. A few are something the program got from the host and has to give back -- a file descriptor, a C string handed to cairo, a decoded picture, a handle a native library keeps a pointer to. Mark the struct that stands for one `#[macro.owned(release)]`, naming the function that gives it back, and the compiler releases every value of the type the program makes:

```sngl
import macro "sngl:macro"
import ui "sngl:ui"

#[macro.owned(close)]
struct File {
    fd int
}

func open(path string) => File{fd=path.length}

func close(f File) {
}

func size(f File) => f.fd * 10

ui.app {
    ui.text(value="{size(open("/etc/hosts"))}")
}
```

`open` makes a `File` that `size` only reads, so it is released once the statement is done, whether it completed, returned or raised. Nothing in the program says so, and nothing has to.

**Declare `#[owned]` on the type, once.** An owned value is tracked wherever a copy of it goes, and a copy is the same value: releasing either releases both. The mark is for a value something outside the program holds a reference to and will not reclaim on its own, and not for a value that is merely expensive -- a large list is garbage like any other. A `string` handed to a `#[c.native]` function is already covered: it crosses as a `c.str` from `sngl:language/c`, which is owned, and is freed after the call.

**Name a retain only where the host counts.** A GObject, a texture, gtk4's `Picture` -- anything with a `ref` beside its `unref` -- names it, `#[macro.owned(unref, retain=ref)]`, and a value of the type stored into a second var, a field or a list from a var that holds it is stored as a reference: the compiler writes the `ref`, and each holder's release is one `unref`. A file descriptor, a C string, a handle with one `close` has no retain, and should not be given one that pretends: a value of such a type belongs to the one var that made it, and a program that wants it in two places makes it twice. The interpreter counts the holders either way and reports a value some holder never released.

**Which lifetime a value gets is decided by where it is written.** The compiler picks the narrowest of four that holds it:

| Written as                                                                                                                        | Lifetime     | Released                                                |
|-----------------------------------------------------------------------------------------------------------------------------------|--------------|---------------------------------------------------------|
| an argument a function only reads, a receiver, a field read, a discarded result                                                   | statement    | after the statement, before a `return`, when it raises  |
| a component's or view block's `var`, what its initializer borrows, an owned derived value, a `#[retains]` argument in a component | node         | on overwrite, when what it reads changes, at `@unmount` |
| an element of a list or a map, a struct's field, an option's value                                                                | its holder's | when replaced or removed, and with the holder           |
| a literal or `const func` call over constants, a package `var`                                                                    | application  | at teardown                                             |
| an argument to a `#[moves]` parameter                                                                                             | moved        | never -- the callee owns it now                         |

Aim for the statement lifetime. A value made and spent inside one statement is the easiest to see is right, and a canvas drawing text per frame is nothing but such statements. A value the next event needs goes in a `var` of the component, where overwriting it releases what it held and leaving the tree releases the last:

```sngl
import macro "sngl:macro"
import ui "sngl:ui"

#[macro.owned(close)]
struct File {
    fd int
}

func open(path string) => File{fd=path.length}

func close(f File) {
}

component Editor ui.node {
    var path = "notes.txt"
    var current = open(path)

    ui.input(value=&path)
    ui.button(text="Open", @click { current = open(path) })
    ui.text(value="fd {current.fd}")
}

ui.app {
    Editor()
}
```

Do not release such a var by hand: the compiler already does, and a second release is an error. The var holds the value it made -- initialize or assign it from `open`, not from another var, or both vars release the one value; a type with a retain is the exception, since the second var then holds a reference of its own.

A value computed from state is an owned derived value: a zero-arg function answering the owned type, made once per value of what it reads, remade when that is written, and the old one released after the new one exists. It is the shape for a picture decoded from a URL or a font face built from a name, where the program wants one decode per input rather than one per frame:

```sngl
import macro "sngl:macro"
import ui "sngl:ui"

#[macro.owned(free)]
struct Picture {
    width int
}

func decode(url string) => Picture{width=url.length}

func free(p Picture) {
}

component Thumb(url string) ui.node {
    func picture() => decode(url)

    ui.text(value="{picture.width}px")
}

ui.app {
    var url = "a.png"
    ui.input(value=&url)
    Thumb(url=url)
}
```

Writing `url` remakes `picture` once the write has settled; the render that follows the write still sees the old value, and nothing is ever read after its release.

A value built only from constants -- a literal of the type, or a `const func` over literals and package constants -- is made once when the application starts and released when it tears down, however many times the statement runs. A package `var` of the type lives the same way, released on overwrite and last at teardown. A function with no body that keeps a pointer to its argument says so with `#[macro.retains]`, and one that takes the argument with `#[macro.moves]`; a `gir:` import writes `moves` from the GIR's transfer annotations itself.

**The key limitation, and the shape that avoids it.** A derived value is remade when what it reads changes, so what it reads has to be able to say that it changed: a value compared the way an effect's `on` is. A function value, a list or a map cannot, and a derived value reading one is refused where it is written rather than remade and released on every render. Two shapes avoid it. Read the scalar that actually keys the value -- a selected id, a length, a name -- rather than the collection it comes from. Or make the value a `var` and write it from an effect keyed on the collection: a var's initializer runs once and may read anything, and each assignment releases what the var held:

```sngl
import macro "sngl:macro"
import ui "sngl:ui"

#[macro.owned(free)]
struct Sheet {
    rows int
}

func render(rows list[string]) => Sheet{rows=rows.length}

func free(s Sheet) {
}

component Grid ui.node {
    var rows list[string] = []
    var sheet = render(rows)

    effect(on=rows, @update(xs) { sheet = render(xs) })
    ui.button(text="Add", @click { rows.push("row") })
    ui.text(value="{sheet.rows} rows")
}

ui.app {
    Grid()
}
```

**Teardown for a host that outlives the GUI.** By default the application ends with its process. On gtk4 and fyne the host may take `@run(args, run)`, which hands the program its own start: the handler gets the command line and a `run` that presents the windows and runs the loop, and the process ends when the handler returns. A CLI that opens a window for part of its work and goes on afterwards is written that way:

```sngl
import go "sngl:language/go"
import gtk4 "sngl:platform/gtk4"
import ui "sngl:ui"

#[go.native("fmt", "fmt.Println")]
func println(s string)

go.main {
    gtk4.app(@run(args, run) {
        println("starting")
        run()
        println("windows closed")
    }) {
        ui.window(title="Pick") {
            ui.text(value="Choose a file")
        }
    }
}
```

When `run` returns, the tree has unmounted, so every `@unmount` has run and every node-lifetime value is released; timers have stopped; and every application-lifetime value is released. The code after `run()` holds nothing the windows made. There is one application per process: a second `run()` ends the process with an error naming the handler, so a program that wants the window again keeps it open. A test is an application too, torn down when the test function returns.

**State a host reads and writes.** A generated Go package is a program's own code, not an API: its names are the compiler's and change with it. What a host program may use, name with `#[go.export]`:

```sngl
import bubbletea "sngl:platform/bubbletea"
import go "sngl:language/go"
import ui "sngl:ui"

#[go.export("Draft")]
var draft = ""

go.library(package="editor") {
    bubbletea.program {
        ui.window {
            ui.input(value=&draft)
        }
    }
}
```

A var is exported as a getter and a setter, a func or a type under the name given, so the host writes `m := editor.New()`, `m.SetDraft("…")` before it starts the program and `m.Draft()` once it has ended. The setter is a write like any other: the input shows it and an effect keyed on it runs. Mark a struct the var holds as well, or the host cannot write its type. State the host has no business with stays unmarked, and moving it or renaming it breaks nothing.

**What is released twice.** Nothing the compiler reaches is held, so the shapes to avoid are the ones it releases twice: a var of a component or a package assigned another var's value, a var's value pushed into a list or stored in a field, and a function that answers its argument, since the caller takes the answer for a new value. For a type with a retain the first two are what the retain is for, and the third is written `=> ref(f)`. For one without, make the value where it is held: a second var calls `open` again, a list is pushed what `open` answers, and a function that would hand back a var's value hands back its fields instead. A `#[retains]` call no component encloses is refused outright; the specification's *Owned values* has the rules.

**Finding a leak.** The interpreter tracks every owned value, so `sngl test` is the leak checker: a test whose teardown finds a value still held fails naming where it was made, and a double release or a use after release fails where it happens, naming the allocation, the release and the use. A target's natives have no body the interpreter can run, so a binding leak-checks under the target's overrides with the natives stubbed:

```
sngl test --simulate gtk4 app.sngl
```

Every `#[c.native]` and `#[go.native]` call is stubbed: an owned result is a fresh value the tracker follows, a `#[moves]` argument is the native's from then on, and a `#[retains]` one may not be released while the lifetime that made the call lasts. The host paints a frame after every settle, so a draw routine that leaks per frame reports as one line with a count:

```
--- FAIL: Keeps/testKeeps (0.00s)
    leak: the Buf allocated at app.sngl:25:19 was never released, 2 times
```

Run it without a C toolchain; nothing is compiled. A widget is made, written and connected through the same calls its target declares, so a string handed to one is tracked like any other.

## Style

### Inline styles

All styles are applied via the `style` param, whose type is `ui.Style`:

<!-- SNGL-component -->

```sngl
ui.vbox(style={gap=12px, padding=16px})
ui.text(value="bold", style={fontWeight=bold, color=#007700, fontSize=24px})
ui.button(text="go", style={margin=4px, background=#ff0000, padding=8px})
```

Enum-typed properties take a member, written bare: `fontWeight=bold`, `fontStyle=italic`, `alignItems=center`. A string is not a member.

### Named styles

There is no `style` declaration and no `class` prop. A reusable style is a
`ui.Style` constant, applied through the same `style=` prop as an inline one:

```sngl
import ui "sngl:ui"

const primary ui.Style = ui.Style{color=#0000ff, fontWeight=bold, fontSize=16px}
const secondary ui.Style = ui.Style{color=#777777, fontStyle=italic}

ui.app {
    ui.vbox {
        ui.text(value="hello", style=primary)
        ui.text(value="world", style=secondary)
    }
}
```

### Colors

Hex literals accept three, four, six, or eight digits — `#fff`, `#fff8`, `#ff0000`, `#00000080` — where the short forms expand CSS-style by doubling each digit. Use `color.rgb()` and `color.rgba()` for dynamic construction. Access channels with `.r`, `.g`, `.b`, `.a`.

### Units in styles

Lengths are `ui.measurement` values: `12px`, `1.5em`, `2rem`. Write the unit; it is what makes a length mean the same thing on every target. An `em` is a font size: html's cascade where there is one, and the platform's base text size everywhere else.

### Gotchas

Style property names are camelCase: `fontSize`, `fontWeight`, `borderRadius`. Not `font-size`, not `font_size`.

## Testing

### Test functions

A test is a top-level function whose name starts with `test` and whose first parameter is a `test.Test`. A second parameter of a component type gets a fresh instance of that component, with its state reachable through the parameter:

```sngl
import ui "sngl:ui"
import test "sngl:test"

component Counter ui.node {
    var count = 0
    ui.button(text="+", @click { count += 1 })
    ui.text(value="Count: {count}")
}

ui.app {
    Counter()
}

func testStartsAtZero(t test.Test, c Counter) {
    t.assert(c.count == 0)
}

func testCountsUp(t test.Test, c Counter) {
    c.count += 1
    t.assert(c.count == 1)
}
```

Run them with `sngl test`; `--platform` picks the target the tests run on, and `--run` filters by name. This is one more reason to keep state in components: a component is the unit a test instantiates.

Each platform needs its own toolchain to test on, and one whose toolchain is missing reports its tests as skipped rather than failed:

| `--platform`         | Needs                                                                                            |
|----------------------|--------------------------------------------------------------------------------------------------|
| `none` (the default) | nothing: the tests run on the interpreter                                                        |
| `html`               | Chrome or Chromium on `PATH`, which the tests drive headless                                     |
| `bubbletea`, `fyne`  | Go, and for fyne cgo with its development headers                                                |
| `gtk4`               | a C compiler (or Go with cgo, under `--language go`), `pkg-config` and GTK 4's development files |
| `win32`              | MinGW-w64, and Wine off Windows                                                                  |
| `android`            | the Android SDK (`ANDROID_HOME`) and JDK 17–23: the tests run under Robolectric through Gradle   |

`--platform all` runs every one, and `--skip-platform` leaves some out. See [What Each Target Needs](/learn/installation.html#what-each-target-needs) for the packages to install.

### assert and must

`t.assert(condition)` records a failure and lets the test continue, so one run can report several. `t.must(condition)` stops the test on the spot -- use it when the statements after it would be meaningless if the condition failed.

### Element refs

Tag nodes with `#id`, then read props and fire events in tests:

<!-- SNGL-nocheck -->

```sngl
import ui "sngl:ui"
import test "sngl:test"

component Counter ui.node {
    var count = 0
    ui.button #inc(text="+", @click { count += 1 })
    ui.text #display(value="Count: {count}")
}

ui.app {
    Counter()
}

func testIncrements(t test.Test, c Counter) {
    c.inc.click()
    t.assert(c.count == 1)
    t.assert(c.display.value == "Count: 1")
}
```

Read props: `c.display.value`. Fire events: `c.inc.click()`. A ref inside a `for` becomes a list: `c.item[0].value`, `c.item[2].value`. A ref inside an `if` is `null` while the branch is hidden, so `t.assert(c.banner != null)` checks that it is shown.

### State isolation

Each test starts with fresh state. Mutations in one test do not leak to another.

### When the component mounts

The component a test takes mounts at the first statement that does not set it up. A `t.setContext` sets the value the mount reads, and a plain write of one of the component's props or vars, whose value reads neither the component nor the package's state, sets the value it starts from, as a call site would. Any other statement -- a read, a call, a `var`, an assertion -- mounts it first, on every target:

<!-- SNGL-nocheck -->

```sngl
func testShowsTheNameItWasGiven(t test.Test, c Greeting) {
    t.setContext(i18n.locale, "fr-FR")
    c.name = "Ada"
    t.assert(c.label.value == "Bonjour, Ada")
}
```

A test makes no request unless it says so: each fails, "no answer for" its url, until the test sets `http.answer`, to a function answering the requests it means to, or to `http.network` to reach the network:

<!-- SNGL-nocheck -->

```sngl
func greet(r http.Request) option[http.Response] {
    if r.url.endsWith("/hi") {
        return http.Response{status=200, headers={}, body="hello"}
    }
    return null
}

func testGreets(t test.Test, c Greeter) {
    t.setContext(http.answer, greet)
    t.assert(c.reply.value == "hello")
}
```

Nothing it renders, fetches or runs on mount has happened before that, so a page that asks for its data as it mounts asks once, with what the test set up. A test checking what a change does reads the starting state first, which mounts it, and then writes. A test that never needs the component still mounts it, at its end.

### Timers in tests

Time does not pass on its own in a test. `t.tick()` advances to the next timer deadline and fires what is due; a timer whose `enabled` is false does not fire:

```sngl
import ui "sngl:ui"
import time "sngl:time"
import test "sngl:test"

component Ticker ui.node {
    var (
        progress = 0
        running = true
    )
    time.timer(interval=100ms, enabled=running, @tick { progress += 1 })
    ui.text(value="{progress}")
}

ui.app {
    Ticker()
}

func testTicks(t test.Test, c Ticker) {
    t.tick()
    t.assert(c.progress == 1)
    c.running = false
    t.tick()
    t.assert(c.progress == 1)
}
```

`t.wait(predicate, timeoutMs)` advances simulated time until the predicate holds or the timeout passes.

### Subtests

`t.test(name, func(t test.Test, c Box) { ... })` runs a subtest on its own snapshot of the state. Its function takes the subtest's own `Test` and the component the enclosing test took, annotated as a lambda's parameters are when nothing else says their types. Changes in the subtest do not affect the enclosing test:

```sngl
import ui "sngl:ui"
import test "sngl:test"

component Box ui.node {
    var x = 0
    ui.text(value="{x}")
}

ui.app {
    Box()
}

func testNesting(t test.Test, c Box) {
    c.x = 1
    t.test("inner", func(t test.Test, c Box) {
        c.x = 5
        t.assert(c.x == 5)
    })
    t.assert(c.x == 1)
}
```

### Disabling tests

Prefix a declaration with `/-` to comment it out whole: `/- func testFlaky(t test.Test, c Box) { ... }`.

## Platform Targets

The roots a program writes (see File Structure) are what it builds: `sngl generate --platform bubbletea` builds a `ui.app` for a platform (`--language` picks the language when a platform supports more than one), and `--target tui` the root of that `#id`. Other commands: `sngl run` (compile and execute), `sngl build` (distributable artifact), `sngl test` (run all tests), `sngl preview` (live preview).

Each platform maps stdlib components to native widgets. Core components (`vbox`, `hbox`, `text`, `button`, `input`, `checkbox`) work everywhere. Overlay components (`modal`, `drawer`, `popover`) have varying support.

## Naming Conventions

| Category         | Convention                  | Examples                   |
|------------------|-----------------------------|----------------------------|
| Files            | `kebab-case.sngl`           | `todo-item.sngl`           |
| Components       | `PascalCase`                | `TodoItem`, `Counter`      |
| Variables/params | `camelCase`                 | `newTodo`, `isActive`      |
| Structs/enums    | `PascalCase`                | `Todo`, `Status`           |
| Style properties | `camelCase`                 | `fontSize`, `fontWeight`   |
| Events           | `@camelCase`                | `@click`, `@longPress`     |
| Constants        | `camelCase` or `UPPER_CASE` | `defaultName`, `MAX_ITEMS` |
| Import aliases   | last path segment           | `ui`, `time`, `draw`       |

The standard library's own components are lower camelCase (`ui.vbox`, `ui.datepicker`); the package qualifier keeps them apart from yours.

## Common Patterns

### Todo list

```sngl
import ui "sngl:ui"

struct Todo {
    id   int = 0
    text string = ""
    done bool = false

    const func key() => id
}

ui.app(title="Todos") {
    var (
        newTodo = ""
        nextId = 1
        todos list[Todo] = []
    )
    ui.vbox(style={padding=16px, gap=8px}) {
        ui.hbox(style={gap=8px}) {
            ui.input(value=&newTodo, placeholder="New todo")
            ui.button(text="Add", disabled=newTodo == "", @click {
                todos.push(Todo{id=nextId, text=newTodo})
                nextId += 1
                newTodo = ""
            })
        }
        for var idx, todo = todos {
            ui.hbox(style={gap=8px}) {
                ui.checkbox(checked=todo.done, @change { todos[idx].done!! })
                ui.text(value=todo.text)
                ui.button(text="x", @click { todos.remove(idx) })
            }
        } else {
            ui.text(value="Nothing to do")
        }
    }
}
```

### Form with validation

```sngl
import ui "sngl:ui"

ui.app {
    var email = ""
    func valid() => email.contains("@") && email.length > 3
    ui.vbox(style={padding=16px, gap=8px}) {
        ui.input(value=&email, placeholder="Email", type=ui.InputType.email)
        if !valid {
            ui.text(value="Enter a valid email", style={color=#CC0000, fontSize=12px})
        }
        ui.button(text="Submit", disabled=!valid)
    }
}
```

### Modal open/close

```sngl
import ui "sngl:ui"

ui.app {
    var showModal = false
    ui.vbox(style={padding=16px}) {
        ui.button(text="Open", @click { showModal = true })
        ui.modal(open=showModal, title="Settings", @close { showModal = false }) {
            component content {
                ui.text(value="Content goes here")
                ui.button(text="Close", @click { showModal = false })
            }
        }
    }
}
```

### Timer animation

```sngl
import ui "sngl:ui"
import time "sngl:time"

component Loader ui.node {
    var (
        progress float = 0.0
        running = false
    )
    time.timer(interval=50ms, enabled=running, @tick {
        progress += 0.01
    })
    ui.vbox(style={padding=16px, gap=8px}) {
        ui.progress(value=progress, max=1.0, showValue=true)
        ui.button(text=running ? "Pause" : "Start", @click { running!! })
        ui.button(text="Reset", @click {
            progress = 0.0
            running = false
        })
    }
}

ui.app {
    Loader()
}
```

### Filtered list

```sngl
import ui "sngl:ui"

struct Todo {
    id   int = 0
    text string = ""
    done bool = false

    const func key() => id
}

ui.app {
    var todos = [Todo{id=1, text="Write docs", done=true}, Todo{id=2, text="Fix bug", done=false}]
    func active() => todos.filter(func(t) => !t.done)
    func activeCount() => active().length
    ui.vbox(style={padding=16px, gap=8px}) {
        ui.text(value="{activeCount} remaining")
        for var idx, todo = todos {
            ui.checkbox(checked=todo.done, label=todo.text, @change { todos[idx].done!! })
        }
    }
}
```
