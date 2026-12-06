package ir

// RuntimeInstance reports whether instances of c are built while the program
// pkg builds runs (Package.RuntimeInstances).
func RuntimeInstance(pkg *Package, c *Component) bool {
	if pkg == nil || c == nil {
		return false
	}
	return pkg.RuntimeInstances[RefTo(c).In(pkg)]
}

// MarkRuntimeInstance records that instances of c are built at run time.
func MarkRuntimeInstance(pkg *Package, c *Component) { SetRuntimeInstance(pkg, c, true) }

// SetRuntimeInstance records whether instances of c are built at run time.
func SetRuntimeInstance(pkg *Package, c *Component, built bool) {
	if pkg == nil || c == nil {
		return
	}
	c = RefTo(c).In(pkg)
	if !built {
		delete(pkg.RuntimeInstances, c)
		return
	}
	if pkg.RuntimeInstances == nil {
		pkg.RuntimeInstances = map[*Component]bool{}
	}
	pkg.RuntimeInstances[c] = true
}
