# Writing shared code once

**Status: agreed.** Only step 1 of the order of work is built; the rest is a
merge request of its own. It is the design section 3 of `TODO.md` asks for.

A program that uses `async.query` 39 times should hold one query and 39 uses
of it. What the Pokédex example emitted before that step, in lines of `model.go`:

|                                                                         | bubbletea           | fyne                  |
|-------------------------------------------------------------------------|---------------------|-----------------------|
| whole file                                                              | 25,091              | 18,114                |
| `__effectN_enter`, a spliced instance's state set to its initial values | 3,490 (85 copies)   | none                  |
| `__effectN_down` / `_up` / `_teardown`, a bracket's two lists compared  | 3,519 (58 brackets) | 9 per-type copies     |
| `__effectN_mount` / `_unmount`, 39 of them a query's                    | 2,373               | 9 per-type copies     |
| `__query_state5__<Type>_list_Named`, equal but for one type             | none                | about 1,900 (9 types) |

These are three different repetitions, and each has its own answer. Only the
second is about generics.

## 1. Machinery a pass writes is a library function

`passEffect` writes the comparison of `live` with `desired` into every bracket.
The comparison reads nothing of the bracket but its keys, so it is one SNGL
function in `lib/internal/bracket`, which the pass calls:

```go
// The indices of `from` that `to` does not hold at the same place.
func moved[K any](from list[K], to list[K]) list[int]
```

`down` ends `moved(live, desired)` newest first and `up` begins
`moved(desired, live)`, so what is left at the site is the position, the key,
and the two calls. It answers indices rather than taking `mount` and `unmount`
as callbacks because every analysis after it follows `Call.Func`: a mount
reached through a func value would hide its writes from the updater injection
and its waiting from `colorAsync`. Computing the list ahead of the loop is
safe while the handlers cannot change `live` or `desired`, which is what the
settle's `settling` guard already promises; a fixture has to pin it for a
handler that writes its own key.

A key under a loop is matched by its copy's path instead, so that shape needs a
second function or keeps its own code. Most brackets are not under a loop.

The same answer placed a render slot's nodes (`slot_placement.go`) and covers
the reverse-destroy loop, and it is the one to reach for first: the code is SNGL,
shaken when unused, and every target gets it. A runtime package is not needed
for any of them.

## 2. A declaration that only moves a T is emitted once

Go and Kotlin have generics, and SNGL copies every generic for them. The
reasons (`design/architecture.md`, *A generic function is copied per
instantiation*) are real, but they hold for some bodies and not others. A
query stores its `T`, wraps it in an option and hands it to `load`; it never
looks inside.

**A body makes demands of each type parameter**, found by one walk
(`ir.TypeDemands`):

| what the body does with T                                        | Go                                                     | Kotlin    |
|------------------------------------------------------------------|--------------------------------------------------------|-----------|
| stores, passes, returns it, holds it in a list, option or struct | `any`                                                  | `T : Any` |
| compares two with `==`                                           | `comparable`, where Go's `==` on the binding is SNGL's | nothing   |
| needs its zero value                                             | `var zero T`                                           | copy      |
| copies it on store (`ir.ValueCopy`)                              | copy, where the binding holds a value                  | same      |
| reads a field, calls a constraint's method, formats, encodes it  | copy                                                   | copy      |

"Copy" is what happens today, so an unmet demand costs nothing but the
repetition. The demand is the body's and the answer is the language's: a
language claims `opaqueGenerics` in `#[gen.can]`, and the decision is made per
instantiation, since `==` on a `string` is Go's and on an `option[string]`,
which Go holds as a pointer, is not.

**Every pass that copies asks the same question**: `Monomorphize`,
`monomorphizeStructs`, `MonomorphizeEnums` and `instantiateRuntime`. They must
agree, since a generic `query[K, T]` holding a copied `Result__TypeDetail` has
no way to name it. So a declaration is generic only if every generic it names
at its own `T` is, a fixpoint over the reach, and it is computed once and kept
on the package.

**A function on the Model is still copied.** Go allows no type parameter on a
method. A generic *type* may have methods, which is what a component instance
is, so this limits functions that read a program's state and not components.

The result on fyne is one `queryInstance[K, T]`, one `Result[T]` and one
`Cache[V]`; on android one `Query<K, T>` composable and one
`SnglResult<T>`. html already emits one factory; its three identical
`__asked_stateN` are copies `passImplicitState` makes per call site, which
should be keyed by which props are unbound and not by the site.

C keeps its copies. A `void *` version would trade readable types for fewer
lines, and lose what the compiler checks.

## 3. bubbletea keeps a record for a component that shows nothing

Generics alone do nothing for bubbletea. It withholds `instanceState`, so each
query is spliced into the Model as five vars and a bracket, and no declaration
is left to share. The reason is that a component built at run time there is a
render function with nowhere to keep a cell.

`async.query` has no render function: it renders nothing. For such a component
the obstacle is absent, so it can be a record as it is on fyne:

- **An instance is itself a bracket.** Its position describes a list of keys,
  as an effect's does. Arriving builds the record, staying hands it its props,
  leaving calls its `Destroy`. `passEffect` already lowers exactly this.
- **The state lives in the record**, one Model field per site, or a map by
  copy under a `for`. A new record starts at its initial values, so the
  `__effectN_enter` brackets of its cells are not needed.
- **`refresh` is a method of the record**, called through the `#id`.

A site is then its position and its props, and the 39 mounts are one generic
type's. A component that shows something stays spliced: giving those records
would mean a view per record, a much larger change with less to win.

What this changes: a record settles its own brackets, so the order between a
query's lifetimes and its owner's is the one fyne, gtk4 and html have today
and not the one bubbletea has. The interpreter is the reference for which of
those a program may rely on, and the async query scripts run on both.

## Order of work

Each step stands alone and is measured on the Pokédex before the next.

1. **Join `enter` brackets at one position.** Done (`joinEnters`): 85 brackets
   became 41, and the file 22,733 lines. A spliced instance makes one per
   group of cells, so a query had three with the same conditions, back to back.
   No design in it, and it was the largest single block on bubbletea. Step 4
   removes the queries' altogether, but not those of spliced components that
   show something.
2. **`moved`, and the other machinery** of section 1.
3. **`opaqueGenerics`**: payload enums and structs, then functions, then
   components, on Go and then Kotlin. Enums and structs come first because a
   component cannot be generic until what it names is.
4. **Records for components that show nothing**, on bubbletea. After step 3,
   or it replaces 39 splices with 16 copied types.

Fixtures to write first: a golden for each row of the demand table, with a
`deny` on the copied name; one instantiation of a generic that qualifies and
one that does not, in one program; an option-typed key; a query under `if`,
under `for` and inside another component, run on bubbletea against the
interpreter's answers.
