package mavenpkg

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

const (
	androidNS = "http://schemas.android.com/apk/res/android"
	toolsNS   = "http://schemas.android.com/tools"

	// applicationID is the one placeholder a declaration holds: the app's
	// package, which the writer of an app's manifest fills in.
	applicationID = "${applicationId}"

	// minSDK is the lowest Android an app is built for; a library that asks
	// for more is noted, and the build's own check is the authority.
	minSDK = 26
)

var placeholder = regexp.MustCompile(`\$\{[^}]*\}`)

// node is an element of a manifest: its attributes, bar the namespaces it
// declares, and the elements in it.
type node struct {
	tag   string
	attrs []xml.Attr
	kids  []*node
}

func parse(manifest []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(manifest))
	var root *node
	var open []*node
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			n := &node{tag: tok.Name.Local}
			for _, a := range tok.Attr {
				if a.Name.Space != "xmlns" && a.Name != (xml.Name{Local: "xmlns"}) {
					n.attrs = append(n.attrs, a)
				}
			}
			if len(open) > 0 {
				parent := open[len(open)-1]
				parent.kids = append(parent.kids, n)
			} else if root == nil {
				root = n
			}
			open = append(open, n)
		case xml.EndElement:
			open = open[:len(open)-1]
		}
	}
	if root == nil {
		return nil, errors.New("it holds no element")
	}
	return root, nil
}

// attr is the attribute of n that is name in the android namespace.
func (n *node) attr(name string) (string, bool) {
	for _, a := range n.attrs {
		if a.Name.Space == androidNS && a.Name.Local == name {
			return a.Value, true
		}
	}
	return "", false
}

// attrName is an attribute as a manifest writes it: android:name.
func attrName(a xml.Attr) string {
	switch a.Name.Space {
	case "":
		return a.Name.Local
	case androidNS:
		return "android:" + a.Name.Local
	case toolsNS:
		return "tools:" + a.Name.Local
	}
	return a.Name.Space + ":" + a.Name.Local
}

// dropped reports whether a is a marker that says nothing a declaration
// holds: tools:node="merge", which is how every declaration is merged, and
// the two that only speak to lint.
func dropped(a xml.Attr) bool {
	if a.Name.Space != toolsNS {
		return false
	}
	switch a.Name.Local {
	case "node":
		return a.Value == "merge"
	case "ignore", "targetApi":
		return true
	}
	return false
}

// reader reads one library's manifest: coord, whose package is pkg.
type reader struct {
	coord, pkg string
	notes      []string
}

// Read is what an AAR's AndroidManifest.xml declares, each element From coord
// (children carry none), in the order the manifest holds them, and a note per
// construct left out.
//
// What is read is what sngl:platform/android/manifest can say: a
// <uses-permission>, a <permission>, and of the <application> its
// appComponentFactory and each <service>, <provider>, <receiver> and
// <meta-data>, with the <meta-data> and <intent-filter> of each. A class is
// named in full, resolved against the manifest's package. Anything else is
// left out and noted, and what is left out is a whole declaration, never an
// attribute or a child of one: an element or an attribute the table has no
// row for or a library's is not read of (a <uses-feature>, <queries>), a tools: marker other than node="merge", ignore and targetApi, a
// placeholder other than ${applicationId}, and an intent filter with <data>
// or with more than one category. A <uses-sdk> says nothing an app declares;
// one asking for an Android above the app's own, or for one that is no
// number, is noted, and no declaration is left out for it.
func Read(manifest []byte, coord string) (elements []ir.ManifestElement, notes []string, err error) {
	root, err := parse(manifest)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: AndroidManifest.xml: %w", coord, err)
	}
	if root.tag != "manifest" {
		return nil, nil, fmt.Errorf("%s: AndroidManifest.xml: it is a <%s>, not a <manifest>", coord, root.tag)
	}
	r := &reader{coord: coord}
	for _, a := range root.attrs {
		if a.Name.Space == "" && a.Name.Local == "package" {
			r.pkg = a.Value
		}
	}
	for _, n := range root.kids {
		switch n.tag {
		case "uses-sdk":
			if v, ok := n.attr("minSdkVersion"); ok {
				switch min, err := strconv.Atoi(v); {
				case err != nil:
					// Not held to the app's, so said: it may ask for more.
					r.leftOut(fmt.Sprintf("android:minSdkVersion=%q on <uses-sdk>", v))
				case min > minSDK:
					r.notes = append(r.notes, fmt.Sprintf("%s: declares minSdkVersion %d, above %d", coord, min, minSDK))
				}
			}
		case "uses-permission", "permission":
			elements = r.add(elements, n)
		case "application":
			elements = r.application(elements, n)
		default:
			r.leftOut(r.describe(n))
		}
	}
	return elements, r.notes, nil
}

func (r *reader) leftOut(construct string) {
	r.notes = append(r.notes, r.coord+": left out "+construct)
}

// add reads n onto els, or notes why it is left out.
func (r *reader) add(els []ir.ManifestElement, n *node) []ir.ManifestElement {
	e, why := r.element(n, true)
	if why != "" {
		r.leftOut(why)
		return els
	}
	e.From = r.coord
	return append(els, e)
}

// application reads the <application>: its own declaration, which is its
// appComponentFactory, and then each element in it.
func (r *reader) application(els []ir.ManifestElement, n *node) []ir.ManifestElement {
	why, factory := "", ""
	for _, a := range n.attrs {
		switch {
		case dropped(a):
		case a.Name.Space == androidNS && a.Name.Local == "appComponentFactory":
			factory = a.Value
		case why == "":
			why = r.unread(a) + " on <application>"
		}
	}
	if why == "" {
		if p := unfilled(n, false); p != "" {
			why = p + " in <application>"
		}
	}
	if why == "" && factory != "" && relative(factory) && r.pkg == "" {
		why = "<application> with no package to resolve its appComponentFactory against"
	}
	switch {
	case why != "":
		r.leftOut(why)
	case factory != "":
		els = append(els, ir.ManifestElement{Tag: "application", From: r.coord, Attrs: []ir.ManifestAttr{{Name: "name", Value: r.resolve(factory)}}})
	}
	for _, c := range n.kids {
		switch c.tag {
		case "service", "provider", "receiver", "meta-data":
			els = r.add(els, c)
		default:
			r.leftOut(r.describe(c))
		}
	}
	return els
}

// unread names an attribute no declaration holds: a tools: marker with what
// it says, since that is what it is, and another by its name.
func (r *reader) unread(a xml.Attr) string {
	if a.Name.Space == toolsNS {
		return fmt.Sprintf("%s=%q", attrName(a), a.Value)
	}
	return attrName(a)
}

// unfilled is the first placeholder in n's attributes, and with deep in
// those of every element in it, that is not the app's package; "" where
// there is none.
func unfilled(n *node, deep bool) string {
	for _, a := range n.attrs {
		for _, p := range placeholder.FindAllString(a.Value, -1) {
			if p != applicationID {
				return p
			}
		}
	}
	if !deep {
		return ""
	}
	for _, c := range n.kids {
		if p := unfilled(c, true); p != "" {
			return p
		}
	}
	return ""
}

// named reports whether an element of tag is named by a class.
func named(tag string) bool {
	switch tag {
	case "service", "provider", "receiver", "activity", "activity-alias":
		return true
	}
	return false
}

// relative reports whether a class name is written against the manifest's
// package: one that starts with a dot, and one that holds none.
func relative(class string) bool {
	return strings.HasPrefix(class, ".") || !strings.Contains(class, ".")
}

// resolve is a class's full name.
func (r *reader) resolve(class string) string {
	switch {
	case r.pkg == "" || !relative(class):
		return class
	case strings.HasPrefix(class, "."):
		return r.pkg + class
	}
	return r.pkg + "." + class
}

// describe names an element in a note, as a manifest writes it: by its tag
// and, where it has one, its name, a class's in full.
func (r *reader) describe(n *node) string {
	name, ok := n.attr("name")
	if !ok {
		return "<" + n.tag + ">"
	}
	if named(n.tag) {
		name = r.resolve(name)
	}
	return fmt.Sprintf("<%s android:name=%q>", n.tag, name)
}

// element reads n, an element the table has a row for, or says why it is
// left out. A child's reason is its parent's.
func (r *reader) element(n *node, top bool) (ir.ManifestElement, string) {
	spec, _ := Spec(n.tag)
	desc := r.describe(n)
	e := ir.ManifestElement{Tag: n.tag}
	// In the table's order, whatever order the manifest writes them in.
	values := map[string]string{}
	for _, a := range n.attrs {
		if dropped(a) {
			continue
		}
		at := -1
		if a.Name.Space == androidNS {
			for i, s := range spec.Attrs {
				// A Build column is the build's: no manifest's attribute is one.
				if s.XML == "android:"+a.Name.Local && !s.Build {
					at = i
				}
			}
		}
		if at < 0 {
			return e, r.unread(a) + " on " + desc
		}
		s := spec.Attrs[at]
		value := a.Value
		switch s.Kind {
		case Bool:
			if value != "true" && value != "false" {
				return e, fmt.Sprintf("%s=%q on %s", attrName(a), value, desc)
			}
		case Int:
			i, err := strconv.Atoi(value)
			if err != nil {
				return e, fmt.Sprintf("%s=%q on %s", attrName(a), value, desc)
			}
			value = strconv.Itoa(i)
		}
		values[s.Prop] = value
	}
	for _, s := range spec.Attrs {
		value, ok := values[s.Prop]
		switch {
		case ok && s.Prop == "name" && named(n.tag):
			if r.pkg == "" && relative(value) {
				return e, desc + " with no package to resolve its name against"
			}
			value = r.resolve(value)
		case !ok && s.Required:
			return e, desc + " with no " + s.XML
		}
		if ok {
			e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: s.Prop, Value: value})
		}
	}
	if top {
		if p := unfilled(n, true); p != "" {
			return e, p + " in " + desc
		}
	}
	holds := n.tag == "service" || n.tag == "provider" || n.tag == "receiver"
	for _, c := range n.kids {
		switch {
		case holds && c.tag == "meta-data":
			child, why := r.element(c, false)
			if why != "" {
				return e, why + " in " + desc
			}
			e.Children = append(e.Children, child)
		case holds && c.tag == "intent-filter":
			filters, why := r.filters(c)
			if why != "" {
				return e, why + " on " + desc
			}
			e.Children = append(e.Children, filters...)
		default:
			return e, r.describe(c) + " in " + desc
		}
	}
	return e, ""
}

// filters reads an <intent-filter> as one filter per action, each holding
// that <action> and the filter's one <category> where it has one: a filter
// matches on any of its actions, so the several say what the one did.
func (r *reader) filters(n *node) ([]ir.ManifestElement, string) {
	const filter = "an <intent-filter>"
	for _, a := range n.attrs {
		if !dropped(a) {
			return nil, r.unread(a) + " on " + filter
		}
	}
	var actions, categories []string
	for _, c := range n.kids {
		name, ok := c.attr("name")
		switch {
		case c.tag == "data":
			return nil, filter + " with <data>"
		case c.tag != "action" && c.tag != "category":
			return nil, r.describe(c) + " in " + filter
		case !ok || len(c.attrs) != 1 || len(c.kids) != 0:
			return nil, filter + " with an <" + c.tag + "> that is more than a name"
		case c.tag == "action":
			actions = append(actions, name)
		default:
			categories = append(categories, name)
		}
	}
	switch {
	case len(categories) > 1:
		return nil, filter + " with several categories"
	case len(actions) == 0:
		return nil, filter + " with no <action>"
	}
	var out []ir.ManifestElement
	for _, action := range actions {
		e := ir.ManifestElement{Tag: "intent-filter", Children: []ir.ManifestElement{
			{Tag: "action", Attrs: []ir.ManifestAttr{{Name: "name", Value: action}}},
		}}
		if len(categories) == 1 {
			e.Children = append(e.Children, ir.ManifestElement{Tag: "category", Attrs: []ir.ManifestAttr{{Name: "name", Value: categories[0]}}})
		}
		out = append(out, e)
	}
	return out, ""
}
