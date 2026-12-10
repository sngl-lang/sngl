// Package golibrt is the runtime android's golib module carries for the
// functions a `go:` import gives a program. Its source is copied into each
// generated golib.go (see codegen/platform/android/gobridge.go) rather than
// imported, since golib is a module of its own that gomobile binds and cannot
// require this one; it lives here so it is compiled and tested as Go.
//
// Values cross between Kotlin and Go as JSON keyed by the Go field names. The
// json tags the imported package declares are ignored: they describe that
// package's own wire format, and the Kotlin side was generated from the field
// names, so encoding/json's own rules would rename a field the Kotlin side
// expects. Every name here is unexported, because gomobile binds every
// exported one.
package golibrt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
)

// snglEncode writes v as JSON, a struct as an object keyed by its exported
// fields' Go names.
func snglEncode(v any) (string, error) {
	b, err := json.Marshal(snglTree(reflect.ValueOf(v)))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// snglTree is v as the maps, slices and scalars encoding/json writes without
// consulting a tag.
func snglTree(v reflect.Value) any {
	switch v.Kind() {
	case reflect.Invalid:
		return nil
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return snglTree(v.Elem())
	case reflect.Struct:
		m := make(map[string]any, v.NumField())
		t := v.Type()
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() {
				m[f.Name] = snglTree(v.Field(i))
			}
		}
		return m
	case reflect.Slice:
		if v.IsNil() {
			return nil
		}
		fallthrough
	case reflect.Array:
		out := make([]any, v.Len())
		for i := range out {
			out[i] = snglTree(v.Index(i))
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		m := make(map[string]any, v.Len())
		for it := v.MapRange(); it.Next(); {
			m[fmt.Sprint(it.Key().Interface())] = snglTree(it.Value())
		}
		return m
	}
	return v.Interface()
}

// snglContext is the type of a leading context.Context parameter, which the
// SNGL side does not see and the bridge supplies.
var snglContext = reflect.TypeFor[context.Context]()

var snglError = reflect.TypeFor[error]()

// snglCall calls fn, a function a `go:` import declares, with the arguments
// args holds as a JSON array, and returns its result as JSON ("null" for none).
// A trailing error result is returned as the error, which gomobile throws on
// the Kotlin side. Reflection, rather than a typed wrapper per function, is
// what lets a parameter keep its exact Go type -- an int32, a named string --
// which SNGL's int and string do not record.
func snglCall(fn any, args string) (string, error) {
	f := reflect.ValueOf(fn)
	t := f.Type()
	in := make([]reflect.Value, t.NumIn())
	first := 0
	if t.NumIn() > 0 && t.In(0) == snglContext {
		in[0] = reflect.ValueOf(context.Background())
		first = 1
	}
	raw, err := snglArgs(args, t.NumIn()-first)
	if err != nil {
		return "", err
	}
	for i, r := range raw {
		p := reflect.New(t.In(first + i))
		if err := snglDecode(r, p.Interface()); err != nil {
			return "", fmt.Errorf("golib: argument %d: %w", i+1, err)
		}
		in[first+i] = p.Elem()
	}
	out := f.Call(in)
	if n := len(out); n > 0 && t.Out(n-1) == snglError {
		if e := out[n-1]; !e.IsNil() {
			return "", e.Interface().(error)
		}
		out = out[:n-1]
	}
	if len(out) == 0 {
		return "null", nil
	}
	return snglEncode(out[0].Interface())
}

// snglArgs splits the JSON array a bridged call's arguments arrive in, and
// refuses one holding other than n.
func snglArgs(args string, n int) ([]json.RawMessage, error) {
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(args), &raw); err != nil {
		return nil, fmt.Errorf("golib: arguments: %w", err)
	}
	if len(raw) != n {
		return nil, fmt.Errorf("golib: %d arguments, want %d", len(raw), n)
	}
	return raw, nil
}

// snglDecode reads JSON written by the Kotlin side into dst, a pointer,
// matching an object's keys to the Go names of dst's fields.
func snglDecode(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return err
	}
	return snglAssign(tree, reflect.ValueOf(dst).Elem())
}

// snglAssign stores tree, as snglDecode parsed it, into v. A null, or a key
// the object lacks, leaves the zero value: Kotlin writes every field, and Go
// writes nil for an empty slice.
func snglAssign(tree any, v reflect.Value) error {
	if tree == nil {
		v.SetZero()
		return nil
	}
	mismatch := func() error {
		return fmt.Errorf("golib: cannot store %T in %s", tree, v.Type())
	}
	switch v.Kind() {
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		if err := snglAssign(tree, p.Elem()); err != nil {
			return err
		}
		v.Set(p)
	case reflect.Struct:
		m, ok := tree.(map[string]any)
		if !ok {
			return mismatch()
		}
		t := v.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if x, ok := m[f.Name]; ok {
				if err := snglAssign(x, v.Field(i)); err != nil {
					return fmt.Errorf("%s.%s: %w", t.Name(), f.Name, err)
				}
			}
		}
	case reflect.Slice:
		a, ok := tree.([]any)
		if !ok {
			return mismatch()
		}
		s := reflect.MakeSlice(v.Type(), len(a), len(a))
		for i, x := range a {
			if err := snglAssign(x, s.Index(i)); err != nil {
				return err
			}
		}
		v.Set(s)
	case reflect.Map:
		m, ok := tree.(map[string]any)
		if !ok || v.Type().Key().Kind() != reflect.String {
			return mismatch()
		}
		out := reflect.MakeMapWithSize(v.Type(), len(m))
		for k, x := range m {
			e := reflect.New(v.Type().Elem()).Elem()
			if err := snglAssign(x, e); err != nil {
				return err
			}
			out.SetMapIndex(reflect.ValueOf(k).Convert(v.Type().Key()), e)
		}
		v.Set(out)
	case reflect.String:
		s, ok := tree.(string)
		if !ok {
			return mismatch()
		}
		v.SetString(s)
	case reflect.Bool:
		b, ok := tree.(bool)
		if !ok {
			return mismatch()
		}
		v.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := tree.(json.Number)
		if !ok {
			return mismatch()
		}
		i, err := n.Int64()
		if err != nil || v.OverflowInt(i) {
			return fmt.Errorf("golib: %s does not fit %s", n, v.Type())
		}
		v.SetInt(i)
	case reflect.Float32, reflect.Float64:
		n, ok := tree.(json.Number)
		if !ok {
			return mismatch()
		}
		f, err := n.Float64()
		if err != nil {
			return err
		}
		v.SetFloat(f)
	default:
		return mismatch()
	}
	return nil
}
