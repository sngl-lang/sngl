# Component parameters (#291)

The design is `design/component-params.md`. Delete this file before the merge,
with `internal/cmd/fixparams`, and fold the design into the specification and
the `design/` files it touches.

- [X] `const` before a parameter's type
- [X] `for var &x` is a `ref[T]`, and `*` narrows
- [X] `:name` becomes `ref[T]` and `&`
  - The checker gives the prop's name the type `ref[T]` and makes `*value` the
    plain read the IR has today, so `ir.Prop.Bidirectional`, `ir.PropBinding`
    and every lowering stay as they are and no golden moves.
  - A prop with no default is required; `*` applies through an `#id`.
  - `fixparams` needs the checker's types to know which reads take a `*`.
- [X] `@name(...)` declarations become `func` parameters; bare forwarding goes
  - `name func(...) = null` fills the `ir.EventDecl` the lowerings read, so no
    golden moves. A no-result `func` prop with no default stays an `ir.Prop`,
    as android's `onClick func()` is, and `@name { … }` hands it a literal.
  - `ast.EventDecl` goes; `ast.Param.EventType` says which parameter is one.
  - `name=fn` at a call site is a handler calling `fn` with every parameter,
    named `__fwdN` as a bare forward's were.

Android runs are recorded with `ANDROID_HOME` set and `unzip` on the path, and
`examples_runs` needs `-timeout 60m`.
