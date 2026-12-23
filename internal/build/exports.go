package build

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/ir"
)

// goPackageNames are what a generated Go package declares for its importer
// whatever the program is.
var goPackageNames = []string{"Model", "New", "Init", "Update", "View", "BuildUI", "Teardown", "SetTerminalSize"}

// installExports gives a Go build the functions its #[go.export] marks name:
// a func takes the name for its own, and a var gets a getter and a setter.
// Those are SNGL ahead of the lowering, so a setter's write redraws, settles
// and marks what any write does.
func installExports(pkg *ir.Package, t Target) error {
	if t.Lang != "go" {
		return nil
	}
	taken := map[string]bool{}
	for _, n := range goPackageNames {
		taken[n] = true
	}
	for _, sd := range pkg.Structs {
		taken[golang.ExportName(sd.Name)] = true
	}
	for _, ed := range pkg.Enums {
		taken[golang.ExportName(ed.Name)] = true
	}
	for _, ud := range pkg.Units {
		taken[golang.ExportName(ud.Name)] = true
	}
	vars := checker.ProgramVars(pkg)
	for _, v := range vars {
		taken[v.Name] = true
	}
	for _, f := range pkg.Funcs {
		if f.GoExport != f.Name {
			taken[f.Name] = true
		}
	}
	export := func(fn *ir.Func) error {
		if taken[fn.Name] {
			return ir.Decline(t.Platform, "#[go.export] names %s, which the generated package declares already; choose another name", fn.Name)
		}
		pkg.Exports = append(pkg.Exports, fn)
		return nil
	}
	for _, f := range pkg.Funcs {
		if f.GoExport == "" {
			continue
		}
		f.Name = f.GoExport
		if err := export(f); err != nil {
			return err
		}
	}
	for _, v := range vars {
		if v.GoExport == "" {
			continue
		}
		read := func(s ir.Symbol, typ *ir.Type, name string) ir.Expr {
			return &ir.Ident{Type: typ, Name: name, Sym: ir.RefTo(s)}
		}
		get := &ir.Func{
			Name:   v.GoExport,
			Return: v.Type,
			Block:  []ir.Stmt{&ir.Return{Value: read(v, v.Type, v.Name)}},
		}
		p := &ir.Param{Name: "value", Type: v.Type}
		set := &ir.Func{
			Name:   "Set" + v.GoExport,
			Params: []*ir.Param{p},
			Return: ir.TypVoid,
			Block:  []ir.Stmt{&ir.Assign{Target: read(v, v.Type, v.Name), Op: ast.AssignSet, Value: read(p, p.Type, p.Name)}},
		}
		for _, fn := range []*ir.Func{get, set} {
			checker.AnalyzeSynthesizedFunc(pkg, nil, fn)
			pkg.Funcs = append(pkg.Funcs, fn)
			if err := export(fn); err != nil {
				return err
			}
		}
	}
	return nil
}
