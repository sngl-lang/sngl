package snglstring

import "testing"

func TestSubstring(t *testing.T) {
	for _, c := range []struct {
		s          string
		start, end int
		want       string
	}{
		{"abc", 0, 5, "abc"}, {"abc", -2, 3, "abc"}, {"abc", 2, 1, ""}, {"abc", 5, 9, ""},
		{"abc", 1, -1, ""}, {"héllo", 1, 3, "él"}, {"héllo", 4, 5, "o"}, {"", 0, 1, ""}, {"é", 1, 1, ""},
	} {
		if got := Substring(c.s, c.start, c.end); got != c.want {
			t.Errorf("Substring(%q, %d, %d) = %q, want %q", c.s, c.start, c.end, got, c.want)
		}
	}
}
