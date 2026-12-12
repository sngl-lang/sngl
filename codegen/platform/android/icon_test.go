package android

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// An SVG launcher icon's longer side spans the 66dp circle every launcher
// mask keeps, centered on the 108dp canvas: at 72dp a round mask clipped its
// corners, and with its diagonal in the circle it came out far too small.
func TestAnIconFillsTheSafeZone(t *testing.T) {
	for _, size := range []struct{ w, h float64 }{{64, 64}, {100, 40}, {24, 48}} {
		svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %g %g"><rect x="0" y="0" width="%g" height="%g"/></svg>`,
			size.w, size.h, size.w, size.h)
		vd, err := svgToVectorDrawable([]byte(svg))
		if err != nil {
			t.Fatal(err)
		}
		var tx, ty, sx, sy float64
		i := strings.Index(string(vd), "<group ")
		if i < 0 {
			t.Fatalf("no group in\n%s", vd)
		}
		if _, err := fmt.Sscanf(string(vd[i:]), `<group android:translateX="%g" android:translateY="%g" android:scaleX="%g" android:scaleY="%g">`, &tx, &ty, &sx, &sy); err != nil {
			t.Fatalf("reading the group: %v\n%s", err, vd)
		}
		w, h := size.w*sx, size.h*sy
		if got := max(w, h); math.Abs(got-66) > 1e-9 {
			t.Errorf("%gx%g: longer side is %gdp, want 66", size.w, size.h, got)
		}
		if cx, cy := tx+w/2, ty+h/2; math.Abs(cx-54) > 1e-9 || math.Abs(cy-54) > 1e-9 {
			t.Errorf("%gx%g: centered at (%g,%g), want (54,54)", size.w, size.h, cx, cy)
		}
	}
}

// An adaptive icon has a monochrome layer, which Android 13 tints for a
// themed icon: the app's own drawing where it gives one, else the icon's
// foreground.
func TestAdaptiveIconHasAMonochromeLayer(t *testing.T) {
	xml := adaptiveIconXML("ic_launcher_foreground")
	bg := strings.Index(xml, "<background")
	fg := strings.Index(xml, "<foreground")
	mono := strings.Index(xml, `<monochrome android:drawable="@drawable/ic_launcher_foreground"/>`)
	if bg < 0 || fg < bg || mono < fg {
		t.Errorf("want background, foreground, monochrome in order:\n%s", xml)
	}

	dir := t.TempDir()
	const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="0" y="0" width="24" height="24"/></svg>`
	for _, name := range []string{"icon.svg", "mono.svg"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(svg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	iconXML := func(cfg Config) string {
		t.Helper()
		var got string
		for _, f := range scaffoldSources(newScaffoldData(cfg)) {
			if strings.HasPrefix(f.Name, "res/mipmap-anydpi-v26/") {
				text := outputText(t, f)
				if !strings.Contains(text, "@drawable/ic_launcher_") {
					t.Fatalf("%s: no drawable in\n%s", f.Name, text)
				}
				got += text
			}
		}
		return got
	}

	cfg := Config{Icon: filepath.Join(dir, "icon.svg")}
	if got := iconXML(cfg); strings.Count(got, "@drawable/ic_launcher_foreground") != 4 || strings.Contains(got, "monochrome.xml") {
		t.Errorf("no monochrome option: both XMLs name the foreground twice:\n%s", got)
	}

	cfg.IconMonochrome = filepath.Join(dir, "mono.svg")
	if got := iconXML(cfg); !strings.Contains(got, `<monochrome android:drawable="@drawable/ic_launcher_monochrome"/>`) {
		t.Errorf("the XML does not name the monochrome drawable:\n%s", got)
	}
	files, err := iconFiles(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, f := range files {
		found = found || f.Name == "res/drawable/ic_launcher_monochrome.xml"
	}
	if !found {
		t.Errorf("iconFiles wrote no res/drawable/ic_launcher_monochrome.xml")
	}

	png := filepath.Join(dir, "mono.png")
	if err := os.WriteFile(png, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.IconMonochrome = png
	_, err = iconFiles(cfg)
	var declined *ir.TargetDeclined
	if !errors.As(err, &declined) || !strings.Contains(err.Error(), "is not an SVG; the themed icon is a vector") {
		t.Errorf("a PNG monochrome: got %v, want a decline", err)
	}
}

func outputText(t *testing.T, f *codegen.OutputFile) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := f.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// An icon the build cannot read or draw, or an option that has nothing to
// apply to, declines naming what the app wrote, rather than building XML that
// names drawables which do not exist.
func TestAnIconThatCannotBeUsedDeclines(t *testing.T) {
	dir := t.TempDir()
	const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="0" y="0" width="24" height="24"/></svg>`
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.svg", svg)
	bad := write("bad.svg", "not xml <")
	missing := filepath.Join(dir, "missing.svg")
	png := write("icon.png", "x")
	for _, c := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"missing monochrome", Config{Icon: good, IconMonochrome: missing}, `iconMonochrome "` + missing + `": no such file`},
		{"malformed monochrome", Config{Icon: good, IconMonochrome: bad}, `iconMonochrome "` + bad + `"`},
		{"missing icon", Config{Icon: missing}, `icon "` + missing + `": no such file`},
		{"malformed icon", Config{Icon: bad}, `icon "` + bad + `"`},
		{"no icon", Config{IconMonochrome: good}, "iconMonochrome needs an SVG icon; the themed icon is a layer of the adaptive one"},
		{"png icon", Config{Icon: png, IconMonochrome: good}, "iconMonochrome needs an SVG icon; the themed icon is a layer of the adaptive one"},
	} {
		_, err := iconFiles(c.cfg)
		if _, ok := errors.AsType[*ir.TargetDeclined](err); !ok || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a decline holding %q", c.name, err, c.want)
		}
	}
}
