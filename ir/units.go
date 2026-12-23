package ir

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// A unit value is a magnitude per base. `unit measurement { px, em, rem }`
// declares three independent bases, so `1px + 2em` has no single number and
// must keep both magnitudes. `unit duration { ms, s = 1000ms, m = 60s, h = 60m }` declares
// one, so every duration is a number of ms.
//
// The helpers here answer that for a UnitDef so no backend has to re-derive
// it, and that includes what a value in that shape is *spelled* as: a program
// reading "{width}" gets the same string on every target. What belongs to a
// platform is a spelling its host demands for its own reasons -- html's CSS
// wants the base named `pct` written "%", and that rename lives in
// internal/htmlutil, off this path entirely.

// Bases returns u's base suffixes in declaration order -- the ones that
// reduce to themselves, and so the ones a value of u carries a magnitude for.
func (u *UnitDef) Bases() []*UnitSuffix {
	if u == nil {
		return nil
	}
	var out []*UnitSuffix
	for _, s := range u.Suffixes {
		if s.IsBase() {
			out = append(out, s)
		}
	}
	return out
}

// CountType is the type a magnitude of s's base has.
func (s *UnitSuffix) CountType() *Type {
	if s.Type == nil {
		return TypFloat
	}
	return s.Type
}

// Integer reports whether s's base counts in an integer of any width.
func (s *UnitSuffix) Integer() bool { return s.CountType().Kind == TypeInt }

// SuffixByName returns the named suffix of u, or nil.
func (u *UnitDef) SuffixByName(name string) *UnitSuffix {
	if u == nil {
		return nil
	}
	for _, s := range u.Suffixes {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// IsSingleBase reports whether every suffix of u reduces to one common base,
// which is what lets a value of u be a plain number rather than a record.
func (u *UnitDef) IsSingleBase() bool { return len(u.Bases()) == 1 }

// HasIntBase reports whether any base of u counts in an integer, which is what keeps
// a value of u from being scaled by a float.
func (u *UnitDef) HasIntBase() bool {
	return u != nil && slices.ContainsFunc(u.Suffixes, func(s *UnitSuffix) bool { return s.Integer() })
}

// CountType is the type a value of u is one number of, or nil where u has
// several bases and a value is a number per base.
func (u *UnitDef) CountType() *Type {
	if !u.IsSingleBase() {
		return nil
	}
	return u.Bases()[0].CountType()
}

// NumberType is t, or the type a value of t is one number of where t is a unit
// of one base.
func NumberType(v View, t *Type) *Type {
	if count := UnitDeclOf(v, t).CountType(); count != nil {
		return count
	}
	return t
}

// MaxUnitCount is the largest count of a base of `int` every target holds
// exactly: JavaScript's is a double.
const MaxUnitCount = 1 << 53

// ErrUnitNotWhole and ErrUnitTooLarge are why a number of a suffix is no count
// of its base.
var (
	ErrUnitNotWhole = errors.New("not a whole number")
	ErrUnitTooLarge = errors.New("too large")
)

// UnitCount is num of a suffix that is factor of a base counting in t, as a
// count of the base: 1.5 at 1000 is 1500. A count is an int, or a uint64 where
// t is one, and is worked out exactly, since 0.57 * 1000 is not 570 in a
// float; a float is a float64, rounded where t is a float32.
func UnitCount(num string, factor float64, t *Type) (any, error) {
	num = strings.ReplaceAll(num, "_", "")
	if t.Kind != TypeInt {
		n, err := strconv.ParseFloat(num, 64)
		if err != nil {
			return nil, ErrUnitTooLarge
		}
		if n *= factor; t.Bits == 32 {
			n = float64(float32(n))
		}
		if math.IsInf(n, 0) {
			return nil, ErrUnitTooLarge
		}
		return n, nil
	}
	r, ok := new(big.Rat).SetString(num)
	f := new(big.Rat).SetFloat64(factor)
	if !ok || f == nil {
		return nil, ErrUnitTooLarge
	}
	if r.Mul(r, f); !r.IsInt() {
		return nil, ErrUnitNotWhole
	}
	lo, hi := countRange(t)
	if n := r.Num(); n.Cmp(lo) < 0 || n.Cmp(hi) > 0 {
		return nil, ErrUnitTooLarge
	} else if t.Unsigned && t.Bits == 64 {
		return n.Uint64(), nil
	} else {
		return int(n.Int64()), nil
	}
}

func countRange(t *Type) (lo, hi *big.Int) {
	one := big.NewInt(1)
	switch {
	case t.Bits == 0:
		hi = big.NewInt(MaxUnitCount)
		return new(big.Int).Neg(hi), hi
	case t.Unsigned:
		return new(big.Int), new(big.Int).Sub(new(big.Int).Lsh(one, uint(t.Bits)), one)
	}
	hi = new(big.Int).Lsh(one, uint(t.Bits)-1)
	return new(big.Int).Neg(hi), new(big.Int).Sub(hi, one)
}

// UnitDeclOf returns the UnitDef behind a unit-typed t, as v holds it, or
// nil.
func UnitDeclOf(v View, t *Type) *UnitDef {
	if t == nil || t.Kind != TypeUnit {
		return nil
	}
	ud, _ := t.Decl.In(v).(*UnitDef)
	return ud
}

// UnitMagnitude reduces a unit literal to the magnitude and base it stands
// for: 1rem is (16, "em") because `rem = 16em`, and 1s is (1000, "ms").
// Reports false when lit is not a unit literal or carries no resolvable
// suffix, in which case the caller has nothing to reduce and should leave the
// literal alone.
func UnitMagnitude(lit *Literal) (mag float64, base string, ok bool) {
	if lit == nil || lit.Type == nil || lit.Type.Kind != TypeUnit || lit.Suffix == "" {
		return 0, "", false
	}
	ud := UnitDeclOf(nil, lit.Type)
	suf := ud.SuffixByName(lit.Suffix)
	if suf == nil {
		return 0, "", false
	}
	// Value is the number alone -- the suffix is Suffix. A literal may carry
	// `_` digit separators, which no host language's parser accepts.
	n, err := strconv.ParseFloat(strings.ReplaceAll(lit.Value, "_", ""), 64)
	if err != nil {
		return 0, "", false
	}
	if suf.Integer() {
		return math.Round(n * suf.Factor), suf.BaseName, true
	}
	return n * suf.Factor, suf.BaseName, true
}

// UnitAmount is UnitMagnitude in the type the base counts in, as UnitCount
// answers one: a float64 does not hold every int64. It is what an evaluator and
// a generator read; UnitMagnitude is for a unit known to count in float.
func UnitAmount(lit *Literal) (n any, base *UnitSuffix, ok bool) {
	mag, name, ok := UnitMagnitude(lit)
	if !ok {
		return nil, nil, false
	}
	ud := UnitDeclOf(nil, lit.Type)
	base = ud.SuffixByName(name)
	n, err := UnitCount(lit.Value, ud.SuffixByName(lit.Suffix).Factor, base.CountType())
	switch {
	case err == nil:
		return n, base, true
	case base.Integer():
		// A fold went past what the checker lets a literal be.
		return int(mag), base, true
	}
	return mag, base, true
}

// UnitCountLiteral is lit's amount as a literal of the type its base counts
// in, for a generator holding the value as that number.
func UnitCountLiteral(lit *Literal) (count *Literal, base *UnitSuffix, ok bool) {
	n, base, ok := UnitAmount(lit)
	if !ok {
		return nil, nil, false
	}
	t := base.CountType()
	return &Literal{Type: t, Value: FormatUnitAmount(n, t)}, base, true
}

// Scalar is e, a number scaling a unit, as a literal of the type b counts in,
// or nil where e is no literal or takes no type: a literal has every base's
// type, where a variable has one.
func (b *UnitSuffix) Scalar(e Expr) *Literal {
	lit, ok := e.(*Literal)
	t := b.CountType()
	if !ok || !lit.Type.IsNumeric() || !t.IsSized() && !lit.Type.IsSized() {
		return nil
	}
	return &Literal{Type: t, Value: lit.Value}
}

// Counted is n, arithmetic or a comparison on a unit, as it is on the numbers
// of base b: each operand of a unit type, and a result of one, has the type b
// counts in. Its operands are only their types, or a literal scaling the unit.
func (b *UnitSuffix) Counted(n *Binary) *Binary {
	t := b.CountType()
	side := func(e Expr) Expr {
		if et := e.ExprType(); et == nil || et.Kind != TypeUnit {
			return e
		}
		return &Ident{Type: t}
	}
	out := &Binary{Op: n.Op, Type: n.Type, Left: side(n.Left), Right: side(n.Right)}
	if n.Type != nil && n.Type.Kind == TypeUnit {
		out.Type = t
	}
	return out
}

// FormatUnitMagnitude renders a magnitude as source text, preferring integer
// form when the value is whole so `7px` reads as 7 rather than 7.000000.
func FormatUnitMagnitude(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// FormatUnitAmount is n, an amount UnitAmount answers of a base counting in t,
// as source text.
func FormatUnitAmount(n any, t *Type) string {
	f, ok := n.(float64)
	if !ok {
		return fmt.Sprint(n)
	}
	if t.Bits == 32 && (f != math.Trunc(f) || math.Abs(f) > MaxUnitCount) {
		return strconv.FormatFloat(f, 'g', -1, 32)
	}
	return FormatUnitMagnitude(f)
}

// Fielded is a declaration whose members include named fields. Struct and unit
// are the two -- a struct's fields are written down and a unit's are its bases
// -- so a member lookup need not know which it is holding.
type Fielded interface {
	Symbol
	FieldList() []*StructField
}

// UnitFields is the member table a UnitDef carries: one field per base
// suffix, of the type the base counts in, in declaration order, and none at
// all for a single-base unit.
func UnitFields(u *UnitDef) []*StructField {
	if u == nil || u.IsSingleBase() {
		return nil
	}
	bases := u.Bases()
	out := make([]*StructField, len(bases))
	for i, b := range bases {
		out[i] = &StructField{Name: b.Name, Type: b.CountType()}
	}
	return out
}

// UnitTermSep joins the per-base terms of a displayed unit value. A value is
// a magnitude per base and a multi-base one has no single number, so what it
// displays as is the sum it would have been written as: "3px + 2em".
const UnitTermSep = " + "

// FormatUnitTerm renders one base's magnitude as it is displayed: (3, "px")
// is "3px". Every target spells a unit value by joining these, so the two
// compile-time callers here and the three runtime helpers each backend emits
// are all restating this one rule.
func FormatUnitTerm(n any, base *UnitSuffix) string {
	return FormatUnitAmount(n, base.CountType()) + base.Name
}

// FormatUnitZero is what a value carrying no magnitude at all displays as.
// The first declared base, not the base the value was written in: a record of
// zeros has no memory of its spelling, and 0rem and 0px are the same value,
// so they have to print the same.
func FormatUnitZero(u *UnitDef) string {
	bases := u.Bases()
	if len(bases) == 0 {
		return "0"
	}
	return "0" + bases[0].Name
}
