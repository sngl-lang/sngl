package android

import "testing"

func TestDefaultPackage(t *testing.T) {
	for name, want := range map[string]string{
		"":          "test.sngl.app",
		"Cog Feed":  "test.sngl.cogfeed",
		"2048":      "test.sngl.app2048",
		"Is":        "test.sngl.appis",
		"Café-Menu": "test.sngl.cafmenu",
	} {
		if got := DefaultPackage(name); got != want {
			t.Errorf("DefaultPackage(%q) = %q, want %q", name, got, want)
		}
	}
}
