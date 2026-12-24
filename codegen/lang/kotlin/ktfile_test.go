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
		{"arm", "when {\n(a is B) -> c()\n}\n", "when {\n    a is B -> c()\n}\n"},
		{"destructured parameter", "f {\n(a) -> b(a)\n}\n", "f {\n    (a) -> b(a)\n}\n"},
		{"float literal", "f(0.0.toFloat(), 6.toFloat())\n", "f(0.0f, 6f)\n"},
		{"negative literal", "f((-6.5).toFloat())\n", "f(-6.5f)\n"},
		{"subtracted literal", "x = a - 1.toLong()\n", "x = a - 1L\n"},
		{"unsigned literal", "x = 21.toUInt() + 3.toULong()\n", "x = 21u + 3uL\n"},
		{"double literal", "x = 4.toDouble() / 2.5.toDouble()\n", "x = 4.0 / 2.5\n"},
		{"literal past an Int", "x = 4294967296.toInt()\n", "x = 4294967296.toInt()\n"},
		{"byte literal", "x = 6.toUByte()\n", "x = 6.toUByte()\n"},
		{"negated name", "x = !(a.b)\n", "x = !a.b\n"},
		{"negated test", "x = !(a is B)\n", "x = !(a is B)\n"},
		{"negative receiver", "x = (-a).b()\n", "x = (-a).b()\n"},
		{"minus a negative", "x = -(-a)\n", "x = -(-a)\n"},
		{"type arguments", "x = f<A?>(null)\n", "x = f<A?>(null)\n"},
		{"compared arguments", "f((a < b), (c > (d + e)))\n", "f((a < b), c > d + e)\n"},
		{"cast then less", "x = (a as B) < c\n", "x = (a as B) < c\n"},
		{"function type", "val f: ((A) -> B)? = null\n", "val f: ((A) -> B)? = null\n"},
		{"function type of a generic", "val f: ((List<A>) -> B)? = null\n", "val f: ((List<A>) -> B)? = null\n"},
		{"when on a line", "x = when { (a is B) -> 1; (a > c) -> 2; else -> 3 }\n", "x = when { a is B -> 1; a > c -> 2; else -> 3 }\n"},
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
		{"empty chain", "x = Modifier.then(a.b())\n", "x = a.b()\n"},
		{"empty chain read on", "x = Modifier.then(if (a) b else c).d()\n", "x = (if (a) b else c).d()\n"},
		{"chain begun with something", "x = Modifier.a().then(b)\n", "x = Modifier.a().then(b)\n"},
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
