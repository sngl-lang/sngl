// Package mavenpkg is what a Maven library's manifest says as SNGL: the
// declarations of sngl:platform/android/manifest, and which XML each is.
package mavenpkg

import "strconv"

// Kind is what a declaration's prop holds, and so how its value is written.
type Kind int

const (
	// String is a `const string`: unset where it is "".
	String Kind = iota
	// Bool is a `const bool` defaulting to false: "true" or "false".
	Bool
	// Int is a `const int` defaulting to 0, which says nothing: a decimal.
	Int
)

// AttrSpec is one attribute of a manifest element: the prop a declaration
// says it in, the XML attribute it is, what the prop holds, and whether a
// declaration has to say it (the prop has no default).
type AttrSpec struct {
	Prop, XML string
	Kind      Kind
	Required  bool
	// Build says the build writes the column from its own facts: no primitive
	// declares it, Read reads none, and Source refuses an element holding one.
	Build bool
	// Yes says a Bool defaults to true, so false is what is written.
	Yes bool
}

// Unset reports whether value says nothing of the attribute: a string left
// empty, and an int of 0. A bool that is there says something: one a node
// does not write is left out of what it says (ir.ManifestElement.Attrs).
func (a AttrSpec) Unset(value string) bool {
	return value == "" || a.Kind == Int && value == "0"
}

// Default reports whether value is what the prop holds where a declaration
// does not write it: nothing, or a bool that is its default.
func (a AttrSpec) Default(value string) bool {
	return a.Unset(value) || a.Kind == Bool && value == strconv.FormatBool(a.Yes)
}

// TagSpec is one manifest element: its tag, the component of
// sngl:platform/android/manifest that declares one, and its attributes in the
// order the XML is written.
type TagSpec struct {
	Tag, Component string
	Attrs          []AttrSpec
}

// Attr is the attribute a declaration of the element says in prop.
func (t TagSpec) Attr(prop string) (AttrSpec, bool) {
	for _, a := range t.Attrs {
		if a.Prop == prop {
			return a, true
		}
	}
	return AttrSpec{}, false
}

// required is a string a declaration has to say, str one it may, boolean a
// bool and number an int.
func required(prop, xml string) AttrSpec { return AttrSpec{Prop: prop, XML: xml, Required: true} }
func str(prop, xml string) AttrSpec      { return AttrSpec{Prop: prop, XML: xml} }
func boolean(prop, xml string) AttrSpec  { return AttrSpec{Prop: prop, XML: xml, Kind: Bool} }
func number(prop, xml string) AttrSpec   { return AttrSpec{Prop: prop, XML: xml, Kind: Int} }

// tags is the one table a manifest's reader, the emitter of its SNGL and the
// writer of an app's manifest share, in manifest order: what an app asks for
// and defines, the application's own attribute, then what the application
// holds.
var tags = []TagSpec{
	{"uses-permission", "permission", []AttrSpec{required("name", "android:name"), number("maxSdk", "android:maxSdkVersion")}},
	{"permission", "definesPermission", []AttrSpec{required("name", "android:name"), required("protectionLevel", "android:protectionLevel")}},
	{"uses-feature", "feature", []AttrSpec{required("name", "android:name"), {Prop: "required", XML: "android:required", Kind: Bool, Yes: true}}},
	// What the app looks for among the others installed: a <package> or an
	// <intent> each.
	{"queries", "queries", nil},
	{"package", "package", []AttrSpec{required("name", "android:name")}},
	{"intent", "intent", nil},
	{"application", "appComponentFactory", []AttrSpec{
		{Prop: "class", XML: "android:name", Build: true},
		required("name", "android:appComponentFactory"),
		{Prop: "cleartext", XML: "android:usesCleartextTraffic", Kind: Bool, Build: true},
		{Prop: "theme", XML: "android:theme", Build: true},
	}},
	{"service", "service", []AttrSpec{
		required("name", "android:name"),
		boolean("exported", "android:exported"),
		str("foregroundServiceType", "android:foregroundServiceType"),
		str("enabled", "android:enabled"),
		str("permission", "android:permission"),
		boolean("directBootAware", "android:directBootAware"),
	}},
	{"provider", "provider", []AttrSpec{
		required("name", "android:name"),
		required("authority", "android:authorities"),
		boolean("exported", "android:exported"),
		str("enabled", "android:enabled"),
		boolean("multiprocess", "android:multiprocess"),
	}},
	{"receiver", "receiver", []AttrSpec{
		required("name", "android:name"),
		boolean("exported", "android:exported"),
		str("enabled", "android:enabled"),
		str("permission", "android:permission"),
		boolean("directBootAware", "android:directBootAware"),
	}},
	{"meta-data", "metaData", []AttrSpec{required("name", "android:name"), str("value", "android:value"), str("resource", "android:resource")}},
	// An intent filter says nothing of its own: it is its children, an
	// <action> or more, and any <category> and <data>.
	{"intent-filter", "intentFilter", []AttrSpec{boolean("autoVerify", "android:autoVerify")}},
	{"action", "action", []AttrSpec{required("name", "android:name")}},
	{"category", "category", []AttrSpec{required("name", "android:name")}},
	{"data", "data", []AttrSpec{
		str("scheme", "android:scheme"),
		str("host", "android:host"),
		str("path", "android:path"),
		str("pathPrefix", "android:pathPrefix"),
		str("mimeType", "android:mimeType"),
	}},
}

// Spec is the element tag names.
func Spec(tag string) (TagSpec, bool) {
	for _, t := range tags {
		if t.Tag == tag {
			return t, true
		}
	}
	return TagSpec{}, false
}

// Tags are the elements, in manifest order.
func Tags() []TagSpec { return tags }

// Portal is the portal of sngl:platform/android/manifest an entry of tag is
// written in: "root" for what the <manifest> holds, else "application".
func Portal(tag string) string {
	switch tag {
	case "uses-permission", "permission", "uses-feature", "queries":
		return "root"
	}
	return "application"
}
