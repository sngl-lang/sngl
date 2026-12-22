package build

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"syscall"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/ir"
)

// A command is what `sngl run` and `sngl build` do with a target's output:
// a `gen.run` or `gen.build` in the body of the artifact's declaration
// (`go.main`, `html.site`), whose handler runs in the interpreter with the
// artifact's props bound to the options the target was built with. An
// artifact that writes none does not have the command -- `go.library` runs
// nothing -- which is the capability polarity, applied to the CLI.

// command is one handler a target's node holds.
type command struct {
	handler *ir.EventHandler
	node    *ir.Component
	pkg     *ir.Package
}

// findCommand is t's command of the given kind, the one its artifact's
// declaration holds. A target that names no artifact has none.
func findCommand(t Target, kind ir.BuiltinKind) (*command, error) {
	if t.Output == nil || t.Output.Artifact == nil {
		return nil, nil
	}
	return artifactCommand(t.Output.Artifact, kind), nil
}

// artifactCommand is the command of the given kind comp's body holds, or nil.
func artifactCommand(comp *ir.Component, kind ir.BuiltinKind) *command {
	if h := commandIn(comp.Pkg, comp.Stmts, kind); h != nil {
		return &command{handler: h, node: comp, pkg: comp.Pkg}
	}
	return nil
}

func targetNode(uri string, tier ir.BuiltinKind) (*command, error) {
	pkg, diags := checker.CheckLibPackage(uri)
	for _, d := range diags {
		if d.Severity == ir.Error {
			return nil, fmt.Errorf("%s: %s", uri, d.Msg)
		}
	}
	return &command{node: ir.TargetNodeOf(pkg, tier), pkg: pkg}, nil
}

// commandIn is the handler of the command of the given kind a node's body
// holds.
func commandIn(pkg *ir.Package, stmts []ir.Stmt, kind ir.BuiltinKind) *ir.EventHandler {
	for _, st := range stmts {
		ni, ok := st.(*ir.NodeInst)
		if !ok || ni.Component.In(pkg) == nil || ni.Component.In(pkg).Builtin != kind {
			continue
		}
		for i := range ni.Handlers {
			return &ni.Handlers[i]
		}
	}
	return nil
}

// HasCommand reports whether t can run kind.
func HasCommand(t Target, kind ir.BuiltinKind) bool {
	c, err := findCommand(t, kind)
	return err == nil && c != nil
}

// RunCommand runs t's command of the given kind with args, which are the
// handler's parameters in order: `dir` and `args` for gen.run, `dir` and
// `out` for gen.build.
func RunCommand(t Target, kind ir.BuiltinKind, args ...any) error {
	c, err := findCommand(t, kind)
	if err != nil {
		return err
	}
	what := "run"
	if kind == ir.BuiltinGenBuild {
		what = "build"
	}
	if c == nil {
		return fmt.Errorf("%s does not say how to %s what it generates", artifactName(t), what)
	}
	env, err := c.bind(t)
	if err != nil {
		return err
	}
	fn := c.handler.Func
	if len(args) > len(fn.Params) {
		args = args[:len(fn.Params)]
	}
	_, err = env.CallUserFuncValues(fn, args)
	if raised, ok := errors.AsType[*interp.RaisedError](err); ok {
		msg, _ := raised.Event["message"].(string)
		return fmt.Errorf("%s: %s", c.node.DisplayName(), msg)
	}
	if err != nil && !interp.IsReturn(err) {
		return err
	}
	return nil
}

// bind is an interpreter for c's node with each of its props bound to the
// option t sets, or else to its default -- which may ask gen.release(), so the
// build host answers before the first is read.
func (c *command) bind(t Target) (*interp.Env, error) {
	env, err := interp.BuildEnv(c.pkg, "", nil)
	if err != nil {
		return nil, err
	}
	env.SetBuildHost(&commandHost{opts: t.Options, release: t.Release})
	for p := range c.node.ValueProps() {
		var v any
		if e, ok := codegen.OptionField(t.Options, p.Name); ok {
			v, err = env.Eval(e)
		} else if p.Default != nil {
			v, err = env.Eval(p.Default)
		}
		if err != nil {
			return nil, fmt.Errorf("%s option %s: %w", c.node.DisplayName(), p.Name, err)
		}
		env.Set(p.Sym, v)
	}
	return env, nil
}

// ResolveOptions is t's options with each scalar or enum option t's language
// node declares and t leaves unset bound to its default, as this build reads
// it: what a test launcher, which compiles outside the node's own command, is
// handed. A list or a slot is no build option a launcher reads, and is left
// out. An option set as text -- `sngl test --opt`, which no root
// types -- is read against the type the node declares for it, so an enum's
// member is refused here, before a record could answer for the launch, as
// `sngl build` refuses it (applyCLIOpts).
func ResolveOptions(pkg *ir.Package, t Target) (*ir.StructLit, error) {
	out := cloneStructLit(pkg, t.Options)
	lang, err := targetNode("language/"+t.Lang, ir.BuiltinFamilyLanguage)
	if err != nil || lang.node == nil {
		return out, err
	}
	for p := range lang.node.ValueProps() {
		v, set := codegen.OptionField(out, p.Name)
		_, isText := v.(*ir.Literal)
		if !set || !isText || p.Holds() == nil || p.Holds().Kind != ir.TypeEnum {
			continue
		}
		member, err := enumOption(pkg, p.Name, codegen.OptionString(out, p.Name), p.Holds())
		if err != nil {
			return nil, err
		}
		codegen.SetOptionField(out, p.Name, member)
	}
	t.Options = out
	env, err := lang.bind(t)
	if err != nil {
		return nil, err
	}
	for p := range lang.node.ValueProps() {
		if _, set := codegen.OptionField(out, p.Name); set || p.Default == nil {
			continue
		}
		v, _ := env.Value(p.Sym)
		switch v.(type) {
		case string, bool, int, int64, float64:
			codegen.SetOptionField(out, p.Name, v)
		}
	}
	return out, nil
}

// commandHost answers the build-only calls a command handler makes: gen.shell,
// gen.release, and whatever a target registered with codegen.RegisterCommand.
type commandHost struct {
	opts    *ir.StructLit
	release bool
}

func (h *commandHost) Call(id string, _ *ir.Func, _ *ir.Call, args []any) (any, error) {
	switch id {
	case "gen.shell":
		return shell(args)
	case "gen.release":
		return h.release, nil
	}
	if fn := codegen.LookupCommand(id); fn != nil {
		return fn(h.opts, args)
	}
	return nil, fmt.Errorf("%s does not answer in a command handler", id)
}

// shell runs a process on the user's terminal and returns its exit status.
func shell(args []any) (any, error) {
	var cmd []string
	if len(args) > 0 {
		xs, _ := args[0].([]any)
		for _, x := range xs {
			s, _ := x.(string)
			cmd = append(cmd, s)
		}
	}
	if len(cmd) == 0 {
		return nil, errors.New("gen.shell: no command")
	}
	c := exec.Command(cmd[0], cmd[1:]...)
	if len(args) > 1 {
		c.Dir, _ = args[1].(string)
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	slog.Info("exec", "cmd", cmd, "dir", c.Dir)
	err := c.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		// A signal leaves ExitCode at -1; the shell's 128+n says which one.
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("gen.shell: %w", err)
	}
	return 0, nil
}

// artifactName is what an error says t's artifact is: its declaration's name
// with its target's, `go.main`, or the platform and language where t names
// none.
func artifactName(t Target) string {
	if t.Output != nil && t.Output.Artifact != nil {
		return t.Output.Artifact.DisplayName()
	}
	return fmt.Sprintf("platform %q with language %q", t.Platform, t.Lang)
}

// CanCommand reports whether an artifact of the platform's or the
// language's package holds a command of the given kind: what a target can do,
// for a page that lists the targets rather than builds a program.
func CanCommand(platform, lang string, kind ir.BuiltinKind) bool {
	for _, uri := range []string{"platform/" + platform, "language/" + lang} {
		pkg, _ := checker.CheckLibPackage(uri)
		if pkg == nil {
			continue
		}
		for _, comp := range pkg.Components {
			if ir.ArtifactTarget(comp) != "" && artifactCommand(comp, kind) != nil {
				return true
			}
		}
	}
	return false
}
