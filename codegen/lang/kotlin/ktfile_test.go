package kotlin

import "testing"

func TestFormat(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"condition", "if ((a == b)) {\n\tc()\n}\n", "if (a == b) {\n    c()\n}\n"},
		{"same operator, left", "x = ((a + b) + c)\n", "x = a + b + c\n"},
		{"same operator, right", "x = (a - (b - c))\n", "x = a - (b - c)\n"},
		{"tighter operand", "x = (a + (b * c))\n", "x = a + b * c\n"},
		{"looser operand", "x = ((a + b) * c)\n", "x = (a + b) * c\n"},
		{"and in or", "if (((a && b) || c)) d()\n", "if (a && b || c) d()\n"},
		{"or in and", "if (((a || b) && c)) d()\n", "if ((a || b) && c) d()\n"},
		{"elvis operand", "x = ((a ?: b) == c)\n", "x = (a ?: b) == c\n"},
		{"receiver call", "x = (a.b()).copy()\n", "x = a.b().copy()\n"},
		{"receiver sum", "x = (a + b).toInt()\n", "x = (a + b).toInt()\n"},
		{"receiver if", "x = (if (a) b else c).d\n", "x = (if (a) b else c).d\n"},
		{"argument if", "f((if (a) b else c), d)\n", "f(if (a) b else c, d)\n"},
		{"lambda after else", "x = if (a) null else ({ b() })\n", "x = if (a) null else ({ b() })\n"},
		{"negated name", "x = !(a.b)\n", "x = !a.b\n"},
		{"negated test", "x = !(a is B)\n", "x = !(a is B)\n"},
		{"negative receiver", "x = (-a).b()\n", "x = (-a).b()\n"},
		{"minus a negative", "x = -(-a)\n", "x = -(-a)\n"},
		{"type arguments", "x = f<A?>(null)\n", "x = f<A?>(null)\n"},
		{"cast then less", "x = (a as B) < c\n", "x = (a as B) < c\n"},
		{"function type", "val f: ((A) -> B)? = null\n", "val f: ((A) -> B)? = null\n"},
		{"lambda parameters", "f { (a, b) -> a }\n", "f { (a, b) -> a }\n"},
		{"labelled return", "return@f (a)\n", "return@f (a)\n"},
		{"infix operand", "x = a shl (b + c)\n", "x = a shl (b + c)\n"},
		{"over lines", "x = (a\n    + b)\n", "x = (a\n    + b)\n"},
		{"statement start", "a()\n(b + c).d()\n", "a()\n(b + c).d()\n"},
		{"string", "x = \"((a)) ${f((b))} {\"\n", "x = \"((a)) ${f((b))} {\"\n"},
		{"raw string", "{\nx = \"\"\"\n\ta\n\"\"\"\n}\n", "{\n    x = \"\"\"\n\ta\n\"\"\"\n}\n"},
		{"empty lambda", "f(\n    g = {\n},\n)\n", "f(\n    g = {\n    },\n)\n"},
		{"chain", "x = a\n.b()\n.c()\n", "x = a\n    .b()\n    .c()\n"},
		{"expression body", "fun f() =\nif (a) b else c\n", "fun f() =\n    if (a) b else c\n"},
		{"unpaired", "f((a)\n", "f((a)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Format(tc.in)
			if got != tc.want {
				t.Errorf("got\n%s\nwant\n%s", got, tc.want)
			}
			if again := Format(got); again != got {
				t.Errorf("formatted twice\n%s\nonce\n%s", again, got)
			}
		})
	}
}
