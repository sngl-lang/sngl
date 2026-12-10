// Package unbindable has a function of types gomobile expresses but a shape
// it does not, which fails the whole bind.
package unbindable

// Split returns two strings.
func Split(s string) (string, string) { return s, s }
