package android

import (
	_ "embed"
	"path"
	"strings"

	"duckfam.us/sngl/codegen"
)

// secretKt is SnglSecret, the AndroidKeyStore-backed store sngl:store/secret
// keeps secrets in.
//
//go:embed secret.kt
var secretKt string

// emitSecretFile writes SnglSecret beside MainScreen.kt.
func emitSecretFile(req *codegen.Request, sink codegen.Sink, mainScreen, pkg string) error {
	if !codegen.UsesSecret(req.Pkg) {
		return nil
	}
	src := strings.Replace(secretKt, "package PACKAGE", "package "+pkg, 1)
	return writeAndroidFile(sink, path.Join(path.Dir(mainScreen), "SnglSecret.kt"), []byte(src))
}
