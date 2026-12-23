package android

import (
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// compileNoted is src lowered and compiled as a build is, after the reach
// pass noted what the program reaches (optimize runs it in a build).
func compileNoted(t *testing.T, src string) string {
	t.Helper()
	pkg := lowerSrc(t, src)
	ir.NoteReachedMarks(pkg, "android", "kotlin")
	out, err := CompileIR(codegen.NewCodegenCtx(&codegen.Request{Pkg: pkg}, "android"), Config{Main: true})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return string(out)
}

// A build that reaches no `android.intent` call walks nothing for it
// (checkIntents), and one that reaches a call walks once. intentWalks is the
// counter checkIntents keeps for this test.
func TestIntentCheckWalksOnlyABuildThatReachedOne(t *testing.T) {
	before := intentWalks.Load()
	compileNoted(t, twoActivities)
	if got := intentWalks.Load() - before; got != 0 {
		t.Fatalf("a build with no intent call walked %d times", got)
	}

	withIntent := strings.Replace(twoActivities, "    hears()\n", "    hears()\n    ui.button(text=\"play\", @click { android.start(android.host, android.intent(p)) })\n", 1)
	withIntent = strings.Replace(withIntent, "    player { ui", "    player #p { ui", 1)
	before = intentWalks.Load()
	out := compileNoted(t, withIntent)
	if got := intentWalks.Load() - before; got != 1 {
		t.Fatalf("a build with an intent call walked %d times, want 1", got)
	}
	if !strings.Contains(out, "Player::class.java") {
		t.Fatalf("no intent for Player in:\n%s", out)
	}
}
