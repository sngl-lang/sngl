package ir

import (
	"errors"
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
	if s.Integer {
		return TypInt
	}
	return TypFloat
}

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

// HasIntBase reports whether any base of u counts in int, which is what keeps
// a value of u from being scaled by a float.
func (u *UnitDef) HasIntBase() bool {
	return u != nil && slices.ContainsFunc(u.Suffixes, func(s *UnitSuffix) bool { return s.Integer })
}

// IsIntUnit reports whether a value of u is one int.
func (u *UnitDef) IsIntUnit() bool { return u.IsSingleBase() && u.HasIntBase() }

// maxUnitCount is the largest count of an int base every target holds
// exactly: JavaScript's is a double.
const maxUnitCount = 1 << 53

// ErrUnitNotWhole and ErrUnitTooLarge are why a number of an int base's suffix
// is no count of the base.
var (
	ErrUnitNotWhole = errors.New("not a whole number")
	ErrUnitTooLarge = errors.New("too large")
)

// UnitCount is num of a suffix that is factor of an int base, as a count of
// the base: 1.5 at 1000 is 1500. It is worked out exactly, since 0.57 * 1000
// is not 570 in a float.
func UnitCount(num string, factor float64) (float64, error) {
	r, ok := new(big.Rat).SetString(strings.ReplaceAll(num, "_", ""))
	f := new(big.Rat).SetFloat64(factor)
	if !ok || f == nil {
		return 0, ErrUnitTooLarge
	}
	r.Mul(r, f)
	switch {
	case !r.IsInt():
		return 0, ErrUnitNotWhole
	case r.Num().CmpAbs(big.NewInt(maxUnitCount)) > 0:
		return 0, ErrUnitTooLarge
	}
	n, _ := r.Float64()
	return n, nil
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
	if suf.Integer {
		return math.Round(n * suf.Factor), suf.BaseName, true
	}
	return n * suf.Factor, suf.BaseName, true
}

// FormatUnitMagnitude renders a magnitude as source text, preferring integer
// form when the value is whole so `7px` reads as 7 rather than 7.000000.
func FormatUnitMagnitude(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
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
func FormatUnitTerm(mag float64, base string) string {
	return FormatUnitMagnitude(mag) + base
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
	return FormatUnitTerm(0, bases[0].Name)
}
