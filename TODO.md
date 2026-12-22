# Component parameters (#291)

The design is `design/component-params.md`. Delete this file before the merge,
with `internal/cmd/fixparams`, and fold the design into the specification and
the `design/` files it touches.

- [X] `const` before a parameter's type
- [X] `for var &x` is a `ref[T]`, and `*` narrows
- [ ] `:name` becomes `ref[T]` and `&`
  - The checker gives the prop's name the type `ref[T]` and makes `*value` the
    plain read the IR has today, so `ir.Prop.Bidirectional`, `ir.PropBinding`
    and every lowering stay as they are and no golden moves.
  - A prop with no default is required; `*` applies through an `#id`.
  - `fixparams` needs the checker's types to know which reads take a `*`.
- [ ] `@name(...)` declarations become `func` parameters; bare forwarding goes

Android runs are recorded with `ANDROID_HOME` set and `unzip` on the path, and
`examples_runs` needs `-timeout 60m`.
