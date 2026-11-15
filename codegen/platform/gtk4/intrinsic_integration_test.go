package gtk4

import (
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	_ "duckfam.us/sngl/codegen/lang"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

func TestIntegration_ReactiveIfEmitsRenderSlot(t *testing.T) {
	src := `
import . "sngl:ui"
window {
    var visible bool = true
    button(text="toggle", @click { visible = !visible })
    if visible {
        text(value="hi")
    }
}
`
	doc, err := parser.Parse("t.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: codegen.CollectPlatforms(), Languages: codegen.CollectLangs(), Targets: []ir.StaticTarget{{Platform: "gtk4", Language: "go"}}})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Fatalf("check diag: %s", d.Msg)
		}
	}
	g := &Generator{}
	lang := codegen.LookupLang("go")
	if lang == nil {
		t.Fatal("go lang not registered")
	}
	pkg = ir.ClonePackage(pkg)
	if err := lower.Lower(pkg, codegen.CapsOrNone(lang.LanguageIdentifier(), g.PlatformIdentifier()), lower.Options{Platform: "gtk4", Language: "go"}); err != nil {
		t.Fatalf("lower: %v", err)
	}
	mem := codegen.NewMemSink()
	if err := g.Generate(&codegen.Request{Pkg: pkg, Lang: lang, Source: "t.sngl"}, mem); err != nil {
		t.Fatalf("generate: %v", err)
	}
	files := mem.Files()
	modelSrc, ok := files["model.go"]
	if !ok {
		t.Fatal("model.go not found in generated files")
	}
	out := string(modelSrc)

	// This program draws nothing and calls no #[cnative], so gtk4 codegen
	// emits it in wrapped mode: pkg/go/gtk4rt calls over
	// gtk4rt.Handle, with no inline cgo. The reactive-if still lowers to a
	// __renderSlot0 with teardown-and-rebuild; only the target API changes.
	for _, snippet := range []string{
		"func (m *Model) __renderSlot0(parent gtk4rt.Handle)",
		"gtk4rt.BoxRemove(parent,",
		"m.__slot0 = nil",
		`gtk4rt.New("GtkLabel")`,
		// The slot-local label does not escape __renderSlot0 (it is created,
		// appended, and tracked in m.__slot0 all within this scope), so the
		// node-escape lower pass emits it as a function-local `__n1 := ...`
		// rather than a shared Model field. The slot slice keeps it alive.
		// It is __n2: lowered without optimizing, the window's
		// `if searchable` stays standing and its Search takes __n1.
		`__n2 := gtk4rt.New("GtkLabel")`,
		"gtk4rt.LabelSetLabel(",
		"gtk4rt.BoxAppend(",
		"m.__slot0 = append(m.__slot0",
	} {
		if !strings.Contains(out, snippet) {
			t.Errorf("emitted Go missing snippet %q\n--- generated ---\n%s", snippet, out)
		}
	}

	for _, leak := range []string{
		"lower.CreateNode",
		"lower.AppendChild",
		"lower.RemoveChild",
		"stdlib.ListPush",
	} {
		if strings.Contains(out, leak) {
			t.Errorf("untranslated intrinsic %q leaked into emitted Go", leak)
		}
	}
}

// TestIntegration_StdlibComponentsWrapWithoutCgo asserts the coverage goal: a
// program built only from stdlib components generates in wrapped mode with
// zero inline cgo, so it imports pkg/go/gtk4rt and never `import "C"`. A
// program pays the cgo compile cost only for a canvas or a #[cnative] it calls.
func TestIntegration_StdlibComponentsWrapWithoutCgo(t *testing.T) {
	src := `
import . "sngl:ui"
window {
    var name string = ""
    var on bool = false
    vbox {
        text(value="hello")
        button(text="go", @click { on = !on })
        input(value=name, @input(e) { name = e })
        checkbox(checked=on, label="check")
        image(alt="x") {
            remote(url="/x.png")
        }
        hbox {
            text(value="a")
            text(value="b")
        }
        if on {
            text(value="shown")
        }
    }
}
`
	doc, err := parser.Parse("t.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: codegen.CollectPlatforms(), Languages: codegen.CollectLangs(), Targets: []ir.StaticTarget{{Platform: "gtk4", Language: "go"}}})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Fatalf("check diag: %s", d.Msg)
		}
	}
	g := &Generator{}
	lang := codegen.LookupLang("go")
	pkg = ir.ClonePackage(pkg)
	if err := lower.Lower(pkg, codegen.CapsOrNone(lang.LanguageIdentifier(), g.PlatformIdentifier()), lower.Options{Platform: "gtk4", Language: "go"}); err != nil {
		t.Fatalf("lower: %v", err)
	}
	mem := codegen.NewMemSink()
	if err := g.Generate(&codegen.Request{Pkg: pkg, Lang: lang, Source: "t.sngl"}, mem); err != nil {
		t.Fatalf("generate: %v", err)
	}
	for name, src := range mem.Files() {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		if strings.Contains(string(src), `import "C"`) {
			t.Errorf("%s used inline cgo; stdlib-only program should be fully wrapped", name)
		}
		if bytesUseCgo(src) {
			t.Errorf("%s has residual cgo reference; stdlib-only program should be fully wrapped", name)
		}
	}
	if !strings.Contains(string(mem.Files()["model.go"]), "gtk4rt.") {
		t.Error("expected model.go to call the gtk4rt runtime")
	}
}
