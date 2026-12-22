package parser

import (
	"strings"
	"testing"
)

// roundTrip parses src, formats it, parses again, formats again,
// and asserts the two formatted outputs are identical.
func roundTrip(t *testing.T, src string) string {
	t.Helper()
	doc, err := Parse("test.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := Format(doc)

	// Round-trip: parse formatted output and format again.
	doc2, err := Parse("test.sngl", []byte(got))
	if err != nil {
		t.Fatalf("parse formatted: %v\n---\n%s", err, got)
	}
	got2 := Format(doc2)
	if got != got2 {
		t.Errorf("round-trip mismatch:\n--- first ---\n%s\n--- second ---\n%s", got, got2)
	}
	return got
}

func assertFormat(t *testing.T, src, want string) {
	t.Helper()
	got := roundTrip(t, src)
	if strings.TrimSpace(got) != strings.TrimSpace(want) {
		t.Errorf("format mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestFormatImport(t *testing.T) {
	assertFormat(t,
		`import "widgets/counter"`,
		`import "widgets/counter"`)

	assertFormat(t,
		`import c "widgets/counter"`,
		`import c "widgets/counter"`)

	assertFormat(t,
		`import "widgets" => "git://example.com/widgets@v1#-"`,
		`import "widgets" => "git://example.com/widgets@v1#-"`)

	// The dot occupies the alias slot, so it round-trips through the same
	// prefix path as an identifier alias — including with a replace clause.
	assertFormat(t,
		`import . "sngl:ui"`,
		`import . "sngl:ui"`)

	assertFormat(t,
		`import . "widgets"`,
		`import . "widgets"`)

	assertFormat(t,
		`import . "widgets" => "git://example.com/widgets@v1#-"`,
		`import . "widgets" => "git://example.com/widgets@v1#-"`)

	assertFormat(t,
		`import w "widgets" => "git://example.com/widgets@v1#-"`,
		`import w "widgets" => "git://example.com/widgets@v1#-"`)
}

func TestFormatVar(t *testing.T) {
	assertFormat(t,
		`var count int`,
		`var count int`)

	assertFormat(t,
		`var name string = "hello"`,
		`var name string = "hello"`)
}

func TestFormatConst(t *testing.T) {
	assertFormat(t,
		`const pi float = 3.14`,
		`const pi float = 3.14`)
}

func TestFormatConstGrouped(t *testing.T) {
	assertFormat(t,
		"const (\n    a = 1\n    b = 2\n)",
		"const (\n    a = 1\n    b = 2\n)")
}

func TestFormatConstExpr(t *testing.T) {
	assertFormat(t,
		`const x = const (1 + 2)`,
		`const x = const (1 + 2)`)
}

func TestFormatStruct(t *testing.T) {
	assertFormat(t,
		"struct Todo {\n    title string\n    done bool\n}",
		"struct Todo {\n    title string\n    done  bool\n}")
}

func TestFormatEmptyStruct(t *testing.T) {
	assertFormat(t,
		`struct Point {}`,
		`struct Point {}`)
}

func TestFormatEnum(t *testing.T) {
	assertFormat(t,
		`enum Color { red, green, blue }`,
		`enum Color { red, green, blue }`)
}

func TestFormatEnumMultiline(t *testing.T) {
	assertFormat(t,
		"enum Status {\n    active\n    inactive\n}",
		"enum Status {\n    active\n    inactive\n}")
}

func TestFormatUnit(t *testing.T) {
	assertFormat(t,
		`unit length { px, em, rem }`,
		`unit length { px, em, rem }`)
}

func TestFormatFunc(t *testing.T) {
	assertFormat(t,
		`func add(a int, b int) => a + b`,
		`func add(a int, b int) => a + b`)
}

func TestFormatFuncBlock(t *testing.T) {
	assertFormat(t,
		"func greet(name string) string {\n    return name\n}",
		"func greet(name string) string {\n    return name\n}")
}

func TestFormatMethod(t *testing.T) {
	assertFormat(t,
		`func int.double(x int) => x + x`,
		`func int.double(x int) => x + x`)
}

// An event's parameter list is a function's, and as a function may it leaves
// the parens off when there are none; both spellings are kept.
func TestFormatEventParams(t *testing.T) {
	assertFormat(t,
		"component c(@pick(index int, label string), @done(), @tick) {\n}",
		"component c(@pick(index int, label string), @done(), @tick) {\n}")
}

// `@change T` was a list of one shortened to its type, which a function's
// list has no form for; it is refused naming the list.
func TestParseEventTypeShorthand(t *testing.T) {
	_, err := Parse("test.sngl", []byte("component c(@change map[string, int]) {}"))
	want := `event "change" declares its parameters as a function does: @change(v map[string, int])`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %q", err, want)
	}
}

func TestFormatComponent(t *testing.T) {
	assertFormat(t,
		"component Counter(label string, :count int, @click) {\n}",
		"component Counter(label string, :count int, @click) {\n}")
}

func TestFormatVisualNode(t *testing.T) {
	assertFormat(t,
		"text(value=\"hello\")",
		"text(value=\"hello\")")
}

func TestFormatVisualNodeBlock(t *testing.T) {
	assertFormat(t,
		"hbox {\n    text(value=\"a\")\n    text(value=\"b\")\n}",
		"hbox {\n    text(value=\"a\")\n    text(value=\"b\")\n}")
}

func TestFormatIf(t *testing.T) {
	assertFormat(t,
		"if x > 0 {\n    text(value=\"pos\")\n}",
		"if x > 0 {\n    text(value=\"pos\")\n}")
}

func TestFormatIfElse(t *testing.T) {
	assertFormat(t,
		"if x > 0 {\n    text(value=\"pos\")\n} else {\n    text(value=\"neg\")\n}",
		"if x > 0 {\n    text(value=\"pos\")\n} else {\n    text(value=\"neg\")\n}")
}

func TestFormatFor(t *testing.T) {
	assertFormat(t,
		"for var item = items {\n    text(value=item)\n}",
		"for var item = items {\n    text(value=item)\n}")
}

func TestFormatForKeyValue(t *testing.T) {
	assertFormat(t,
		"for var i, item = items {\n    text(value=item)\n}",
		"for var i, item = items {\n    text(value=item)\n}")
}

func TestFormatExpressions(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{"binary", `const x = 1 + 2`, `const x = 1 + 2`},
		{"unary", `const x = !true`, `const x = !true`},
		{"ternary", `const x = a ? b : c`, `const x = a ? b : c`},
		{"call", `const x = add(1, 2)`, `const x = add(1, 2)`},
		{"index", `const x = items[0]`, `const x = items[0]`},
		{"select", `const x = foo.bar`, `const x = foo.bar`},
		{"list", `const x = [1, 2, 3]`, `const x = [1, 2, 3]`},
		{"paren", `const x = (1 + 2)`, `const x = (1 + 2)`},
		{"spread", `const x = [...items]`, `const x = [...items]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertFormat(t, tt.src, tt.want)
		})
	}
}

func TestFormatAssign(t *testing.T) {
	assertFormat(t,
		"func foo() {\n    x = 1\n}",
		"func foo() {\n    x = 1\n}")
}

func TestFormatToggle(t *testing.T) {
	assertFormat(t,
		"func foo() {\n    active!!\n}",
		"func foo() {\n    active!!\n}")
}

func TestFormatEmit(t *testing.T) {
	// Emits are sigil-free calls: `click()` (the checker resolves the name
	// to a declared event). They format like any other call statement.
	assertFormat(t,
		"func foo() {\n    click()\n}",
		"func foo() {\n    click()\n}")
}

func TestFormatEventHandler(t *testing.T) {
	assertFormat(t,
		"button(text=\"ok\", @click { count = count + 1 })",
		"button(text=\"ok\", @click { count = count + 1 })")
}

func TestFormatDisabled(t *testing.T) {
	assertFormat(t,
		`/- var x int`,
		`/- var x int`)
}

func TestFormatComment(t *testing.T) {
	assertFormat(t,
		`// hello`,
		`// hello`)
}

func TestFormatBlankLines(t *testing.T) {
	got := roundTrip(t, "var x int\n\nvar y int\n")
	if !strings.Contains(got, "\n\n") {
		t.Error("expected blank line preserved between vars")
	}
}

func TestFormatLambda(t *testing.T) {
	assertFormat(t,
		`const f = func(x int) => x + 1`,
		`const f = func(x int) => x + 1`)
}

func TestFormatTypeAnnotations(t *testing.T) {
	assertFormat(t,
		`var items list[int]`,
		`var items list[int]`)
}

func TestFormatRefType(t *testing.T) {
	// ref[T] reuses the generic-type grammar (NamedType{Name:"ref", TypeArgs:...}),
	// so it should round-trip identically to list[T] / option[T].
	assertFormat(t,
		`var counter ref[int]`,
		`var counter ref[int]`)

	assertFormat(t,
		`var label ref[string]`,
		`var label ref[string]`)

	assertFormat(t,
		`func bump(r ref[int]) => r`,
		`func bump(r ref[int]) => r`)

	assertFormat(t,
		"func makeCounter() ref[int] {\n    return null\n}",
		"func makeCounter() ref[int] {\n    return null\n}")
}

func TestFormatUnaryAddrDeref(t *testing.T) {
	// & (UnaryAddr) and * (UnaryDeref) should round-trip identically.
	// Checker support for these ops lands in later NoLambda Phase A tasks;
	// this test exercises parse -> format only.
	assertFormat(t,
		`const a = &x`,
		`const a = &x`)

	assertFormat(t,
		`const a = *p`,
		`const a = *p`)

	assertFormat(t,
		`const a = **q`,
		`const a = **q`)

	assertFormat(t,
		`const a = &list[i]`,
		`const a = &list[i]`)

	assertFormat(t,
		`const a = f(&x, *p)`,
		`const a = f(&x, *p)`)

	assertFormat(t,
		`func bump(r ref[int]) => &r`,
		`func bump(r ref[int]) => &r`)
}

func TestFormatFuncType(t *testing.T) {
	assertFormat(t,
		`var f func(int, string) bool`,
		`var f func(int, string) bool`)
}

func TestFormatFuncTypeNamedParams(t *testing.T) {
	assertFormat(t,
		`var f func(x int, y int) bool`,
		`var f func(x int, y int) bool`)
}

func TestFormatFuncTypeMixedParams(t *testing.T) {
	assertFormat(t,
		`var f func(_ int, y int) bool`,
		`var f func(_ int, y int) bool`)
}

func TestFormatFuncTypeAnonymousGeneric(t *testing.T) {
	assertFormat(t,
		`var f func(list[int]) bool`,
		`var f func(list[int]) bool`)
}

func TestFormatFuncTypeNamedGeneric(t *testing.T) {
	assertFormat(t,
		`var f func(items list[int]) bool`,
		`var f func(items list[int]) bool`)
}

func TestFormatFuncTypeNamedQualified(t *testing.T) {
	assertFormat(t,
		`var f func(x int, cb func(string) bool) int`,
		`var f func(x int, cb func(string) bool) int`)
}

func TestFormatGenericFunc(t *testing.T) {
	assertFormat(t,
		`func identity[T any](x T) => x`,
		`func identity[T any](x T) => x`)
}

func TestFormatReturn(t *testing.T) {
	assertFormat(t,
		"func foo() int {\n    return 42\n}",
		"func foo() int {\n    return 42\n}")
}

func TestFormatCompoundAssign(t *testing.T) {
	assertFormat(t,
		"func foo() {\n    x += 1\n}",
		"func foo() {\n    x += 1\n}")
}

func TestFormatIncrement(t *testing.T) {
	assertFormat(t,
		"func foo() {\n    x++\n}",
		"func foo() {\n    x++\n}")
}

func TestFormatDecrement(t *testing.T) {
	assertFormat(t,
		"func foo() {\n    x--\n}",
		"func foo() {\n    x--\n}")
}

// A list broken across lines by a multi-line type keeps no blank line its
// source did not have between two items: the blank above the declaration is
// above the item written on the declaration's own line, not between items,
// and read as one it split the list in two and ended the run its types are
// lined up over.
func TestFormatParamsSplitOnTheirFirstLine(t *testing.T) {
	assertFormat(t, `var n = 1

component show(xs list[int], w struct {
    v int
}, @chose(w struct {
    v int
})) {}
`, `var n = 1

component show(
    xs list[int],
    w  struct {
        v int
    },
    @chose(w struct {
        v int
    }),
) {}
`)
}

// Names listed before a type share it, so an atom the source set apart from
// a payload with a `;` is never printed in its list.
func TestFormatEnumSharedPayload(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"one line", "enum E { a, b int }", "enum E { a, b int }"},
		{"each its own", "enum E { ok T, failed Failure }", "enum E { ok T, failed Failure }"},
		{"atom after a semicolon", "enum E { a; b int }", "enum E {\n    a\n    b int\n}"},
		{"list across lines", "enum E {\n    a,\n    b int\n    long string\n    c\n}", "enum E {\n    a, b int\n    long string\n    c\n}"},
		{"aligned", "enum E {\n    a, b int // both\n    long string // one\n}", "enum E {\n    a, b int    // both\n    long string // one\n}"},
		{"comment among the names", "enum E {\n    a, // first\n    b int\n}", "enum E {\n    a int // first\n    b int\n}"},
		{"mark among the names", "enum E {\n    a,\n    #[m.x]\n    b int\n}", "enum E {\n    a int\n    #[m.x]\n    b int\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertFormat(t, tc.src, tc.want)
			assertFormat(t, tc.want, tc.want)
		})
	}
}

// Each of these once changed again when its formatted form was formatted.
func TestFormatSettles(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"two statements on one line", "A { x() y() }", "A {\n    x()\n    y()\n}\n"},
		{"a mark in a one-line block", "A { #[m] var x = 1 }", "A {\n    #[m]\n    var x = 1\n}\n"},
		{"a grouped const in a one-line block", "A { const (b = 1) }", "A {\n    const (\n        b = 1\n    )\n}\n"},
		{"nested one-line blocks", "A { B { const (b = 1) } }", "A {\n    B {\n        const (\n            b = 1\n        )\n    }\n}\n"},
		{"a bare name between a map's keys", `var m = {"a"=1, b=2, "c"=3}`, `var m = {"a"=1, b=2, "c"=3}` + "\n"},
		{"an argument that spreads before another", "A { f(@click { x() y() }, 3) }", "A {\n    f(\n        @click {\n            x()\n            y()\n        },\n        3,\n    )\n}\n"},
		{"a last argument that spreads", "A { f(3, @click { x() y() }) }", "A {\n    f(3, @click {\n        x()\n        y()\n    })\n}\n"},
		{"an empty literal across lines", "A {\n    f({\n    })\n}", "A {\n    f({})\n}\n"},
		{"a comment in an empty literal", "A{f({//\n//\n})()}", "A { //\n    //\n    f({})()\n}\n"},
		{"an escape in an import path", `import "a\\b"`, `import "a\\b"` + "\n"},
		{"comments aligned below a string that spans lines", "var a = `1\n2`\nvar b = 1 // b\nvar cc = 1 // c\n", "var a = `1\n2`\nvar b = 1  // b\nvar cc = 1 // c\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := roundTrip(t, tc.src)
			if got != tc.want {
				t.Errorf("formatted to\n%s\nwant\n%s", got, tc.want)
			}
			if again := roundTrip(t, got); again != got {
				t.Errorf("formatted again to\n%s\nwas\n%s", again, got)
			}
		})
	}
}
