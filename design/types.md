# Built-in generic types, structs and units

The types themselves are the spec's (*Types*). A `map[K, V]` is Go's
`map[K]V`, JavaScript's `Map` and Kotlin's `Map<K,V>`.

**An anonymous struct is its fields.** `struct {}` and `{a int}` written
inline are interned per package as a synthesized declaration
(`checker.internAnonStruct`, `StructDef.Anon`), whose host name is derived
from the field signature alone. Two of them are one type when they have the
same fields at equal types, whichever package spelled them (`Type.Equal`):
`sngl:ui/nav`'s page family defaults `meta` to its own `struct {}`, and a
program declaring the prop writes the program's. Compared by declaration
instead, the two never matched.

**A type the lowering declares is named last** (`lower.settleTypes`, the end
of `SettleNames`). The checker and several passes each make such a name and
have to agree without asking one another, so it carries a hash
(`__anon_id_elem_c6a818`) or its arguments (`Box__int`) until nothing more
will be made. An anonymous struct is then `IdElem`, after its first three
fields; the only copy of a generic takes the generic's name; anything else is
its parts joined, `PairString`; and what is taken is numbered. A copied func is
settled the same way, by `FuncLowering.InstanceOf`. A name the program wrote is
never changed. The `__merge_` and `__set_` helpers are spelled from the struct
at emission and called by name, so the calls are renamed with it.
`testdata/type_names.txtar`.

The record a func hands its `ref` parameters back in has a field per
parameter, under the parameter's name (`ir.HandedBackName`). `sngl tool cgogen` declares the C wrappers' records by the same rule, since Go converts
one to the other only where the fields match name for name.

**An anonymous struct may name a type parameter**, wherever a type is written:
`func unwrap[T any](w struct { v T }) T`. Such a struct is declared and
interned nowhere (`anonStructType`, `ir.IsUninternedAnon`, which is an
anonymous `StructDef` with no name), since its fields mean the parameters in
scope where it was written: two declarations each writing `struct { v T }`
name two `T`s, where interning by the field signature had handed the second
the first one's, constraint and all. `Type.Substitute` substitutes it field
by field into another un-interned declaration, `ir.BindTypeParams` binds `T`
from the argument's field by name (`ir.FieldsOf`, so `{v=1}`, a named struct
with a `v` and a `T` constrained to one bind alike), and `HasTypeParam` reads
its fields; `Type.Equal` needed nothing, comparing anonymous structs by
fields already.

**A struct literal holds the fields the program wrote, and every reader asks
`ir.StructLit.Field`** (the written value, else the declared default, else
the type's zero at the literal's type arguments: `ir.FieldZero`) or walks
`EachField`, which hands over every field in declaration order as `Field`
answers it. Nothing reads a field's presence, so an omitted field and one
written at that value are one value everywhere. Before, JavaScript wrote only
the fields named, so an omitted one read undefined, and Go left an omitted
enum field `""`, which no member is
(`cmd/sngl/testdata/struct_omitted_fields_runs.txt`); and `ui.Style` read a
field at its type's zero as unset everywhere but html, which read presence
instead, so `{padding=16px, paddingTop=0px}` was 16 on top on four targets and
0 on the fifth (`style_side_zero_runs.txt`). A field whose absence means
something is an option, as `ui.Style`'s lengths, colors, numbers and enums
are. Its enums led with an `unset` member instead until that cost Go eleven
fields spelled `"unset"` in every Style literal, `""` being no member of an
enum there.

**Go holds an option of a plain enum as the enum's own string, `""` for
null** (`BareOption` in `codegen/lang/golang/enums.go`): no member is spelled
`""`, so the zero value is free to mean none, and a Style reads
`Style{AlignItems: "end"}` and `s.AlignItems == "end"` with no pointer to
take, compare through or test. An option of that option is a pointer to the
string, and an enum carrying a payload is a struct and stays a pointer.
`sngljson` tells one by its Go kind, a string where any other option is a
pointer. For a null to print as `""` it has to say what it is a null of, so
the checker types each arm of a ternary and of a value `match` as the
option they agree on, and `ir.NullOf` spells a null an option's type
carries (`cmd/sngl/testdata/option_enum_runs.txt`,
`testdata/option_enum.txtar`). A host's own struct holds what its host gives a field
left out, so `Field` does not answer for one.

The fields left out are not written into the IR. The checker did that for a
while, and it was what the docs site's build cost: every Style literal became
52 fields, copied by every splice and unroll. Each backend fills where it
spells a literal instead (`irwalk`, the literal spellers): JavaScript writes
every field, Go leaves out a field holding Go's own zero for it (`atGoZero`,
nil for an option) and Kotlin one holding the default its data class declares
(`atDeclaredDefault`). A literal the fold spells from a value leaves out each
field at what it would hold left out (`StructLit.HoldsOmitted`), so a folded
Style is the fields it sets.

**A spread writes each field of its operand that is not at its type's
zero**, a declared default other than the zero included, and a field written
after the spread is the literal's own. With Style's unset fields at their
zero, `{display=flex, ...style}` lays a caller's Style over a component's
look. Only the running value knows which fields those are, so the
interpreter (`Env.mergeSpread`), the merge helpers `NoStructSpread` writes
(`__merge_<Struct>`, each field compared with its zero as `==` compares it)
and the folding of a literal operand (`spreadWrites`, by `ir.ZeroKnown`) all
ask the value. A field written after a spread the build cannot read goes
through a `__set_<Struct>_<field>` rather than the merge, which would skip
it at zero (`cmd/sngl/testdata/struct_spread_zero_runs.txt`). The helpers are
written before a component is inlined, so a caller's literal over the
component's own is known only afterwards: the fold answers such a call
(`lower.SettledMerge`, `testdata/style_merge_settled.txtar`). html withholds
`structSpread` under any language, since JavaScript's own `{...s}` writes a
null over what came before it. NoStructSpread runs after `LibFuncs`, so a
library helper's spread is lowered with the program's: before, the helper
joined the package after the spreads were lowered and kept its `{...c, a=1}`
(`internal/lower/lib_funcs_test.go`).

**A type is walked by `ir.Type.Any` and rebuilt by `ir.Type.MapChildren`**
(`ir/typewalk.go`), and nothing else restates which types are inside one:
the elements, the signature's parameters and result, and an un-interned
anonymous struct's fields. `HasTypeParam`, `Substitute`, the monomorphizer's
struct rewrite and `passAnonStructs` are each a predicate or a rewrite handed
to one of the two. They were six walks, and each one written after
anonymous structs could hold a `T` had to remember the fields --
`mentionsTypeParam`, a seventh, did not, so a component's prop typed
`struct { v T }` bound nothing. The checker's and the monomorphizer's
binders are one `ir.BindTypeParams` for the same reason; the monomorphizer
treats a binding that names a type parameter as none. A constraint naming a type parameter is this same struct. A
substitution that makes one concrete names a declaration no package declares,
so the always-on `passAnonStructs` points it, after every pass that copies a
body at bound types and before any that names a struct (`NoStructSpread`
names a merge helper for one), at the package's interned struct with those fields, declaring one under the name the
checker would have given it (`ir.AnonStructBaseName`) -- giving the
instantiation a generic declaration's `Elems` instead would have made
`Box__int`-style copies, a second host type beside the literal's that Go and
Kotlin cannot assign between (`testdata/generic_anon_struct.sngl`,
`error_generic_anon_struct.sngl`, `generic_anon_struct.txtar`). The pass also
merges two *interned* declarations of equal fields into the first: a
directory-imported package interns its own `struct { v int }`, which spells
the program's host name, and the output declared both
(`testdata/anon_struct_from_package.txtar`).

**`methodsOf[S]`'s functions are methods of S**
(`constraintFuncs`): each is a bodyless `Func` whose `Receiver` is the
type parameter it constrains and whose `this` is a `RecvParam`, held in
S's `StructDef.Methods`, so `ir.ResolveMethod` on a T finds it
(`ir.ConstraintMethod`) and the checker's method call, the formatting of
`"{v}"` and the LSP need nothing else. S is declared un-interned, since two
of the same functions constrain different parameters, and `MapChildren`
carries its methods over. A type is
measured against one by the call it would take (`methodUnsatisfied`, over
`ir.MethodParams`), not by signature equality, so `int.format`, which takes
`width` and `pad` too, satisfies `const func format(base int) string`. A
constraint's parameter may default to a constant, and the method has to
default to the same one (`ir.SameConstant` through any `const` naming it);
the method's defaults are checked with its body, which may come after the
call that binds it, so the comparison waits for the end of the check
(`matchDefaults`). A call
through one is the bound type's own method once the type is bound
(`ir.BoundCall`, beside `_format`'s), which the interpreter asks with the
running frame's bindings, the optimizer once a body is spliced or specialized
at its call's types, and lowering in copies: `passBuiltinMethods` first copies
every generic function that makes such a call at its own parameters, itself or
through a generic it calls (`ir.BoundReach`), at each binding
(`monomorphizeFuncs`), because a target keeping generic functions whole would
have no type to call. `ir.GenericCallee` binds a receiver its parameters do
not list for that, and `Monomorphize` binds through it too. A
generic component's body is spliced at its bound types only after
`Monomorphize`, so a program generic it calls at the component's parameters
-- `cache.keep(k, v)` on a `:cache Cache[V]` -- is kept then and copied by
`MonomorphizeCodecs` after the splice, which copies every generic but one
kept past `maxInstances` (`FuncLowering.PastInstances`)
(`cmd/sngl/testdata/generic_method_in_generic_component_runs.txt`). A
`_formatArgs[T]` written for a T holds what the constraint's format takes, and
the bound type's may take more: `ir.FormatCall` leaves a field the literal
does not hold to the format's default, and the interpreter completes such a
literal at the running bindings (`ir.FormatArgsLit`)
(`testdata/generic_constraint_method.sngl`,
`error_generic_constraint_method.sngl`, `generic_constraint_method.txtar`,
`internal/lower/testdata/builtin_methods_constraint.txtar`).

**A method declared outside its type names its receiver**, generic or not:
`func Box[T].get(this Box[T])`, the brackets restating the type's parameters
for the parameters and body, as an event override's restate a component's.
One with no parameter of the receiver's type is static on a generic type as
on a concrete one, and its body has no `this` (`staticThisHint`). Such a
method once took an ambient `this` the checker declared for it, which made
`func Box[T].make(v T)` an instance method while `func Money.zero()` was
static, and a body's receiver a name no parameter declared. Only a
component's method -- an event override, `nav.stack`'s `current` -- still
binds one, and is called on an instance whether or not it has a body.
The receiver is then an ordinary first parameter everywhere after the check,
so a call's arguments line up with a library method's parameters: points-to
leaves a frozen function's parameters uncolored, which the off-by-one of the
implicit receiver had done by accident, and passBuiltinMethods finds the
receiver in either place (`genericBuiltinReceiver`)
(`testdata/error_static_method_this.sngl`). A named receiver is a value
whatever its name, `this` included; one declared `ref[T]` writes back, so
`list.push` declares `this ref[list[T]]`. Only the receiver a method written
in a struct's body binds without declaring it is the caller's by default,
and the checker marks it `Param.Ambient` where it desugars the method, since
the desugared parameter is otherwise the one a declaration writes
(`testdata/ref_params.sngl`).

**A static method on a generic type is bound by its brackets or by what it
answers** where no argument says its T. `async.queue[Ask].new()` is a call
on the type at its arguments: `inferMethodCall` resolves a bracketed type
name as the type rather than indexing it, and the static call binds the
receiver's parameters from it before inferring the rest
(`testdata/static_method_type_args.sngl`,
`error_static_method_type_args.sngl`). `var q async.queue[Ask] = async.queue.new()` binds them from the expected type. The
inliner bound a generic method's parameters from its receiver alone and
spliced `new`'s body as a `queue[T]` literal, which Go then declared a
`queue__Ask` var holding; it binds `Func.Return` against the call's type too
(`testdata/generic_static_method_from_package.txtar`). Kotlin has no value
to extend for one, so android declares each static method a plain function
named after its type, `money_zero(n)`, where an extension was called on its
first argument (`ir.Func.IsStatic`, `pageTypeMethods`,
`testdata/static_method_codegen.txtar`).

**A receiver's list may narrow a parameter its declaration leaves `any`**
(`func list[T ordered].sort()`). The parser keeps the constraint on
`FuncDef.RecvTypeParams`; `inheritReceiverConstraints` skips a parameter with
one, so `resolveTypeParams` gives the method's T the narrower constraint, and
a body reads it as that. Narrowing a parameter the declaration already
constrains would ask for both, which no constraint spells, so it is an error
and the declaration's stands. A call measures the receiver's binding against
the narrowed constraint (`checkNarrowedReceiver`) where it binds the
receiver's parameters; the declaration's own were measured where the
receiver's type was written. `ordered` is a constraint the checker answers
(`ordered` in constraints.go): a number, a single-base unit, a string, or a
type parameter constrained to `ordered`; Go and Kotlin copy a generic body per
type, so `<` on a `T ordered` needs nothing of them
(`testdata/list_sort.sngl`, `error_list_sort.sngl`,
`cmd/sngl/testdata/list_sort_runs.txt`).

**`==` on a type parameter needs `comparable`**, or `ordered`, which implies
it. The constraint and the operator ask one question
(`checker.incomparable`), so a generic body is judged where it is written and
a call where it binds the parameter; before there was a constraint,
`func same[T any](a T, b T) => a == b` checked and called with two functions
failed in `go build`. A target that keeps a generic function whole does not
know how a `T` compares, so `passMonomorphizeCodecs` copies one that compares
a `T` or searches a list of it (`ir.ComparesParam`) at each binding the
target's own `===` does not answer (`ir.ComparesErased`). `list.indexOf`, and
`contains` through it, compare elements as `==` does on each target
(`goEqualer.indexOf`, `indexOfJS`)
(`testdata/comparable_constraint.sngl`, `error_comparable_constraint.sngl`,
`cmd/sngl/testdata/comparable_constraint_runs.txt`).

**An alias is an `ir.Alias`, not a declaration of what it names**
(`internal/checker/aliases.go`): `struct Name = Type` parses as an
`ast.StructDef` whose `Alias` holds the type -- `enum` and `unit` as their own
-- so its doc comment, export and position are a declaration's, but the
checker declares it apart from `Package.Structs`, which every later phase
walks. It is replaced by what it names wherever it is written: a type where a
type is (`aliasType`, from `resolveNamedType`), a constraint where a
constraint is (`namedConstraint`), and the declaration where its name stands
for one -- a literal, a member, a conversion, a method's receiver
(`aliasedDecl`, `literalAlias`). So nothing after the check meets one, and
no target emits one. What it names is resolved once, on demand, at the
package root through its own file's imports, whichever scope first names it,
so a use may come before the declaration; `aliasing` catches one naming
itself, and reports it once. Whether it names a constraint is read off the
name written (`namesConstraint`), since a constraint resolves on the
parameter it constrains and a type does not. A function `methodsOf` names is
called on that parameter, which an alias does not know, so a constraint's
alias resolves on a `Self` of its own and each use substitutes the parameter
for it and its arguments for its parameters (`ir.ExpandAlias`), into each
function's parameters, result and receiver as well
(`ir.SubstituteConstraint`), which `Type.Substitute` leaves to a struct's
declaration (`testdata/type_alias.sngl`, `constraint_alias.sngl`,
`error_alias.sngl`, `type_alias.txtar`, `constraint_alias.txtar`).

**A method is looked up on the declaration its receiver's name finds, past
any binding of the name that holds no method** (`ir.LookupMethodIn`). A
scalar's type names no declaration, so its methods are found by name, and a
node `#int` or a variable `string` bound between the program and sngl:builtin
answered first: `"{n}"` with `n` an int was "cannot format int"
(`testdata/method_lookup_past_binding.sngl`).

**A program may add a method to a library type, and may not redefine one it
has.** `func int.twice` is an addition; `func int.abs` collides with the
`sngl:builtin` declaration and is the duplicate two declarations in one
package are (`reportDuplicateMethod`,
`testdata/error_method_redefines_library.sngl`). It used to replace the
library's member, which made what `x.abs()` means depend on the program
that checked first once the library is shared between checks.

**What a program adds to a library declaration is held on the program**
(`ir.Overlay`, `internal/checker`'s `overrideMap` and `attachMethod`): an
override of a library component or function goes in `ir.Package.Overlay`, a
method on a library type in the program's root `ir.Scope.Added`, so a check
leaves the library as it found it -- `TestLibraryShared` holds every fixture to
that. The checker reads both through `overridesOf` and `ir.MethodOn`, an
import adopts what the imported package added (`adoptAdditions`), and every
phase after the check finds the overrides where a target package's are because
`ir.InstallOverlay` writes them there first: `ClonePackage(For)`, the two
`Specialize` entries, `optimize.Optimize`, `lower.Lower`, `build.Emit` and
`interp.BuildProgramEnv` each call it, on the build's copy (see *Every phase
after the check works on a copy*).

**A prop its default types is typed before any body is checked**
(`ensurePropDefaults`). Pass 2 checked a component's prop defaults with its
body, in declaration order, so a call site above the component saw the prop
untyped: `card(style={fontWeight=bold})` above `component card(style = ui.Style{})` gave the literal no type and read `bold` as a name of its own,
and an override restating the type was held to nothing. The defaults are
checked ahead, each in the scope its body check gives it, and an override's
restatement waits for them (`afterPropDefaults`)
(`testdata/prop_default_typed_call_site.sngl`,
`error_override_restates_default_type.sngl`).

## What a base counts in

**What a base counts in is what its declaration says** (`ms int`,
`ir.UnitSuffix.CountType`), never which unit it is: `time.duration` is a unit
like a program's own to the checker, the folder and the interpreter. Only a
generator holding one in a type of its host asks for `ir.BuiltinDuration`, as
Go does for `time.Duration`. A duration was a float of milliseconds, so a var
holding `1.5ms` printed so on html and did not build on Go.

- The checker asks exactly whether a literal converts (`ir.UnitCount`, a
  `big.Rat`), since 0.57 of 1000 is not 570 in a float. Every phase after it
  reads the literal by `ir.UnitAmount`, or `ir.UnitCountLiteral` for one of the
  base's type; `ir.UnitMagnitude` is a float64, which does not hold every
  `int64`, and is for a unit known to count in one.
- A literal of an `int` base past 2^53 is refused, which is what JavaScript
  holds exactly; a sized base is held to its type's range. Kotlin's `int` is 32
  bits and an int base is a `Long` there, read as an `Int` by its member.
- **No target has arithmetic of its own for a unit.** The interpreter and the
  folder hand each base to `opeval.Arith` at its type, and a generator hands
  `ir.UnitSuffix.Counted`, the operation with each unit's type replaced by the
  number's, back to the code it writes any number with. Wraparound, `BigInt` and
  `Math.fround` are then the ones a number of that type has.
- A number scaling a unit has the base's own type. `duration * int64` was let
  through while every integer scaled an int base, and Kotlin and JavaScript had
  each to convert it.
- A literal has the type of every base it scales, where a variable has one, so a
  generator writes it again for each (`ir.UnitSuffix.Scalar`): Kotlin
  multiplied a `Double` by the `UByte` another base's `2` was.
- The literal `0` of a unit is a literal of its first base from the checker on
  (`adaptLiteralZero`). It was a conversion of the int, which html read as a
  Number and could not add to a `BigInt`.
- `-x` is written `0 - x` by the checker and `x += y` as the assignment of
  `x + y`, so no generator has either to write.
- A box a reference is held through is named for what it holds, its width or
  unit included (`canonicalTypeName`): `ref[storage]` and `ref[cell]` were one
  struct, and `ref[int8]` and `ref[int64]` another.
- **A unit written in place** has a name of the compiler's (`ir.UnitDef.Anon`),
  as a struct does, since Go declares a type for it. Each is its own type; a
  diagnostic and a dump print what was written.
- The folder holds a single-base unit as its bare magnitude and the interpreter
  as a unit, so an argument is converted on the way into an interpreted call
  and its result on the way out (`bindUnits`). It was not, and a call folded
  from a constant lost the suffix and matched no unit it was compared with.
- Go's `time.Duration` keeps nanoseconds, so a quotient, `time.between`, and
  one a `go:` function answers or a `go:` struct or var holds are cut to the
  millisecond where they are read (`wholeDuration`). One inside a list a `go:`
  function answers is not.

Pinned by `testdata/unit_int_base.sngl`, `error_unit_int_base.sngl`,
`error_unit_base_type.sngl`, `unit_sized_base.sngl`,
`error_unit_sized_base.sngl`, `error_unit_compound_assign.sngl`, and on every
target by `cmd/sngl/testdata/unit_int_base_runs.txt`,
`unit_sized_base_runs.txt`, `unit_base_edges_runs.txt`, `unit_places_runs.txt` and
`go_duration_whole_ms_runs.txt`.

## Units on C

A single-base unit is the C type of what its base counts in, an `int64_t` for
an `int` and a `double` for a `float`. A unit of several bases is a struct of one per base, which C
adds, subtracts, scales and compares through functions the file
defines (`codegen/lang/c/units.go`). Its text is the sum the interpreter
prints (`unitValue.String`): each base it holds a magnitude in, joined by
`ir.UnitTermSep`, or its zero in the first base, each term written by the
runtime's `sngl_unit_term` as `ir.FormatUnitTerm` writes one.

## Sized numerics on each target

**A sized integer holds its width on every target, the interpreter's answer
included.** Go has the types. C has them and promotes an 8- or 16-bit operand
to an `int`, so each result of one is cast back (`narrowed` in
`codegen/lang/c/context.go`), and a `uint64` is divided and printed by runtime
functions of its own: `int8` 100 + 100 printed 200, and the largest `uint64` -1. JavaScript holds an int as a double and
narrows each result (`jsWrapArith`: a shift pair, `>>> 0`, or
`BigInt.asIntN` for 64 bits). Kotlin has the types but widens `Byte` and
`Short` arithmetic to `Int` and `UByte` and `UShort` to `UInt`, and has no
literal for them: a literal is `250.toUByte()`, and each `+ - * / %` and
negation of an 8- or 16-bit operand is converted back (`narrowed` in
`codegen/lang/kotlin/ircontext.go`). Unconverted, a state var of one was a
`mutableStateOf(250)` -- an `Int` that never wrapped -- and a struct field's
`UByte = 0` did not compile. A compound assignment is the binary expression
it stands for on both (`AssignOp.Binary`): JavaScript's bare `x += 100` left
an `int8` at 200. `cmd/sngl/testdata/sized_numbers_runs.txt` runs the
`testdata/test_sized_*.sngl` fixtures on html and android, the two targets
whose numbers are not Go's. A number literal written where an option of a
sized type is wanted -- passed, assigned, returned, compared -- takes the
element's type, as it takes the sized type's itself (`numericWanted`), and
Go spells its wrap with the type, `snglSome[int64](252)`: inferred, it was a
`*int` (`testdata/test_sized_option_literal.sngl`).
