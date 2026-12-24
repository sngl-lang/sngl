---
title: Language Specification
order: 50
description: Formal grammar and semantics of the SNGL language
---

<!-- The fenced blocks and tables delimited by BEGIN/END GENERATED markers are
     produced by internal/cmd/specgen from internal/parser/sngl.ebnf. Do not
     edit those spans by hand; run `go run ./internal/cmd/specgen` to refresh
     them. All prose outside the markers is hand-authored and may be edited
     freely. -->

## Introduction

This is the reference manual for the SNGL language. SNGL is a declarative
language for describing user interfaces. A single `.sngl` program is compiled
ahead of time to native source for a chosen *platform* (the rendering target,
such as HTML, a Bubble Tea terminal UI, or Android/Compose) expressed in a
chosen *language* (the host language of the generated code, such as Go,
JavaScript, or Kotlin).

This document specifies the **core language**: its lexical structure, grammar,
type system, declarations, expressions, statements, the component and
reactivity models, and the module system. It is intended to be precise enough
to implement a conforming compiler front end and semantic analyzer.

### Scope and conformance

The core language is deliberately small. Two bodies of functionality live
*outside* this specification and are required to build complete programs:

- **The standard library** — components (`ui.text`, `ui.button`, `ui.vbox`,
  …), types (`color`, `ui.Style`, the
  `ui.measurement` and `time.duration` units), and functions, all written in
  SNGL and distributed as source under `lib/<package>/*.sngl`, one directory
  per importable package. A conforming implementation parses and checks the
  standard library with the same front end it applies to user code; the
  library is not privileged by the grammar. This manual references standard
  library entities by example but does not define them. A few library
  declarations stand for a construct the compiler itself implements —
  `ui.window`, `ui.app`, `effect`, `context`, `boundary`, and the tree
  families — and are recognized by a `#[builtin]` mark rather than by name.
  This manual specifies those constructs by the role they play.
- **Platform and language plugins** — the code generators that lower checked
  programs to a particular platform/language pair, and the *capabilities* they
  declare (see [Platform and language plugins](#platform-and-language-plugins)).

A conforming front end is one that, given the standard library source and a set
of user `.sngl` files, accepts exactly the programs this manual describes as
well-formed and rejects the rest, producing the typed intermediate
representation that plugins consume.

Where the present implementation diverges from a rule stated here, this
specification is authoritative and the implementation is considered to have a
bug to be fixed.

### Notation

The grammar is written in Extended Backus–Naur Form (EBNF):

```
Production  = expression .
```

- `{ X }` — zero or more repetitions of `X`
- `[ X ]` — `X` is optional (zero or one)
- `X | Y` — either `X` or `Y`
- `( X )` — grouping
- `"text"` — the literal token `text`
- Names in `UPPER_CASE` denote terminal token classes produced by the lexer
  (for example `IDENT`, `INT`, `STRING`).

The complete grammar appears in the [Grammar appendix](#grammar-appendix);
individual productions are reproduced inline in the relevant sections. The
grammar is LL(1) over the token stream described in
[Lexical structure](#lexical-structure).

## Source representation

A SNGL source file is a sequence of Unicode code points encoded as UTF-8. The
lexer processes the input as a sequence of runes.

The space (`U+0020`), horizontal tab (`U+0009`), and carriage return
(`U+000D`) are *whitespace* and are insignificant except as token separators.
The newline (`U+000A`) is a *line terminator*; it separates tokens and may
trigger automatic semicolon insertion (see
[Semicolons](#semicolons-and-automatic-insertion)).

Source files carry no byte-order mark requirement and no shebang handling at
the lexical level.

## Lexical structure

### Comments

There are three forms of comment. Two are *lexical* — discarded before
parsing — and one is *structural*, removing a whole construct from the program.

- A **line comment** begins with `//` and runs to the end of the line.
- A **block comment** begins with `/*` and ends with the matching `*/`. Block
  comments **nest**: each `/*` increases nesting depth and each `*/` decreases
  it, so a block comment may enclose other block comments. An unterminated
  block comment is a lexical error.
- A **slashdash comment** is the prefix `/-` applied to a statement or
  declaration; it comments the construct *out*. See
  [The slashdash prefix](#the-slashdash-prefix).

Line and block comments are not significant to the grammar and carry no
semantic meaning; they are discarded before parsing. A comment that ends a line
is treated, for the purpose of automatic semicolon insertion, as though the
token preceding the comment were at end of line.

Slashdash differs in kind: the construct it prefixes is still lexed and parsed —
so it must be syntactically well-formed — and is then dropped from the program.
It is the way to comment out a statement, a declaration, or a visual node
(including its nested body) without deleting the text:

<!-- SNGL-component -->

```sngl
ui.vbox {
    ui.text(value="shown")
    /- ui.text(value="hidden")
    /- ui.button(text="also gone", @click {})
}
```

A slashdash may precede any statement at file scope or inside a block, and may
itself be preceded by macro attributes.

### Tokens

Tokens are the identifiers, keywords, literals, operators, and punctuation
described below. The lexer always forms the longest valid token, with the
documented exception for `.`/`...`.

### Semicolons and automatic insertion

The formal grammar uses the semicolon `;` as the terminator that separates
declarations and statements. Source code rarely contains explicit semicolons
because the lexer inserts them automatically:

> When a line terminator is encountered, a semicolon is inserted into the token
> stream if the last token before it was one of:
> - an identifier;
> - an integer, float, string, raw-string, unit, or `#`-token (a color literal
>   or element reference), or the closing segment of an interpolated or i18n
>   string;
> - the keyword `return`;
> - one of the tokens `@`, `)`, `]`, `}`, `!!`, `++`, `--`.

A semicolon is likewise inserted at end of file if the final token satisfies
the rule above. The closing `]` of a macro attribute does **not** trigger
insertion, so an attribute may precede the declaration it decorates on the next
line. Multiple statements may be placed on one line by writing explicit
semicolons between them.

### Identifiers

An identifier begins with an ASCII letter (`a`–`z`, `A`–`Z`) or underscore and
continues with ASCII letters, decimal digits, and underscores. Identifiers are
ASCII only; non-ASCII letters are not permitted in identifiers.

```
identifier = ( letter | "_" ) { letter | digit | "_" } .
```

The compiler synthesizes names beginning with two underscores (`__`), so user
code should not declare them; the prefixes `__async_` and `__hoist_` are
rejected outright.

### Keywords

The following words are reserved and may not be used as identifiers:

<!-- BEGIN GENERATED: keywords -->

`break` `component` `const` `continue` `else` `enum` `for` `func` `if` `import` `match` `return` `struct` `unit` `var`

`true`, `false` and `null` are **predeclared identifiers**, not keywords, and may be shadowed by user declarations. Every other name a program uses without importing it — `int`, `string`, `list`, `effect`, `boundary` — is declared in `sngl:builtin`.

<!-- END GENERATED: keywords -->

`break` and `continue` act on the innermost enclosing loop; see
[The for statement](#the-for-statement). Predeclared
identifiers occupy the outermost scope and may be shadowed by a user
declaration of the same name (see [Declarations and scope](#declarations-and-scope)).

### Integer literals

An integer literal is a non-empty run of decimal digits, optionally containing
underscores as digit separators. There is no sign (a leading `-` is the unary
minus operator) and there are no non-decimal bases. A digit run immediately
followed by letters is a [unit literal](#unit-literals), not a based number, so
`0x`, `0o`, and `0b` are simply the quantity `0` with the unit suffixes `x`,
`o`, and `b` — there is no hexadecimal, octal, or binary integer syntax.

```
int_lit = digit { digit | "_" } .
```

### Float literals

A float literal is a decimal mantissa, a `.`, and a decimal fraction. The
decimal point must be followed by at least one digit, so `1.` is not a float
literal. Underscores may separate digits on either side. There is **no
exponent syntax**: `1e9` lexes as the unit literal `1e` followed by the
integer `9`.

```
float_lit = digit { digit | "_" } "." digit { digit | "_" } .
```

### String literals

SNGL has three string forms, each of which may be plain or interpolated:

- **Quoted strings** are delimited by `"`. They support escape sequences and
  interpolation.
- **Raw strings** are delimited by backticks (```). They contain no escape
  sequences and no interpolation; every character up to the closing backtick is
  literal, including `{` and `}`.
- **Triple-quoted strings** are delimited by `"""`. They span multiple lines
  (literal newlines are part of the value), support escapes and interpolation,
  and are *dedented*: a leading line break immediately after the opening `"""`
  is dropped, the longest common leading-whitespace prefix of the non-blank
  content lines is removed from every line, and a trailing blank line before the
  closing `"""` is dropped.

The escape sequences valid in quoted and triple-quoted strings are:

| Escape | Meaning                                        |
|--------|------------------------------------------------|
| `\n`   | newline (`U+000A`)                             |
| `\t`   | tab (`U+0009`)                                 |
| `\r`   | carriage return (`U+000D`)                     |
| `\"`   | double quote                                   |
| `\\`   | backslash                                      |
| `\{`   | literal `{` (suppresses interpolation)         |
| `\}`   | literal `}`                                    |
| `\0`   | NUL (`U+0000`)                                 |
| `\xHH` | the byte with the given two hexadecimal digits |

An unterminated string and an ill-formed `\x` escape are lexical errors.

### String interpolation

Inside a quoted or triple-quoted string, an unescaped `{` begins an
*interpolation*: the text up to the matching `}` is lexed and parsed as an
expression and spliced into the string. Braces nest, so an interpolation may
contain brace-delimited subexpressions (for example a struct literal).

The lexer emits a string as a single token when it has no interpolations, and
otherwise as a sequence of segment tokens surrounding the interpolated
expressions:

```
InterpStr    = STR_START Expr { STR_RESUME Expr } STR_END
TripleInterp = TRIPLE_START Expr { STR_RESUME Expr } TRIPLE_END
```

For example `"a {x} b {y} c"` produces the segments `STR_START "a "`, the
expression `x`, `STR_RESUME " b "`, the expression `y`, and `STR_END " c"`.
A comma after the expression begins the arguments of its format, `"{n, 16}"`,
lexed as any argument list is; a string inside them is a string of its own,
so `"{n, pad="0"}"` holds one. Each field is the string its value's format
method writes (see
[String interpolation expressions](#string-interpolation-expressions)).

### Translatable (i18n) strings

A string prefixed with `$` — `$"…"` or `$"""…"""` — is a *translatable*
string. Lexically it behaves like an ordinary string with interpolation, but
its tokens are distinguished (`I18N_*`) so the checker can route it through the
internationalization machinery, where it is lowered to a translation lookup.

Two additional lexical rules apply inside translatable strings:

- **ICU apostrophe quoting**: `''` denotes a literal apostrophe; an apostrophe
  immediately before one of the ICU metacharacters `{ } # |` begins a quoted
  run of literal text that ends at the next apostrophe.
- **ICU case bodies**: within a plural/select/selectordinal placeholder, a
  selector keyword or `=`-prefixed number followed by `{` introduces a *case
  body* whose literal text is lexed as a case-body token, allowing nested
  placeholders.

An interpolation field in a translatable string may carry up to three
comma-separated parts — the value, a format keyword or function, and a style
or message body — following ICU MessageFormat conventions for plurals and
selects.
An `option` value in a field is its value where it holds one and the empty
string where it is null: `$"Hello {name}!"` with `name` null is `"Hello !"`.
A unit or a color is the text it is in an interpolated string: `$"takes {d}"`
with `d` `1100ms` is `"takes 1100ms"`, and `$"in {c}"` with `c` `#fff` is
`"in #ffffff"`. Neither has a number a format keyword could read.

### Color literals

A color literal is `#` followed by three, four, six, or eight hexadecimal
digits: `#rgb`, `#rgba`, `#rrggbb`, or `#rrggbbaa`. The three- and four-digit
short forms expand CSS-style by doubling each digit — `#fff` is `#ffffff` and
`#f00a` is `#ff0000aa`. Alpha defaults to fully opaque when omitted (the three-
and six-digit forms).

A color's string -- `string(c)`, and `c` interpolated -- is its `hex()`: the
long form of the literal that writes it, `#rrggbb`, or `#rrggbbaa` where it is
not opaque. `"{#fff}"` is `"#ffffff"`.

The lexer does **not** distinguish a color from an
[element reference](#element-references); both are the single `#`-token (the
text after `#`, which may begin with a digit). Position alone decides: a
`#`-token in value position is a color literal — the checker validates the hex
shape and reports `invalid color literal` otherwise — while as a postfix it is
an element reference. Because the lexer does not guess by shape, no
identifier is "stolen" by the color rule: `#facade` and `#deadbeef` are valid
element-reference names, and `#0f0f0f` is a valid color.

### Unit literals

A unit literal is a numeric literal (integer or float form) immediately
followed, with no intervening whitespace, by a unit suffix consisting of one or
more ASCII letters: `5ms`, `3.5s`, `100px`, `1rem`. The suffix names a member
of a `unit` type (see [Unit types](#unit-types)); the numeric part is the
quantity in that suffix. Which unit a suffix belongs to is read from the
expected type at the literal's position, not from the suffix alone, so a unit
literal where nothing expects a unit type (`var d = 2s`) is an error.

### Element references

An element reference is the `#`-token used as a postfix declaration tag: it
names a visual node (`ui.button #submit(…)`). Its value is the text after `#`,
and — since the lexer does not split `#`-tokens by shape — that name may be any
identifier, including one made of hex digits (`#deadbeef`). An element reference
is never a standalone operand; in value position the same token is a
[color literal](#color-literals) instead. A named node is reached elsewhere by
its bare name (or, from a handle to its container, by ordinary field selection —
`c.id.value`) — for example to read a node's state or drive its events in a test
(see [Element references](#element-references-1)).

### Macro attributes

A macro attribute begins with `#[` and ends with the matching `]`. It decorates
what follows it: a declaration, a statement, a function parameter or a
component prop.

<!-- BEGIN GENERATED: grammar-macro-attributes -->

```ebnf
MacroAttr = "#[" ( IDENT [ "." ( IDENT | "component" ) ] | "component" ) [ "(" [ ArgList ] ")" ] "]"

```

<!-- END GENERATED: grammar-macro-attributes -->

A mark's name may be the keyword `component` (`#[android.component(activity)]`),
which is why a func may be declared with that name; only a macro may, since a
call could not name one.

`#[android.component(kind)]` says which Android app component a component
with a `#[kt.self]` var is: `activity`, `service` or `application`. What the
manifest says of an activity or a service is a `manifest.self` written in it or
in what it shows, and an activity the launcher starts holds
`android.launcher()`.

A macro attribute's arguments are an argument list like a call's, positional or by name —
`#[macro.foreign("go:strings", name="ToUpper")]` — and bind to the macro's
declared parameters the way a call's bind to a function's. A mark is read when
the program is checked, so each argument is a constant, and a binding, a spread
or a handler is an error.

Brackets nest within the attribute, and the closing `]` suppresses automatic
semicolon insertion so the decorated construct may begin on the following line.

A macro is an ordinary declaration of a package, and none is ambient: the
attribute names it through the file's import of that package, qualified by the
import's alias like any other member — `#[family.crosses]` after
`import family "sngl:family"`, `#[macro.foreign(…)]` after
`import macro "sngl:macro"`. A macro name that does not resolve is an error.

### The slashdash prefix

The token `/-` (slashdash) prefixes a declaration or statement to disable it:
the construct is still lexed and parsed but is dropped from the program. It is
the structured-comment mechanism for temporarily removing a node without
deleting its text.

### Operators and punctuation

```
+   -   *   /   %        arithmetic
==  !=  <   <=  >   >=    comparison
&&  ||  !                 logical
=   +=  -=  *=  /=  %=    assignment
++  --                    increment / decrement
!!                        boolean toggle
?   :                     ternary, map entries (`:`)
&   *                     reference / dereference (unary)
.   ,   ;                 selector, separators
(   )   [   ]   {   }     grouping, lists, blocks
@                         events and handlers
=>                        expression body, import redirect
...                       spread / variadic
/-                        slashdash (disable)
#[ ]                      macro attribute
```

## Document structure

A source file is a sequence of statements, each optionally preceded by macro
attributes and a slashdash prefix, and optionally followed by a semicolon
(usually inserted automatically):

<!-- BEGIN GENERATED: grammar-document -->

```ebnf
Document = NATIVE_VALUE Expr [ ";" ] | { [ "/-" ] { MacroAttr } Stmt [ ";" ] }

StmtBlock = "{" { [ "/-" ] { MacroAttr } Stmt [ ";" ] } "}"

```

<!-- END GENERATED: grammar-document -->

The lexer produces `NATIVE_VALUE` only for a value the compiler encoded itself,
never from a source file, so a file is always the second form.

The top level admits the same statement forms as a block (see
[Statements](#statements)); in practice a file consists of imports, type
declarations (`struct`, `enum`, `unit`), `const` and `var` declarations, `func`
declarations, component declarations, and the roots of the program — a
`ui.app`, or the artifacts it builds. Declaration order is not significant
(see [Declarations and scope](#declarations-and-scope)). An `import` may be
written only at the root of a file. What a file's root nodes may be, and what
makes a package a program, is described under [Programs](#programs).

## Types

A type classifies values and the operations on them. The built-in type names
listed below are predeclared; `struct`, `enum`, and `unit` introduce
user-defined types. A type is written with a type's name: a var's, a const's,
a function's or a parameter's names a value, and so does `null`, and writing
one where a type goes is an error.

<!-- BEGIN GENERATED: grammar-types -->

```ebnf
Type = 
    IDENT [ "." IDENT [ TypeArgs ] | TypeArgs ]
    | "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

TypeArgs = "[" TypeList "]"

TypeList = Type { "," Type }

FuncTypeParamList = FuncTypeParam { "," FuncTypeParam }

FuncTypeParam = 
    IDENT [ "." IDENT [ TypeArgs ] | TypeArgs | Type ]
    | "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

```

<!-- END GENERATED: grammar-types -->

### Predeclared types

| Type     | Description                                                                                                                                                          |
|----------|----------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `bool`   | `true` or `false`.                                                                                                                                                   |
| `int`    | Signed integer of the target's own width: 64 bits on Go and C, 32 on Kotlin (its `Int`), a number on JavaScript, exact within ±2^53. Division truncates toward zero. |
| `float`  | 64-bit IEEE-754 floating point.                                                                                                                                      |
| `string` | Immutable UTF-8 text.                                                                                                                                                |

A value whose width is part of what it means takes a sized numeric instead,
`int64` or `uint8` and the rest, which every target holds at its width: a
count past 2^31 -- an id, a timestamp in milliseconds -- is an `int64`,
which Kotlin holds as a `Long`.

`any`, `anyStruct`, `anyFields`, `fieldsOf`, `methodsOf`, `comparable` and `ordered` are predeclared
beside them and are no type a value may have: they are the constraints a type
parameter names (see [Generic type parameters](#generic-type-parameters)).

A type may be designated *string-representable*: it has a canonical textual
form and converts implicitly to and from `string` in both directions (a literal
such as `"2026-03-12"` is therefore a valid value for one). This is a property a
type opts into rather than a fixed set of built-in names. The standard library's
`color` (ambient) and `time.date`, `time.time` and `time.datetime` are
string-representable types; the library also supplies the `ui.measurement` and
`time.duration` units used by `ui.Style` and `time.timer`. None of these are
core types — they are defined in SNGL under `lib/`.

### Composite and generic types

| Type        | Description                                                           |
|-------------|-----------------------------------------------------------------------|
| `list[T]`   | An ordered sequence of `T`. Literal: `[a, b, c]`.                     |
| `option[T]` | Either a `T` or absent (`null`).                                      |
| `map[K, V]` | A mapping from comparable keys `K` to values `V`. Literal: `{k = v}`. |
| `iter[T]`   | An opaque pull sequence yielding `T`; no methods and no fields.       |
| `ref[T]`    | A mutable reference to a `T` (see [References](#references)).         |

All five are declarations in `sngl:builtin`, marked as the construct they
stand for; `list[T]` and `map[K, V]` carry methods there (`length`, `map`,
`filter`, `keys`, `contains`, `get`, …). A `list[T]` converts implicitly to
`iter[T]`; a `map[K, V]` does not, so a map never reaches an `iter` position
with its map-ness erased. The integer sequences a counting loop walks are
`iter[int]` values produced by `sngl:seq` — `seq.count(n)`,
`seq.range(start, end)` and `seq.step(start, end, by)`.

A `map` literal is written `{k1 = v1, k2 = v2}` and is distinguished from a
struct literal by the expected type at its position. The key type `K` must be
*comparable*: primitives, enums, units, and named structs are comparable;
lists, maps, and functions are not.

Reading a key the map does not hold, `m[k]`, yields the zero value of `V` and
adds nothing to the map; a compound write of one, `m[k] += v`, starts from it.

An entry is set by assigning to it, `m[k] = v`, and taken out by
`m.remove(k)`; removing a key the map does not hold leaves it unchanged. Like
a list's `push` and `remove`, `remove` writes its receiver in place and
returns nothing, so it is a statement, called on a variable or a field of
one. A map's entries come in no defined order, before a removal or after it.

### Function types

A function type is written `func(P1, P2, …) R`, where each `Pi` is a parameter
type and the optional `R` is the result type; its omission denotes a function
that yields no value. Function types are values: they may be stored, passed,
and returned. A `null` is assignable to any function type and stands for a
function that does nothing: calling it yields the result type's zero value. It is
a function all the same, so comparing a function with `null` is an error; one
that may be missing is an `option[func(…)]`, which does compare with `null`.
Two functions are never compared, nor are two values holding one: an option, a
list or a struct with a function in it.

### Struct, enum, and unit types

<!-- BEGIN GENERATED: grammar-type-declarations -->

```ebnf
StructDecl = "struct" [ IDENT ] [ TypeParamList ] ( "{" { StructBodyItem [ ";" ] } "}" | "=" Type )

StructBodyItem = { MacroAttr } StructBodyDecl

StructBodyDecl = FuncDecl | "const" FuncDecl | StructField

StructField = IdentList Type [ "=" Expr ]

EnumDecl = "enum" [ IDENT ] [ TypeParamList ] ( "{" [ EnumBodyItem { ("," | ";") EnumBodyItem } [ "," | ";" ] ] "}" | "=" Type )

EnumBodyItem = { MacroAttr } EnumBodyDecl

EnumBodyDecl = FuncDecl | "const" FuncDecl | EnumMember

EnumMember = IDENT [ Type ] [ "=" Expr ]

UnitDecl = "unit" [ IDENT ] ( "{" [ UnitSuffix { ("," | ";") UnitSuffix } [ "," | ";" ] ] "}" | "=" Type )

UnitSuffix = IDENT [ Type ] [ "=" Expr ]

```

<!-- END GENERATED: grammar-type-declarations -->

`struct`, `enum`, and `unit` declare named types. Each may also appear
*anonymously* in a type position — `var p struct { x int; y int }` gives `p`
an anonymous struct type — but a name may only be bound at the point of
declaration.

A type declared inside a body — a component, window or function body — is
scoped to that body: its name is visible there and nowhere else, and two
bodies each declaring `struct Local` declare two distinct types.

#### Struct types

A struct is a record of named, typed fields, each optionally with a default
value. Structs, like lists and maps, are **value types**: storing one -- an
assignment, a variable's initializer, a `push` or `insert`, an element, field or
entry of a literal -- stores a copy, as deep as the value holds structs, lists
and maps, so a later write to either place leaves the other as it was. A
named parameter is passed by value the same way: a function that writes it
writes its own copy and not the caller's, and so is a receiver a method
declares, whatever it is called. Two parameters are passed by reference
instead -- the `this` a method written in a struct's body binds, so such a
method that writes `this` writes the value it was called on, and a parameter
declared `ref[T]`, a method's receiver among them (see
[References](#references)). A struct may be
generic over type parameters:

```
struct Box[T any] { value T }
```

A struct may carry methods declared as `func StructName.method(…)` (see
[Functions and methods](#functions-and-methods)).

A struct's zero value holds each field's default, or its type's zero where the
field has none. A struct whose zero would hold the struct again has none, and
is an error: a field of the struct's own type, default or not, or of a type
whose zero holds it -- another such struct, a function answering it, an enum
whose first member carries it. An `option` or `list` field ends it, since its
zero is empty, and so does a written default of an enum field.

#### Enum types

An enum is a finite set of named members. A member is a name, not a value; the
grammar admits `name = value` so that a declaration describing a host
enumeration can record the host constant a member corresponds to, which does
not change what the member means in SNGL. A member is referenced through the
enum type's namespace
(`Status.active`) or, where the expected type makes the enum unambiguous, by
its bare name. A bare name is the member only where nothing in scope is
declared by it: beside a `var search`, `type=search` is the var, and an error
when the var is no `InputType`, so the member is written `InputType.search`.
Enums are comparable and may be used as map keys. An enum may
also carry methods.

A member may carry a type, its **payload**, and an enum may take type
parameters; a value then holds exactly one member and that member's payload:

```
enum Result[T any] {
    ok     T
    failed Failure
}
```

- Names listed with commas share the type written after them, as a struct's
  fields do: `a, b int` is `a int, b int`, and `ok T, failed Failure` gives
  each its own. A comma list is all atoms or all typed, so an atom beside a
  member with a payload goes on its own line or after a semicolon:
  `{ none; some int }`. A mark is written on one member and marks that one.
- A value is built as a struct literal naming one member,
  `Result[int]{ok=2}`, or `{ok=2}` where the type is expected. A member with
  no payload is written as any member is, `Shape.empty`.
- `r.ok` is an `option` of the payload, present only where `r` holds `ok`,
  so a null test narrows it; a member with no payload reads as a `bool`.
- `match var v = r { ok { … } failed { … } }` takes the arm of the member
  held, and in each arm `v` is that member's payload (see *The match
  statement*). Every match is exhaustive.
- The zero value is the first member's, with its payload's zero. An enum whose
  first member's zero would hold the enum again -- it carries the enum, a
  function answering it, or a struct whose zero holds it -- has none, and is
  an error.
- Two values are equal when they hold one member with equal payloads; an
  enum whose payloads do not all compare is not comparable, and one carrying
  payloads has no format unless it declares `format`.

#### Unit types

A unit type declares a set of suffixes. A suffix written `name = literal` is
**reduced**, defined as a multiple of an already-declared suffix; any other is
a **base**, which may name the type it counts in:

```
unit duration { ms int, s = 1000ms, m = 60s, h = 60m }
unit measurement { px, em, rem = 16em, vw, vh, pct }
```

A base counts in any number type -- `int`, `float`, or a sized one such as
`int8`, `uint64` or `float32` -- and in `float` where it names none. An `int`'s
size is the target's, so a literal of an `int` base is held to 2^53 either side
of zero, which every target holds; one of a sized base is held to its type's
range.
Between commas, bases sharing a type write it once, after the last, as a
struct's fields do (`{ col, row int }`), and either every base of a list has a
type or none does; one that differs goes on its own line or after a semicolon.
A suffix reducing to an integer base is a whole number of it.

A value of a unit type is a magnitude per base. `duration` has one base, so a
value is one integer counted in `ms`; `measurement` has five, so
`3px + 2em` is a single value holding 3 in `px` and 2 in `em`, and `2rem` is
32 in `em`. Unit literals (`5ms`, `2s`) have the unit type the position
expects (see [Unit literals](#unit-literals)). A literal of an integer base may
be written with a decimal where it converts to a whole number of the base:
`1.5s` is 1500 in `ms`, and `1.5ms` is an error.

- **Arithmetic** is per base: `+` and `-` combine two values of one unit type
  base by base, `*`, `/` and `%` by a number scale every base, and dividing two
  values of a single-base unit yields a dimensionless `float`.
  `-x` negates every base, and `x += y` is `x = x + y`, as each compound
  assignment is of its operator.
- **At the base's type.** Arithmetic on a base is that of the type it counts in:
  an integer divides truncating toward zero, so `1s / 7` is `142ms`, a sized one
  wraps at its width, and a `float32` rounds to one.
- **Scaling** takes a number of the type the base counts in, as two operands of
  any operator have one type: a duration is scaled by an `int`, not an `int64`
  or a `float`, and `d * 1.5` is an error, since nothing says which way to round
  it. A number literal takes the base's type. A base counting in a float is
  scaled by any integer also, and one of plain `float` by any number. A unit
  whose bases count in different integer types is scaled by none.
- **Equality** compares every base.
- **Ordering** (`<`, `<=`, `>`, `>=`) is defined only for a single-base unit;
  two values of a multi-base unit may each be the larger on a different base,
  so comparing them is an error.
- **Members.** A multi-base unit has one member per base — `m.px`,
  `m.em` — reading that base's magnitude, in the type the base counts in. A
  single-base unit has no members.
- **Conversion.** `int(x)`, `float(x)` and a sized type's own, `int64(x)`, read
  the magnitude of a single-base unit, counted in its base; on a multi-base unit they are an error, since
  there is no single number to produce. `string(x)` and interpolation print
  the magnitude per base, joined by plus signs (`3px + 2em`), with an all-zero
  value printed in the first declared base (`0px`).

The integer literal `0` is assignable to any unit type; other bare numbers must
be scaled by a unit literal (`5 * 1s`). Where an `option` of a unit is
expected, a unit literal and `0` are the unit's value, wrapped as any value
of the option's element type is.

### References

`ref[T]` is a mutable reference to a value of type `T`: what holds one goes on
seeing what the referenced cell becomes. `&x` makes one and `*r` reads through
it. References arise chiefly from reference loop variables (`for var &x = xs`),
which refer to the list's own elements
(see [The for statement](#the-for-statement)). A parameter declared `ref[T]`
is the caller's cell: `f(&x)` hands it `x`, a field of it is read and written
as one of the value is (`p.n = 5`), a method of it is called through it, and
the whole value is written with `*p = v`. What the function writes is `x`'s
when the call returns. It also accepts a plain `T`, which is then an ordinary
value — permitted only where the callee does nothing with the parameter but
read through it.

A component's `ref[T]` parameter is a [two-way parameter](#parameters), which
takes a plain value too, as where a cell of the instance starts.

`*` is the whole value: written where it is read, assigned, compared or given
as a `T`. A field, a method and an interpolation go through the reference
without it. It takes the place written after it, so `*box.checked` is
`*(box.checked)`, what the reference `box.checked` refers to, and an element of
a list is `(*xs)[0]`. A reference where a `T` is expected is an error, and so is
a declaration that would take its type from one, `var m = r`: a reference is
handed on, not kept.

A call writing back through a parameter is made in a statement of its own or
an expression the statement always evaluates once; one under `&&`, `||` or a
ternary's branch, in a loop's condition, or outside any statement is an error.
So is taking such a function as a value, since what calls a value cannot know
where its argument came from.

### Aliases

An **alias** names a type, or a [constraint](#generic-type-parameters), under
another name: `struct Name = Type`. It is what it names wherever it is
written, not a new type, so a value of one is a value of the other. It is
written with the keyword of what it names: `enum Name = Type` names an enum,
`unit Name = Type` a unit, and `struct Name = Type` anything else -- a
struct, an anonymous struct, a builtin type or a constraint, all of which are
declared as structs. Where its name stands for a declaration -- a literal
`Alias{…}`, a member `Alias.member`, a conversion `Alias(x)`, a method's
receiver `func Alias.m(this Alias)` -- it is the declaration it names. A
method is declared on a declaration, so an alias of an instance of a generic,
`struct Ints = Box[int]`, takes none.

An alias may take type parameters, which what it names may use and which a
use binds, each held to its own constraint. It may name another alias, and may
be named before it is declared, but not, through any chain, itself. It is
exported by case, like any declaration, and declared at a package's top level
only.

```sngl
struct Point {
    x int
    y int
}

struct P = Point

struct Box[T any] {
    value T
}

struct Boxed[T any] = Box[T]

enum Direction { up, down }

enum Dir = Direction

struct Count = int

func area(p P) => p.x * p.y

var b = Boxed[int]{value=1} // a Box[int]
var d Dir = Dir.down        // a Direction
```

### Type identity

Two types are *identical* when:

- they are the same predeclared type;
- they are both `list`, `option`, `iter`, or `ref` and their element types are
  identical;
- they are both `map` and their key and value types are identical;
- they are struct, enum, or unit types introduced by the same declaration; for
  generic structs the type arguments must also be identical pairwise;
- they are function types with identical signatures.

### Assignability

A value of type `A` may be used where type `B` is expected when any of the
following holds:

1. `A` and `B` are identical.
2. `A` is `null` and `B` is an `option` type or a function type.
3. `A` is `int` and `B` is `float`.
4. one of `A` and `B` is `string` and the other is a string-representable type
   (a standard-library type such as `color`, `date`, `time`, or `datetime`).
5. `A` is `list[S]`, `B` is `list[T]`, and `S` is assignable to `T` (lists are
   covariant in their element type).
6. `A` is `list[S]` and `B` is `iter[T]` with `S` assignable to `T` (the
   conversion that underlies `for` over a list).
7. `A` is `map[K, S]` and `B` is `map[K, T]` with `S` assignable to `T`.
8. `A` is `option[S]` and `B` is `option[T]` with `S` assignable to `T`, or `A`
   is `T` and `B` is `option[T]` (a bare value auto-wraps into an option).

The auto-wrap stores the value, not a reference to where it was read from: a
struct is a value in SNGL, so a later write to what was wrapped does not reach
the option.

```sngl
struct box {
    value int = 0
}

struct holder {
    inner option[box] = null
}

func wrapped() int {
    var b = box{value=3}
    var h = holder{inner=b} // h keeps what b was
    b.value = 99
    if h.inner != null {
        return h.inner.value // 3
    }
    return 0
}
```

### Conversions

An explicit conversion is written `T(x)`, naming a type and an operand. The
operand is typed as it would be on its own, whatever the conversion is wanted
as: in `uint8(n * 85)` with `n` an `int`, `n * 85` is an `int`. A number
literal written as the whole operand takes `T`, and must fit it (`uint8(300)`
is an error). The permitted conversions among primitives are:

- to `int` — from `int`, `float` (truncating), `string`, `bool`, an enum
  whose members carry no payload (the index of the member it holds, in the
  order the enum declares them), or a single-base unit;
- to `float` — from the same set as `int`;
- to `bool` — from `bool` or `string`;
- to a string-representable type — from `string` or from itself.

`string(x)` is no conversion: it is `x.format()`, the string `"{x}"` holds (see
[String interpolation expressions](#string-interpolation-expressions)), and is
rejected where x's type declares no format. Other conversions whose operand is
a struct, component, function, list, option, or `null` are rejected, and so
are `int` and `float` of a multi-base unit (see [Unit types](#unit-types)).
An alias of a primitive converts as the primitive does, named bare or through
its package (`api.UINT(n)`). A struct is no conversion's type: it is built by
a literal, and a `#[c.native]` handle, which has no fields, by a cast function
(`#[c.native("T", cast)]`) or by the C function answering one.

### Narrowing an option

A comparison against `null` says what a value is in the branch where the
comparison holds. Within that branch an `option[T]` reads as a `T`:

```sngl
func doubled(maybe option[int]) int {
    if maybe != null {
        return maybe * 2 // maybe is an int here
    }
    return 0
}
```

The narrowed thing is a *path*: a variable, parameter or loop variable,
extended by any number of struct field reads (`node.left`, `a.b.c`). An index
never extends one, since two spellings may name a single element.

The forms that narrow are:

- `if x != null { … }` — the then branch.
- `if x == null { … } else { … }` — the else branch.
- `x != null ? … : …` and `x == null ? … : …` — the matching arm.
- `a && b` — a null test in `a` narrows `b` and everything the whole condition
  guards. `a || b` is the same fact negated: a `== null` test in `a` narrows
  `b`.
- `if x == null { … }` whose block always leaves — its last statement is a
  `return`, `break` or `continue`, or an `if` or `match` each of whose
  branches ends so — narrows `x` for the rest of the enclosing block, which
  only the test failing reaches. So does `if x != null { … } else { … }`
  whose else always leaves.
- `for x != null { … }` — the body, from its start to the statement of it
  that assigns `x`. The head is tested again before each turn, so a body
  ends by assigning the next value to test:

```sngl
struct Node {
    next option[Node] = null
}

func length(start option[Node]) int {
    var count = 0
    var n = start
    for n != null {
        count += 1
        n = n.next // n is a Node up to here
    }
    return count
}
```

Every other form leaves the value an `option[T]`, so reading it as a `T` is
the ordinary type error rather than a silent wrong type.

A narrowing does not survive anything that could make the value absent again.
Within the branch -- the rest of the block after a branch that leaves, and in
a loop's body the statements before the one assigning the tested path, which
is a statement of the body itself rather than of a block nested in it --
assigning to the tested path or to a prefix of it, taking
its address, calling a method that mutates it, or — when the path is rooted at
package or component state a callee could reach — calling anything that
mutates state, is an error naming the write. A branch that narrows nothing
anybody read is unaffected, so `if x != null { x = null }` is legal.

A narrowing does not cross into a lambda. The body runs when the lambda is
called, which may be after the test has stopped holding. An event handler of
a node under a view's test is not part of the branch either: it runs when the
event fires, and the view tests again before anything reads the value, so
what a handler writes or calls leaves the test standing.

### Generic type parameters

Type parameters are introduced by a type-parameter list in brackets
(`[T any]`, `[K any, V any]`) on a struct, a function, a method's name, or a
component. Every type parameter names a **constraint** after its name: what a
type bound to it must be. A constraint is one `sngl:builtin` declares, or an
alias of one, and every file has them without an import:

| Constraint     | A type bound to the parameter must                                 |
|----------------|--------------------------------------------------------------------|
| `any`          | be anything                                                        |
| `anyStruct`    | be a struct, whatever its fields                                   |
| `anyFields`    | have fields: a struct, or a data component's record                |
| `fieldsOf[S]`  | have each of S's fields, at an equal type                          |
| `methodsOf[S]` | have a method fitting each function S declares                     |
| `comparable`   | be compared by `==`: see [Operator semantics](#operator-semantics) |
| `ordered`      | be ordered by `<`: a number, a single-base unit or a string        |

S is an anonymous struct, of fields for `fieldsOf` and of functions for
`methodsOf`. A struct is no constraint by itself: `[T struct { name string }]`
is an error, and so is `[T struct {}]`. A constraint is a constraint only, and
written where a value's type goes is an error: every value has a type the
program can name. A type parameter may also carry a default after its
constraint (`[T any = struct {}]`), used when nothing binds it; a constraint
is never a default, so a parameter with no default has none, and
`[T anyStruct = struct {}]` writes both. A default may not name its own
struct, directly or through another struct's default: a bare `t` is `t` bound
by its defaults, so `struct t[T any = t]` would never end, and is an error.

An [alias](#aliases) may name a constraint, `struct Formattable = methodsOf[…]`: a type satisfies the alias exactly when it satisfies what the
alias names, and where a function `methodsOf` names is called on, the alias
names the parameter it constrains.

`fieldsOf[S]` says the type has **at least** S's fields, each at an equal
type: `[T fieldsOf[struct { name string }]]` is any type with a `name` field
that is a `string`. Fields are matched by name and at equal types, not
assignable ones, and a named struct satisfies the constraint as readily as an
anonymous one, since the constraint is about fields, not identity. S's field
may not carry a default -- a constraint says what a type has, not what it
starts with -- and the defaults of a struct being measured play no part. Every
type bound to a parameter is held to its constraint: one an argument binds,
one written in brackets, a type's own argument, one the children of a slot
bind, a family's argument in a member's return position, and a default. A
type parameter bound to another is measured by the other's own constraint: a
`T anyFields` is no `anyStruct`, and a `T fieldsOf[…]` is an `anyFields`.

S's field may name another type parameter of the same list, or the one it
constrains: `[T any, U fieldsOf[struct { value T }]]` is a `U` whose `value`
is whatever `T` is, and `[T fieldsOf[struct { next option[T] }]]` a type whose
`next` holds one of its own type. The field is measured with the list's other
parameters bound, and where one is not -- nothing written or passed binds it
-- the field of the type bound to the parameter it constrains does, so
`valueOf(Cell{value=1})` binds `T` to `int`. A default binds its list the
same way where its declaration is checked.

`methodsOf[S]` declares functions, each written as a method in a struct's
body is and conventionally without one: `[T methodsOf[struct { const func format() string }]]` is any type with a `format` that a call of that shape
fits. A type's method satisfies a constraint's function when it has the
function's name, each of the function's parameters is one of the method's of
that name at an equal type, every other parameter of the method has a default,
it returns an equal type, and it is `const` where the function is. A
constraint's function takes no body and no type parameters. A parameter of one
may have a default, which lets a call through the constraint leave it out;
the default is a constant -- a literal, an enum member, or a `const` naming
one -- and the method must declare the same default for that parameter.
`methodsOf` asks for nothing else, so any type with those methods satisfies
it, a builtin type, an enum and a list included. A function's parameter may
name the type parameter it constrains or another of the list, as a field may.

```sngl
func hex[T methodsOf[struct {
    const func format(base int) string
}]](v T) => v.format(16)

var a = hex(255) // "ff": int.format also takes width and pad, which have defaults
```

Two values of a `T comparable` compare with `==` and `!=` as two values of the
type bound to it do: `func same[T comparable](a T, b T) => a == b`. No other
type parameter's do, but for a `T ordered`'s, since what `<` orders `==`
compares too: a type parameter is `comparable` only where its own constraint
is that or `ordered`. A list of one is searched with `contains()` and
`indexOf()`. A type parameter is not compared with `null`, which it may have
no way to be; an `option[T]` is, whatever `T` is.

Two values of a `T ordered` compare with `<`, `<=`, `>` and `>=` as two values
of the type bound to it do: `func larger[T ordered](a T, b T) => a < b ? b : a`. A list of one sorts with `sort()`. A type parameter is `ordered` only
where its own constraint is.

In a generic body a value of a constrained `T` has the fields `fieldsOf`
names, typed from the constraint, and the functions `methodsOf` names, and
nothing else: `v.name` reads a field, `v.format(16)` calls the bound type's
own method of that name, with its defaults for any parameter the constraint
does not declare, and any other member is unknown. A spread of a `T` binds
those fields by name, as a struct's spread binds its own.

```sngl
struct User {
    name string
    age  int
}

func nameOf[T fieldsOf[struct {
    name string
}]](v T) => v.name

var a = nameOf(User{name="ann"}) // User may have other fields
var b = nameOf({name="anon"})    // an anonymous struct
```

An anonymous struct type may name a type parameter wherever a type is
written -- a parameter, a result, a field, a variable, a list's element, an
option: `struct { v T }` is the anonymous struct whose `v` is whatever `T` is
bound to. A call binds `T` from the field of that name in the argument, as it
binds one from a list's element, and once `T` is bound the type is the
anonymous struct written with that type, since two anonymous structs with the
same fields at equal types are one type. Its `T` is the parameter in scope
where it is written, so two declarations each writing `struct { v T }` name
two parameters.

```sngl
func unwrap[T any](w struct {
    v T
}) T {
    return w.v
}

func wrap[T any](x T) struct {
    v T
} {
    return {v=x}
}

var one = unwrap({v=1}) + 1 // T is int
var two = unwrap(wrap("w")) // T is string
```

The bracket after a declaration's name is also where an override names the
target it implements (`component ui.vbox[platform]`, see
[Target-dependent code](#target-dependent-code)), and the constraint is what tells
the two apart: a target is a name or a qualified name alone, so a bracket whose
first name is followed by `]` or `.` is a target and one whose first name is
followed by a type is a type-parameter list. `func first[T]` is therefore an
override of a target named `T`, not a generic function.

A method on a generic type restates its receiver's parameters by name, since
the type's declaration already constrains them, and in its parameters and
body each is what that declaration says it is:
`func list[T].map[U any](this list[T], f func(T) U) list[U]`. The `.` after
the bracket is what makes it a receiver's. The method names its receiver as
its first parameter, as one on a concrete type does, and one with no such
parameter is static (see [Functions and methods](#functions-and-methods)). A receiver's list may instead write a constraint
for a parameter its declaration constrains to `any`, which narrows it: the
method belongs to a receiver only where the type bound to that parameter
satisfies the constraint, and in its body the parameter is what the
constraint says. `func list[T ordered].sort(this list[T])` is a method of a `list[int]`
and no method of a `list[bool]`, and a call of it on one is an error. Written
for one parameter, the list writes one for each, `any` for those it leaves
alone (`func pair[K any, V ordered].least(this pair[K, V])`), and none takes a default.
Writing a parameter its declaration constrains with anything but `any` or
that same constraint is an error.

In a type position the arguments are written in brackets (`Box[int]`,
`map[string, int]`). At a call site they may be written the same way, after
the name of the func, method, component or struct being instantiated:
`empty[int]()`, `xs.map[string](f)`, `tagged[int](v=1)`, `Box[int]{value=3}`.
A bracket after a name is an index too, and which it is depends on what the
name is: on a declaration it holds type arguments, and on a value it holds one
index. The written arguments bind a prefix of the declaration's own type
parameters -- a method's own, after its receiver's -- inference binds the rest,
and a default fills what neither reaches. A bracket holds a type or an
expression, so any type may be written there: `apply[func(int) bool](fs)`,
`Box[struct { n int }]{…}`. A func literal with no body is the func type it
spells, and a struct declaration with no literal after it the struct type,
wherever an expression goes; a value that is a type is an error.

Where nothing is written, a type parameter is bound by inference:

- A **receiver type parameter** of a method on a generic type is bound from the
  receiver's concrete type. For `func list[T].first(this list[T]) T`, a call on a
  `list[int]` binds `T = int`, so the result type is `int`.
- A **method type parameter** is bound from the call's argument types,
  typically through a function argument's result type. For
  `func list[T].map[U any](this list[T], f func(T) U) list[U]`, calling `xs.map(g)` on a
  `list[int]` with `g : func(int) string` binds `T = int` and `U = string`,
  yielding a `list[string]`.

Inference walks parameter and argument types structurally, recursing through
function signatures and type arguments, and substitutes the bound types into the
signature's result.

A **component's** type parameters are bound from its arguments, and a slot's
content is an argument: the children written in a slot typed `component T` bind
`T` to the family they belong to (see [Trees and families](#trees-and-families)).

## Declarations and scope

A *declaration* binds a name to an entity — a constant, variable, function,
component, type, import namespace, or loop variable — within a region of the
program text called a *scope*.

### Declaration order

The order of top-level declarations is not significant. Every top-level name —
a type, constant, variable, function, or component — is visible throughout its
package regardless of where it is declared, and a reference need not follow the
declaration it resolves to in source order. An imported namespace is in scope
throughout the file that imports it.

A declaration may not read itself through its initializer, directly or through
other declarations: a constant, a package or component variable, a function
either one calls, or a node's property read through an `#id`. Such a cycle is
an error. A lambda's body is not read until it is called, so a variable's
initializer may hold one that reads the variable.

### Scopes

Scopes nest from the innermost outward:

- the **built-in scope**, holding the ambient declarations of `sngl:builtin` —
  the predeclared types and identifiers;
- the **package scope**, holding the package's top-level declarations and, per
  file, that file's import aliases and the names its dot imports lift;
- a **component scope** for each component, holding its parameters, variables,
  nested functions, nested components, and nested types; a component nested in
  another body also sees that body's declarations;
- a **function scope** for each function or method body, holding its
  parameters. A `func` declared inside a function body is hoisted rather than
  closed over: it sees its sibling declarations and the scope its enclosing
  function was entered from, but not that function's parameters or locals;
- a fresh **block scope** for each `if` branch, `else` branch, `for` body, and
  nested statement block, holding that block's local variables;
- a **loop scope** wrapping a `for` body, holding the loop variables.

Lookup proceeds outward through the enclosing scopes. A name declared in an
inner scope **shadows** the same name in an outer scope; package declarations
shadow built-in and imported declarations of the same name, which is how user
code overrides a library entity. Declaring the same name twice in one scope is an
error. Methods attached to a type (`func Type.m`) occupy that type's method set
rather than a value scope, and are not shadowed: a program may add a method to a
library type, but one the library already declares is a duplicate declaration.

### Predeclared identifiers and the library tiers

Apart from `bool`, everything predeclared is an ordinary declaration
in `sngl:builtin`: the scalar and collection types (`int`, `float`, `string`,
`color`, `list`, `map`, `option`, `ref`, `iter`) with their methods; the
constraint `any`; the constants
`true`, `false` and `null`; the compile-time context
`host`; the `platform` target-identity type; the `error` type; and the compiler's node
constructs `effect`, `context` and `boundary`. That package is in
scope in every file implicitly and cannot be imported explicitly; it is the
only implicit import in the language.

`host` is the platform showing the part of the tree that reads it, a
[compile-time context](#contexts): at the root it is the platform a build is producing. Its type is
`platform`, which has no literal: a value of it is the
node a platform's own package declares, read as a value, so a
platform is compared as
`host == html.platform` (after `import html "sngl:platform/html"`), and
`host == "html"` is a type error. The comparison folds at build time and
the branch not taken is removed. See
[Target-dependent code](#target-dependent-code).

Nothing here is a keyword. `true`, `false`, `null` and the rest resolve through
the scope chain like every other name, and a declaration of your own by one of
those names shadows it — the grammar reserves none of them.

Everything else the standard library provides is imported, and each directory
under `lib/` is one package, `lib/<path>` being `sngl:<path>`:

| Package               | Provides                                                                                                     |
|-----------------------|--------------------------------------------------------------------------------------------------------------|
| `sngl:ui`             | the portable components, `window`, the `node` family, `Style`, the style enums, `measurement`                |
| `sngl:ui/draw`        | `canvas` and the 2D `shape` family it hosts                                                                  |
| `sngl:ui/markup`      | inline rich text: the `span` family, `richText`, and the block components a document is written in           |
| `sngl:ui/markup/md`   | the vocabulary of the `md:` scheme, such as the `order` mark                                                 |
| `sngl:build`          | the families a root and an artifact hold, the `platform` identity type, and `build.opt`                      |
| `sngl:x/gen`          | what a target package says about what it generates                                                           |
| `sngl:x/gen/cache`    | what a generated file records it was generated from                                                          |
| `sngl:time`           | `date`, `time`, `datetime`, `duration`, `timer`                                                              |
| `sngl:seq`            | `count`, `range`, `step`: the `iter[int]` sequences a counting loop walks                                    |
| `sngl:family`         | the `crosses` and `eventless` marks, and the `one[T]` slot count                                             |
| `sngl:math`           | `pi`, `tau`                                                                                                  |
| `sngl:async`          | `start`, `compute`, `query`, and `Lifetime`: what a request belongs to, ended to stop it                     |
| `sngl:dialog`         | `Alert`, `File`                                                                                              |
| `sngl:store/settings` | `kept`, `load`, `save` and the `store` context: values an app keeps from one run to the next                 |
| `sngl:store/secret`   | `save`, `load`, `forget`, `available` and the `store` context: a named secret in the platform's secure store |
| `sngl:test`           | `Test`                                                                                                       |
| `sngl:i18n`           | the translation surface `$"…"` lowers to                                                                     |
| `sngl:macro`          | the marks a package writes to describe its own declarations (`foreign`, …)                                   |

A library package is imported under an alias, conventionally its last path
segment, and its members are written qualified:

```sngl
import ui "sngl:ui"
import draw "sngl:ui/draw"

ui.app(title="Shapes") {
    draw.canvas(width=100px, height=100px) {
        draw.circle(cx=50, cy=50, r=20)
    }
}
```

The dot form, `import . "sngl:ui"`, is also legal and flattens the package's
declarations into the file so they are written unqualified; the qualified form
is the recommended one. Imported packages register beneath the package scope,
so a top-level declaration named like a library entity takes precedence over it
within the package.

A library package may carry macros next to the declarations they apply to:
`import family "sngl:family"` brings the `#[family.crosses]` mark beside the
`family.one` count it qualifies a rest slot with (see
[Trees and families](#trees-and-families)).

Packages under `sngl:internal/` are the compiler's own tier. They declare the
intrinsics a backend implements natively and the marks that identify built-in
constructs. Only library source may import one; a program's import of one is an
error.

### Package comments

A run of line comments at the top of a file, separated from what follows by a
blank line, documents the package rather than the declaration below it. The
text is markdown. Where several of a package's files carry one, they are
concatenated in load order, separated by blank lines; that order is
unspecified, so prose whose sequence matters belongs in one file.

### Exported and unexported names

A name is **unexported** if it begins with an underscore (`_`), and **exported**
otherwise. The distinction governs cross-package access only: an unexported
name is freely referenced anywhere within the package that declares it, but is
not reachable from another package. That covers three routes — a qualified
reference (`ns.name`), a name lifted by a dot import, and a **member reached
through an imported declaration**: importing a type does not carry its
unexported fields or methods with it.

<!-- SNGL-nocheck -->

```sngl
// package w
struct Box {
    v       int = 0
    _hidden int = 0
}

func Box._secret() => 42
```

Given `import w "w"`, a value of `w.Box` exposes `v` but neither `_hidden` nor
`_secret`. The rule holds wherever a member is named, not only on a field read:
a struct literal (`w.Box{_hidden = 2}`), a method call, an enum member reached
through its type (`w.Mode._B`) or resolved bare against an expected enum type,
and an assignment target are all rejected alike.

### One name, one meaning

A name has one meaning over the scope its binding has. A top-level declaration
is package-wide, so two files of one package declaring the same name is an
error. An import binds into one file, so two imports claiming one alias, two
dot imports lifting one name, or a declaration taking a name one of the file's
import aliases binds are errors within that file. None of these has a
tiebreak, so resolving by source order would make meaning depend on ordering.

The single exception is shadowing, where only one of the two bindings is
written in this package: a declaration may shadow a name that a dot import
lifted, including a built-in. This is what lets a package define its own `text`
or `color` over the library's.

The rule covers every kind of declaration — types, components, free functions,
constants and variables alike — and the alias an import binds. Where a name is
genuinely taken, an alias resolves it: an import chooses its own alias, so
`import d "sngl:ui/draw"` reaches a package under a name nothing else in the
file claims.

Two bindings that mean the same package are a restatement, not a conflict. The
standard library exposes the intrinsic namespaces it imports, so a file may
also import one of them by name without colliding.

Inside a body the same principle applies to a narrower scope: a duplicate
local constant, a duplicate component-level variable, and a `for` loop binding
one name to both of its variables are all errors.

## Constants and variables

<!-- BEGIN GENERATED: grammar-constants-variables -->

```ebnf
ConstDecl = 
    "const" ( ConstSpec
    | "(" { ConstSpec [ "," | ";" ] } ")"
    | FuncDecl
    | ComponentDecl )

ConstSpec = IdentList [ Type ] [ "=" Expr ]

IdentList = IDENT { "," IDENT }

VarDecl = 
    "var" VarSpec
    | "var" "(" { VarSpec [ "," | ";" ] } ")"

VarSpec = IdentList [ Type ] [ "=" Expr ] { VarHandler }

VarHandler = "@" IDENT [ "(" [ ParamList ] ")" ] StmtBlock

```

<!-- END GENERATED: grammar-constants-variables -->

A `const` declaration binds an immutable name. Its initializer must be a
*constant expression*: a literal (including a list, map or struct literal whose
elements are constant), an enum member, an operator applied to constant
operands, a primitive conversion, a reference to another constant, one of the
predeclared constants `true`, `false`, `null`, or a
call to a [const function](#const-functions) with constant arguments. A constant initializer may not reference a variable, an ordinary
function, or a context. Constants may refer to one another in any source order.
Assigning to a constant is an error.

A `var` declaration binds a mutable name. The type may be given explicitly,
inferred from the initializer; a declaration with neither is an error.
A variable initializer is evaluated **once**; it provides the initial value
only and does not establish a reactive dependency. A derived value that should
recompute when its inputs change must be a function, not a variable (see
[Reactivity](#reactivity)).

Both forms have a grouped variant — `const ( … )` and `var ( … )` — that lists
several specifications inside parentheses. A `var` takes no handler: code that
runs after a write to one is an [effect](#effects) keyed on it.

A `var` marked `#[macro.untracked]` is ordinary storage and takes no part in
[reactivity](#untracked-variables).

### The const prefix

`const` says *this is known at compile time*, and so takes no part in
reactivity. Before a name it declares a constant. Before another declaration, or
before the type of a parameter, it says the same thing of what that declaration
produces or that parameter takes:

| Written                              | Means                                                                  |
|--------------------------------------|------------------------------------------------------------------------|
| `const func f(…)`                    | [f is pure](#const-functions): its value depends only on its arguments |
| `const component c(…)`               | [c's render depends only on its props](#const-components)              |
| `name const T` (a parameter or prop) | the argument is constant at every call site                            |
| `name const component(…)` (a slot)   | every population of the slot is a const render                         |

A **const parameter** — of a function or a component — requires every call
site's argument, and the default, to be a constant expression; inside the body
a read of the parameter is one, so it may flow into `const(…)`, a constant
initializer, or another const parameter. The build then folds the argument to a
literal and reports one it cannot fold. `const` heads the parameter's type and
is not part of it: a parameter with no written type is `name const = value`, no
type nested in another may say it, and `f const func(int) int` says that the
argument is constant, not that the function is pure. `const` is refused on a lambda's, a
handler's, or a slot population's parameter, since what supplies those is not a
call site; on a `ref` parameter; and beside `#[construct]`, which it
already implies.

A loop variable is not a constant, so it is no argument for a const prop, with
one exception. Where the component draws nothing and only declares what an app
is built with (a node of `sngl:platform/android/manifest`, `res` or `apk`, or a
component whose body holds only those), a variable of a loop over a constant list is constant in
each iteration, and each iteration declares its own:

```sngl
import manifest "sngl:platform/android/manifest"

const component links(schemes const list[string]) manifest.componentEntry {
    manifest.intentFilter {
        manifest.action(name="android.intent.action.VIEW")
        for var scheme = schemes {
            manifest.data(scheme=scheme, host="example.com")
        }
    }
}
```

## Functions and methods

<!-- BEGIN GENERATED: grammar-functions -->

```ebnf
FuncDecl = "func" FuncName FuncTail

FuncTail = 
    "(" [ ParamList ] ")" FuncBodyTail
    | FuncBodyTail

FuncBodyTail = 
    "=>" Expr
    | [ Type ] [ StmtBlock ]

FuncName = ( IDENT | "component" ) { "." IDENT | "[" IDENT FuncNameBracket }

FuncNameBracket = 
    "]"
    | "," IDENT { "," IDENT } "]"
    | "." IDENT "]"
    | TypeParamRest

TypeParamRest = Type [ "=" Type ] { "," TypeParam } "]"

TypeParamList = "[" TypeParam { "," TypeParam } "]"

TypeParam = IDENT Type [ "=" Type ]

TargetIndex = "[" IDENT [ "." IDENT ] "]"

ParamList = Param { "," Param } [ "," ]

Param = { MacroAttr } ( IDENT [ "const" [ Type ] | Type | "." IDENT [ TypeArgs ] | TypeArgs ] | KeywordType ) [ "=" Expr ]

KeywordType = 
    "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

```

<!-- END GENERATED: grammar-functions -->

A function has one of two bodies, and no third form exists:

- a **block body** — `func name(params) [Type] { … }` — whose return type
  annotation is optional and required only when the function returns a value:
  a `return` with a value in one that writes none is an error;
- an **expression body** — `func name(params) => expr` — whose result type is
  always inferred and which therefore may not carry a return type annotation.

A function that returns a value may not mutate the program's state; see
[Purity](#purity).

The form `func name(params) -> Type` is not valid syntax, and `->` appears
nowhere in the grammar: a function type writes its result type directly after
the parameter list, `func(int) string`.

A block body may also be omitted. A function with no body is a *signature*,
and the checker requires its body to come from somewhere the declaration names:
a `#[macro.foreign]` mark describing a host function, or a per-target override
(see [Target-dependent code](#target-dependent-code)).

A parameter is a name with an optional type and an optional default value. The
parameter list itself is optional: `func now => …` declares a parameterless
function. A parameterless function is a *computed* value (see
[Reactivity](#reactivity)); where it is read as a value in a node property, an
interpolation, or a condition, it is called implicitly. Elsewhere it is a value
of function type and is called explicitly.

The last parameter may be **variadic**, written `...T`: it collects the
positional arguments past the others, and the body reads it as a `list[T]`.
`func sum(first int, rest ...int)` is called as `sum(1)`, `sum(1, 2, 3)` or
`sum(1, ...xs)`, where a list spread contributes its elements. A spread of a
struct keeps its meaning, naming parameters by its fields. A variadic parameter
given no arguments is the empty list, so it takes no default.

A **method** is a function whose name is qualified by a receiver type,
`func Type.method(…)`, which may be another package's, named through its
import: `func http.Response.fine(…)`. Type parameters may appear after the
receiver type (receiver-level: its names, or a constraint for each, which
narrows one the type's declaration leaves `any` and restates any other) and
after the method name (method-level, each naming its constraint); see
[Generic type parameters](#generic-type-parameters). A method is dispatched on
the type of the receiver expression. Declared outside its type, a method
names its receiver as its first parameter, of the receiver's type or a `ref` to it:
`func Money.plus(m Money, cents int)` is called as `m.plus(5)` and as
`Money.plus(m, 5)`. The receiver is a copy, as any parameter is, whatever it
is called. One declared `ref[T]` is the caller's cell, so a write to it is a
write to the value the method was called on: `func Money.add(m ref[Money], cents int)` is called as `m.add(5)`, which hands it `m` as `&m` would, and
as `Money.add(&m, 5)`. So it is called on a place, as `&` takes one: not on a
`const` or a call's result, where the write would land nowhere. A method with no such parameter is static, called on
the type, `Money.zero()`, and its body has no `this`. On a generic type it
may be called on the type at its arguments, `Box[int].empty()`, which bind
the type's parameters where no argument would; `Box.empty()` binds them from
the type the call is expected to be. A `func` written inside a `struct` or
`enum` body is a method of that type, and its body reads the receiver's fields
by bare name. A `func` written in a component body is a method of the
component.

A **function literal** (`FuncLit`) is an anonymous function written `func(params) => expr` or `func(params) [Type] { … }`; it is an ordinary expression of
function type and may capture variables from the enclosing scope. It
captures the variable, not the value it held: a write the enclosing code
makes after the literal is evaluated is what the literal reads, a write the
literal makes is what the enclosing code reads, and every function value
made from literals capturing one variable shares it, a copy of one
included. A captured variable lives as long as a function value that
captured it, past the end of the call that declared it.

How deep calls may nest, and how deep a value may nest inside another, is
limited by the target. A program past either limit stops; it never runs on
with memory the overflow wrote.

### Purity

Every function is classified by its effect on state:

- **pure** — reads neither variables nor state, only its parameters;
- **read-only** — reads variables but writes no state;
- **mutating** — writes at least one state variable.

An [untracked variable](#untracked-variables) is not state, so writing one
does not make a function mutating; a function that reads or writes one is
read-only and never pure.

The classification follows from the body and what it calls. It is *inferred*,
and promises nothing to a caller: a change to the body changes it.

**A function that returns a value may not mutate.** A function, a method or a
function literal whose result is a value is pure or read-only, and one that
writes is an *action*, which returns nothing and so is called as a statement.
The order in which the parts of an expression are evaluated therefore does not
show in the program's state: `slots[at] = next()` writes one slot whichever of
`at` and `next()` is evaluated first.

What a function may not write is anything that outlives the call or belongs to
its caller: a variable of the package or of a component, a two-way prop, a
prop of a node, what a `ref` parameter points to, the receiver of a method
written in its type's body, or a variable a function literal captured. It may
not emit an event, whose handler may write. Nor may it do any of these through
an action it calls, or through a function value that returns nothing and that
it runs. The error is at the write, or at the call that reaches it.

What a function declares is its own. It may write its locals, and its
parameters, which are copies, directly or by calling an action on them:

```sngl
func sorted(xs list[int]) list[int] {
    xs.sort()
    return xs
}
```

Making a function literal is not running it, so a function may return an action
that writes. A function that runs an action it is handed mutates what that
action does, which is judged where it is handed one: `run(f)` is an error in a
function that returns a value if `f` writes state, and an event handler may
make the call. Handed such an action, a call is best a statement of its own:
beside others in an expression, when its writes land is the target's to say.

An effect of the host is not the program's state. A native, an intrinsic or an
imported function may return a value and have one -- a dialog answered, a
request sent, a random number drawn -- and a function that returns a value may
call it. A call of one is taken to write each `ref` it is handed, and to run
each function. Which of two host effects in one expression comes first is the
target's to say.

**A function marked `#[macro.untracked]` is exempt**: it may return a value and
write state, for a counter that hands out the number it issued or a method a
host calls and wants an answer from. Its writes are writes like any other and
update what depends on them; the exemption is from the rule alone. What it
gives up is the rule's guarantee. A caller is not told that it writes, and
`slots[at] = next()`, where `next` is marked and writes `at`, writes the slot
the target's order of evaluation picks. Ordering such a call is the author's
to do, by making it a statement of its own: `var n = next()`. The mark goes on
a function or a method, and on no function literal, which is judged by the rule
wherever it is written.

### Const functions

`const func` *declares* a function pure, and only a declared one is a
compile-time value: a call to it with constant arguments is a constant
expression, which `const(…)`, a constant initializer and a const parameter
accept. The declaration is a contract the checker holds the body to. The body
may read its parameters, its own locals and constants, and call only other
`const func`s; its locals are the call's own and may be written. Reading or
writing a variable, reading a context, emitting an event, or calling a function
that is not const is an error naming what was reached.

A const function with no body — a host identifier, an intrinsic, an import — is
trusted, since nothing in the program says what the host does. The Go importer
reads `//sngl:pure` and the TypeScript importer its pure doc tag as `const`.
The compiler may run a const function at build time, so one wrongly declared
const runs during a build.

### Asynchrony

A function is *asynchronous* if it transitively calls an asynchronous primitive
(for example a host-language import that returns a promise). Asynchrony
propagates along the call graph to a fixed point. An asynchronous function that
takes parameters may not be used in a *reactive expression* (a property of a
visual node), because the reactive update mechanism keys a single cached result
per computed and cannot distinguish per-argument results; asynchronous calls
are permitted in event handlers and ordinary function bodies. Constructing a
function literal is not calling it: a body that only builds a closure over an
asynchronous call is not itself asynchronous.

A call that both waits for an answer and acts on the user or the world to get
it, as `Alert.confirm` of `sngl:dialog` does, may not be made while a view is
drawn: neither a variable's initializer, a property, the head of a view's
`if`, `match` or `for`, nor the value a context is provided with may make it,
directly, through a function or through a function value. A parameter that is a
function counts as each function the program hands it anywhere, so a view may
not call `apply(plain)` where a handler calls `apply(asks)` and `asks` waits for
an answer. A function read out of a container counts as each function the
program puts there, and a view may not call one where any of them waits, whether
or not it acts on anything. An event handler that calls one is suspended
until the answer arrives, while the program goes on drawing and handling other
events, and then runs from the call on. What it calls after a wait, in a
branch or in a function it calls included, runs on the thread that draws. A
function that waits has ended when its caller goes on, whether it is called by
its name, for its value or through a function value, and what it wrote before a
wait is what it, and everything else, reads after it.

`async.start(f)` calls `f` without waiting for it, and that is all it does: the
statement after it runs once `f` has ended or has reached its first wait,
whichever comes first. A function that waits for nothing has therefore ended
when `start` returns. `start` makes no thread, and what `f` does to the
program's state, before a wait or after one, it does on the thread that draws,
as an event handler does. A computation in it holds up the screen as one in a
handler does.

`async.compute(f)` is a wait for what `f` works out, off the thread that draws:
the program goes on drawing and handling events however long `f` takes. `f` is
a function literal or a [const function](#const-functions). A literal may read
any variable, whose value is copied where `compute` is called, so nothing
written later shows in the answer; it may call only a const function, and may
read no context, no node and no variable holding a function. Neither may the
answer hold a function.

```sngl
import async "sngl:async"
import seq "sngl:seq"
import ui "sngl:ui"

const func squares(n int) int {
    var t = 0
    for var i = seq.count(n) {
        t = t + i * i
    }
    return t
}

component main {
    var total = 0

    ui.button(text="Add up", @click {
        total = async.compute(func() => squares(100000))
    })
    ui.text("Total: {total}")
}
```

## Expressions

An expression denotes a value. Operators combine sub-expressions according to
the precedence and associativity in the table below; primary expressions are
operands.

<!-- BEGIN GENERATED: grammar-expressions -->

```ebnf
Expr = TernaryExpr

TernaryExpr = OrExpr [ "?" Expr ":" Expr ]

OrExpr = AndExpr  { "||"  AndExpr  }

AndExpr = EqExpr   { "&&" EqExpr   }

EqExpr = CmpExpr  { EqOp  CmpExpr  }

CmpExpr = AddExpr  { CmpOp AddExpr  }

AddExpr = MulExpr  { AddOp MulExpr  }

MulExpr = UnaryExpr { MulOp UnaryExpr }

EqOp = "==" | "!="

CmpOp = "<" | "<=" | ">" | ">="

AddOp = "+" | "-"

MulOp = "*" | "/" | "%"

UnaryExpr = 
    PostfixExpr
    | "!"  UnaryExpr
    | "-" UnaryExpr
    | "&"   UnaryExpr
    | "*"  UnaryExpr
    | "const" UnaryExpr

PostfixExpr = PrimaryExpr { ExprPostfixOp }

PrimaryExpr = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | FuncLit
    | Match
    | StructDecl [ StructLitBody ]
    | ImportExpr StructLitBody
    | IDENT [ StructLitBody ]

ImportExpr = "import" "(" STRING ")" "." IDENT

ExprPostfixOp = 
    "." IDENT [ StructLitBody ]
    | "[" IndexList "]" [ StructLitBody ]
    | "(" [ ArgList ] ")"

StmtPostfixOp = 
    "." IDENT
    | HASH
    | "[" IndexList "]"
    | "(" [ ArgList ] ")"
    | [ "(" [ ArgList ] ")" ] StmtBlock

IndexList = IndexElem { "," IndexElem }

IndexElem = 
    Expr
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | EnumDecl
    | UnitDecl

```

<!-- END GENERATED: grammar-expressions -->

### Operator precedence

From lowest to highest binding:

<!-- BEGIN GENERATED: precedence -->

| Precedence | Operators                           | Associativity | Description    |
|------------|-------------------------------------|---------------|----------------|
| 1          | `? :`                               | right         | Ternary        |
| 2          | <code>&#124;&#124;</code>           | left          | Logical OR     |
| 3          | `&&`                                | left          | Logical AND    |
| 4          | `==`, `!=`                          | left          | Equality       |
| 5          | `<`, `>`, `<=`, `>=`                | left          | Comparison     |
| 6          | `+`, `-`                            | left          | Addition       |
| 7          | `*`, `/`, `%`                       | left          | Multiplication |
| 8          | `!`, `-`, `&`, `*`, `const` (unary) | right         | Unary          |
| 9          | `.`, `[]`, `()`                     | left          | Postfix        |

<!-- END GENERATED: precedence -->

The comparison operators order two numbers of one type, two values of a
single-base unit, or two strings, which compare character by character by
their codes: `"apple" < "fig"`, and `"pear" < "pears"`.

The ternary operator `c ? a : b` evaluates `a` when `c` is true and `b`
otherwise; `c` must be `bool`. Where one arm is an `option[T]` and the other a
`T`, the ternary is the `option[T]`: `o == null ? 1.0 : o` handed to an
`option[float]` parameter is that option. Otherwise one arm's type is
assignable to the other's, or an arm is `null`: a bare name in an arm is
whatever the scope binds under it, so where a component is named `grid`,
`ok ? flex : grid` is an error rather than two members of an enum, and the
member is written `Display.grid`. The unary operators are `!` (logical negation,
on `bool`), `-` (numeric or unit negation), `&` (reference), `*`
(dereference), and `const` (constant assertion).

### Operands

Operands are literals, identifiers, parenthesized expressions, list literals,
struct and map literals, function literals, interpolated and translatable
strings, and color and unit literals. An event name is not an operand: the
`@` sigil belongs to an event's handler and a `var` handler, and an event is
referred to by its bare name. An
element reference (`#id`) is not an operand either; it appears only as a
postfix declaration tag (see [Element references](#element-references-1)).
A type's name is no value either: it is written only to be called, as a
conversion (`float(n)`), to select from (`Status.active`, `color.hex(c)`), or
as what a `for` walks (`for var m = Method`).
Nor is a component's name, outside its own body: it is rendered as a node,
`shown(…)`, and inside the body it names the component's own state
(`main.log`).

<!-- BEGIN GENERATED: grammar-literals -->

```ebnf
ListBody = [ ListElem { "," ListElem } [ "," ] ]

ListElem = "..." Expr | Expr

StructLitBody = "{" [ AnonField { ( "," | ";" ) AnonField } [ "," | ";" ] ] "}"

AnonStructLit = "{" [ AnonField { ( "," | ";" ) AnonField } [ "," | ";" ] ] "}"

AnonField = 
    "..." Expr
    | Expr [ "=" Expr ]

FuncLit = "func" [ "(" [ ParamList ] ")" ] FuncBodyTail

```

<!-- END GENERATED: grammar-literals -->

A **list literal** `[a, b, …]` may contain spread elements `...xs`. A **struct
literal** is written `Name{field = value, …}` (named) or `{field = value, …}`
(anonymous), and may spread another struct's fields with `...other` -- an
anonymous literal that spreads takes its type from where it is written, since
which fields a spread writes depends on their values; the same
brace syntax denotes a **map literal** when a map type is expected, and writes
each key once. A struct
literal whose head is a bare identifier is recognized only outside condition
position, where a following `{` would otherwise begin a statement block (see
[Condition expressions](#condition-expressions)).

A struct literal of a named type holds every field of its type. A field the
literal neither writes nor takes from a spread holds its declared default, or
its type's zero value where the declaration gives none: an `option` is
`null`, a number `0`, a string empty, an enum its first member and a struct
its own fields' defaults. A literal leaving a field out and one writing that
value are the same value, and nothing can tell them apart. A value whose
absence means something is an `option`, or an enum leading with a member that
says so (`ui.Style`'s `unset`). Fields are written in order, and a spread
writes each field of its operand that does not hold its type's zero value over
what came before it, a declared default other than the zero included. A field
written after a spread is the literal's own whatever it holds. So
`{display=flex, ...style}` lays a caller's Style over a component's look: what
the caller left unset leaves the look's.

```sngl
struct Box {
    w int = 4
    h int
}

var a = Box{h=1}            // {w = 4, h = 1}
var b = Box{w=2, ...a}      // {w = 4, h = 1}: a's w is 4, not int's zero
var z = Box{w=0}            // {w = 0, h = 0}
var c = Box{w=2, h=3, ...z} // {w = 2, h = 3}: z holds both at their zero
var d = Box{...a, w=0}      // {w = 0, h = 1}
```

### Selectors, indexing, and calls

A primary expression may be followed by postfix operators:

- `.field` or `.method` — member selection (a named node is addressed the same
  way, `c.id.value`, and an event invoked through a reference, `c.inc.click()`,
  is an ordinary call — neither carries a sigil);
- `[index]` — indexing into a list, by an `int`, or a map, by its key type; on
  a generic declaration the brackets hold its type arguments instead,
  `Box[int]`, one or more separated by commas;
- `(args)` — a call.

The exact set of admissible postfix operators depends on context: in expression
position a `.field` may be followed by a struct-literal body, whereas in
statement position a primary may instead be followed by a statement block (a
visual node body). See the grammar for `ExprPostfixOp`, `StmtPostfixOp`, and
`CondPostfixOp`.

### Arguments

A call's argument list unifies positional arguments, named arguments
(`name = value`, the same surface as struct-literal fields), binding arguments
(`:prop = target`), spread arguments (`...xs`), and event handlers
(`@event { … }`). Named and binding arguments are meaningful chiefly at visual
node and component instantiations (see [Components](#components)).

<!-- BEGIN GENERATED: grammar-argument-lists -->

```ebnf
ArgList = Arg { ("," | ";") Arg } [ "," | ";" ]

Arg = 
    "..." Expr
    | EventArg
    | IDENT IdentArgCont
    | "!" UnaryExpr ArgExprCont
    | "-" UnaryExpr ArgExprCont
    | "&" UnaryExpr ArgExprCont
    | "*" UnaryExpr ArgExprCont
    | "const" UnaryExpr ArgExprCont
    | NonIdentPrimary { StmtPostfixOp } ArgExprCont

EventArg = "@" IDENT [ "(" [ ParamList ] ")" ] StmtBlock

IdentArgCont = 
    "=" Expr
    | StructLitBody { ExprPostfixOp } ArgExprCont
    | { ExprPostfixOp } ArgExprCont

ArgExprCont = 
    { MulOp UnaryExpr }
    { AddOp MulExpr }
    { CmpOp AddExpr }
    { EqOp CmpExpr }
    { "&&" EqExpr }
    { "||" AndExpr }
    [ "?" Expr ":" Expr ]

NonIdentPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | FuncLit

```

<!-- END GENERATED: grammar-argument-lists -->

### Operator semantics

- The logical operators `&&`, `||`, `!` require `bool` operands and yield
  `bool`. `&&` and `||` evaluate their right operand only when the left does
  not decide the result.
- Equality `==` / `!=` applies when the operands have the same kind, when both
  are numeric, or when one is `null`; it yields `bool`. A struct compares field
  by field, a list item by item, an option by what it holds and an enum by its
  member and payload. A function, a map and an iterator do not compare, nor
  does a type parameter not constrained to, nor a value holding one of these:
  `==` between two of those is an error. An option of any type compares with
  `null`.
- The relational operators `<`, `<=`, `>`, `>=` apply to two numbers of one type, to two
  values of one single-base unit type, or to two strings.
- `+` is addition on numbers, concatenation when either operand is a `string`,
  and the per-base sum of two values of one unit type. Two lists are joined
  with spreads, `[...a, ...b]`, not with `+`.
- `-`, `*`, `/`, `%` are the arithmetic operators; `int` divided by `int`
  truncates. A unit may be scaled by a number (`5px * 2`), and dividing two
  values of one single-base unit type yields a dimensionless `float` (see
  [Unit types](#unit-types)).
- Dividing by zero, with `/` or `%`, is an error when the program runs. A
  divisor written as zero (`n / 0`, `x % -0.0`, `n / int8(0)`) is an error
  of the check.

When a binary arithmetic operator mixes `int` and `float` operands, the `int`
operand is converted to `float` and the result is `float`.

### String interpolation expressions

The segments of an interpolated string surround fields, each the string its
value's `format` method writes: `{x}` is `x.format()`, and `{x, a, b}` is
`x.format(a, b)`. The arguments are checked as any call's are, so a format
may declare defaults and a field may pass them by name, `{n, width=4}`. A
format returns `string`.

A type is formatted only if it declares `format`, and `string(x)` is the same
call. The builtin types do:

| Type                        | Format                                                                                                 | Options                                                                                                                        |
|-----------------------------|--------------------------------------------------------------------------------------------------------|--------------------------------------------------------------------------------------------------------------------------------|
| `int`                       | decimal, or in `base` from 2 to 36                                                                     | `base = 10`, `width = 0`, `pad = " "`: at least `width` characters, `pad` filling on the left, after the sign when it is `"0"` |
| `float`                     | as the target writes the number, or with `places` digits after the point, rounding half away from zero | `places = -1`                                                                                                                  |
| sized numbers               | decimal                                                                                                | none                                                                                                                           |
| `bool`                      | `true` or `false`                                                                                      | none                                                                                                                           |
| `string`                    | itself                                                                                                 | none                                                                                                                           |
| `color`                     | its `hex()`                                                                                            | none                                                                                                                           |
| `date`, `time`, `datetime`  | the canonical form a literal of it is written in                                                       | none                                                                                                                           |
| `builder`                   | what has been built                                                                                    | none                                                                                                                           |
| `list[T]`                   | each element's format, `sep` between them, no brackets                                                 | `sep = ", "`, and the element's                                                                                                |
| `option[T]`                 | its value's format, or `none` where there is none                                                      | `none = ""`, and the value's                                                                                                   |
| an enum carrying no payload | its member's name                                                                                      | none                                                                                                                           |
| a unit                      | its magnitude per base                                                                                 | none                                                                                                                           |

How a `float` is written is the target's own, `1e+06` on one and `1000000` on
another, and on any one target it is the same for a constant as for a var.
A `float32` is written in the fewest digits that read back as the same
`float32`: `{float32(0.1)}` is `0.1` on every target.

An enum's and a unit's format is one the compiler declares, and one the
type declares is the one called instead. `null` has no type to format, so
`{null}` is an error. A parameterless computed in an interpolation is called
implicitly.

A value of a type parameter is formatted where its constraint declares
`format` (see [Generic type parameters](#generic-type-parameters)), and its
field may pass what that function declares: `{v}` is the format of the type
bound to it.

A list and an option are formatted only where their element type is, and a
named argument a list's or an option's format does not declare is passed to
each element's: `{xs, sep="; ", base=16}` writes each int in base 16, and
`{grid, base=2}` reaches the ints of a `list[list[int]]`. A name the
container declares is the container's, so an element parameter of that name
is not reachable from the field.

A type may also declare `appendFormat`, taking a `ref[builder]` after the
receiver and then format's parameters, which puts the same text on the end of
the builder. The compiler may write a string whose fields include such a type
with one builder, calling appendFormat for those fields in place of format;
what the string holds is the same either way.

<!-- BEGIN GENERATED: grammar-string-interpolation -->

```ebnf
InterpStr = STR_START InterpField { STR_RESUME InterpField } STR_END

TripleInterp = TRIPLE_START InterpField { STR_RESUME InterpField } TRIPLE_END

InterpField = Expr [ "," ArgList ]

I18nInterpStr = I18N_STR_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_STR_END

I18nTriple = I18N_TRIPLE_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_TRIPLE_END

I18nPlaceholder = Expr [ "," IDENT [ "," I18nThirdArg ] ]

I18nThirdArg = IDENT [ MsgBodyTail ] | "=" INT MsgBody { MsgCase }

MsgBodyTail = MsgBody { MsgCase }

MsgCase = Selector MsgBody

Selector = IDENT | "=" INT

MsgBody = 
    I18N_CASE_FULL
    | I18N_CASE_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_CASE_END

```

<!-- END GENERATED: grammar-string-interpolation -->

### Condition expressions

<!-- BEGIN GENERATED: grammar-condition-expressions -->

```ebnf
CondExpr = CondOrExpr [ "?" Expr ":" CondExpr ]

CondOrExpr = CondAndExpr  { "||"  CondAndExpr  }

CondAndExpr = CondEqExpr   { "&&" CondEqExpr   }

CondEqExpr = CondCmpExpr  { EqOp  CondCmpExpr  }

CondCmpExpr = CondAddExpr  { CmpOp CondAddExpr  }

CondAddExpr = CondMulExpr  { AddOp CondMulExpr  }

CondMulExpr = CondUnaryExpr { MulOp CondUnaryExpr }

CondUnaryExpr = CondPostfixExpr | "!" CondUnaryExpr | "-" CondUnaryExpr | "&" CondUnaryExpr | "*" CondUnaryExpr | "const" CondUnaryExpr

CondPostfixExpr = CondPrimary { CondPostfixOp }

CondPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | IDENT

CondPostfixOp = 
    "." IDENT
    | "[" IndexList "]"
    | "(" [ ArgList ] ")"

```

<!-- END GENERATED: grammar-condition-expressions -->

In the condition of an `if`, the iterator of a `for` and the subject of a
`match`, a `{` begins the statement block that follows, so the expression
grammar in these positions (`CondExpr`) excludes the bare-identifier struct
literal, a leading anonymous-struct or map literal, and the trailing statement
block. A head expression therefore never begins with `{`. Parenthesize a
struct or map literal if one is genuinely needed in a condition.

A conditional expression in a head keeps the rule for the operand after its
`:`, which is a `CondExpr` too, so `if ready ? count > 0 : done {` reads `done`
as the operand and `{` as the block. The operand between `?` and `:` is any
expression, since the `:` ends it.

## Statements

<!-- BEGIN GENERATED: grammar-statements -->

```ebnf
Stmt = 
    ImportDecl
    | StructDecl
    | EnumDecl
    | UnitDecl
    | ConstDecl
    | VarDecl
    | FuncDecl
    | ComponentDecl
    | "return" [ Expr ]
    | "break"
    | "continue"
    | IfNode
    | ForNode
    | Match
    | VisualOrStmt

VisualOrStmt = StatementPrimary { StmtPostfixOp } [ AssignOp Expr | "!!" | IncDecOp ]

StatementPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | IDENT
    | "*" StatementPrimary

IfNode = "if" CondExpr StmtBlock [ "else" ( IfNode | StmtBlock ) ]

ForNode = "for" ( "var" [ "&" ] IDENT [ "," [ "&" ] IDENT ] "=" CondExpr | [ CondExpr ] ) StmtBlock [ "else" StmtBlock ]

Match = "match" [ "var" IDENT "=" CondExpr | CondExpr ] "{" [ ";" ] [ MatchArm { ";" [ MatchArm ] } ] "}"

MatchArm = ( "else" | CondExpr { "," CondExpr } ) ( StmtBlock | "=>" Expr )

AssignOp = "=" | "+=" | "-=" | "*=" | "/=" | "%="

IncDecOp = "++" | "--"

```

<!-- END GENERATED: grammar-statements -->

### Assignment

An assignment `target = value` stores `value` into an *lvalue*: a variable, a
parameter, a loop variable, a field selection, or an index expression. The
value must be assignable to the target's type. The compound forms
`+= -= *= /= %=` apply the corresponding arithmetic operator to the current
value; `target++` and `target--` are shorthand for adding or subtracting `1`
and require a numeric target. Constants and contexts may not be assigned, and
neither may a visual node's property reached through its element reference
(`box.value = …`): a property says what the node shows for as long as it is
rendered, so change the state it reads instead.

### The toggle statement

`target!!` negates a boolean lvalue in place; it is equivalent to
`target = !target` and requires a `bool` target.

### The return statement

`return` with no operand returns from a function that yields no value; `return expr` returns a value, which must be assignable to the function's declared or
inferred result type.

### The break and continue statements

`break` ends the innermost enclosing loop; `continue` ends the current
iteration of it and begins the next. Neither takes a label, and neither may be
written where no loop encloses it.

A loop encloses these statements only if it is one they can still be running
inside. A lambda body starts over: a `break` written in a lambda that sits in a
loop body acts on a loop in the lambda, not on the loop the lambda was written
inside, because the lambda's body runs later — or not at all — and by then that
loop may be over.

Both are restricted to imperative bodies, for the reason the loop forms below
are: a view body's loop is a template stamped once per element, not a statement
stream, so there is no iteration for an escape to cut short.

### The if statement

```
IfNode = "if" CondExpr StmtBlock [ "else" ( IfNode | StmtBlock ) ]
```

The condition must be `bool`; a parameterless `bool`-returning
computed is called implicitly. The `if` body and the optional `else` body are
each their own scope; `else if` chains without nesting braces.

A comparison of `host` against a platform identity folds at
build time, so the branch not taken is removed rather than tested at run time
(see [Target-dependent code](#target-dependent-code)).

### The for statement

```
ForNode = "for" ( "var" [ "&" ] IDENT [ "," [ "&" ] IDENT ] "=" CondExpr | [ CondExpr ] ) StmtBlock [ "else" StmtBlock ]
```

`for` has one head, and what that head *is* says what the loop does. An
iterable is walked, a `bool` is a condition tested before each iteration, and
no head at all is a loop that runs until its body leaves it.

Iterating a list, an iterator, or a map:

- `for var x = xs` binds `x` to each element of a list or iterator;
- `for var i, x = xs` binds `i` to the index (an `int`) and `x` to the element;
  over an iterator, which has no index, `i` counts the elements yielded so far;
- `for var k, v = m` binds `k` and `v` to each key and value of a map; map
  iteration requires the two-variable form;
- `for xs` binds nothing, for a loop whose body never names the element.

The name of an enum is iterable too. `for var m = Method` walks the members of
`Method` in the order the type declares them, as though the head were the list
of them, so `for var i, m = Method` binds each member's position as well. A
member another package keeps to itself is left out. An enum with a member that
carries a payload has no such list, since that member is no value without
one, and neither has a generic enum named without its type arguments; naming
either is an error.

A counting loop iterates a `sngl:seq` sequence:

<!-- SNGL-component -->

```sngl
import seq "sngl:seq"
import ui "sngl:ui"

for var i = seq.count(3) {
    ui.text(value="row {i}")
}
```

`seq.count(n)` yields `0 … n-1`, `seq.range(start, end)` yields
`start … end-1`, and `seq.step(start, end, by)` steps by `by`, stopping short
of `end`.

A loop that names its element declares a variable, and `var` says so, as it
does everywhere else a name is introduced. It is also what tells the two forms
apart: without it, the head is the iterable alone.

The loop variables are scoped to the loop body. Prefixing the element variable
with `&` (`for var &x = xs`, `for var i, &x = xs`) binds it as a `ref[T]` to the
element, used as a [`ref[T]` parameter](#references) is: `*x` is the element,
read or assigned, a field of it is written as `x.done = true`, and `x` alone hands the reference to a
function that takes one. A write through it lands in the list. The index variable may not be taken by reference.

Every other loop variable is read-only, of type `readonly[T]`: a plain element
variable is a copy of the element, and the index, a map's key and value, and an
iterator's element are values. `readonly[T]` is the compiler's to give; a
program may not write it. Assigning to one, toggling it, or calling a mutating method such as
`push` on it or on a field of it is an error, which for the element of a list
names the `&` form that writes the element.

Iterating on a condition, or on nothing:

- `for x < n` runs its body while the head is `true`, testing it before each
  iteration;
- `for` runs its body until a `break` or a `return` leaves the loop.

Neither walks anything, so neither declares a variable. `for var x = cond` is
an error — there is no element for it to bind — and the headless form has no
way to write `var` at all, since the grammar takes it only in the branch that
goes on to require an `=` and an expression.

Both are restricted to **imperative bodies** — a function or a handler. A view
body repeats its body once per element of something, which is what
gives the rendered tree a shape: a list gives that a length and a counted
sequence gives it a number, while a condition gives it neither. Writing either
form in a view body is an error.

A loop over a **map** is restricted the same way, for the same reason applied
to order rather than to count. A map says how many copies of the body the tree
holds and in no defined order, so two renders of one map may lay it out
differently. Walk the map in a function or a handler and render the list that
comes back.

A loop over a map may remove entries from the map it walks. The entry being
visited, or one already visited, may be removed, and the loop goes on to reach
every entry still in the map when its turn comes, once; whether it reaches
an entry the body removed before its turn came is not specified.

A head expression may not begin with `{`: that brace is the body's. A map or
anonymous-struct literal in the head of a `for` — or of an `if` — is written
parenthesized.

#### A copy's identity

Each copy of a view loop's body keeps its state and its lifetimes — the vars
of a component it renders, an effect's mount — while a render holds a copy of
the same **identity**, wherever in the list that copy is. An element's identity
is, in order:

- what its type's `key` method answers, where the type declares one taking
  nothing but the element;
- for a record of a data family that declares content (a `ui.tab`), where it
  was written among the call site's records, so one written under an `if`
  coming or going leaves the others their copies;
- the element itself, where it is a `bool`, a number, a `string`, a unit or an
  enum carrying no payload;
- otherwise its index, which is the identity of every copy of a loop over a
  struct with no `key`.

An element whose type is a type parameter -- the loop a generic component
writes over its `T`, as `ui.list` does -- has the identity of the type the
parameter is bound to, decided as above for each call site.

```sngl
struct Todo {
    id   int
    text string

    const func key() => id
}
```

A copy whose identity a render no longer holds ends its lifetimes, and one
whose identity is new begins them. A `key` answers a value that compares alike
on every target (as an effect's `on` does) and that formats: anything else is
an error at the loop. A struct is no identity of its own, though it compares,
since a field written would make the copy another; nor is an element bound
with `&`, for the same reason, though its type's `key` still is. Copies sharing
one identity are told apart by their order among themselves. A test's path into
a loop's copies, `c.row[1]`, counts by position whatever the identities are.

#### The else block

A loop's `else` block runs when **the body never ran**:

<!-- SNGL-component -->

```sngl
var items list[string] = []
for var item = items {
    ui.text(value=item)
} else {
    ui.text(value="Nothing yet")
}
```

For a loop over an iterable that is "the iterable was empty"; for a condition
loop it is "the condition was false the first time it was asked". A `break`
does not trigger the `else`, because a loop cannot break out of a body that
never ran.

`for { } else { }` is an error: a loop with no condition always runs its body,
so the block would be unreachable rather than an empty case.

In a view body the emptiness is asked of the iterable on every render, so the
head of a view loop with an `else` must be **measurable** — a list, a map, or a
`sngl:seq` range, whose emptiness is known without consuming an element; a
general `iter[T]` is an error there — and must be safe to evaluate twice.

### The match statement

```
Match    = "match" [ "var" identifier "=" CondExpr | CondExpr ] "{" [ ";" ] [ MatchArm { ";" [ MatchArm ] } ] "}"
MatchArm = ( "else" | CondExpr { "," CondExpr } ) ( StmtBlock | "=>" Expr )
```

A **match** compares its subject with each arm's patterns in order and takes
the first arm with a pattern equal to it. It is a statement and an expression,
and the arm says which, as the two forms of a function body do: where a
statement goes an arm is a block, and where a value goes it is `=> value`.
Writing the other form is an error.

<!-- SNGL-component
enum Status { active, inactive, pending }
-->

```sngl
var status Status = Status.pending

match status {
    active { ui.text(value="on") }
    inactive, pending { ui.text(value="off") }
}

ui.text(value=match status {
    active => "on"
    else => "not on"
})
```

A pattern is a constant — an enum member, written bare as it is in a
comparison, a literal, a `const`, or `null` — of a type the subject compares
with by `==`. Commas give one arm several patterns. `else` is the arm taken
when no other was, and must be the last; no arm falls through to the next.
A pattern takes no guard: a test beyond equality is a match with no subject,
below, whose conditions read the value.

With no subject, each arm's patterns are conditions of type `bool`, tested in
order:

<!-- SNGL-component -->

```sngl
var n = 0

ui.text(value=match {
    n > 10 => "many"
    n > 0 => "some"
    else => "none"
})
```

Every match is **exhaustive**. A subject of an enum type has an arm for each
member, a `bool` one for `true` and for `false`, and an `option[T]` one for
`null` as well as `T`'s; any other subject, and every match without one, has
an `else`. A pattern written twice is an error.

An `else` beside patterns that cover every case is allowed, and is how a match
over an enum keeps compiling when the enum gains a member. Leaving it out is
how a match asks to be revisited when it does.

The subject is evaluated once. In a view body there is nowhere to hold it, so
it is evaluated again for each arm tested, and a subject there that writes
state is an error. Like an `if` head, a subject may not begin with `{`, and a
match in the head of an `if` or `for` is written parenthesized.

`match var v = subject` names the subject for the arms, as `for var x = xs`
names the element. What the name holds is what the arm knows the subject to
be: in an arm whose one pattern is an enum member carrying a payload, it is
that payload; in every other arm it is the subject, and where the subject is
an `option[T]` and the arm cannot be taken on `null` -- its patterns are not
`null`, or it is an `else` after the `null` arm -- it is the `T`.

<!-- SNGL-component
struct Size {
    w float
    h float
}

enum Shape {
    empty
    circle float
    rect Size
}
-->

```sngl
var shape Shape = Shape.empty

ui.text(value=match var v = shape {
    circle => "radius {v}"
    rect => "{v.w} by {v.h}"
    else => "nothing"
})
```

In a block run imperatively the name is a local the arm may write; anywhere
else -- a view, a match expression -- it is read off the subject where it is
read, and may not be written.

### The emit statement

An **emit** fires an event declared on the enclosing component, invoking the
handler the caller attached. It is written as an ordinary call on the event's
name — `event(args)` — and carries no sigil; the checker resolves the name to
the declared event. See [Parameters](#parameters).

## Components

A **component** is a reusable, parameterized fragment of user interface.

<!-- BEGIN GENERATED: grammar-components -->

```ebnf
ComponentDecl = 
    "component" ( ( "var" | "const" ) IDENT [ Type ] [ "=" Expr ]
    | IDENT [ "." IDENT ] [ NameBracket ] [ "(" [ ParamList ] ")" ] [ Type ] [ StmtBlock ] )

NameBracket = "[" IDENT ( [ "." IDENT ] "]" | TypeParamRest [ TargetIndex ] )

```

<!-- END GENERATED: grammar-components -->

```
component Name<TypeParams>(params) Family { body }
```

The parameter list defines the component's public interface — props, events
and slots alike. The type after it, the **return position**, names the tree
family the component *is* a member of (`ui.node` for a widget, `draw.shape`
for a shape); what it *hosts* is said by its slots (see
[Trees and families](#trees-and-families)). The body is a sequence of
statements, chiefly visual node instantiations.

The body is optional, as a function's is, and the two spellings say different
things. An empty body — `component Spacer() ui.node { }` — says the component
renders nothing. **No body at all** — `component Name(params) Family` — is a
*signature*: the render comes from somewhere the declaration names, and the
checker requires that to be true. The answer a program can write is a
per-target override (see [Target-dependent code](#target-dependent-code));
`#[intrinsic]` and `#[builtin]` are the library's own, and are accepted for
it. An override may not itself be bodyless, since an override *is* the body a
target renders.

The dotted name and the bracketed index, `component ui.text[html.platform](…)`,
are the override form: the name is the declaration being overridden, reached
through an import alias when it lives in another package, and the index is
the target the override is for.

A component written in another component's body is scoped to that body, and
its body sees the enclosing body's props, variables and functions; a write it
makes to one of them is a write to the enclosing component's own state.

### Const components

`const component` says the render depends only on the props. The render is
every expression the view body evaluates — a node's props and bindings, an `if`
or `for` head, a slot insertion's arguments, a context override's value — and
not a handler's or an effect's body. It may read props, constants, const
function results, loop variables, a slot's invocation arguments, contexts and
an [owned derived value](#owned-values) of its own; a variable read there, or
a call to any other function that is not const, is an error. A variable only
handlers touch is allowed, and so is a child with state of its own, which is
its own instance.

`const` on a declaration an override implements is part of its contract, so
every override of it is held to the rule. An override of a non-const
declaration may say `const` itself, and one that does not is an ordinary body,
which may hold state, in a target package as in a program. A target package's
own component that says `const` is inlined into every program that renders it;
one that does not is an ordinary body too.

A **const slot** holds every population written for it to the same rule, while
its invocation arguments need not be constant — a slot inserted once per list
item is pure over the item. A build directive's contents are populations of
const slots, which is what requires every value in one to be constant.

### Parameters

A component parameter is one of four kinds:

- a **regular parameter** — `name Type = default` — an input supplied by the
  caller, with an optional default, and constant at every call site when
  written `name const Type` (see [the const prefix](#the-const-prefix)). One
  written `name = default` takes its default's type, and is typed exactly as
  if that type were written: a call site gives an argument the same context,
  so `style={fontWeight=bold}` is a `ui.Style` for `style = ui.Style{}`,
  wherever the component is declared, and an override may restate the type;
- a **two-way parameter** — `name ref[Type] = default` — a
  [reference](#references) the caller binds to a place, `name = &target`, or
  hands on, `name = r` with `r` a reference of its own. A write the component
  makes to `*name`, or inside it (`name.push(x)`, `(*name)[0] = x`), lands
  there, so parent and child stay in sync. Given a plain
  value, or left to its default, which is written as a `Type`, it is a cell of
  the instance that starts there and follows nothing after. With no default it
  is required, as any parameter is. Unlike a regular parameter it may also be
  read as a reference and written from outside, through the node's `#id` or a
  parameter holding that handle (`*box.checked = true`): the write lands where
  the component's own does. Writing a regular parameter that way is an error,
  since what it shows is the expression the caller wrote;
- an **event parameter** — `name func(a A, b B) = null` — a function with no
  result, which the component calls (`name(x, y)`) to report something and the
  caller answers with a handler, `@name(a, b) { … }`. The `= null` lets a caller
  leave it out, and calling it then does nothing; one with no default is
  required, as any parameter is. The body cannot ask whether one was left out;
  besides being called, its name stands only where a function is taken. A control's event reports what
  the user, or a test's trigger, did: a write the program makes to a two-way
  parameter fires none of its events;
- a **slot** — `name component …` — a region of UI the caller supplies,
  described next.

A handler, `@name { … }` or `@name(a, b) { … }`, is a function written for the
parameter `name`, which is any `func` parameter with no result. It binds what is
passed by position, with the types the declaration gives, and may leave trailing
parameters unbound; binding more than are passed, or annotating a type other
than its position's, is an error. `name = fn` gives a function by name instead,
one of the component's own events among them (`Entry(input = input)`), and that
one takes everything the parameter passes. A call of an event is a call: it
supplies every parameter.

The arguments of a call of an event are values, evaluated where the call is,
when the component raises it, and the handler's parameters hold them: a
handler that writes the state an argument was computed from and then reads
the parameter reads what was raised. A prop is a value too, the one the
instance was drawn with, in a handler as anywhere else in the body. In

```sngl
import ui "sngl:ui"

struct entry {
    index int
}

component row(index int, play func(at int) = null) ui.node {
    ui.button(text="▶", @click { play(index) })
}

component queueView ui.node {
    var queue = [entry{index=4}, entry{index=7}]
    var playing = 0

    for var i, _ = queue {
        row(index=queue[i].index, @play(at) { playing = at })
    }
}
```

`at` is the index the row was drawn with, not `queue[i].index` read again
when the button is pressed, after the queue may have moved.

### Slots and children

A **slot** is a region of UI the caller supplies. It is an ordinary parameter
whose type is a **component type**, so a component's whole API — props, events
and slots — is one parameter list:

- `header component` — inserted exactly once, holding nodes of whatever family
  the component itself belongs to;
- `shapes component draw.shape` — inserted exactly once, holding that family's
  members;
- `badge option[component ui.node]` — inserted at most once, possibly under an
  `if`;
- `cell list[component(Row)]` — a *scoped* slot inserted any number of times:
  each insertion passes a `Row`, and the population binds a name for it.

The wrapper is the builtin `option` or `list`, or an alias of one.

The wrapper counts *insertions*, not the nodes a population holds, because a
ref read through the slot is wrapped the same way: a node in `cell`'s population
is a list, one per insertion, and one in `badge`'s an option. The body is held
to it over every path through it. A caller may leave any named slot
unpopulated, and the insertion's block renders instead.

What the component type holds counts the *nodes* a fill renders, in a named
slot and the rest slot alike: `component ui.node` is any number,
`component family.one[ui.node]` exactly one (bare `family.one` is exactly one
of whatever the slot already accepts) and `component option[ui.node]` none or
one. So `src option[component option[imageSource]]` is inserted at most once
and holds at most one source.

The rest slot's fill is the children a caller writes bare. It is inserted exactly
once, and takes no insertion count: an `#id` a caller writes bare names one
node at the position it was written. Content the body may leave out or repeat
is a named slot, `option[component ui.node]` or `list[component ui.node]`,
whose population is a namespace of its own.

A slot's invocation parameters may be named in the type — `cell component(row Row)` — and the name is **part of the contract**, not documentation: two slot
types match by name. Renaming one is therefore a breaking change to every
component supplied to that slot.

A slot renders where its name is written in the body, as an ordinary node
(`header { … }` supplies a fallback, `cell(r)` passes an argument). When an
insertion appears inside a conditional or loop, the surrounding structure is
rendered per the reactive rules below.

A caller populates a slot by name with a `component` declaration written
directly in the instantiation's block:

<!-- SNGL-component
struct Row { title string }
component table(rows list[Row], cell list[component(Row)]) ui.node { ui.vbox { for var r = rows { cell(r) } } }
var rs list[Row] = []
-->

```sngl
table(rows=rs) {
    component cell(row) {
        ui.text(value=row.title)
    }
}
```

The parameters a population declares are its own names for what the insertion
passes, matched by position; a type written on one is optional and must agree
with the position it names.

**The rest slot takes the children written bare.** `...` before the component
type is a count bound saying the slot collects everything the caller did not
supply by name:

```sngl
import ui "sngl:ui"

component card(header component, content ...component) ui.node {
    ui.vbox {
        header {}
        content
    }
}

ui.app {
    card {
        component header {
            ui.text(value="Title")
        }
        ui.text(value="Body")
    }
}
```

A component declares at most one rest slot, and a component that declares none
accepts no children at all. `...` composes with a count bound — `content ...component family.one` is "the bare children, of which exactly one" — because
the two say different things: `...` says which children arrive here, the
wrapper how many. Populating a rest slot by name *and* writing bare children
populates it twice.

A rest slot may be scoped — `children ...component(v T) ui.node` — and then
the population written by name, `component children(v) { … }`, is the only
form that reaches its arguments. Children written bare see none of them: a
spread has nowhere to write a name.

A slot's invocation list may itself declare a component entry —
`layout component(page Page, content component ui.node) ui.node` — which the
insertion populates by name, `layout(p) { component content { … } }`, and the
population inserts under its own positional name. The bare block written at
an insertion is that slot's fallback, and `...` may not appear in an
invocation list.

A `component` declaration in a body is read by **position**: at the root of a
component definition it is a nested declaration, and directly in a child node's
block it is a slot population. Anywhere else — inside an `if` or `for`, or in a
function body — is an error.

### Instantiation and visual nodes

A statement of the form `Name(args) { children }` instantiates a component or a
platform element as a **visual node**. Its arguments may be positional, named,
binding (`:prop = target`), and event (`@event { … }`) arguments; nested
statements form its children, which fill the component's rest slot, and a
`component` declaration directly in the block populates a named slot. Every
child must belong to the family the slot it lands in accepts. A node may be
labeled with an element reference, `Name #id(args)`, naming it for later use.
The block ends the statement: a second block, or anything else after it on its
line, is an error.
`Name` that names a value, such as an `int` const, a `string` var or a node
already made through its `#id`, is an error: a value is no component, and
nothing renders it. Nor does a node's own `#id` name what it renders.

### Element references

Attaching `#id` to a node (`ui.button #id(…)`) names it within the component and
declares `id` in the component's scope: an opaque, immutable handle to that
node. `id` is a name, so unlike a color literal it cannot start with a digit. The declaration is hoisted there from wherever the node is written, and
binds the name as any declaration does: it shadows a name an enclosing scope
declares (`card #card` beside a package's `component card` makes `card` the
node throughout the component), and another declaration of the name in the
component's scope -- a var, a prop, a method -- is a redeclaration. A node
position names a component whatever the scope binds, so `card #card()` still
renders `card`. Read from outside an `if` or a `for` the node is written in,
the handle is an `option` or a `list` of the node, and the program reads it
inside instead. The node is reached either by
that bare name or, from a handle to its container, by ordinary field
selection — `c.id.value` reads the node's state and `c.id.click()` drives its
events (event invocation through a reference is an ordinary call on the event
name, `value.event(args)`). The `#` sigil itself appears only as the node- or
context-naming declaration tag; it is never a selection field nor written on
its own as an operand.

A handle is for reading. A node's properties may not be assigned through it
(see [Assignment](#assignment)), and a node's own arguments may not read its
`#id`, since the id names the instance that argument list is building: a name
there reads what the id would have shadowed -- `ui.scroll #both(direction=both)`
is the enum member -- and one nothing else declares is a recursive
declaration (`ui.text #t(value = t.value)`). A handler among the arguments runs
once the node is built, and reads it like any other code; so does the node's
content. A body rendered more than once gives
each copy its own nodes, and a read or a method call written in the body
through one of its handles reaches its own copy's: a property (`bar.text` is
what that copy's `bar` was given), a component instance's state (`k.count` off
`counter #k`), and a two-way property the call site left unbound, which is the
instance's own.

## Reactivity

SNGL is reactive: when state changes, the parts of the UI that depend on it
update, with the dependencies determined entirely at compile time. How a target
applies an update — patching exactly the nodes that depend on the change, or
re-rendering from state for a host framework that reconciles — is the
target's choice; the observable result is the same.

### State and derivation

- A **reactive variable** is any non-constant `var` at package, component, or
  window scope. Its initializer runs once; thereafter its value changes only by
  assignment. A window owns no state of its own: a `var` in a window body
  belongs to what holds the window — the package, or the component that renders
  it.
- A **derived value** is a parameterless function (`func total => price * qty`).
  It re-evaluates whenever a reactive variable it reads is assigned.

Each reactive variable has a statically determined set of dependents — every
node property, condition, and loop iterator whose expression reads it — and an
assignment to the variable updates exactly those. A conditional or loop whose
condition or iterator is reactive is re-rendered as a unit when its
dependencies change.

This is the central reason `var` and `func` differ: `var x = expr` captures a
value once, while `func x => expr` defines a relationship that the compiler
keeps current. Use `var` for state and `func` for anything derived from it.

A handler runs when its event fires. What a handler reads does not subscribe
it to anything; only node properties, conditions, loop heads and computed
functions are re-evaluated because of what they read.

### Untracked variables

`#[macro.untracked]` on a `var` of the package, of a component or of a view's
block makes it storage and not state:

```sngl
#[macro.untracked]
var issued = 0

func next() int {
    issued += 1
    return issued
}
```

A read is the value it holds when it is read. A write updates nothing: it
redraws no node, makes no derived value answer again and fires no effect. Any
function may write one, a function that returns a value included, directly,
through a `ref` or by a mutating method.

A view may read one, directly or through a function, and shows the value it
held when that part of the view was last drawn. Which writes draw it again is
the target's to say, beyond that a write of a reactive variable the same
expression reads always does, and that a write of the untracked one never does.
A target that draws its whole view after every event cannot keep to that, and
refuses such a view: `bubbletea` does. So does a compiled target asked, through
an `#id`, for a node's property that shows one, since the node shows what the
variable held and the target has no way to read it back.

What would have to follow the variable's writes is an error: an effect's `on`
that reads one, a two-way property bound to one, and a `for var &x` in a view
over one. So is the mark on anything else: a constant, a component's
parameter, a field, a type, a component, or a variable of a function's body,
which is no state to begin with.

### References in loops

A write through a reference loop variable (`for var &x = xs`), to the element
(`*x = v`) or to a field of it, lands in the list, as described under
[The for statement](#the-for-statement). This is the supported way to mutate a
list's elements in place; structs are otherwise value types and copying them
would discard the mutation.

### Effects

`effect` (from `sngl:builtin`) brackets a lifetime. It is a node placed in the
tree, so it lives exactly as long as the position it occupies: `@mount` runs
when it enters the tree and `@unmount` when it leaves. One inside an `if` lives
as long as that branch.

`on` makes the bracket keyed: while `on` holds the same value it is the same
effect, and a different value ends the old lifetime (`@unmount`) and begins a
new one (`@mount`). Each handler receives the key its own lifetime was begun
with. An effect declaring neither handler brackets nothing and is an error.

```sngl
import ui "sngl:ui"

ui.app {
    var room = "lobby"
    var log = ""

    effect(
        on = room,
        @mount(r) {
            log = "joined {r}"
        },
        @unmount(r) {
            log = "left {r}"
        },
    )
    ui.text(value=log)
    ui.button(text="Next room", @click {
        room = "hall"
    })
}
```

An effect also **reports writes** to what `on` reads, through the functions it
calls too. `@update(v)` runs after each settle in which something wrote it --
an assignment, a list mutation, a write to a field or an element below it --
and is handed the value `on` then has; it does not run on mount. When `on` reads a list held in a cell (a var, a
field of one, an element bound with `&`), `@insert(at, item)`,
`@set(at, item)`, `@remove(at, item)` and `@clear` report that list's changes
one by one, in the order made and before `@update`. A write none of them
describes, or one whose handler the effect does not declare, reaches `@update`.
Writes reported in one settle run before the bracket rekeys. A key whose type
does not compare may not declare `@mount` or `@unmount`, and a key reading a
loop variable bound by copy is refused: nothing writes it.

```sngl
import ui "sngl:ui"

ui.app {
    var todos list[string] = []
    var saved = 0

    effect(
        on = todos,
        @update(t) {
            saved = t.length
        },
    )
    ui.button(text="Add", @click {
        todos.push("x")
    })
    ui.text(value="{saved}")
}
```

`effect` belongs to no tree family, so it may be placed in any of them — inside
a layout, a drawing, or a menu.

An effect above every window — at the root of a file, or in an artifact's or
a host's slot beside the windows — brackets the **application**. Its `@mount`
runs once the package's vars are initialized and before any window's tree is
built, and its `@unmount` runs when the application tears down, after every
window's. This is the place for start-up work that does not belong to a
window. On android the application is the process, which a service or a
worker starts with no window at all, and which the system ends without
notice: there a root effect mounts before any activity is created, and its
`@unmount` never runs outside a test.

### Contexts

A context is a value supplied to a subtree rather than passed down as a
parameter. `component var name = default` at the root of a file declares one,
typed by its default, and binds `name`; reading `name` anywhere yields the value
supplied by the nearest enclosing provider, or the default. Instantiating the
context as a node, `name(value) { … }`, provides `value` to everything under it:

```sngl
import ui "sngl:ui"

component var theme = "light"

component badge() ui.node {
    ui.text(value="theme: {theme}")
}

ui.app {
    badge()
    theme("dark") {
        badge()
    }
}
```

A default whose type says too little -- `null`, an empty list -- states the
context's type between the name and `=`, and the default is held to it:
`component var who option[User] = null`.

`component const name = value` declares a compile-time context instead. Its
default and every provider's value must be a constant, and a read of it folds
to that value at build time: with `host` a `component const`, `if host == gtk4.host` is a constant condition and the branch not taken is removed. A
component reached under two different values is specialized once per value, as a
generic is per type argument -- which is what lets one component serve both. A
compile-time context has no run-time value, so `t.setContext` cannot set one.

A context may not be assigned, and may not be captured into a `var`, which
would freeze the value and miss later changes; read it where it is used.

A function kept as a value reads a context from the providers over the place it
was made, wherever it is called, and reads what they provide at the call. One
made inside a function that was called may read the value that call was given
instead, so make one where it is kept if a later change matters to it.

### Timers

`time.timer` (from `sngl:time`) fires its `@tick` handler every `interval`
while `enabled` is true:

<!-- SNGL-component -->

```sngl
import time "sngl:time"
import ui "sngl:ui"

var running = true
var progress = 0.0
time.timer(interval=100ms, enabled=running, @tick {
    progress += 0.1
})
ui.text(value="{progress}")
```

Toggling `enabled` stops or restarts the timer; a timer is torn down when the
position it occupies leaves the tree. The interval is a `time.duration`. Like
`effect`, a timer belongs to no tree family.

### Error boundaries

`error.raise(message, kind)` raises an `error`, a struct carrying `message` and
`kind`. The error propagates to the nearest enclosing `boundary`, which catches
errors raised in the event handlers and expressions of its content. A boundary
has two halves: `@error(e) { … }` reports the error, and a `failed` slot
replaces the content from then on. Either is enough on its own, and one is
required — a boundary with neither would catch an error and do nothing with it.

```sngl
import ui "sngl:ui"

ui.app {
    var last = ""

    boundary(@error(e) {
        last = e.message
    }) {
        ui.button(text="Fail", @click {
            error.raise("could not save", "io")
        })
        component failed {
            ui.text(value="Something went wrong: {last}")
        }
    }
}
```

A raise in an event handler ends the handler. A raise from an expression the
content renders — a prop's value, the list a `for` walks, an `if`'s condition —
reaches the boundary around that expression, whatever write asked for the
render and wherever that write was made: the handler runs, the call that
raised is its type's zero value, and the rest of the render goes on. A raise
on the first draw lands the same way as one on a later render.

`boundary` is generic over the family of what it wraps: its content binds the
family, and `failed` must belong to the same one, since it stands where the
content stood. A window's `@error` is its outermost boundary, and it catches
whether or not the program handles it: a raise under a window whose call site
wrote no `@error` is caught and dropped. An error no boundary catches goes to
the platform's default handler.

### Owned values

A struct marked `#[macro.owned(release)]` is **owned**: a value of it is
something the program allocated and must give back, and `release` is the
function that does. The release takes exactly one value of the type and
returns nothing; anything else is an error at the mark. Only a struct may be
owned, and nothing is owned by its name. A type whose host counts references
names its **retain** beside the release, `#[macro.owned(unref, retain=ref)]`:
a function taking one value of the type and answering it.

A type that holds an owned value is owned by what it holds: a struct with an
owned field, and a `list`, a `map` or an `option` of an owned type. Releasing
a value of one releases what it holds, newest first -- a list's last element
first, a struct's last owned field first -- and a var, a temporary or a literal
of one lives as long as a value of the owned type itself would.

```sngl
import macro "sngl:macro"

#[macro.owned(close)]
struct file {
    fd int
}

func close(f file) {
}
```

Copying an owned value copies a reference to the one value: releasing any copy
releases it, and every copy is released from then on. Releasing a value twice,
or reading or passing one after its release, is a runtime error.

A value is **made** by a literal of the type or by a call of a function
answering it. A function taking an owned value and answering the same type is
taken to answer a new value: one that answers its argument leaves the compiler
releasing the one value twice, unless it is the type's retain.

The compiler releases every owned value the program makes, at the narrowest of
four lifetimes that holds it:

- **Statement** -- a value a statement makes and only reads -- passed to a
  parameter that only reads or copies it, used as a receiver, read a field or
  an element of, or discarded -- is released once the statement completes,
  including when it returns or raises. An arm of a ternary or of a `match`
  expression and the right operand of `&&` or `||` are the statement's: a
  value the taken arm makes is released with the statement, and an arm not
  taken makes nothing. The head of a `for` over an iterable is evaluated once
  and what it makes is released when the loop ends, by a `return` out of it
  included; a condition head is evaluated before each iteration and what it
  makes is released before the test.
- **Node** -- a value held in a `var` of a component or of a view block,
  computed by an owned derived value, or handed to a `#[macro.retains]`
  parameter from inside a component -- by an effect's handler, an event
  handler, a timer's `@tick` or a function of the component -- lives as long
  as the node: it is released when the var is overwritten, when what the
  derived value reads is written, when the native is handed the next value
  from the same call, and when the node unmounts. The
  compiler releases these itself, so a program that releases one by hand as
  well releases it twice. The value such a var holds is one its initializer
  or the assignment made: a var initialized or assigned from another var's
  value is released twice, once by each, unless the type names a retain
  (below). What a var's initializer makes and
  only borrows -- `open(fd)` in `var n = size(open(fd))` -- is held with
  the var and released with it, since an initializer has no statement to
  release it after: with the node for a component's var, at teardown for a
  package's.
- **Application** -- a value built only from constants, which is a literal of
  the type, or a call of a `const func`, whose arguments are literals or
  package constants, is made once and released when the application tears
  down. The value is made when the application starts. A package-level `var`
  of an owned type holds its value the same way: it is released when the var
  is overwritten and, last of all, at teardown.
- **Moved** -- a value handed to a `#[macro.moves]` parameter belongs to the
  callee, and the program never releases it.

**A write into a collection moves the value in.** `push` and `insert` hand the
list what they are given, and it is released with the list. An assignment to
an element of a list, to a map entry or to a field releases what stood there
once the new value is in place; a list's or a map's `remove` releases what
it took out, and `clear` what the list held. A value stored in two places -- pushed from a var,
or assigned to an element from another -- is released by each, as a var
assigned another var's value is, unless the type names a retain.

**A type with a retain is stored by reference.** Where a value of such a type
is stored from what another holder holds -- a component's, a view block's or
a package's `var`, a field, an element, a parameter, which is the caller's --
into a second var, a field or a collection, the stored value is passed through
the retain, and each holder releases its own: the host counts, and the
program's copies are its references. A local names a value rather than
holding it: one initialized by a value made there moves that value into the
holder it is stored in, and one initialized from what a holder holds is
stored as the holder's own would be. A function that answers a holder's value
retains it itself, since its caller takes the answer for a new value. The
retain is the type's alone: a list, a map, an option or a struct holding one
is still released by each var that holds it.

`#[macro.retains]` and `#[macro.moves]` mark a parameter of a function with no
body: a native that keeps a pointer to its argument while the caller still
owns it, and one that takes the argument. A function with a body says what it
does with its arguments itself, so the marks are an error there. A value
handed to a `#[macro.retains]` parameter is released by the node that made
the call, so a call that makes the value where no component encloses it -- in
a free function, a test, a package `var`'s initializer or the package's own
body -- is an error naming the parameter. A value some other holder owns may
be handed over anywhere: it lives as long as that holder, and the holder may
not release it while the native keeps it.

A derived value of an owned type -- an **owned derived value**, a function of
a component taking nothing and answering an owned type -- is computed when
the node is created, before any var whose initializer reads it, and computed
again once a write to what it reads has settled, the old value released after
the new one is made; a prop counts as written when its value changes. What it
reads is the key of its lifetime and must be comparable as an effect's `on`
is: a derived value that reads a function value, a list or a map is an error.
A `var`'s initializer runs once and is not keyed. The value is state the
component holds, so a const component's render may read one as it reads a
prop.

**Nothing the compiler reaches is held.** Every owned value a program makes
has one of the four lifetimes, and the compiler releases it at that
lifetime's end; a program releases nothing by hand, and one that releases a
value the compiler releases as well releases it twice. What the compiler
cannot reach it refuses: a `#[macro.retains]` call no component encloses.

**An application tears down before its process ends.** When the event loop
exits, the root tree unmounts, so every `@unmount` runs and every node-lifetime
value is released; timers stop; and every application-lifetime value is
released, package vars last. Only then does a platform's `@run` handler's
`run` return, so a program that goes on after the windows close holds nothing
they allocated. A process runs one application: a second call of `run` ends
the process with an error naming the handler. A test is an application: it
tears down when the test function returns, and an owned value still held
after that is a leak the test fails with.

## Trees and families

A user interface is a tree, and it is segmented into **families**: a container
accepts members of its own family and nothing else. Widgets are one family
(`ui.node`), the shapes a canvas draws are another (`draw.shape`), the windows
and build directive at the root of a file a third (`root`, declared in `sngl:builtin` and so in scope everywhere).

A shape may not draw itself, directly or through other shapes: a drawing is
the paint calls its shapes expand to, so a cycle has no end, even one a prop
bounds at run time.

A family is declared by a component that is a member of `build.family`, the
family of families in `sngl:build`. It takes no parameters, has no body, holds
nothing and is never placed in a tree; it *is* the family, identified by its
declaration rather than its name, so two packages each declaring
`component item build.family` declare two families. A family may be declared
after the components that name it.

```sngl
import build "sngl:build"
import family "sngl:family"
import ui "sngl:ui"

component item build.family

component entry(label string) item {}

component menu(items ...component item) ui.node {
    #[family.crosses]
    items
}

ui.app {
    menu {
        entry(label="Open")
        entry(label="Save")
    }
}
```

The rules:

- **The return position says what a component is.** `component entry(…) item`
  is a member of `item`. Naming anything there that is not a family is an
  error.
- **A slot says what a component hosts.** A slot typed with a family accepts
  that family's members; a slot naming none accepts the family its component
  belongs to. A component that declares no slot hosts nothing.
- **A component's body is held to its own family.** What the body puts in the
  tree must belong to the family the return position names, so a
  `ui.node` component whose body renders a window is an error.
- **An omitted return position is inferred from the body**: a declaration
  whose body renders widgets is a widget. The evidence is what the body itself
  places, reached through any `if`, `for`, `boundary` or context provider
  around it. A body rendering members of two families, or of none, is an
  error. A library declaration always names its family.
- **A type parameter in the return position takes the family a component is
  placed in.** `component effect[T any, F any](…) F` may be placed in any
  family, and
  its body may render only what is generic in `F` the same way -- another such
  component, or a slot typed `F` -- so a widget cannot reach a drawing through
  it. `effect`, `context` and `time.timer` are such components.
- **`if`, `for`, `boundary` and context providers are transparent**: they say
  when, how many, and under what conditions nodes appear, but put nothing in
  the tree themselves, so every membership rule looks through them.

A component generic over the family it wraps writes a type parameter where a
family goes — `component boundary[T any](…, content ...component T, failed option[component(error error) T]) T` — and the children written in the slot bind `T`.

A rest slot's count is what the children written bare render, not the
statements written: `family.one` takes one node, so a `for` there is an error
and an `if` must render one in each branch; `option[T]` takes none or one. A
named slot's count is how many times the body inserts it (see *Slots and
children*).

### Data components

A component that names **itself** as its family is **data**: its own family
and the only member of it. It has no body and is never rendered. Written in a
slot of its type, it is a **record** of its props, and the slot's name in the
container's body is the list of those records, in the order the population
renders them. This is how a widget that takes its choices as a list has them
written as children.

```sngl
import ui "sngl:ui"

component fruit(name string, ripe bool = true) fruit

component basket(fruits ...component fruit) ui.node {
    for var f = fruits {
        ui.text(value=f.ripe ? f.name : "{f.name} (unripe)")
    }
}

component shop ui.node {
    var more = false
    var extra = ["date", "fig"]
    basket {
        fruit(name="apple")
        if more {
            fruit(name="elder", ripe=false)
        }
        for var e = extra {
            fruit(name=e)
        }
    }
    ui.button(text="more", @click {
        more = true
    })
}

ui.app {
    shop()
}
```

The rules:

- **The list follows the population.** An `if` contributes its records when
  its condition holds; a `for` over a list contributes one record per element,
  and may hold an `if` around it. A `for` whose body renders more than one
  record is an error. The list is an ordinary value, so it is recomputed when
  state read by the population changes.
- **A data slot is read, never inserted.** Writing the slot's name as a node
  in the container's body is an error. Inserted in the population of another
  slot of the same family, it **forwards**: its records are spread there.
- **A data component declares props, events, slots of records and one rest
  slot of content, and nothing else.** A prop the call site omits holds its
  default in the record.
- **An event is a field of the record**: a function taking the event's
  parameters, which the container calls where it means the record was acted
  on. The handler written at the call site is that function, closing over the
  call site's scope, and an event nobody handled does nothing. A record never
  emits one itself.
- **A slot of records is a field too**, so a record may be a tree:
  `component treeItem(label string, children ...component treeItem) treeItem`.
- **Content is not a field.** A rest slot of anything other than records holds
  what the call site wrote inside the record. The container shows it by
  writing `r.content` as a node in its own body, `r` being a record and
  `content` the slot's name, and it renders in the call site's scope.
  Content may bind values, `cell ...component(row T) node`: the container
  hands them where it inserts it, `col.cell(row)`, and the call site names
  them in a population by name, `component cell(row) { … }`. Content that
  binds nothing renders at most once for its record; content that binds
  renders once for each insertion, a table column's cell once a row. It
  declares no component entry.
- **A generic member takes its family's arguments from the slot it is
  written in** where its own props bind none: a `column` in a
  `table[Move]` is a `column[Move]`, and its cell is handed a `Move`.
- **Its name is its record type in a value position.** `list[fruit]` is a list
  of records. In a family position (a return position, a slot's content) the
  name is the component.
- **A generic data component's record is generic too.** `component choice[T any](label string, value T) choice[T]` records a `value` of whatever type its
  container binds: a slot `options ...component choice[T]` is read as a
  `list[choice[T]]`, and a record's `value` is a `T` there.

A component **with a body** may compose records: it names the data family in
its return position, or leaves its family to be inferred from a body that
renders records, and it is replaced by what its body renders wherever it is
written among them. Such a component is not itself a record. A data family's
props are its record's fields, not props shared by its members, so a composer
may declare props of the same names under its own meaning and is not required
to declare the rest. A composer keeps no state, and a bodyless component
naming a data family is an error. This is how a library keeps a record private
while programs write it: `sngl:ui/draw`'s `path` takes
`steps ...component _step`, and `moveTo`, `lineTo`, `bezierTo`, `arcTo` and
`close` each compose one `_step` with only their own fields set.

```sngl
import draw "sngl:ui/draw"
import ui "sngl:ui"

component unripe(name string) fruit {
    fruit(name=name, ripe=false)
}

component fruit(name string, ripe bool = true) fruit

component basket(fruits ...component fruit) ui.node {
    for var f = fruits {
        ui.text(value=f.name)
    }
}

component art ui.node {
    basket {
        unripe(name="lime")
        fruit(name="apple")
    }
    draw.canvas(width=40px, height=40px) {
        draw.path(style={stroke=#336699}) {
            draw.moveTo(x=4.0, y=4.0)
            draw.lineTo(x=36.0, y=4.0)
            draw.arcTo(cx=36.0, cy=36.0, x=4.0, y=36.0, r=8.0)
            draw.close()
        }
    }
}

ui.app {
    art()
}
```

## Programs

A package is a **program** when its body renders something; a package whose
body renders nothing is a library, which may be type-checked but has nothing to
run.

The package body — the statements at the root of its files — is a slot that
accepts the `root` family, whose members say what a build writes out:
`sngl:ui`'s `app`, the artifacts a target's package declares, and a component
whose return position is `root`. A `ui.node` written at the root of a file is
therefore a family error, and so is a `ui.window`, which is held by an app's
platform or by a host. An `if` or `for` at the root is not a node and may hold
roots. There is no entry-point function or component: a component named `main`
is an ordinary component.

```sngl
import ui "sngl:ui"

ui.app(name="counter", title="Counter") {
    var count = 0
    ui.button(text="Clicked {count} times", @click {
        count++
    })
}
```

A root is permitted only in the program's own package: a package another
imports offers what it draws as components.

### The generic root

`sngl:ui`'s `app` is a root that names no target: a whole application,
written once.

```sngl
import ui "sngl:ui"

ui.app #counter(name="counter", title="Counter") {
    Counter()
}

component Counter ui.node {
    var count = 0
    ui.button("Add {count}", @click { count += 1 })
}
```

Its content is the content of one window, members of `node`. Every platform
overrides it as the artifact that platform builds, the host that runs in it
and that window, so a build of one is for the platform `--platform` names, in
the language the platform's override chooses. There is no default platform: a build that names none is an
error listing them. `name`, `icon`, `description`, `version`, `id` and `color`
are constant and are the artifact's options of those names where the platform
has them; `title`, `canGoBack`, `@back`, `@key` and `@error` are the window's.
It has no option of one platform's, no second window and no second language:
a program that wants any of them writes the artifact and the host.

### Artifacts and hosts

A root of a file may instead say what a build writes out. An **artifact** is
a member of `root` a target's package declares: `go.main` and `c.main`,
an executable, hold a host; `android.app` and `html.site` are artifact and
host in one. A **host** is a member of `sngl:build`'s `program` family that
runs inside an artifact and shows the program's surfaces: `gtk4.app`,
`fyne.app`, `win32.app`, `bubbletea.program` and `html.server`. What a host
holds is a member of `sngl:ui`'s `surface` family: a `ui.window`, or a
component of the program's that renders windows and holds the state they
share.

```sngl
import go "sngl:language/go"
import gtk4 "sngl:platform/gtk4"
import html "sngl:platform/html"
import ui "sngl:ui"

go.main #desktop(name="counter") {
    gtk4.app {
        Counter()
    }
}

html.site #web {
    Counter()
}

component Counter ui.surface {
    var count = 0
    ui.window(title="Count {count}") {
        ui.button("Add", @click { count += 1 })
    }
}
```

Each artifact is a target of the package, built from what its host holds and
nothing another root does. An artifact and a host are named through an import
of the package that declares them, and their props are that target's build
options: every value is constant, since a root is read before the program
runs. An artifact holds one host; a
host written at the root of a file, a window written in an artifact and a
widget written in a host are each a tree-membership error. An artifact's
`#id` names it on the command line: `--target desktop,web` builds the roots
named, and a build naming none builds every one.

A build of an artifact is a program, written with its entry whichever command
builds it: a `go.main` is `package main` and has its `func main()`. Go that
a program of its own links is a `go.library` instead, which names its
`package` and has no entry.

```sngl
import bubbletea "sngl:platform/bubbletea"
import go "sngl:language/go"
import ui "sngl:ui"

go.library #lib(package="widgets") {
    bubbletea.program {
        ui.window {
            ui.text(value="linked")
        }
    }
}
```

A host that declares the event may take `@run(args, run)`, which
wraps the process start: the handler is called with the command line and a
`run` that presents the windows and runs the event loop, and the process ends
when the handler returns. The tree is built before the handler runs, so a
write it makes is state the windows show. A handler that never calls `run`
runs the loop with no window presented. The application tears down before
`run` returns (see *Owned values*), and a second call of `run` is an error.
gtk4 and fyne declare the event.

### Windows and surfaces

A window is an ordinary component of `sngl:ui`, a member of its `surface`
family, which each target implements. A component whose return position is
`ui.surface` renders windows, holds the state they share, and is held where a
window is.

```sngl
import bubbletea "sngl:platform/bubbletea"
import go "sngl:language/go"
import ui "sngl:ui"

component Shell ui.surface {
    var count = 0

    ui.window #home(title="Home") {
        ui.button(text="Clicked {count} times", @click {
            count++
        })
    }

    ui.window #about(title="About") {
        ui.text(value="A two-window program.")
    }
}

go.main {
    bubbletea.program {
        Shell
    }
}
```

A window's prop is its `title`, and its `favicon` slot takes an image source
as a `ui.image` does; a window is a surface, not a destination. The destinations a user moves between are the pages of a
`sngl:ui/nav` stack the window holds, each with an `href`. A page whose href
has `{name}` placeholders is handed their values as one struct value in its
`params` prop; the body that reads them is the population of the page's
`content` slot, `component content(p) { … }`, and every field of that struct is
one of the href's placeholders.

A window's `@key(e, stop)` hears each key pressed in it before anything in
it does -- before a focused field types it, a focused button's Enter presses
it, Tab moves focus or Escape goes back -- and a handler that calls `stop`
keeps the key from going further; one that does not leaves it to go where it
would have. `e` is a `sngl:ui` `KeyPress`: the key named as a browser names
it, the character typed or `"Enter"`, `"Tab"`, `"Escape"` and the rest the
type lists, whether Control, Alt, Shift and Meta were held, and whether focus
is in a field that takes typing (`editing`). A key the system or the target
keeps for itself is not reported.

A window's body is its content; state it declares belongs to what holds the
window (see [State and derivation](#state-and-derivation)). A node's `#id` at
the root of a file -- a root's own -- is the package's: every root statement,
function and component body reaches it, and a second declaration of the name
in the package is an error. A window's body hoists its ids as any node's does. Where several
windows read one package-level variable, whether they share one value or each
get a copy is the target's: windows that are one process share it, windows
that are separate documents copy it.

## Modules

A program is organized into **packages**. A package is the set of `.sngl` files
in one directory; all of its files share a single top-level namespace and are
checked together as one unit. A name declared in any file of a package is
visible throughout the package, and declaring the same top-level name twice
within a package is an error.

### Build options

A const of the package marked `#[build.opt]` (`sngl:build`) is a **build
option**: the command line may give its value, and the declaration's own is the
default.

```
import build "sngl:build"

enum Env { dev, stg, prod }

#[build.opt]
const env = Env.dev
```

`--opt env=prod` builds with `env` as `Env.prod`. The value is checked against
the const's type, which must be one a command line can write: a bool, a number,
a string, or an enum whose members hold no payload, written by the member's
name. A build option must have a default, and is declared at the root of a
file, not in a body. Everywhere it is read it is a const like any other, so a
branch on one folds at build time and the arm not taken is removed.

### Imports

<!-- BEGIN GENERATED: grammar-imports -->

```ebnf
ImportDecl = "import" [ IDENT | "." ] STRING [ "=>" STRING ]

```

<!-- END GENERATED: grammar-imports -->

An import binds a *namespace* through which another package's exported names are
reached:

```
import "./widgets"          // namespace "widgets"; widgets.Button
import w "./widgets"        // explicit alias: w.Button
import "./ui/cards"         // namespace "cards" (last path segment)
import . "./widgets"        // dot import: Button, unqualified
```

A directory path is resolved relative to the importing file, and a directory
that holds no `.sngl` file is an error of the import. Without an
explicit alias, the namespace name is the last segment of the path. A member is
accessed as `namespace.Member`. A dot import lifts the package's exported names
into the file instead; it is legal, but the qualified form is recommended, and
a package does not re-export the names it dot-imports. A lifted component that
is no type -- neither data nor a family -- does not hide a builtin generic
type of its name where a type is written: under `import . "sngl:ui"`, which
lifts the `list` component, `list[string]` is still the builtin list. An import may be written
only at the root of a file, and binds only in that file.

The `=> "target"` form redirects a local import path to another target while
keeping the local name:

```
import "./cdn/ui" => "https://cdn.example.com/ui"
```

The redirect applies to the whole package: every import of that local path, in
any of the package's files, resolves to the target.

### Scheme imports and target routing

An import path may carry a URI scheme, which routes the import to a provider
rather than to a directory of `.sngl` files:

- `sngl:` — a standard library package (`import ui "sngl:ui"`), or a target's
  own package (`import html "sngl:platform/html"`,
  `import go "sngl:language/go"`), which is served by that target's plugin;
- `go:`, `js:`, `c:` — declarations describing a host-language package
  (`import strings "go:strings"`, `import slug "js:slugify"`), so generated
  code in that language can call into it;
- `git:`, `http:`, `https:` — SNGL source fetched from elsewhere;
- `md:` — a markdown document (`import doc "md:./guide.md"`) or directory
  (`import docs "md:./docs/"`) imported as SNGL source: a file is a package
  holding one `document` component, and a directory is a site of page
  components with a `site` component that renders each through a layout.

An import of a host-language package is the boundary at which the *language*
selected for compilation matters: see
[Platform and language plugins](#platform-and-language-plugins). Members of a
scheme import are namespaced exactly like directory imports.

## Target-dependent code

A program is written once for every target, and says where it differs in two
ways.

**A comparison against the platform identity.** `host` is the platform showing
this part of the tree. Each platform's package declares its identity,
`html.platform`, and a comparison against one folds at build time, removing the
branch not taken:

<!-- SNGL-component -->

```sngl
import html "sngl:platform/html"
import ui "sngl:ui"

if host == html.platform {
    ui.text(value="Running in a browser")
} else {
    ui.text(value="Running natively")
}
```

**A per-target override.** A function or component declaration indexed by a
target identity is that target's body for the declaration of the same name,
used in place of the unindexed one when building for that target:

```sngl
import html "sngl:platform/html"
import ui "sngl:ui"

func greeting() => "hello"

func greeting[html.platform]() => "hello, web"

component badge(label string) ui.node

component badge[html.platform](label) {
    html.span {
        ui.text(value=label)
    }
}

ui.app {
    badge(label=greeting())
}
```

An override's parameter list selects by name the parameters of the declaration it overrides — props,
slots and events of a component, parameters of a function — so every name
the body reads is written in its header; a body that reads none writes no list,
or `()`, which is the same. An entry may restate a parameter's
type only where it matches the declaration's, and takes no default, `const` or
mark of its own: those are the declaration's. The base may be a signature with no
body, as `badge` is here; an override satisfies it for every target, so a
target with no override renders nothing for it. An override may itself not be
bodyless. A target's raw elements, such as `html.span`, are reached through an
import of its package like any other name.

The index shares its bracket with a type-parameter list, and is told from one
by its shape: a target is a name or a qualified name alone, while every type
parameter names a constraint. An override of a method on a generic type writes
the index after the method's name, `func list[T].second[html.platform](this list[T])`, and a
declaration with type parameters of its own writes its list first,
`func f[T any][html.platform]()`.

**An override of an event** says how a test raises the event on that target.
It is written as a method of the component named for the event, with the
target's index after it, and its parameter list selects the event's
parameters by name as any override's does. A receiver is written as its
declaration names it, qualified by its package and with its type parameters,
which are never implied:

```sngl
import none "sngl:platform/none"
import ui "sngl:ui"

component dial(value ref[int] = 0, change func(to int) = null) ui.node

component dial[none.platform](value, change) {
    ui.button #up(text="{value}", @click {
        *value += 1
        change(*value)
    })
}

func dial.change[none.platform](to) {
    *value = to
    change(to)
}

ui.app {
    dial(value=0)
}
```

The body is a method of that target's override of the component, so it reads
the props and the nodes the override named, and an override of an event for a
target with no override of its component is an error. A test's
`c.d.change(3)` runs it in place of reaching the control the override
renders; an event a target does not override is raised there as before.

## Platform and language plugins

A compilation targets a **platform** (what is rendered — HTML, a Bubble Tea
TUI, Android/Compose, a Fyne desktop window, …) paired with a **language** (the
host language of the emitted code — Go, JavaScript, Kotlin, …). Platforms and
languages are plugins, not part of the core language; this specification fixes
the *contract* between the core and a plugin but not any plugin's
implementation.

The contract has these observable facts:

- **Checked IR is the interface.** A plugin consumes the typed intermediate
  representation produced by the front end this manual specifies, never the
  source text. Anything a plugin needs about a program is present in that
  representation.
- **Capabilities gate lowering.** A target declares, in its own package, the
  constructs it emits natively (ternaries, lambdas, reactivity primitives, and
  so on); a capability it does not name is one it does not hold. The compiler
  runs capability-driven lowering passes between checking and code generation,
  so that a program is rewritten into the subset a target can express — for
  example replacing lambdas, ternaries, or reactive bindings where a target
  lacks them. These rewrites preserve the observable semantics defined in this
  manual; they do not change what a well-formed program means.
- **Target packages contribute names.** Each platform and language serves a
  package of declarations reachable through a `sngl:platform/…` or
  `sngl:language/…` import: its artifacts and hosts, a platform's
  identity, its raw elements (for example HTML tags), and its overrides of library
  components.
- **Some targets restrict programs.** A platform may support only certain
  languages, and a language may lack a capability that a program relies on; such
  a combination is rejected at build time rather than mis-compiled.

A conforming front end need not implement any platform or language. It must
produce the intermediate representation and enforce the core rules above;
plugins are responsible for everything downstream.

## Grammar appendix

The complete grammar, assembled from `internal/parser/sngl.ebnf`:

<!-- BEGIN GENERATED: grammar-full -->

```ebnf
Document = NATIVE_VALUE Expr [ ";" ] | { [ "/-" ] { MacroAttr } Stmt [ ";" ] }

StmtBlock = "{" { [ "/-" ] { MacroAttr } Stmt [ ";" ] } "}"

```

```ebnf
MacroAttr = "#[" ( IDENT [ "." ( IDENT | "component" ) ] | "component" ) [ "(" [ ArgList ] ")" ] "]"

```

```ebnf
Stmt = 
    ImportDecl
    | StructDecl
    | EnumDecl
    | UnitDecl
    | ConstDecl
    | VarDecl
    | FuncDecl
    | ComponentDecl
    | "return" [ Expr ]
    | "break"
    | "continue"
    | IfNode
    | ForNode
    | Match
    | VisualOrStmt

VisualOrStmt = StatementPrimary { StmtPostfixOp } [ AssignOp Expr | "!!" | IncDecOp ]

StatementPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | IDENT
    | "*" StatementPrimary

IfNode = "if" CondExpr StmtBlock [ "else" ( IfNode | StmtBlock ) ]

ForNode = "for" ( "var" [ "&" ] IDENT [ "," [ "&" ] IDENT ] "=" CondExpr | [ CondExpr ] ) StmtBlock [ "else" StmtBlock ]

Match = "match" [ "var" IDENT "=" CondExpr | CondExpr ] "{" [ ";" ] [ MatchArm { ";" [ MatchArm ] } ] "}"

MatchArm = ( "else" | CondExpr { "," CondExpr } ) ( StmtBlock | "=>" Expr )

AssignOp = "=" | "+=" | "-=" | "*=" | "/=" | "%="

IncDecOp = "++" | "--"

```

```ebnf
ImportDecl = "import" [ IDENT | "." ] STRING [ "=>" STRING ]

```

```ebnf
StructDecl = "struct" [ IDENT ] [ TypeParamList ] ( "{" { StructBodyItem [ ";" ] } "}" | "=" Type )

StructBodyItem = { MacroAttr } StructBodyDecl

StructBodyDecl = FuncDecl | "const" FuncDecl | StructField

StructField = IdentList Type [ "=" Expr ]

EnumDecl = "enum" [ IDENT ] [ TypeParamList ] ( "{" [ EnumBodyItem { ("," | ";") EnumBodyItem } [ "," | ";" ] ] "}" | "=" Type )

EnumBodyItem = { MacroAttr } EnumBodyDecl

EnumBodyDecl = FuncDecl | "const" FuncDecl | EnumMember

EnumMember = IDENT [ Type ] [ "=" Expr ]

UnitDecl = "unit" [ IDENT ] ( "{" [ UnitSuffix { ("," | ";") UnitSuffix } [ "," | ";" ] ] "}" | "=" Type )

UnitSuffix = IDENT [ Type ] [ "=" Expr ]

```

```ebnf
ConstDecl = 
    "const" ( ConstSpec
    | "(" { ConstSpec [ "," | ";" ] } ")"
    | FuncDecl
    | ComponentDecl )

ConstSpec = IdentList [ Type ] [ "=" Expr ]

IdentList = IDENT { "," IDENT }

VarDecl = 
    "var" VarSpec
    | "var" "(" { VarSpec [ "," | ";" ] } ")"

VarSpec = IdentList [ Type ] [ "=" Expr ] { VarHandler }

VarHandler = "@" IDENT [ "(" [ ParamList ] ")" ] StmtBlock

```

```ebnf
FuncDecl = "func" FuncName FuncTail

FuncTail = 
    "(" [ ParamList ] ")" FuncBodyTail
    | FuncBodyTail

FuncBodyTail = 
    "=>" Expr
    | [ Type ] [ StmtBlock ]

FuncName = ( IDENT | "component" ) { "." IDENT | "[" IDENT FuncNameBracket }

FuncNameBracket = 
    "]"
    | "," IDENT { "," IDENT } "]"
    | "." IDENT "]"
    | TypeParamRest

TypeParamRest = Type [ "=" Type ] { "," TypeParam } "]"

TypeParamList = "[" TypeParam { "," TypeParam } "]"

TypeParam = IDENT Type [ "=" Type ]

TargetIndex = "[" IDENT [ "." IDENT ] "]"

ParamList = Param { "," Param } [ "," ]

Param = { MacroAttr } ( IDENT [ "const" [ Type ] | Type | "." IDENT [ TypeArgs ] | TypeArgs ] | KeywordType ) [ "=" Expr ]

KeywordType = 
    "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

```

```ebnf
ComponentDecl = 
    "component" ( ( "var" | "const" ) IDENT [ Type ] [ "=" Expr ]
    | IDENT [ "." IDENT ] [ NameBracket ] [ "(" [ ParamList ] ")" ] [ Type ] [ StmtBlock ] )

NameBracket = "[" IDENT ( [ "." IDENT ] "]" | TypeParamRest [ TargetIndex ] )

```

```ebnf
Expr = TernaryExpr

TernaryExpr = OrExpr [ "?" Expr ":" Expr ]

OrExpr = AndExpr  { "||"  AndExpr  }

AndExpr = EqExpr   { "&&" EqExpr   }

EqExpr = CmpExpr  { EqOp  CmpExpr  }

CmpExpr = AddExpr  { CmpOp AddExpr  }

AddExpr = MulExpr  { AddOp MulExpr  }

MulExpr = UnaryExpr { MulOp UnaryExpr }

EqOp = "==" | "!="

CmpOp = "<" | "<=" | ">" | ">="

AddOp = "+" | "-"

MulOp = "*" | "/" | "%"

UnaryExpr = 
    PostfixExpr
    | "!"  UnaryExpr
    | "-" UnaryExpr
    | "&"   UnaryExpr
    | "*"  UnaryExpr
    | "const" UnaryExpr

PostfixExpr = PrimaryExpr { ExprPostfixOp }

PrimaryExpr = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | FuncLit
    | Match
    | StructDecl [ StructLitBody ]
    | ImportExpr StructLitBody
    | IDENT [ StructLitBody ]

ImportExpr = "import" "(" STRING ")" "." IDENT

ExprPostfixOp = 
    "." IDENT [ StructLitBody ]
    | "[" IndexList "]" [ StructLitBody ]
    | "(" [ ArgList ] ")"

StmtPostfixOp = 
    "." IDENT
    | HASH
    | "[" IndexList "]"
    | "(" [ ArgList ] ")"
    | [ "(" [ ArgList ] ")" ] StmtBlock

IndexList = IndexElem { "," IndexElem }

IndexElem = 
    Expr
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | EnumDecl
    | UnitDecl

```

```ebnf
CondExpr = CondOrExpr [ "?" Expr ":" CondExpr ]

CondOrExpr = CondAndExpr  { "||"  CondAndExpr  }

CondAndExpr = CondEqExpr   { "&&" CondEqExpr   }

CondEqExpr = CondCmpExpr  { EqOp  CondCmpExpr  }

CondCmpExpr = CondAddExpr  { CmpOp CondAddExpr  }

CondAddExpr = CondMulExpr  { AddOp CondMulExpr  }

CondMulExpr = CondUnaryExpr { MulOp CondUnaryExpr }

CondUnaryExpr = CondPostfixExpr | "!" CondUnaryExpr | "-" CondUnaryExpr | "&" CondUnaryExpr | "*" CondUnaryExpr | "const" CondUnaryExpr

CondPostfixExpr = CondPrimary { CondPostfixOp }

CondPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | IDENT

CondPostfixOp = 
    "." IDENT
    | "[" IndexList "]"
    | "(" [ ArgList ] ")"

```

```ebnf
ArgList = Arg { ("," | ";") Arg } [ "," | ";" ]

Arg = 
    "..." Expr
    | EventArg
    | IDENT IdentArgCont
    | "!" UnaryExpr ArgExprCont
    | "-" UnaryExpr ArgExprCont
    | "&" UnaryExpr ArgExprCont
    | "*" UnaryExpr ArgExprCont
    | "const" UnaryExpr ArgExprCont
    | NonIdentPrimary { StmtPostfixOp } ArgExprCont

EventArg = "@" IDENT [ "(" [ ParamList ] ")" ] StmtBlock

IdentArgCont = 
    "=" Expr
    | StructLitBody { ExprPostfixOp } ArgExprCont
    | { ExprPostfixOp } ArgExprCont

ArgExprCont = 
    { MulOp UnaryExpr }
    { AddOp MulExpr }
    { CmpOp AddExpr }
    { EqOp CmpExpr }
    { "&&" EqExpr }
    { "||" AndExpr }
    [ "?" Expr ":" Expr ]

NonIdentPrimary = 
    INT
    | FLOAT
    | UNIT
    | STRING
    | TRIPLE_STRING
    | RAW_STRING
    | InterpStr
    | TripleInterp
    | I18N_STR_FULL
    | I18N_TRIPLE_FULL
    | I18nInterpStr
    | I18nTriple
    | HASH
    | "(" Expr ")"
    | "[" ListBody "]"
    | AnonStructLit
    | FuncLit

```

```ebnf
ListBody = [ ListElem { "," ListElem } [ "," ] ]

ListElem = "..." Expr | Expr

StructLitBody = "{" [ AnonField { ( "," | ";" ) AnonField } [ "," | ";" ] ] "}"

AnonStructLit = "{" [ AnonField { ( "," | ";" ) AnonField } [ "," | ";" ] ] "}"

AnonField = 
    "..." Expr
    | Expr [ "=" Expr ]

FuncLit = "func" [ "(" [ ParamList ] ")" ] FuncBodyTail

```

```ebnf
InterpStr = STR_START InterpField { STR_RESUME InterpField } STR_END

TripleInterp = TRIPLE_START InterpField { STR_RESUME InterpField } TRIPLE_END

InterpField = Expr [ "," ArgList ]

I18nInterpStr = I18N_STR_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_STR_END

I18nTriple = I18N_TRIPLE_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_TRIPLE_END

I18nPlaceholder = Expr [ "," IDENT [ "," I18nThirdArg ] ]

I18nThirdArg = IDENT [ MsgBodyTail ] | "=" INT MsgBody { MsgCase }

MsgBodyTail = MsgBody { MsgCase }

MsgCase = Selector MsgBody

Selector = IDENT | "=" INT

MsgBody = 
    I18N_CASE_FULL
    | I18N_CASE_START I18nPlaceholder { I18N_STR_RESUME I18nPlaceholder } I18N_CASE_END

```

```ebnf
Type = 
    IDENT [ "." IDENT [ TypeArgs ] | TypeArgs ]
    | "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

TypeArgs = "[" TypeList "]"

TypeList = Type { "," Type }

FuncTypeParamList = FuncTypeParam { "," FuncTypeParam }

FuncTypeParam = 
    IDENT [ "." IDENT [ TypeArgs ] | TypeArgs | Type ]
    | "func"      [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "component" [ "(" [ FuncTypeParamList ] ")" ] [ Type ]
    | "..." Type
    | StructDecl
    | EnumDecl
    | UnitDecl

```

<!-- END GENERATED: grammar-full -->
