package ir

// OptionUnwritable says why a value of t cannot be given on a command line,
// and "" where it can: a bool, a number, a string, or an enum whose members
// carry no payload.
func OptionUnwritable(pkg *Package, t *Type) string {
	if t == nil {
		return "of no type"
	}
	switch t.Kind {
	case TypeBool, TypeInt, TypeFloat, TypeString:
		return ""
	case TypeEnum:
		def, _ := t.Decl.In(pkg).(*EnumDef)
		if def == nil {
			return "an enum with no members"
		}
		for _, m := range def.Members {
			if m.Payload != nil {
				return "an enum whose member " + m.Name + " holds a value"
			}
		}
		return ""
	}
	return "a " + t.String()
}

// ProgramOption is the build option pkg declares under name
// (`#[build.opt]`), nil where it declares none.
func ProgramOption(pkg *Package, name string) *Var {
	for _, v := range pkg.Consts {
		if v.Option && v.Name == name {
			return v
		}
	}
	return nil
}

// ProgramOptions are the build options pkg declares, in the order written.
func ProgramOptions(pkg *Package) []*Var {
	var out []*Var
	for _, v := range pkg.Consts {
		if v.Option {
			out = append(out, v)
		}
	}
	return out
}
