package kotlin

import "testing"

func TestFormatLocals(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"never assigned", "var a = b()\nc(a)", "val a = b()\nc(a)"},
		{"assigned", "var a = 1\na = 2", "var a = 1\na = 2"},
		{"assigned in a lambda", "var a = 1\nf { a += 2 }", "var a = 1\nf { a += 2 }"},
		{"counted", "var a = 1\na++", "var a = 1\na++"},
		{"named argument", "var a = 1\nf(a = 2)", "val a = 1\nf(a = 2)"},
		{"a field of its name", "var a = 1\nb.a = 2", "val a = 1\nb.a = 2"},
		{"an entry", "var a = b()\na[0] = 2", "val a = b()\na[0] = 2"},
		{"no value yet", "var a: Int\nif (b) a = 1 else a = 2", "var a: Int\nif (b) a = 1 else a = 2"},
		{"delegate", "var a by b()", "var a by b()"},
		{"object's", "f(object : T() {\n    var a = 1\n})", "f(object : T() {\n    var a = 1\n})"},

		{"then", "if (p != null) f(p!!)", "if (p != null) f(p)"},
		{"then block", "if (p != null) {\n    f { p!!.b }\n}", "if (p != null) {\n    f { p.b }\n}"},
		{"same condition", "if (p != null && p!! > 1) q()", "if (p != null && p > 1) q()"},
		{"or", "if (p == null || p!! > 1) q()", "if (p == null || p > 1) q()"},
		{"an operand of or", "x = p != null || p!! > 1", "x = p != null || p!! > 1"},
		{"or between", "x = p != null && a || p!! > 1", "x = p != null && a || p!! > 1"},
		{"one of two", "if (p != null || a) f(p!!)", "if (p != null || a) f(p!!)"},
		{"both", "if (a && p != null) f(p!!)", "if (a && p != null) f(p)"},
		{"else", "x = if (p == null) 1 else p!!.b", "x = if (p == null) 1 else p.b"},
		{"wrong branch", "x = if (p != null) 1 else p!!.b", "x = if (p != null) 1 else p!!.b"},
		{"else if", "if (p == null) {\n    a()\n} else if (b) {\n    f(p!!)\n}", "if (p == null) {\n    a()\n} else if (b) {\n    f(p)\n}"},
		{"guard clause", "if (p == null) {\n    return\n}\nf(p!!)", "if (p == null) {\n    return\n}\nf(p)"},
		{"no guard clause", "if (p == null) {\n    a()\n}\nf(p!!)", "if (p == null) {\n    a()\n}\nf(p!!)"},
		{"after the if", "if (p != null) {\n    a()\n}\nf(p!!)", "if (p != null) {\n    a()\n}\nf(p!!)"},
		{"next argument", "f(if (p != null) 1 else 2, p!!)", "f(if (p != null) 1 else 2, p!!)"},
		{"a var", "var a = b()\na = c()\nif (a != null) f(a!!)", "var a = b()\na = c()\nif (a != null) f(a!!)"},
		{"a val", "var a = b()\nif (a != null) f(a!!)", "val a = b()\nif (a != null) f(a)"},
		{"a field", "if (p.b != null) f(p.b!!)", "if (p.b != null) f(p.b!!)"},
		{"shadowed", "if (p != null) f { p -> p!! }", "if (p != null) f { p -> p!! }"},
		{"untyped", "if (p != null) {\n    val a = p!!\n}", "if (p != null) {\n    val a = p!!\n}"},
		{"not declared here", "if (z != null) f(z!!)", "if (z != null) f(z!!)"},

		{"arm", "when {\n    p is A -> f((p as A).b)\n    else -> f((p as B).b)\n}", "when {\n    p is A -> f(p.b)\n    else -> f((p as B).b)\n}"},
		{"subject", "when (p) {\n    is A -> f((p as A).b)\n}", "when (p) {\n    is A -> f(p.b)\n}"},
		{"another class", "if (p is A) f((p as B).b)", "if (p is A) f((p as B).b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrap := func(body string) string { return Format("fun t(p: T?) {\n" + body + "\n}\n") }
			got, want := wrap(tc.body), wrapPlain(tc.want)
			if got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
			if again := Format(got); again != got {
				t.Errorf("formatted twice\n%s\nonce\n%s", again, got)
			}
		})
	}
}

func wrapPlain(body string) string {
	toks, _ := scanKotlin("fun t(p: T?) {\n" + body + "\n}\n")
	return layOut(toks)
}
