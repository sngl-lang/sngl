package ktmeta

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
)

// metadata is a `@kotlin.Metadata` annotation's elements: k, mv, d1, d2.
type metadata struct {
	kind    int
	version []int
	d1, d2  []string
}

// classReader walks a class file's bytes.
type classReader struct {
	b   []byte
	err error
}

func (r *classReader) u1() int {
	if r.err != nil || len(r.b) < 1 {
		r.fail()
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return int(v)
}

func (r *classReader) u2() int {
	if r.err != nil || len(r.b) < 2 {
		r.fail()
		return 0
	}
	v := binary.BigEndian.Uint16(r.b)
	r.b = r.b[2:]
	return int(v)
}

func (r *classReader) u4() uint32 {
	if r.err != nil || len(r.b) < 4 {
		r.fail()
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *classReader) skip(n int) {
	if r.err != nil || len(r.b) < n {
		r.fail()
		return
	}
	r.b = r.b[n:]
}

func (r *classReader) fail() {
	if r.err == nil {
		r.err = errors.New("truncated class file")
	}
}

// poolEntry is a constant pool entry this reader keeps: a Utf8's text or an
// Integer's value.
type poolEntry struct {
	utf8  string
	ok    bool
	int32 int32
}

// readMetadata finds the `@kotlin.Metadata` annotation on a class file. A
// class file without one -- not Kotlin's -- returns ok false.
func readMetadata(data []byte) (m metadata, ok bool, err error) {
	r := &classReader{b: data}
	if r.u4() != 0xCAFEBABE {
		return m, false, errors.New("not a class file")
	}
	r.skip(4) // minor, major
	n := r.u2()
	pool := make([]poolEntry, n)
	for i := 1; i < n; i++ {
		switch tag := r.u1(); tag {
		case 1: // Utf8
			l := r.u2()
			if r.err != nil || len(r.b) < l {
				r.fail()
				break
			}
			pool[i] = poolEntry{utf8: modifiedUTF8(r.b[:l]), ok: true}
			r.b = r.b[l:]
		case 3: // Integer
			pool[i] = poolEntry{int32: int32(r.u4()), ok: true}
		case 4: // Float
			r.skip(4)
		case 5, 6: // Long, Double take two slots
			r.skip(8)
			i++
		case 7, 8, 16, 19, 20: // Class, String, MethodType, Module, Package
			r.skip(2)
		case 9, 10, 11, 12, 17, 18: // refs, NameAndType, Dynamic, InvokeDynamic
			r.skip(4)
		case 15: // MethodHandle
			r.skip(3)
		default:
			return m, false, fmt.Errorf("constant pool tag %d", tag)
		}
	}
	r.skip(6) // access, this, super
	r.skip(2 * r.u2())
	for range 2 { // fields, then methods
		for range r.u2() {
			r.skip(6)
			for range r.u2() {
				r.skip(2)
				r.skip(int(r.u4()))
			}
		}
	}
	if r.err != nil {
		return m, false, r.err
	}
	utf8 := func(i int) string {
		if i > 0 && i < len(pool) {
			return pool[i].utf8
		}
		return ""
	}
	for range r.u2() {
		name := utf8(r.u2())
		l := int(r.u4())
		if r.err != nil || len(r.b) < l {
			r.fail()
			break
		}
		body := r.b[:l]
		r.b = r.b[l:]
		if name != "RuntimeVisibleAnnotations" {
			continue
		}
		ar := &classReader{b: body}
		for range ar.u2() {
			typ := utf8(ar.u2())
			pairs := ar.u2()
			if typ != "Lkotlin/Metadata;" {
				for range pairs {
					ar.skip(2)
					skipElement(ar)
				}
				continue
			}
			for range pairs {
				key := utf8(ar.u2())
				v := readElement(ar, pool)
				switch key {
				case "k":
					if len(v) == 1 {
						m.kind = int(v[0].int32)
					}
				case "mv":
					for _, e := range v {
						m.version = append(m.version, int(e.int32))
					}
				case "d1":
					for _, e := range v {
						m.d1 = append(m.d1, e.utf8)
					}
				case "d2":
					for _, e := range v {
						m.d2 = append(m.d2, e.utf8)
					}
				}
			}
			return m, ar.err == nil, ar.err
		}
	}
	return m, false, r.err
}

// readElement reads an annotation element value: a constant, or an array of
// them, as pool entries. Anything else is skipped and reads as nothing.
func readElement(r *classReader, pool []poolEntry) []poolEntry {
	switch tag := r.u1(); tag {
	case 'B', 'C', 'D', 'F', 'I', 'J', 'S', 'Z', 's':
		i := r.u2()
		if i > 0 && i < len(pool) {
			return []poolEntry{pool[i]}
		}
		return nil
	case '[':
		var out []poolEntry
		for range r.u2() {
			out = append(out, readElement(r, pool)...)
		}
		return out
	default:
		skipElementBody(r, tag)
		return nil
	}
}

func skipElement(r *classReader) { skipElementBody(r, r.u1()) }

func skipElementBody(r *classReader, tag int) {
	switch tag {
	case 'e':
		r.skip(4)
	case '@':
		r.skip(2)
		for range r.u2() {
			r.skip(2)
			skipElement(r)
		}
	case '[':
		for range r.u2() {
			skipElement(r)
		}
	default:
		r.skip(2)
	}
}

// modifiedUTF8 decodes the JVM's modified UTF-8: NUL as two bytes, and a
// character outside the BMP as two encoded surrogates.
func modifiedUTF8(b []byte) string {
	units := make([]uint16, 0, len(b))
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c < 0x80:
			units = append(units, uint16(c))
			i++
		case c&0xE0 == 0xC0 && i+1 < len(b):
			units = append(units, uint16(c&0x1F)<<6|uint16(b[i+1]&0x3F))
			i += 2
		case c&0xF0 == 0xE0 && i+2 < len(b):
			units = append(units, uint16(c&0x0F)<<12|uint16(b[i+1]&0x3F)<<6|uint16(b[i+2]&0x3F))
			i += 3
		default:
			units = append(units, uint16(c))
			i++
		}
	}
	return string(utf16.Decode(units))
}
