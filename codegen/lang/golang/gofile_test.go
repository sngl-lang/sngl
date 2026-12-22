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
