package ir

import (
	"slices"
	"sync/atomic"

	"duckfam.us/sngl/ast"
)

var spreadSeq atomic.Int64

// NewSpreadID names one spread site, for the Selects that read its fields.
func NewSpreadID() int { return int(spreadSeq.Add(1)) }

// SpreadGroup is the field reads of one spread site within a statement.
// Operand is the expression the site spreads, as the first read holds it.
type SpreadGroup struct {
	ID      int
	Operand Expr
	Selects []*Select
}

// StatementSpreads returns the spread sites s evaluates unconditionally, each
// operand's own sites ahead of it. A site under `&&`, `||`, a ternary branch
// or a lambda is left out, as is a condition loop's head: binding its operand
// once before s would evaluate it where s might not, or once where s asks
// every iteration.
func StatementSpreads(s Stmt) []SpreadGroup {
	var c spreadCollector
	for _, e := range spreadOwnExprs(s) {
		c.walk(e, false)
	}
	var out []SpreadGroup
	for _, g := range c.groups {
		if !g.conditional {
			out = append(out, g.SpreadGroup)
		}
	}
	return out
}

func spreadOwnExprs(s Stmt) []Expr {
	switch n := s.(type) {
	case *Assign:
		return []Expr{n.Value}
	case *LocalVar:
		return []Expr{n.Init}
	case *Return:
		return []Expr{n.Value}
	case *CallStmt:
		if n.Call == nil {
			return nil
		}
		return []Expr{n.Call}
	case *If:
		return []Expr{n.Cond}
	case *Match:
		return []Expr{n.Subject}
	case *For:
		if DeriveIterKind(n) == IterCondition {
			return nil
		}
		return []Expr{n.Iter}
	}
	return nil
}

type spreadGroupAcc struct {
	SpreadGroup
	conditional bool
}

type spreadCollector struct {
	byID   map[int]int
	groups []spreadGroupAcc
	// walked is each spread's operand already walked, and whether any walk of
	// it was conditional, which is what makes a site so: the checker writes one node as the operand of
	// each field's read, and walking it for each again found nothing, fifty
	// times over for a Style and fifty times that for one spread within it.
	walked map[Expr]bool
}

// again reports whether e, a spread's operand, was walked before in a way
// that a walk of it now would add nothing to.
func (c *spreadCollector) again(e Expr, cond bool) bool {
	was, ok := c.walked[e]
	if ok && (was || !cond) {
		return true
	}
	if c.walked == nil {
		c.walked = map[Expr]bool{}
	}
	c.walked[e] = cond
	return false
}

func (c *spreadCollector) walk(e Expr, cond bool) {
	if e == nil {
		return
	}
	_ = Walk(e, func(n Node) error {
		switch x := n.(type) {
		case Stmt, *Lambda:
			return SkipDir
		case *Binary:
			if x.Op == ast.BinAnd || x.Op == ast.BinOr {
				c.walk(x.Left, cond)
				c.walk(x.Right, true)
				return SkipDir
			}
		case *Ternary:
			c.walk(x.Cond, cond)
			c.walk(x.Then, true)
			c.walk(x.Else, true)
			return SkipDir
		case *MatchExpr:
			c.walk(x.Subject, cond)
			for _, arm := range x.Arms {
				for _, p := range arm.Patterns {
					c.walk(p, true)
				}
				c.walk(arm.Value, true)
			}
			return SkipDir
		case *Select:
			if x.Spread != 0 {
				if !c.again(x.Operand, cond) {
					c.walk(x.Operand, cond)
				}
				c.add(x, cond)
				return SkipDir
			}
		}
		return nil
	})
}

func (c *spreadCollector) add(x *Select, cond bool) {
	if c.byID == nil {
		c.byID = map[int]int{}
	}
	i, ok := c.byID[x.Spread]
	if !ok {
		i = len(c.groups)
		c.byID[x.Spread] = i
		c.groups = append(c.groups, spreadGroupAcc{ID: x.Spread, Operand: x.Operand})
	}
	g := &c.groups[i]
	g.conditional = g.conditional || cond
	if !slices.Contains(g.Selects, x) {
		g.Selects = append(g.Selects, x)
	}
}
