// Package snglstring is what generated Go calls for a string method whose
// bounds count code points and are clamped, where Go's own slice counts bytes
// and panics out of range.
package snglstring

// Substring is s from code point start up to end, each clamped to s.
func Substring(s string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end <= start {
		return ""
	}
	from, n := len(s), 0
	for i := range s {
		if n == start {
			from = i
		}
		if n == end {
			return s[from:i]
		}
		n++
	}
	return s[from:]
}
