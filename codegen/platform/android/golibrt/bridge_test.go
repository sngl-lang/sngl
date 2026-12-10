package golibrt

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type tagged struct {
	Text  string `json:"t"`
	Done  bool
	Tags  []string
	N     int32
	Ratio float64
	Next  *tagged
	hid   int
}

// Keys are Go field names whatever the tags say, and a value survives the
// trip.
func TestRoundTrip(t *testing.T) {
	in := []tagged{{Text: "a", Done: true, Tags: []string{"x"}, N: 3, Ratio: 0.5, Next: &tagged{Text: "b"}}}
	s, err := snglEncode(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `"Text":"a"`) || strings.Contains(s, `"t":`) {
		t.Errorf("encoded %s, want Go field names", s)
	}
	if strings.Contains(s, "hid") {
		t.Errorf("encoded %s: an unexported field crossed", s)
	}
	var out []tagged
	if err := snglDecode([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip: got %+v, want %+v", out, in)
	}
}

// Go writes nil for an empty slice, and a key Kotlin omits or nulls is the
// zero value.
func TestNullsAreZero(t *testing.T) {
	s, err := snglEncode([]tagged(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s != "null" {
		t.Errorf("nil slice encoded %s", s)
	}
	v := tagged{Text: "keep", Tags: []string{"gone"}}
	if err := snglDecode([]byte(`{"Tags":null,"Done":true}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.Tags != nil || !v.Done || v.Text != "keep" {
		t.Errorf("got %+v", v)
	}
}

func TestDecodeRefuses(t *testing.T) {
	for _, tc := range []struct{ json, want string }{
		{`{"N":3000000000}`, "does not fit int32"},
		{`{"Text":1}`, "cannot store json.Number in string"},
		{`{"N":1.5}`, "does not fit int32"},
	} {
		var v tagged
		err := snglDecode([]byte(tc.json), &v)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.json, err, tc.want)
		}
	}
}

func TestArgs(t *testing.T) {
	raw, err := snglArgs(`["a",2]`, 2)
	if err != nil || len(raw) != 2 {
		t.Fatalf("got %v, %v", raw, err)
	}
	if _, err := snglArgs(`["a"]`, 2); err == nil {
		t.Error("one argument for two accepted")
	}
}

type label string

func scale(ctx context.Context, n int32, l label, ts []tagged) ([]tagged, error) {
	if ctx == nil {
		return nil, errors.New("no context")
	}
	if n < 0 {
		return nil, errors.New("negative")
	}
	for i := range ts {
		ts[i].N *= n
		ts[i].Text += string(l)
	}
	return ts, nil
}

func nothing() {}

// A call supplies the context, decodes each argument to its exact type, and
// hands back the result or the error.
func TestCall(t *testing.T) {
	got, err := snglCall(scale, `[2,"!",[{"Text":"a","N":3}]]`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"N":6`) || !strings.Contains(got, `"Text":"a!"`) {
		t.Errorf("got %s", got)
	}
	if _, err := snglCall(scale, `[-1,"",null]`); err == nil || err.Error() != "negative" {
		t.Errorf("error result: got %v", err)
	}
	if _, err := snglCall(scale, `[1,""]`); err == nil {
		t.Error("two arguments for three accepted")
	}
	if got, err := snglCall(nothing, `[]`); err != nil || got != "null" {
		t.Errorf("no result: got %q, %v", got, err)
	}
}
