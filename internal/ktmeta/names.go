package ktmeta

import (
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// nameResolver is the JVM metadata's string table: StringTableTypes's
// records over the annotation's d2, as JvmNameResolver reads them. A record
// covers `range` consecutive indexes; each says where its string comes from
// -- its own text, a predefined name, or d2 at the index -- and how to change
// it.
type nameResolver struct {
	records []record
	strings []string
}

type record struct {
	str        *string
	predefined int // -1 for none
	op         int
	substring  []int
	replace    []int
}

func newNameResolver(table []byte, d2 []string) (*nameResolver, error) {
	r := &nameResolver{strings: d2}
	d := &decoder{}
	d.fields(table, func(num protowire.Number, v []byte, _ uint64) {
		if num != 1 {
			return
		}
		rec, rng := record{predefined: -1}, 1
		d.fields(v, func(num protowire.Number, v []byte, x uint64) {
			switch num {
			case 1:
				rng = int(x)
			case 2:
				rec.predefined = int(x)
			case 3:
				rec.op = int(x)
			case 4:
				rec.substring = append(rec.substring, packed(v, x)...)
			case 5:
				rec.replace = append(rec.replace, packed(v, x)...)
			case 6:
				s := string(v)
				rec.str = &s
			}
		})
		for range rng {
			r.records = append(r.records, rec)
		}
	})
	return r, d.err
}

// packed is a repeated int32: a packed run of varints, or one unpacked value.
func packed(v []byte, x uint64) []int {
	if v == nil {
		return []int{int(x)}
	}
	var out []int
	for len(v) > 0 {
		x, n := protowire.ConsumeVarint(v)
		if n < 0 {
			break
		}
		out = append(out, int(x))
		v = v[n:]
	}
	return out
}

func (r *nameResolver) get(i int) string {
	var s string
	var rec record
	if i < len(r.records) {
		rec = r.records[i]
	} else {
		rec = record{predefined: -1}
	}
	switch {
	case rec.str != nil:
		s = *rec.str
	case rec.predefined >= 0 && rec.predefined < len(predefined):
		s = predefined[rec.predefined]
	case i < len(r.strings):
		s = r.strings[i]
	}
	if len(rec.substring) == 2 {
		b, e := rec.substring[0], rec.substring[1]
		if 0 <= b && b <= e && e <= len(s) {
			s = s[b:e]
		}
	}
	if len(rec.replace) == 2 {
		s = strings.ReplaceAll(s, string(rune(rec.replace[0])), string(rune(rec.replace[1])))
	}
	switch rec.op {
	case 1: // INTERNAL_TO_CLASS_ID
		s = strings.ReplaceAll(s, "$", ".")
	case 2: // DESC_TO_CLASS_ID
		if len(s) >= 2 {
			s = s[1 : len(s)-1]
		}
		s = strings.ReplaceAll(s, "$", ".")
	}
	return s
}

// predefined are JvmNameResolverBase.PREDEFINED_STRINGS, which a record
// names by index rather than repeating.
var predefined = []string{
	"kotlin/Any", "kotlin/Nothing", "kotlin/Unit", "kotlin/Throwable", "kotlin/Number",
	"kotlin/Byte", "kotlin/Double", "kotlin/Float", "kotlin/Int", "kotlin/Long", "kotlin/Short", "kotlin/Boolean", "kotlin/Char",
	"kotlin/CharSequence", "kotlin/String", "kotlin/Comparable", "kotlin/Enum",
	"kotlin/Array", "kotlin/ByteArray", "kotlin/DoubleArray", "kotlin/FloatArray", "kotlin/IntArray", "kotlin/LongArray", "kotlin/ShortArray", "kotlin/BooleanArray", "kotlin/CharArray",
	"kotlin/Cloneable", "kotlin/Annotation",
	"kotlin/collections/Iterable", "kotlin/collections/MutableIterable", "kotlin/collections/Collection", "kotlin/collections/MutableCollection",
	"kotlin/collections/List", "kotlin/collections/MutableList", "kotlin/collections/Set", "kotlin/collections/MutableSet",
	"kotlin/collections/Map", "kotlin/collections/MutableMap", "kotlin/collections/Map.Entry", "kotlin/collections/MutableMap.MutableEntry",
	"kotlin/collections/Iterator", "kotlin/collections/MutableIterator", "kotlin/collections/ListIterator", "kotlin/collections/MutableListIterator",
}
