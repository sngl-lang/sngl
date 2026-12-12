package android

import (
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// agentRunner is the TestAgentRunner.kt `sngl test --platform=android`
// emits for src: compiled in test mode, then its test sources written as
// the agent harness writes them.
func agentRunner(t *testing.T, src string) string {
	t.Helper()
	doc, err := parser.Parse("app.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: androidTarget(), Languages: androidLangs(), Targets: []ir.StaticTarget{{Platform: "android", Language: "kotlin"}}})
	if hasErrors(diags) {
		t.Fatalf("check: %s", firstError(diags))
	}
	gen := &Generator{}
	kotlinLang := codegen.LookupLang("kotlin")
	pkg = ir.BuildOf(pkg, "android", "kotlin")
	if err := lower.DataFamilies(pkg, nil, nil); err != nil {
		t.Fatalf("data families: %v", err)
	}
	if err := lower.Lower(pkg, codegen.CapsOrNone(kotlinLang.LanguageIdentifier(), gen.PlatformIdentifier()), lower.Options{Platform: gen.PlatformIdentifier(), RendersNative: codegen.RendersNativeFunc(gen)}); err != nil {
		t.Fatalf("lower: %v", err)
	}
	req := &codegen.Request{
		Doc:     doc,
		Pkg:     pkg,
		Lang:    kotlinLang,
		Options: &ir.StructLit{Fields: []ir.FieldInit{{Name: "testMode", Value: &ir.Literal{Value: `"agent"`}}}},
	}
	ctx := codegen.NewCodegenCtx(req, "android")
	cfg := Config{}.withDefaults()
	_, members, err := compileTestIR(ctx, cfg)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	sink := codegen.NewMemSink()
	if err := emitKotlinTestSources(req, sink, cfg, codegen.FileOptions{}, false, members); err != nil {
		t.Fatalf("test sources: %v", err)
	}
	for name, b := range sink.Files() {
		if strings.HasSuffix(name, "TestAgentRunner.kt") {
			return string(b)
		}
	}
	t.Fatalf("no TestAgentRunner.kt in %v", sink.Files())
	return ""
}

// TestAgentRunnerWritesAStateListElementsField pins a test's write to a field
// of an element of the component's list: the list is a SnapshotStateList, so
// the element is set with its copy. Rebuilding a go: record through every
// list on its path (Task 12) went on past this one to the component itself,
// `c = c.copy(rows = …)`, and `c` is a val of a class with no copy, so the
// runner did not compile.
func TestAgentRunnerWritesAStateListElementsField(t *testing.T) {
	src := `import "sngl:test"
import ui "sngl:ui"

struct Row {
    name string
    n    int
}

component rows ui.node {
    var rows = [Row{name="a", n=0}, Row{name="b", n=0}]

    ui.vbox {
        for var &row = rows {
            ui.text(value=row.name)
        }
    }
}

func testWrite(t test.Test, c rows) {
    c.rows[1].n = 5
    t.assert(c.rows[1].n == 5)
}
`
	out := agentRunner(t, src)
	if want := `c.rows[1] = c.rows[1].copy(n = 5)`; !strings.Contains(out, want) {
		t.Errorf("missing %q in:\n%s", want, out)
	}
	if strings.Contains(out, "c = c.copy(") {
		t.Errorf("rebuilt the component itself:\n%s", out)
	}
}
