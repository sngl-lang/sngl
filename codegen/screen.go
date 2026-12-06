package codegen

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ir"
)

// Screen is the one surface a target that shows one draws, found in the
// statements that are its view: the node, and the conditions it is drawn
// under, outermost first.
type Screen struct {
	Node  *ir.NodeInst
	Conds []ScreenCond
	// Owner is the component built at run time whose body holds the screen,
	// and nil where the view itself does. Conds are then that body's, which
	// is the scope a target evaluates them in.
	Owner *ir.Component
}

// OneWindowError is SoleScreen's refusal. It is a type so that a harness
// compiling every fixture for one platform can tell a program this platform
// refuses by design from a failure of the platform.
type OneWindowError struct{ platform, msg string }

func (e *OneWindowError) Error() string { return e.msg }

// DeclinedBy makes a second window an ir.Declined.
func (e *OneWindowError) DeclinedBy() string { return e.platform }

// Shown is whether the screen is drawn, as the target spells an expression:
// the conditions around it and its own `visible`.
func (sc *Screen) Shown(pkg *ir.Package, eval func(ir.Expr) string) string {
	var parts []string
	for _, c := range sc.Conds {
		e := eval(c.Cond)
		if c.Else {
			e = "!(" + e + ")"
		}
		parts = append(parts, e)
	}
	if v := sc.Visible(pkg); v != nil {
		parts = append(parts, eval(v))
	}
	return strings.Join(parts, " && ")
}

// Visible is the screen's own `visible` prop, or nil where it has none.
func (sc *Screen) Visible(pkg *ir.Package) ir.Expr { return NodeProp(pkg, sc.Node, "visible") }

// ScreenCond is one `if` between the view's root and the screen. Else says
// the screen is in the `else`, so it is drawn when Cond is false.
type ScreenCond struct {
	Cond ir.Expr
	Else bool
}

// SoleScreen finds the node of the primitive `intrinsic` in stmts -- the
// package body, on a target that answers `ui.window` with such a primitive --
// and refuses a second with the positions of both, since a target showing one
// surface would otherwise draw the first and drop the rest without a word. A
// second in the other branch of an `if` is still a second: the program says it
// exists. Under a `for` there is a copy per element, so one there is refused
// too. It returns nil where there is none, which is a harness that isolated a
// component.
//
// A component built at run time is followed into its body, where a window
// under a reactive `if` lands on a target that keeps an instance's state
// (android); the conditions start again there.
func SoleScreen(pkg *ir.Package, stmts []ir.Stmt, intrinsic, platform string, pos func(*ir.NodeInst) string) (*Screen, error) {
	var found *Screen
	var owner *ir.Component
	entered := map[*ir.Component]bool{}
	var walk func(stmts []ir.Stmt, conds []ScreenCond, inLoop bool) error
	walk = func(stmts []ir.Stmt, conds []ScreenCond, inLoop bool) error {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.If:
				if n.FromTernary {
					continue
				}
				if err := walk(n.Body, append(conds[:len(conds):len(conds)], ScreenCond{Cond: n.Cond}), inLoop); err != nil {
					return err
				}
				if err := walk(n.Else, append(conds[:len(conds):len(conds)], ScreenCond{Cond: n.Cond, Else: true}), inLoop); err != nil {
					return err
				}
			case *ir.Match:
				for i, arm := range n.Arms {
					if err := walk(arm.Body, append(conds[:len(conds):len(conds)], ScreenCond{Cond: n.Taken(i)}), inLoop); err != nil {
						return err
					}
				}
			case *ir.For:
				if err := walk(n.Body, conds, true); err != nil {
					return err
				}
				if err := walk(n.Else, conds, inLoop); err != nil {
					return err
				}
			case *ir.NodeInst:
				if n.Component.In(pkg) == nil {
					continue
				}
				// A primitive is marked as one too where it stands in a
				// reactive position; only a body is followed.
				if ir.RuntimeInstance(pkg, n.Component.In(pkg)) && !n.Component.In(pkg).Primitive() && !entered[n.Component.In(pkg)] {
					entered[n.Component.In(pkg)] = true
					outer := owner
					owner = n.Component.In(pkg)
					err := walk(n.Component.In(pkg).Stmts, nil, inLoop)
					owner = outer
					if err != nil {
						return err
					}
					continue
				}
				if n.Component.In(pkg).Intrinsic != intrinsic {
					continue
				}
				if inLoop {
					return &OneWindowError{platform, fmt.Sprintf("%s: %s shows one window, and a `for` makes a copy of this one per element", pos(n), platform)}
				}
				if found != nil {
					return &OneWindowError{platform, fmt.Sprintf("%s: %s shows one window, and this is a second; the first is at %s", pos(n), platform, pos(found.Node))}
				}
				found = &Screen{Node: n, Conds: conds, Owner: owner}
			default:
				// A boundary and a provider: reached through, with nothing
				// about when.
				for _, b := range ir.TransparentBlocks(s) {
					if err := walk(*b, conds, inLoop); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := walk(stmts, nil, false); err != nil {
		return nil, err
	}
	return found, nil
}
