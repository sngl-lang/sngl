// Package snglstr is what generated Go calls on a string where Go's own
// answer is not SNGL's.
package snglstr

// Substring is the characters of s from start up to end, each held to
// [0, length of s], and "" where start is not before end.
func Substring(s string, start, end int) string {
	if end <= 0 {
		return ""
	}
	from := -1
	if start <= 0 {
		from = 0
	}
	n := 0
	for i := range s {
		if n == start {
			from = i
		}
		if n == end {
			if from < 0 || start >= end {
				return ""
			}
			return s[from:i]
		}
		n++
	}
	if from < 0 {
		return ""
	}
	return s[from:]
}
