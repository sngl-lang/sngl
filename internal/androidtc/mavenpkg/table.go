// Package mavenpkg is what a Maven library's manifest says as SNGL: the
// declarations of sngl:platform/android/manifest, and which XML each is.
package mavenpkg

// AttrSpec is one attribute of a manifest element: the prop a declaration
// says it in, and the XML attribute it is.
type AttrSpec struct{ Prop, XML string }

// TagSpec is one manifest element: its tag, the component of
// sngl:platform/android/manifest that declares one, and its attributes in the
// order the XML is written.
type TagSpec struct {
	Tag, Component string
	Attrs          []AttrSpec
}

// tags is the one table a manifest's reader, the emitter of its SNGL and the
// writer of an app's manifest share, in manifest order: what an app asks for
// and defines, the application's own attribute, then what the application
// holds.
var tags = []TagSpec{
	{"uses-permission", "permission", []AttrSpec{{"name", "android:name"}, {"maxSdk", "android:maxSdkVersion"}}},
	{"permission", "definesPermission", []AttrSpec{{"name", "android:name"}, {"protectionLevel", "android:protectionLevel"}}},
	{"application", "appComponentFactory", []AttrSpec{{"name", "android:appComponentFactory"}}},
	{"service", "service", []AttrSpec{
		{"name", "android:name"},
		{"exported", "android:exported"},
		{"foregroundServiceType", "android:foregroundServiceType"},
		{"enabled", "android:enabled"},
		{"permission", "android:permission"},
		{"directBootAware", "android:directBootAware"},
	}},
	{"provider", "provider", []AttrSpec{
		{"name", "android:name"},
		{"authority", "android:authorities"},
		{"exported", "android:exported"},
		{"enabled", "android:enabled"},
		{"multiprocess", "android:multiprocess"},
	}},
	{"receiver", "receiver", []AttrSpec{
		{"name", "android:name"},
		{"exported", "android:exported"},
		{"enabled", "android:enabled"},
		{"permission", "android:permission"},
		{"directBootAware", "android:directBootAware"},
	}},
	{"meta-data", "metaData", []AttrSpec{{"name", "android:name"}, {"value", "android:value"}, {"resource", "android:resource"}}},
	// Written as child elements, <action> and <category>, each by its
	// android:name, and not as attributes.
	{"intent-filter", "intentFilter", []AttrSpec{{"action", "action"}, {"category", "category"}}},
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
