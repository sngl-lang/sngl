package android

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/ir"
)

// applicationID is what a manifest writes for the app's package, which a
// library's manifest names its authorities and permissions under.
const applicationID = "${applicationId}"

// buildLibraries are the libraries a gradle-free build of combo c is built
// against: the combo's own, its gRPC ones where the program calls gRPC, and
// project, the ones the program declares, each where the combo's library of
// that module was (mergeLibs).
func buildLibraries(c androidtc.Combo, grpc bool, project []androidtc.Lib) []androidtc.Lib {
	libs := c.Libs()
	if grpc {
		libs = append(slices.Clone(libs), c.GRPCLibs()...)
	}
	return mergeLibs(libs, project)
}

// builtWith reports whether a gradle-free build is built with the library
// group:module at version: what resolveToolchain builds against
// (buildLibraries), asked without making the list. project is
// selectLibraries' result, whose library of a module stands where the
// combo's was. grpc must agree with what Build asks of the output, whether
// it holds SnglGrpc.kt (build.go), or the two select different libraries.
func builtWith(c androidtc.Combo, grpc bool, project []androidtc.Lib, group, module, version string) bool {
	is := func(l androidtc.Lib) bool { return l.Group == group && l.Module == module }
	if i := slices.IndexFunc(project, is); i >= 0 {
		return project[i].Version == version
	}
	at := func(l androidtc.Lib) bool { return is(l) && l.Version == version }
	return slices.ContainsFunc(c.Libs(), at) || grpc && slices.ContainsFunc(c.GRPCLibs(), at)
}

// manifestUnset reports whether value says nothing of the prop a declaration
// of tag holds it in, as the table has it (mavenpkg.AttrSpec.Unset): a
// string left empty, and an int of 0. A bool a node does not write is not in
// its Attrs at all (ir.ManifestElement), so one that is there was said, and
// two that differ are two answers.
func manifestUnset(tag, prop, value string) bool {
	spec, _ := mavenpkg.Spec(tag)
	a, _ := spec.Attr(prop)
	return a.Unset(value)
}

// manifestWritten reports whether the attribute's value is written into the
// XML: exported always, another bool only where it is not its default, and anything
// else where it is set.
func manifestWritten(a mavenpkg.AttrSpec, value string) bool {
	switch {
	case a.Prop == "exported":
		return true
	case a.Kind == mavenpkg.Bool:
		return value != "" && !a.Default(value)
	}
	return !a.Unset(value)
}

// manifestIdentity is what makes two declarations one entry: the tag and the
// name, bar the application and the queries, which are one; an intent filter, which has no
// name, is its content, the sorted identities of its children; and a <data>
// is each column it sets, prop=value in the row's order.
func manifestIdentity(e ir.ManifestElement) string {
	switch e.Tag {
	case "application", "queries":
		return e.Tag
	case "intent-filter", "intent":
		kids := make([]string, len(e.Children))
		for i, c := range e.Children {
			kids[i] = manifestIdentity(c)
		}
		slices.Sort(kids)
		return e.Tag + "\x00" + strings.Join(kids, "\x01")
	case "data":
		var id strings.Builder
		id.WriteString(e.Tag)
		spec, _ := mavenpkg.Spec(e.Tag)
		for _, a := range spec.Attrs {
			if v := e.Attr(a.Prop); !a.Unset(v) {
				id.WriteString("\x00" + a.Prop + "=" + v)
			}
		}
		return id.String()
	}
	if name := manifestName(e); name != "" {
		return e.Tag + "\x00" + name
	}
	// An element of no name is all it says, as a filter is.
	var id strings.Builder
	id.WriteString(e.Tag)
	for _, a := range slices.SortedFunc(slices.Values(e.Attrs), byAttrName) {
		if a.Value != "" {
			id.WriteString("\x00" + a.Name + "=" + a.Value)
		}
	}
	kids := make([]string, len(e.Children))
	for i, c := range e.Children {
		kids[i] = manifestIdentity(c)
	}
	slices.Sort(kids)
	id.WriteString("\x01" + strings.Join(kids, "\x01"))
	return id.String()
}

func byAttrName(a, b ir.ManifestAttr) int { return cmp.Compare(a.Name, b.Name) }

// manifestName is what e is named by: its `name` prop, or the android:name of
// an element the table has no row of.
func manifestName(e ir.ManifestElement) string {
	return cmp.Or(e.Attr("name"), e.Attr("android:name"))
}

// manifestEntry names an entry in a diagnostic, as the manifest writes it.
func manifestEntry(e ir.ManifestElement) string {
	if e.Tag == "application" || e.Tag == "intent-filter" || e.Tag == "data" {
		return "<" + e.Tag + ">"
	}
	if manifestName(e) == "" {
		return "<" + e.Tag + ">"
	}
	return fmt.Sprintf("<%s android:name=%q>", e.Tag, manifestName(e))
}

// manifestIsRoot reports whether e is the <manifest>'s and not the
// <application>'s: by its tag, or, where the table has no row of it, by the
// portal it was written in.
func manifestIsRoot(e ir.ManifestElement) bool {
	if _, ok := mavenpkg.Spec(e.Tag); ok {
		return mavenpkg.Portal(e.Tag) == "root"
	}
	return e.In == ir.ManifestRoot
}

var (
	manifestTagName  = regexp.MustCompile(`^[A-Za-z_][\w.-]*$`)
	manifestAttrName = regexp.MustCompile(`^(android:)?[A-Za-z_][\w.-]*$`)
)

// manifestTyped is e with what an xml.element says, or a portal's attributes,
// spelled as the node of its tag would spell it: an attribute the tag's row has
// is its prop, so the two forms of one entry merge, and any other keeps the
// XML's name. What is no XML, and what the build writes itself, is declined.
func manifestTyped(e ir.ManifestElement) (ir.ManifestElement, error) {
	if e.Raw {
		if !manifestTagName.MatchString(e.Tag) {
			return e, ir.Decline("android", "%s: %q is no name an element has", e.Pos, e.Tag)
		}
		if e.Tag == "uses-sdk" {
			return e, ir.Decline("android", "%s: the build writes the <uses-sdk>; android.app's minSdk and sdk say what it holds", e.Pos)
		}
		if e.Text != "" {
			return e, ir.Decline("android", "%s: a <%s> of a manifest holds no text", e.Pos, e.Tag)
		}
		spec, known := mavenpkg.Spec(e.Tag)
		attrs := make([]ir.ManifestAttr, 0, len(e.Attrs))
		for _, a := range e.Attrs {
			if e.Tag == "application" && a.Name == "android:name" {
				return e, ir.Decline("android", "%s: the application's class is the program's #[android.component(application)], and no attribute says it", e.Pos)
			}
			if !manifestAttrName.MatchString(a.Name) {
				return e, ir.Decline("android", "%s: %q is no attribute a manifest entry has; one is a name, or android: and a name", e.Pos, a.Name)
			}
			i := slices.IndexFunc(spec.Attrs, func(s mavenpkg.AttrSpec) bool { return s.XML == a.Name && !s.Build })
			if i >= 0 {
				at := spec.Attrs[i]
				if at.Kind == mavenpkg.Bool && a.Value != "true" && a.Value != "false" {
					return e, ir.Decline("android", "%s: %s is %q, and is true or false", e.Pos, a.Name, a.Value)
				}
				if _, err := strconv.Atoi(a.Value); at.Kind == mavenpkg.Int && err != nil {
					return e, ir.Decline("android", "%s: %s is %q, and is a number", e.Pos, a.Name, a.Value)
				}
				a.Name = at.Prop
			}
			attrs = append(attrs, a)
		}
		e.Attrs = attrs
		if known && e.Tag != "application" {
			for _, at := range spec.Attrs {
				if at.Required && e.Attr(at.Prop) == "" {
					return e, ir.Decline("android", "%s: a <%s> says its %s", e.Pos, e.Tag, at.XML)
				}
			}
		}
	}
	children, err := manifestTypedAll(e.Children)
	e.Children = children
	return e, err
}

// manifestTypedAll is manifestTyped of each of els.
func manifestTypedAll(els []ir.ManifestElement) ([]ir.ManifestElement, error) {
	if len(els) == 0 {
		return nil, nil
	}
	out := make([]ir.ManifestElement, len(els))
	for i, e := range els {
		typed, err := manifestTyped(e)
		if err != nil {
			return nil, err
		}
		out[i] = typed
	}
	return out, nil
}

// checkManifestPortal declines a declaration the program wrote where the
// manifest has no place for it: outside any portal, or in the one its tag is
// not of. The families hold the typed nodes to it; one that fits any parent, a
// <meta-data> or an xml.element, is held here.
func checkManifestPortal(els []ir.ManifestElement) error {
	for _, e := range els {
		_, known := mavenpkg.Spec(e.Tag)
		switch {
		case e.In == "":
			return ir.Decline("android", "%s: a <%s> is written in manifest.root, manifest.application or manifest.self, or in the entry it is of", e.Pos, e.Tag)
		case known && manifestIsRoot(e) && e.In != ir.ManifestRoot:
			return ir.Decline("android", "%s: a <%s> is the <manifest>'s; write it in manifest.root", e.Pos, e.Tag)
		case known && !manifestIsRoot(e) && e.In != ir.ManifestApplication:
			return ir.Decline("android", "%s: a <%s> is the <application>'s; write it in manifest.application", e.Pos, e.Tag)
		}
	}
	return nil
}

// manifestSaid is who said an attribute's value: the node at pos, or the
// library from names, whose manifest it was read from.
type manifestSaid struct {
	pos  ast.Pos
	from string
	// rank is whose word it is: the program's own (2), over that of a package
	// it imports or a mark (1), over a Maven library's (0).
	rank int
	// clash is the decline two packages or two libraries that disagree are owed, unless the
	// program says the attribute itself.
	clash error
}

// manifestWhere says where a side of a clash was declared: by a library, at
// the node, or, for one written at no node, by the mark that declares a
// service.
func manifestWhere(tag string, said manifestSaid) string {
	switch {
	case said.from != "":
		return "declared by " + said.from
	case said.pos.Line == 0 && tag == "service":
		return "declared by #[android.service]"
	}
	return "at " + said.pos.String()
}

// widest is, for an attribute that says how much of a thing is asked for, whether
// the value a asks for more than b, so that of two declarations each has what it
// needs; nil for any other, of which an entry says one. Leaving one out says
// the most (manifestSays).
func widest(tag, attr string) func(a, b string) bool {
	switch {
	case tag == "uses-permission" && attr == "maxSdk":
		return func(a, b string) bool {
			m, _ := strconv.Atoi(a)
			n, _ := strconv.Atoi(b)
			return m == 0 || n != 0 && m > n
		}
	case tag == "uses-feature" && attr == "required":
		return func(a, b string) bool { return a == "true" }
	}
	return nil
}

// manifestSays is e saying what leaving out a widest attribute says: a
// permission is asked for always, a feature is required.
func manifestSays(e ir.ManifestElement) ir.ManifestElement {
	most := ir.ManifestAttr{Name: "maxSdk", Value: "0"}
	switch e.Tag {
	case "uses-permission":
	case "uses-feature":
		most = ir.ManifestAttr{Name: "required", Value: "true"}
	default:
		return e
	}
	if e.Attr(most.Name) == "" {
		e.Attrs = append(slices.DeleteFunc(slices.Clone(e.Attrs), func(a ir.ManifestAttr) bool { return a.Name == most.Name }), most)
	}
	return e
}

// mergeManifest merges by identity: two declarations of one tag and name are
// one element, holding the children of both, merged the same way. An
// attribute one left unset takes the other's value. Of two that set it
// differently -- two different bools among them -- the program's stands over
// an imported package's, and that over a library's (one with a From), as an
// app's manifest stands over the manifests merged into it. Of two of one rank
// the wider stands where the attribute has one (widest); any other two are
// declined naming both: the error is an
// ir.Declined. Neither the result nor a decline depends on the order the
// declarations are in, bar which of two clashing sides is named first, and
// the elements stay in the order each was first found in.
func mergeManifest(els []ir.ManifestElement) ([]ir.ManifestElement, error) {
	// said[i][j] is who said the value of out[i].Attrs[j].
	var out []ir.ManifestElement
	var said [][]manifestSaid
	index := map[string]int{}
	for _, e := range els {
		e = manifestSays(e)
		by := manifestSaid{pos: e.Pos, from: e.From, rank: 2}
		switch {
		case e.From != "":
			by.rank = 0
		case e.Imported:
			by.rank = 1
		}
		id := manifestIdentity(e)
		i, ok := index[id]
		if !ok {
			index[id] = len(out)
			first := e
			first.Attrs = slices.Clone(e.Attrs)
			first.Children = slices.Clone(e.Children)
			out = append(out, first)
			said = append(said, slices.Repeat([]manifestSaid{by}, len(e.Attrs)))
			continue
		}
		have := &out[i]
		for _, a := range e.Attrs {
			j := slices.IndexFunc(have.Attrs, func(h ir.ManifestAttr) bool { return h.Name == a.Name })
			if j < 0 {
				have.Attrs = append(have.Attrs, a)
				said[i] = append(said[i], by)
				continue
			}
			was := &said[i][j]
			switch {
			case widest(e.Tag, a.Name) == nil && manifestUnset(e.Tag, a.Name, a.Value):
			case widest(e.Tag, a.Name) == nil && manifestUnset(e.Tag, a.Name, have.Attrs[j].Value):
				have.Attrs[j].Value, *was = a.Value, by
			case was.rank < by.rank:
				// The program's word, over a package's or a library's and over
				// what two of either could not agree on.
				have.Attrs[j].Value, *was = a.Value, by
			case have.Attrs[j].Value == a.Value || was.rank > by.rank:
			case widest(e.Tag, a.Name) != nil:
				if widest(e.Tag, a.Name)(a.Value, have.Attrs[j].Value) {
					have.Attrs[j].Value, *was = a.Value, by
				}
			default:
				err := ir.Decline("android", "%s: %s is %q %s and %q %s; a manifest entry says one", manifestEntry(*have), a.Name, have.Attrs[j].Value, manifestWhere(e.Tag, *was), a.Value, manifestWhere(e.Tag, by))
				if by.rank == 2 {
					return nil, err
				}
				if was.clash == nil {
					was.clash = err
				}
			}
		}
		have.Children = append(have.Children, e.Children...)
	}
	for i := range out {
		for _, s := range said[i] {
			if s.clash != nil {
				return nil, s.clash
			}
		}
		if len(out[i].Children) == 0 {
			continue
		}
		children, err := mergeManifest(out[i].Children)
		if err != nil {
			return nil, err
		}
		out[i].Children = children
	}
	return out, nil
}

// manifestTagOrder is where a tag is written among the others: manifest
// order, which is the table's, and one it does not know after them all.
func manifestTagOrder(tag string) int {
	tags := mavenpkg.Tags()
	if i := slices.IndexFunc(tags, func(t mavenpkg.TagSpec) bool { return t.Tag == tag }); i >= 0 {
		return i
	}
	return len(tags)
}

// sortManifest puts els, and the children of each, in the order they are
// written: by tag in manifest order, by name within one, and then by
// identity, so a filter's children are its actions, categories and data and
// filters stand in the order of their content. The manifest does not depend
// on the order the declarations were found in. Each element's keys are
// computed once, ahead of the sort: an intent filter's identity sorts and
// joins its children's, which a comparator computed on every comparison.
func sortManifest(els []ir.ManifestElement) {
	for _, e := range els {
		sortManifest(e.Children)
	}
	if len(els) < 2 {
		return
	}
	type keyed struct {
		order    int
		name, id string
		el       ir.ManifestElement
	}
	keys := make([]keyed, len(els))
	for i, e := range els {
		keys[i] = keyed{manifestTagOrder(e.Tag), manifestName(e), manifestIdentity(e), e}
	}
	slices.SortStableFunc(keys, func(a, b keyed) int {
		return cmp.Or(cmp.Compare(a.order, b.order), cmp.Compare(a.name, b.name), cmp.Compare(a.id, b.id))
	})
	for i := range keys {
		els[i] = keys[i].el
	}
}

// checkManifestShape declines what no manifest holds: an intent filter that is
// of nothing or names no action, a filter's child outside one, a child a parent
// does not hold, and a child of an element that has none. An element the table
// does not know is held to nothing, nor is what it holds.
func checkManifestShape(els []ir.ManifestElement, parent string) error {
	for _, e := range els {
		_, known := mavenpkg.Spec(e.Tag)
		queried := e.Tag == "package" || e.Tag == "intent"
		filtering := e.Tag == "action" || e.Tag == "category" || e.Tag == "data"
		article := "an"
		if e.Tag == "data" {
			article = "a"
		}
		switch {
		case !known:
		case parent == "" && e.Tag == "intent-filter":
			return ir.Decline("android", "%s: an <intent-filter> is written in the provider, receiver or service it is of", e.Pos)
		case queried && parent != "queries":
			return ir.Decline("android", "%s: %s <%s> is written in a <queries>", e.Pos, map[bool]string{true: "an", false: "a"}[e.Tag == "intent"], e.Tag)
		case parent == "queries" && !queried:
			return ir.Decline("android", "%s: a <queries> holds a <package> or an <intent>, not a <%s>", e.Pos, e.Tag)
		case parent == "intent" && !filtering:
			return ir.Decline("android", "%s: an <intent> holds an <action>, a <category> or a <data>, not a <%s>", e.Pos, e.Tag)
		case parent == "" && filtering:
			return ir.Decline("android", "%s: %s <%s> is written in the <intent-filter> it is of", e.Pos, article, e.Tag)
		case parent == "activity" && e.Tag != "intent-filter" && e.Tag != "meta-data":
			return ir.Decline("android", "%s: a manifest.self holds a <meta-data> or an <intent-filter>, not a <%s>", e.Pos, e.Tag)
		case (parent == "service" || parent == "provider" || parent == "receiver") && e.Tag != "intent-filter" && e.Tag != "meta-data":
			return ir.Decline("android", "%s: a <%s> holds a <meta-data> or an <intent-filter>, not a <%s>", e.Pos, parent, e.Tag)
		case parent == "intent-filter" && !filtering:
			return ir.Decline("android", "%s: an <intent-filter> holds an <action>, a <category> or a <data>, not a <%s>", e.Pos, e.Tag)
		}
		switch e.Tag {
		case "service", "provider", "receiver", "queries":
		case "intent":
			of := func(tag string) (n int) {
				for _, c := range e.Children {
					if c.Tag == tag {
						n++
					}
				}
				return n
			}
			if of("action") != 1 || of("data") > 1 {
				return ir.Decline("android", "%s: an <intent> of a <queries> names one <action>, and one <data> at most", e.Pos)
			}
		case "intent-filter":
			if !slices.ContainsFunc(e.Children, func(c ir.ManifestElement) bool { return c.Tag == "action" }) {
				return ir.Decline("android", "%s: an <intent-filter> names one <action> or more", e.Pos)
			}
		default:
			if !known {
				continue
			}
			if len(e.Children) > 0 {
				return ir.Decline("android", "%s: a <%s> holds no other declaration", e.Pos, e.Tag)
			}
		}
		if err := checkManifestShape(e.Children, e.Tag); err != nil {
			return err
		}
	}
	return nil
}

// selfProps are the props of manifest.self that only one kind of class
// component's entry has.
var selfProps = map[string]string{
	"launchMode":               "activity",
	"configChanges":            "activity",
	"screenOrientation":        "activity",
	"windowSoftInputMode":      "activity",
	"supportsPictureInPicture": "activity",
	"foregroundServiceType":    "service",
}

// kindArticle is a class component's kind as a message names it.
var kindArticle = map[string]string{"activity": "an activity", "service": "a service", "receiver": "a receiver"}

// selfEntry is what a manifest.self says of the class component named class,
// of kind, as a declaration of its element: the entry the build has of the
// class already is merged with it.
func selfEntry(e ir.ManifestElement, kind, class string) (ir.ManifestElement, error) {
	if kind == "application" {
		return e, ir.Decline("android", "%s: manifest.self is an activity's, a service's or a receiver's entry, and the component around it is an application", e.Pos)
	}
	out, err := manifestTyped(e)
	if err != nil {
		return e, err
	}
	out.Tag = kind
	out.Attrs = []ir.ManifestAttr{{Name: "name", Value: "." + class}}
	for _, a := range e.Attrs {
		if a.Value == "" {
			continue
		}
		of, ok := selfProps[a.Name]
		if a.Name == "directBootAware" && kind == "activity" {
			return e, ir.Decline("android", "%s: manifest.self: directBootAware is a service's or a receiver's, and %s is an activity", e.Pos, class)
		}
		if ok && of != kind {
			return e, ir.Decline("android", "%s: manifest.self: %s is %s's, and %s is %s", e.Pos, a.Name, kindArticle[of], class, kindArticle[kind])
		}
		out.Attrs = append(out.Attrs, a)
	}
	return out, checkManifestShape(out.Children, kind)
}

// activitySelves are the entries manifest.self says of each of activities, by
// its class. One the program shows in no activity it writes is the one
// activity's there is, as a #[kt.override] func is (hostClasses), or, where the
// build reaches none, the agent's launcher's; of several it could be any, and
// is declined.
func activitySelves(pkg *ir.Package, activities []*ir.HostClass) (map[string][]ir.ManifestElement, error) {
	if pkg == nil || len(pkg.Reached.Selves) == 0 {
		return nil, nil
	}
	out := map[string][]ir.ManifestElement{}
	for _, s := range pkg.Reached.Selves {
		class := s.Class
		switch {
		case s.Kind == "" && len(activities) == 1:
			class = activities[0].Name
		case s.Kind == "" && len(activities) == 0:
			class = agentLauncher
		case s.Kind == "" && len(activities) > 1:
			return nil, ir.Decline("android", "%s: manifest.self is rendered in no activity, and the app has %d (%s); render it inside the one it speaks of", s.Entry.Pos, len(activities), activityNames(activities))
		case s.Kind != "" && s.Kind != "activity":
			continue
		}
		e, err := selfEntry(s.Entry, "activity", class)
		if err != nil {
			return nil, err
		}
		out[class] = append(out[class], e)
	}
	return out, nil
}

func unreadManifest() error {
	return ir.Decline("android", "a manifest declaration's props, and the list of a loop it is written in, are constants the build reads where the node is written; write them out, or name a const that does")
}

// withoutPermissions is els without the permissions without names, which the app
// refuses whoever asks for them: a mark, an imported package or a library. One
// the program asks for itself is declined.
func withoutPermissions(els []ir.ManifestElement, without []string) ([]ir.ManifestElement, error) {
	if len(without) == 0 {
		return els, nil
	}
	var out []ir.ManifestElement
	for _, e := range els {
		if e.Tag != "uses-permission" || !slices.Contains(without, e.Attr("name")) {
			out = append(out, e)
		} else if !e.Imported && e.From == "" {
			return nil, ir.Decline("android", "%s: the app asks for %s, and its without refuses it; say one", e.Pos, e.Attr("name"))
		}
	}
	return out, nil
}

// manifestElements is everything the manifest declares but its activities,
// merged and in written order: the permissions the program reaches and
// extraPermissions, the services its marks declare and the service components it
// renders, the manifest declarations it reaches, and what the manifests of the
// toolchain's own libraries declare (androidtc.LibManifests). A declaration a library
// brought (From) is written only where the build is built with that library
// at that version, and never by a Gradle build, whose libraries say their
// own.
func manifestElements(pkg *ir.Package, cfg Config, extraPermissions ...string) ([]ir.ManifestElement, error) {
	if pkg.Reached.UnheldManifestChild {
		return nil, ir.Decline("android", "a manifest declaration holds only manifest declarations, written out or in a component whose body holds only those")
	}
	// What is in the wrong place is said as that, ahead of a prop that is no
	// constant: a filter written outside any declaration, in a wrapper whose
	// props are then unbound, is a filter in the wrong place.
	marked, _ := markedEntries(pkg)
	reached, err := manifestTypedAll(append(slices.Clone(pkg.Reached.Manifest), marked...))
	if err != nil {
		return nil, err
	}
	if err := checkManifestShape(reached, ""); err != nil {
		return nil, err
	}
	if err := checkManifestPortal(reached); err != nil {
		return nil, err
	}
	if pkg.Reached.UnreadManifest {
		return nil, unreadManifest()
	}
	var els []ir.ManifestElement
	// An entry the app writes itself stands over a mark's, as over an imported
	// package's.
	for _, p := range append(permissions(pkg), extraPermissions...) {
		els = append(els, ir.ManifestElement{Tag: "uses-permission", Attrs: []ir.ManifestAttr{{Name: "name", Value: p}}, Imported: true})
	}
	// What a manifest.self says of a service component, merged below with the
	// entry its class has where it is rendered. An activity's are its own (activitySelves).
	speaks := map[string]bool{}
	for _, s := range pkg.Reached.Selves {
		if s.Kind == "" || s.Kind == "activity" {
			continue
		}
		e, err := selfEntry(s.Entry, s.Kind, s.Class)
		if err != nil {
			return nil, err
		}
		if isLauncher(e.Children) {
			return nil, ir.Decline("android", "%s: the launcher starts an activity, and %s is %s", e.Children[0].Pos, s.Class, kindArticle[s.Kind])
		}
		speaks["."+s.Class] = true
		els = append(els, e)
	}
	for _, class := range pkg.Reached.Receivers {
		e := ir.ManifestElement{Tag: "receiver", Attrs: []ir.ManifestAttr{{Name: "name", Value: "." + class}}}
		if !slices.ContainsFunc(els, func(o ir.ManifestElement) bool {
			return o.Tag == "receiver" && o.Attr("name") == "."+class && o.Attr("exported") != ""
		}) {
			e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: "exported", Value: "false"})
		}
		els = append(els, e)
	}
	svcs, _ := services(pkg)
	for _, s := range svcs {
		e := ir.ManifestElement{Tag: "service", Attrs: []ir.ManifestAttr{
			{Name: "name", Value: s.Class},
			{Name: "foregroundServiceType", Value: s.ForegroundServiceType},
		}}
		// A mark that does not say a service is exported leaves it to a
		// manifest.self that does; with none, it says it is not.
		if s.Exported || !speaks[s.Class] {
			e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: "exported", Value: strconv.FormatBool(s.Exported)})
		}
		if s.Action != "" {
			e.Children = []ir.ManifestElement{{Tag: "intent-filter", Children: []ir.ManifestElement{
				{Tag: "action", Attrs: []ir.ManifestAttr{{Name: "name", Value: s.Action}}},
			}}}
		}
		els = append(els, e)
	}
	// A Gradle build's libraries say their own, the toolchain's and the
	// program's alike.
	if !cfg.UseGradle() {
		combo := cfg.combo()
		project, err := selectLibraries(combo.Libs(), pkg.Reached.Libraries)
		if err != nil {
			return nil, ir.Decline("android", "%v", err)
		}
		built := func(group, module, version string) bool {
			return builtWith(combo, cfg.GRPC, project, group, module, version)
		}
		// What the toolchain's own libraries declare, which no program
		// writes: a table (androidtc.LibManifests), so it costs a build no
		// node.
		for _, m := range androidtc.LibManifests() {
			if built(m.Group, m.Module, m.Version) {
				els = append(els, m.Elements...)
			}
		}
		for _, e := range reached {
			if e.From != "" {
				group, rest, _ := strings.Cut(e.From, ":")
				module, version, ok := strings.Cut(rest, ":")
				if !ok || !built(group, module, version) {
					continue
				}
			}
			els = append(els, e)
		}
	} else {
		for _, e := range reached {
			if e.From == "" {
				els = append(els, e)
			}
		}
	}
	if err := checkManifestShape(els, ""); err != nil {
		return nil, err
	}
	if els, err = withoutPermissions(els, cfg.Without); err != nil {
		return nil, err
	}
	els, err = mergeManifest(els)
	if err != nil {
		return nil, err
	}
	sortManifest(els)
	return els, nil
}

var manifestEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// manifestValue is a prop's value as the XML holds it: ${applicationId} is
// the app's package, and the rest is escaped.
func manifestValue(value, appPackage string) string {
	return manifestEscaper.Replace(strings.ReplaceAll(value, applicationID, appPackage))
}

// launcherFilter is the intent filter the launcher starts an activity by:
// action MAIN, category LAUNCHER (android.launcher).
func launcherFilter() ir.ManifestElement {
	return ir.ManifestElement{Tag: "intent-filter", Children: []ir.ManifestElement{
		{Tag: "action", Attrs: []ir.ManifestAttr{{Name: "name", Value: launcherAction}}},
		{Tag: "category", Attrs: []ir.ManifestAttr{{Name: "name", Value: launcherCategory}}},
	}}
}

const (
	launcherAction   = "android.intent.action.MAIN"
	launcherCategory = "android.intent.category.LAUNCHER"
)

// isLauncher reports whether one of filters is the launcher's: it holds
// action MAIN and category LAUNCHER.
func isLauncher(filters []ir.ManifestElement) bool {
	holds := func(f ir.ManifestElement, tag, name string) bool {
		return slices.ContainsFunc(f.Children, func(c ir.ManifestElement) bool { return c.Tag == tag && c.Attr("name") == name })
	}
	return slices.ContainsFunc(filters, func(f ir.ManifestElement) bool {
		return f.Tag == "intent-filter" && holds(f, "action", launcherAction) && holds(f, "category", launcherCategory)
	})
}

// writeManifestElement writes e a line below what is written, at indent. A
// provider, a receiver and a service are an attribute to a line, as an
// activity is; a <meta-data>, a permission and a filter's <action>,
// <category> and <data> are one line; an <intent-filter>, which says nothing
// of its own, holds its children; and the application's
// declaration is an attribute of the <application> being written. exported
// is always written, another bool only where true, a string only where set
// and maxSdk only where not 0.
func writeManifestElement(w io.Writer, e ir.ManifestElement, appPackage, indent string) {
	spec, _ := mavenpkg.Spec(e.Tag)
	switch e.Tag {
	case "application":
		for _, a := range spec.Attrs {
			if v := e.Attr(a.Prop); manifestWritten(a, v) {
				fmt.Fprintf(w, "\n%s%s=\"%s\"", indent, a.XML, manifestValue(v, appPackage))
			}
		}
		for _, a := range e.Attrs {
			if _, ok := spec.Attr(a.Name); !ok && a.Value != "" {
				fmt.Fprintf(w, "\n%s%s=\"%s\"", indent, a.Name, manifestValue(a.Value, appPackage))
			}
		}
		return
	}
	// One line where it is a leaf by nature, and an attribute to a line
	// where it is a component.
	sep := " "
	if e.Tag == "service" || e.Tag == "provider" || e.Tag == "receiver" {
		sep = "\n" + indent + "    "
	}
	fmt.Fprintf(w, "\n%s<%s", indent, e.Tag)
	for _, a := range spec.Attrs {
		v := e.Attr(a.Prop)
		if a.Prop == "exported" && v == "" {
			v = "false"
		}
		if manifestWritten(a, v) {
			fmt.Fprintf(w, "%s%s=\"%s\"", sep, a.XML, manifestValue(v, appPackage))
		}
	}
	// An attribute the row does not have, by its name in the XML.
	for _, a := range slices.SortedFunc(slices.Values(e.Attrs), byAttrName) {
		if _, ok := spec.Attr(a.Name); !ok && a.Value != "" {
			fmt.Fprintf(w, "%s%s=\"%s\"", sep, a.Name, manifestValue(a.Value, appPackage))
		}
	}
	if len(e.Children) == 0 {
		io.WriteString(w, " />")
		return
	}
	io.WriteString(w, ">")
	for _, c := range e.Children {
		writeManifestElement(w, c, appPackage, indent+"    ")
	}
	fmt.Fprintf(w, "\n%s</%s>", indent, e.Tag)
}
