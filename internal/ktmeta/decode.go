package ktmeta

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// maxMajor is the newest metadata major version this decoder reads. The
// protobuf schema only grows within one, and a reader of an older minor
// skips what it does not know.
const maxMajor = 2

// Read decodes every class file under classes that holds a public top-level
// Kotlin declaration, in path order. Nested, synthetic and multifile-part
// classes are left out: their declarations reach a program through the
// class or file they belong to.
func Read(classes fs.FS) ([]Decl, error) {
	var out []Decl
	err := fs.WalkDir(classes, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".class" || strings.Contains(path.Base(p), "$") {
			return err
		}
		data, err := fs.ReadFile(classes, p)
		if err != nil {
			return err
		}
		m, ok, err := readMetadata(data)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if !ok || (m.kind != kindClass && m.kind != kindFile) {
			return nil
		}
		decl, public, err := decodeMetadata(strings.TrimSuffix(p, ".class"), m)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if public {
			out = append(out, decl)
		}
		return nil
	})
	return out, err
}

// The metadata kinds (`k`) a declaration is read from.
const (
	kindClass = 1
	kindFile  = 2
)

// decodeMetadata decodes one annotation. name is the class's internal name,
// which is a file facade's FQName.
func decodeMetadata(name string, m metadata) (Decl, bool, error) {
	if len(m.version) == 0 || m.version[0] > maxMajor {
		return Decl{}, false, fmt.Errorf("Kotlin metadata version %v is newer than this compiler reads (%d.x)", m.version, maxMajor)
	}
	data, err := metadataBytes(m.d1)
	if err != nil {
		return Decl{}, false, err
	}
	tableLen, n := protowire.ConsumeVarint(data)
	if n < 0 || uint64(len(data)-n) < tableLen {
		return Decl{}, false, fmt.Errorf("malformed string table")
	}
	names, err := newNameResolver(data[n:n+int(tableLen)], m.d2)
	if err != nil {
		return Decl{}, false, err
	}
	d := &decoder{names: names}
	body := data[n+int(tableLen):]
	var decl Decl
	public := true
	if m.kind == kindFile {
		decl = Decl{Kind: File, FQName: name}
		d.fields(body, func(num protowire.Number, v []byte, _ uint64) {
			switch num {
			case 3:
				d.addFunc(&decl, v)
			case 4:
				d.addProp(&decl, v)
			case 30:
				d.typeTable(v)
			}
		})
	} else {
		flags := uint64(6)
		d.fields(body, func(num protowire.Number, v []byte, x uint64) {
			switch num {
			case 1:
				flags = x
			case 3:
				decl.FQName = names.get(int(x))
			case 6:
				if t := d.typ(v); t.Class != "kotlin/Any" {
					decl.Supertypes = append(decl.Supertypes, t)
				}
			case 8:
				if c, ok := d.ctor(v); ok {
					decl.Ctors = append(decl.Ctors, c)
				}
			case 9:
				d.addFunc(&decl, v)
			case 10:
				d.addProp(&decl, v)
			case 30:
				d.typeTable(v)
			}
		})
		public = visibility(flags) == public_
		switch (flags >> 6) & 7 {
		case 1:
			decl.Kind = Interface
		case 5:
			decl.Kind = Object
		case 0:
			decl.Kind = Class
		default:
			// An enum, an annotation, a companion: none is bound yet.
			public = false
		}
	}
	if d.err != nil {
		return Decl{}, false, d.err
	}
	slices.SortStableFunc(decl.Funcs, func(a, b Func) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortStableFunc(decl.Props, func(a, b Prop) int { return cmp.Compare(a.Name, b.Name) })
	return decl, public, nil
}

// metadataBytes is d1 as bytes. kotlinc writes it in UTF-8 mode, a leading
// NUL then one byte per character; the older 8-to-7 packing is refused, since
// no compiler sngl runs writes it.
func metadataBytes(d1 []string) ([]byte, error) {
	joined := strings.Join(d1, "")
	if !strings.HasPrefix(joined, "\x00") {
		return nil, fmt.Errorf("Kotlin metadata is not in UTF-8 mode")
	}
	var out []byte
	for _, r := range joined[1:] {
		out = append(out, byte(r))
	}
	return out, nil
}

// Visibility, flags bits 1-3.
const public_ = 3

func visibility(flags uint64) uint64 { return (flags >> 1) & 7 }

// decoder decodes the protobuf messages of one class's metadata.
type decoder struct {
	names *nameResolver
	types []Type // the TypeTable, for a type given by id
	err   error
}

// fields calls fn with each field of msg: a length-delimited one's bytes, or
// a varint's value.
func (d *decoder) fields(msg []byte, fn func(num protowire.Number, v []byte, x uint64)) {
	for len(msg) > 0 && d.err == nil {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			d.err = protowire.ParseError(n)
			return
		}
		msg = msg[n:]
		switch typ {
		case protowire.VarintType:
			x, n := protowire.ConsumeVarint(msg)
			if n < 0 {
				d.err = protowire.ParseError(n)
				return
			}
			fn(num, nil, x)
			msg = msg[n:]
		case protowire.BytesType:
			v, n := protowire.ConsumeBytes(msg)
			if n < 0 {
				d.err = protowire.ParseError(n)
				return
			}
			fn(num, v, 0)
			msg = msg[n:]
		default:
			n := protowire.ConsumeFieldValue(num, typ, msg)
			if n < 0 {
				d.err = protowire.ParseError(n)
				return
			}
			msg = msg[n:]
		}
	}
}

func (d *decoder) typeTable(msg []byte) {
	firstNullable := -1
	d.fields(msg, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 1:
			d.types = append(d.types, d.typ(v))
		case 2:
			firstNullable = int(x)
		}
	})
	if firstNullable >= 0 {
		for i := firstNullable; i < len(d.types); i++ {
			d.types[i].Nullable = true
		}
	}
}

func (d *decoder) typeByID(id uint64) Type {
	if int(id) < len(d.types) {
		return d.types[id]
	}
	d.err = fmt.Errorf("type id %d outside the type table", id)
	return Type{}
}

func (d *decoder) typ(msg []byte) Type {
	var t Type
	d.fields(msg, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 2:
			var arg Type
			d.fields(v, func(num protowire.Number, v []byte, x uint64) {
				switch num {
				case 2:
					arg = d.typ(v)
				case 3:
					arg = d.typeByID(x)
				}
			})
			t.Args = append(t.Args, arg)
		case 3:
			t.Nullable = x != 0
		case 6:
			t.Class = d.names.get(int(x))
		}
	})
	return t
}

func (d *decoder) params(v []byte) Param {
	var p Param
	d.fields(v, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 1:
			p.HasDefault = x&2 != 0
		case 2:
			p.Name = d.names.get(int(x))
		case 3:
			p.Type = d.typ(v)
		case 5:
			p.Type = d.typeByID(x)
		}
	})
	return p
}

func (d *decoder) ctor(msg []byte) (Func, bool) {
	flags := uint64(6)
	var f Func
	d.fields(msg, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 1:
			flags = x
		case 2:
			f.Params = append(f.Params, d.params(v))
		}
	})
	return f, visibility(flags) == public_
}

// addFunc adds a public function the class declares; an inherited one
// (a fake override) is the supertype's.
func (d *decoder) addFunc(decl *Decl, msg []byte) {
	flags := uint64(6)
	var f Func
	d.fields(msg, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 9:
			flags = x
		case 2:
			f.Name = d.names.get(int(x))
		case 3:
			f.Result = d.typ(v)
		case 7:
			f.Result = d.typeByID(x)
		case 6:
			f.Params = append(f.Params, d.params(v))
		}
	})
	if visibility(flags) != public_ || (flags>>6)&3 != 0 {
		return
	}
	f.Suspend = flags&(1<<13) != 0
	decl.Funcs = append(decl.Funcs, f)
}

func (d *decoder) addProp(decl *Decl, msg []byte) {
	flags := uint64(518)
	var p Prop
	d.fields(msg, func(num protowire.Number, v []byte, x uint64) {
		switch num {
		case 11:
			flags = x
		case 2:
			p.Name = d.names.get(int(x))
		case 3:
			p.Type = d.typ(v)
		case 9:
			p.Type = d.typeByID(x)
		}
	})
	if visibility(flags) != public_ || (flags>>6)&3 != 0 {
		return
	}
	p.Var = flags&(1<<8) != 0
	decl.Props = append(decl.Props, p)
}
