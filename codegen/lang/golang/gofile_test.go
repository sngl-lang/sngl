package golang

import "testing"

func TestFormatFileDropsWhatItsSurroundingsSay(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"sum left of a sum", `x := ((a + b) + c)`, `x := a + b + c`},
		{"sum right of a difference", `x := (a - (b - c))`, `x := a - (b - c)`},
		{"sum in a product", `x := (a + b) * c`, `x := (a + b) * c`},
		{"product in a sum", `x := (a * b) + (c / d)`, `x := a*b + c/d`},
		{"dereference", `x := (*(p)).f + (*(q))`, `x := (*p).f + *q`},
		{"negation right of a difference", `x := a - (-b)`, `x := a - (-b)`},
		{"double negation", `x := -(-b)`, `x := -(-b)`},
		{"conversion to a pointer", `x := (*T)(p)`, `x := (*T)(p)`},
		{"literal in a header", "if (a == T{1}) {\n\t}", "if (a == T{1}) {\n\t}"},
		{"literal in a call in a header", "if (f(T{1}) == a) {\n\t}", "if (f(T{1}) == a) {\n\t}"},
		{"literal in a header's body", "if (a) {\n\t\tx := (T{1})\n\t}", "if a {\n\t\tx := T{1}\n\t}"},
		{"list of structs", `x := []T{T{1}, T{2}}`, `x := []T{{1}, {2}}`},
		{"list of pointers", `x := []*T{&T{1}}`, `x := []*T{{1}}`},
		{"list of an interface's", `x := []any{T{1}}`, `x := []any{T{1}}`},
		{"nested lists", `x := [][]T{[]T{T{1}}}`, `x := [][]T{{{1}}}`},
		{"map of structs", `x := map[K]T{K{1}: T{1}}`, `x := map[K]T{{1}: {1}}`},
		{"else holding an if", "if a {\n\t} else {\n\t\tif b {\n\t\t}\n\t}", "if a {\n\t} else if b {\n\t}"},
		{"else holding more", "if a {\n\t} else {\n\t\tif b {\n\t\t}\n\t\tc()\n\t}", "if a {\n\t} else {\n\t\tif b {\n\t\t}\n\t\tc()\n\t}"},
		{"silencer of a read local", "x := a\n\t_ = x\n\tb(x)", "x := a\n\tb(x)"},
		{"silencer on the declaration's line", "x := a; _ = x\n\tb(x)", "x := a\n\tb(x)"},
		{"silencer of an unread local", "x := a\n\t_ = x\n\tx = b", "x := a\n\t_ = x\n\tx = b"},
		{"silencer of a local declared again", "x := a\n\t_ = x\n\tif c {\n\t\tx := b\n\t\td(x)\n\t}", "x := a\n\t_ = x\n\tif c {\n\t\tx := b\n\t\td(x)\n\t}"},
		{"silencer of a local a field is named as", "x := a\n\t_ = x\n\tb(T{x: 1}, c.x)", "x := a\n\t_ = x\n\tb(T{x: 1}, c.x)"},
		{"silencer of a parameter", "b(func(x int) {\n\t\t_ = x\n\t\tc()\n\t})", "b(func(x int) {\n\t\tc()\n\t})"},
		{"silencer of a loop's", "for x := range a {\n\t\t_ = x\n\t\tb(x)\n\t}", "for x := range a {\n\t\tb(x)\n\t}"},
		{"silencer after the reads", "x := a\n\tb(x)\n\t_ = x\n\tc()", "x := a\n\tb(x)\n\tc()"},
		{"silencer of a loop's unread value", "for x, y := range a {\n\t\t_ = y\n\t\tb(x)\n\t}", "for x := range a {\n\t\tb(x)\n\t}"},
		{"silencer of a loop's unread key", "for x, y := range a {\n\t\t_ = x\n\t\tb(y)\n\t}", "for _, y := range a {\n\t\tb(y)\n\t}"},
		{"silencers of a loop's variables", "for x, y := range a {\n\t\t_ = x\n\t\t_ = y\n\t\tb()\n\t}", "for range a {\n\t\tb()\n\t}"},
		{"silencer of an outer local", "x := a\n\tif b {\n\t\t_ = x\n\t\tc(x)\n\t}", "x := a\n\tif b {\n\t\t_ = x\n\t\tc(x)\n\t}"},
		{"chosen value returned", "return func() int {\n\t\tvar t int\n\t\tif a {\n\t\t\tt = b\n\t\t} else {\n\t\t\tt = c()\n\t\t}\n\t\treturn t\n\t}()", "return func() int {\n\t\tif a {\n\t\t\treturn b\n\t\t}\n\t\treturn c()\n\t}()"},
		{"chosen value returned as an interface", "return func() any {\n\t\tvar t uint8\n\t\tif a {\n\t\t\tt = b\n\t\t} else {\n\t\t\tt = 1\n\t\t}\n\t\treturn t\n\t}()", "return func() any {\n\t\tvar t uint8\n\t\tif a {\n\t\t\tt = b\n\t\t} else {\n\t\t\tt = 1\n\t\t}\n\t\treturn t\n\t}()"},
		{"chosen value named", "var t int\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = c\n\t}\n\tx := t\n\td(x)", "var x int\n\tif a {\n\t\tx = b\n\t} else {\n\t\tx = c\n\t}\n\td(x)"},
		{"chosen value named as one it reads", "var t int\n\tif a {\n\t\tt = x\n\t} else {\n\t\tt = c\n\t}\n\tx := t\n\td(x)", "var t int\n\tif a {\n\t\tt = x\n\t} else {\n\t\tt = c\n\t}\n\tx := t\n\td(x)"},
		{"chosen value stored", "var t string\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = c\n\t}\n\tm.x = t\n\td()", "if a {\n\t\tm.x = b\n\t} else {\n\t\tm.x = c\n\t}\n\td()"},
		{"chosen nil stored", "var t *T\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = nil\n\t}\n\tm.x = t\n\td()", "var t *T\n\tif a {\n\t\tt = b\n\t}\n\tm.x = t\n\td()"},
		{"chosen value read again", "var t string\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = c\n\t}\n\tm.x = t\n\td(t)", "var t string\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = c\n\t}\n\tm.x = t\n\td(t)"},
		{"nested choice", "var t int\n\tif a {\n\t\tt = b\n\t} else {\n\t\tvar u int\n\t\tif c {\n\t\t\tu = 1\n\t\t} else {\n\t\t\tu = d\n\t\t}\n\t\tt = u\n\t}\n\te(t, t)", "var t int\n\tif a {\n\t\tt = b\n\t} else if c {\n\t\tt = 1\n\t} else {\n\t\tt = d\n\t}\n\te(t, t)"},
		{"zero chosen first", "var t int\n\tif a == b {\n\t\tt = 0\n\t} else {\n\t\tt = c\n\t}\n\td(t, t)", "var t int\n\tif a != b {\n\t\tt = c\n\t}\n\td(t, t)"},
		{"zero of an interface", "var t any\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = 0\n\t}\n\td(t, t)", "var t any\n\tif a {\n\t\tt = b\n\t} else {\n\t\tt = 0\n\t}\n\td(t, t)"},
		{"declared then assigned", "var x string\n\tx = a()\n\tvar y float64\n\ty = 1\n\tb(x, y)", "x := a()\n\tvar y float64\n\ty = 1\n\tb(x, y)"},
		{"key asked in a header", "if !func() bool { _, __ok := m[k]; return __ok }() && a {\n\t\tb()\n\t}", "if _, ok := m[k]; !ok && a {\n\t\tb()\n\t}"},
		{"key asked second", "if a && func() bool { _, __ok := m[k]; return __ok }() {\n\t\tb()\n\t}", "if a && func() bool { _, __ok := m[k]; return __ok }() {\n\t\tb()\n\t}"},
		{"mapped element", "for i, __item := range a { x[i] = func(o T) string { return o.Label }(__item) }", "for i, o := range a {\n\t\tx[i] = o.Label\n\t}"},
		{"mapped element unread", "for i, __item := range a { x[i] = func(_ T) string { return b }(__item) }", "for i := range a {\n\t\tx[i] = b\n\t}"},
		{"mapped element by a branch", "for i, __item := range a { x[i] = func(o T) string {\n\t\tif o.a {\n\t\t\treturn b\n\t\t}\n\t\tc := o.b\n\t\treturn c + c\n\t}(__item) }", "for i, o := range a {\n\t\tif o.a {\n\t\t\tx[i] = b\n\t\t\tcontinue\n\t\t}\n\t\tc := o.b\n\t\tx[i] = c + c\n\t}"},
		{"mapped element out of a loop", "for i, __item := range a {\n\t\tx[i] = func(o T) string {\n\t\t\tfor b := range o {\n\t\t\t\treturn b\n\t\t\t}\n\t\t\treturn c\n\t\t}(__item)\n\t}", "for i, __item := range a {\n\t\tx[i] = func(o T) string {\n\t\t\tfor b := range o {\n\t\t\t\treturn b\n\t\t\t}\n\t\t\treturn c\n\t\t}(__item)\n\t}"},
		{"filtered element", "for _, __item := range a { if func(o T) bool { return o.a > 1 }(__item) { x = append(x, __item) } }", "for _, o := range a {\n\t\tif o.a > 1 {\n\t\t\tx = append(x, o)\n\t\t}\n\t}"},
		{"chosen by a switch", "return func() int {\n\t\tvar t int\n\t\tswitch a {\n\t\tcase 1:\n\t\t\tt = b\n\t\tdefault:\n\t\t\tt = 0\n\t\t}\n\t\treturn t\n\t}()", "return func() int {\n\t\tswitch a {\n\t\tcase 1:\n\t\t\treturn b\n\t\tdefault:\n\t\t\treturn 0\n\t\t}\n\t}()"},
		{"zero of a switch", "var t int\n\tswitch a {\n\tcase 1:\n\t\tt = b\n\tdefault:\n\t\tt = 0\n\t}\n\td(t, t)", "var t int\n\tswitch a {\n\tcase 1:\n\t\tt = b\n\t}\n\td(t, t)"},
		{"chosen for a field", "var __lt0 int\n\tif a {\n\t\t__lt0 = b\n\t} else {\n\t\t__lt0 = c\n\t}\n\td(T{Width: __lt0})", "var width int\n\tif a {\n\t\twidth = b\n\t} else {\n\t\twidth = c\n\t}\n\td(T{Width: width})"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const open, close = "package p\n\nfunc f() {\n\t", "\n}\n"
			got, err := formatFile([]byte(open + tt.in + close))
			if err != nil {
				t.Fatal(err)
			}
			if want := open + tt.want + close; string(got) != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestFormatFileTakesTheFirstSet(t *testing.T) {
	const in = `package p

import "fmt"

func f(s S, m *M) {
	var __lt0 *int
	if s.a != nil {
		__lt0 = s.a
	} else {
		var __lt1 *int
		if s.b != nil {
			__lt1 = s.b
		} else {
			__lt1 = s.c
		}
		__lt0 = __lt1
	}
	var __lt2 int
	if m.w > 0 {
		__lt2 = m.w
	} else {
		__lt2 = 1
	}
	var __lt3 string
	if m.name == "" {
		__lt3 = "none"
	} else {
		__lt3 = m.name
	}
	m.reset()
	fmt.Println(__lt0, __lt2, __lt3)
	var __lt4 []int
	if s.l != nil {
		__lt4 = s.l
	} else {
		__lt4 = s.m
	}
	fmt.Println(__lt4)
	var __lt5 string
	if m.name != "" {
		__lt5 = m.name
	} else {
		__lt5 = "none"
	}
	m.who.SetText(__lt5)
}
`
	const want = `package p

import (
	"cmp"
	"fmt"
)

func f(s S, m *M) {
	var __lt2 int
	if m.w > 0 {
		__lt2 = m.w
	} else {
		__lt2 = 1
	}
	__lt3 := cmp.Or(m.name, "none")
	m.reset()
	fmt.Println(cmp.Or(s.a, s.b, s.c), __lt2, __lt3)
	var __lt4 []int
	if s.l != nil {
		__lt4 = s.l
	} else {
		__lt4 = s.m
	}
	fmt.Println(__lt4)
	m.who.SetText(cmp.Or(m.name, "none"))
}
`
	got, err := formatFile([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFormatFileDropsTheArmLeavingALocalAsItIs(t *testing.T) {
	const in = `package p

func f(a, b int) int {
	if a > b {
		b = a
	} else {
		b = b
	}
	if b < 3 {
		b = b
	} else {
		b = 3
	}
	return b
}
`
	const want = `package p

func f(a, b int) int {
	if a > b {
		b = a
	}
	if !(b < 3) {
		b = 3
	}
	return b
}
`
	got, err := formatFile([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
