package snglstr

import "testing"

func TestSubstringHoldsItsBounds(t *testing.T) {
	const s = "héllo"
	runes := []rune(s)
	for start := -2; start <= 7; start++ {
		for end := -2; end <= 7; end++ {
			from, to := max(0, min(start, 5)), max(0, min(end, 5))
			want := ""
			if from < to {
				want = string(runes[from:to])
			}
			if got := Substring(s, start, end); got != want {
				t.Errorf("Substring(%q, %d, %d) = %q, want %q", s, start, end, got, want)
			}
		}
	}
}
