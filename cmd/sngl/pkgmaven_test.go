package main

import "testing"

func TestPinMavenImports(t *testing.T) {
	const h = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	pins := map[string]string{"maven:g:a:1.0": "maven:g:a:1.0#" + h}
	src := "import work \"maven:g:a:1.0\"\nimport ui \"sngl:ui\"\n\n// maven:g:a:1.0 in a comment stays\nui.app {}\n"
	out, n := pinMavenImports([]byte(src), []int{1}, pins)
	want := "import work \"maven:g:a:1.0#" + h + "\"\nimport ui \"sngl:ui\"\n\n// maven:g:a:1.0 in a comment stays\nui.app {}\n"
	if n != 1 || string(out) != want {
		t.Errorf("n=%d, out:\n%s\nwant:\n%s", n, out, want)
	}

	// Only the line the import's position names: an import-looking line in a
	// multi-line string stays.
	src = "import work \"maven:g:a:1.0\"\nconst s = `\nimport work \"maven:g:a:1.0\"\n`\n"
	out, n = pinMavenImports([]byte(src), []int{1}, pins)
	want = "import work \"maven:g:a:1.0#" + h + "\"\nconst s = `\nimport work \"maven:g:a:1.0\"\n`\n"
	if n != 1 || string(out) != want {
		t.Errorf("n=%d, out:\n%s\nwant:\n%s", n, out, want)
	}

	// Already pinned to the value: nothing changes.
	out, n = pinMavenImports([]byte(want), []int{1}, map[string]string{"maven:g:a:1.0#" + h: "maven:g:a:1.0#" + h})
	if n != 0 || string(out) != want {
		t.Errorf("a pinned import changed: n=%d\n%s", n, out)
	}
}
