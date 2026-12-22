# Component parameters are ordinary parameters

Design for issue #291, "Redesign `@` and `:` parameters".

## Problem

A component parameter list has two forms no other list needs: `:name T`, a
two-way prop, and `@name(…)`, an event. Both say something the type system
already says. `ref[T]` with `&` is a two-way binding, and an event is a `func`
with no result.

The prefix also changes what a call means when it is left out.
`checkbox(checked=item.done)` checks, and clicking the box works, but the box
seeds a cell of its own and never sees a later write to `item.done`.

## Design

Every parameter, of a component or a function, is written
`name Type [= default]`. `:` leaves the language's parameters and arguments
altogether. `@` leaves declarations, and `@name { … }` stays at the call site,
as sugar. A slot keeps its own rules for what may be left out.

```sngl
component input(
    placeholder string = "",
    value       ref[string] = "",
    change      func(value string) = null,
    submit      func() = null,
) node

input(value=&name, @change(v) { log(v) })
input(value=&name, change=log)
```

### `const` is written before the type

```sngl
component app(
    name      const string = "",
    platforms const ...component build.platform,
    content   ...component node,
)

component list(row const component(item string) ui.node)

func scale(factor const int, x int) => factor * x
```

- The meaning is unchanged: the argument is constant at every call site.
- With an inferred type it is `tag const = "x"`.
- It is legal only at the head of a parameter's type. `list[const int]`,
  `func(const int)`, a struct field and a result type are errors.
- It constrains the argument and is not part of the type. A `T` inferred from
  a `const int` parameter is `int`.
- `f const func(int) int` therefore means that the argument is constant, not
  that the function is pure.
- What `const` is refused on today stays refused: a lambda's, a handler's or a
  slot population's parameter, a `ref` parameter, and beside `#[construct]`.
- The declarations `const x = 1`, `const func` and `const component` do not
  change.

### A two-way prop is a `ref[T]`

| Argument                         | Meaning                                         |
|----------------------------------|-------------------------------------------------|
| `value=&name`                    | bound to `name`                                 |
| `value=r`, where `r` is a `ref`  | bound to what `r` refers to                     |
| `value=x`, where `x` is a `T`    | a cell of the instance, starting at `x`         |
| omitted, with a default declared | a cell of the instance, starting at the default |

- The default is written as a `T`: `count ref[int] = 0`.
- **A `ref` prop with no default is required**, as a regular parameter is.
  This replaces the rule that an unbound two-way prop starts at its type's
  zero.
- A `const component` holds no state, so a two-way prop passed inside one must
  be bound, as now.
- A function keeps its own rule: a plain value is refused for a `ref`
  parameter the function writes, since a function has no instance to hold a
  cell.

The library props that declare no default today become:

| Props                                         | Declaration              |
|-----------------------------------------------|--------------------------|
| `string`, `bool` and `int` props of `sngl:ui` | `= ""`, `= false`, `= 0` |
| the date picker's `option[time.date]`         | `= null`                 |
| `value` of `radio[T]` and `select[T]`         | required                 |
| `value` in `sngl:store/settings`              | required                 |

`radio` and `select` have no value to write for an arbitrary `T`. Programs that
render one without a `value` gain one.

### `*` is the whole value

One rule covers a `ref` parameter, a `ref` prop, a loop reference, and a `ref`
prop reached through an `#id`. `*` is written where the whole value is read,
assigned, compared, or passed as a `T`. A field, a method and an interpolation
go through the reference without it, since `"{s}"` calls the format method.

```sngl
component stepper(count ref[int] = 0) node {
    button(text="+", @click { *count += 1 })
    text(value="{count}")
}

s.length()    "{s}"    task.done = true     // through the reference
*n + 1        *n = 4   *s == "a"            // the whole value
g(s)                                        // hands on the reference itself
```

- **`for var &x = xs` gives `x` the type `ref[T]`.** `n = n + 10` becomes
  `*n = *n + 10`, `task.done = true` does not change, and `x` may be passed to
  a `ref` parameter.
- **Through an `#id`** the prop is a `ref` too: `*box.checked`, which parses as
  `*(box.checked)`; `*box.checked = true`; `t.assert(*c.box.checked)`.
  `input(value=field.value)` binds to the field's cell.
- **Narrowing** follows `*`: after `*value != null`, `*value` is not an
  option, under the conditions that narrow a variable today.
- A bare `ref` where a `T` is expected is an error that suggests `*`.
- A declaration takes no type from a bare `ref`: `var m = x` is an error that
  suggests `*x`, since a reference is handed on and not kept.

### An event is a `func` with no result

- An optional event says so: `change func(value string) = null`. One with no
  default is required, which `@` could not express.
- Firing an event is calling the function. Calling a `null` function does
  nothing, so an event needs no check first.
- `@name(a, b) { … }` at a call site is sugar for a function literal passed to
  `name`. It is accepted for any `func` parameter with no result. Its
  parameters take their types from the declaration and bind by position, and
  trailing ones may be left out.
- `change=log` passes a function by name. A function passed this way must match
  the declared type; only the `@` form may leave parameters out.
- A write the program makes to a two-way prop still fires no event.
- A test fires an event as before: `c.box.change(true)`.

**The bare forwarding call goes.** Today `change()`, written in a handler with
no arguments, passes on whatever that handler received. As an ordinary call it
is missing an argument. An override that wraps a host widget passes the
function instead:

```sngl
Entry(@input { input() }, @toggle { change() })    // today
Entry(input=input, toggle=change)                  // new
```

Where the two parameter lists differ, the handler names what it passes:
`@toggle(on) { change(on) }`. An event that carries nothing is unaffected:
`@click { click() }` remains a complete call.

### Overrides

A selected prop is named bare, whatever its type:
`component ui.input[platform](value, change)`.

### Old syntax

`:name` anywhere, `@name` in a declaration and a leading `const` in a parameter list are
plain parse errors. There is no deprecation period and no special message.

## Delivery

One branch, in four steps. The full suite passes after each.

1. `const` moves before the type.
2. `for var &x` gives a `ref[T]`.
3. `:name` becomes `ref[T]` and `&`; a missing default means required; `*`
   applies through an `#id`.
4. `@name(…)` declarations become `func` parameters; bare forwarding goes.

Each step changes the grammar, checker, formatter and specification together,
and migrates `lib/`, the examples, the fixtures, `website.sngl`, the
documentation, the tree-sitter grammar, and the generators that write SNGL.

The migration is a rewriter over the AST. It takes a directory, so it can also
be run on a program outside this repository. It is deleted before the branch
merges.

The IR may keep its `Bidirectional` and event records at first, filled in from
the new declarations. Folding them into ordinary props is later work.

## Testing

- Fixtures come first in each step, and each new one is confirmed to fail
  without the change.
- **The generated code in the goldens should not change** where a program only
  changed spelling. A diff is explained by a rule above, such as a new default
  or a forwarded function, or it is a bug.
- `testdata/prop_two_way_no_default.sngl` pins the opposite of the new rule and
  becomes an error fixture. `test_prop_bindings`, `test_events`,
  `param_list_forms`, `ref_params`, `test_loop_ref`, `const_param` and their
  error counterparts are rewritten.
- New fixtures cover: `const` in a nested type; a required `ref` prop left out;
  a `ref` passed on; a seeded cell; a loop reference passed to a `ref`
  parameter; narrowing through `*`; a required event; a function passed by
  name; `@name` on a `func` prop that returns a value, which is an error; and a
  bare forwarding call, which is an error.
- `README.md` and `examples/todo` pass `checked=item.done` and toggle the item
  in `@change`. They are rewritten by hand to bind it, with no handler, since
  adding `&` alone would toggle it twice:

  ```sngl
  for var &item = todos {
      ui.checkbox(checked=&item.done, label=item.text)
  }
  ```

  `examples/bookshelf` shows a database row and saves it in `@change`, so it
  keeps its plain value.

## Out of scope

- A component value passed as a slot argument (#206).
- One grammar for types wherever they are written (#308).
