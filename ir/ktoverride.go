package ir

import "fmt"

// KtOverrideConflict is why fn cannot override the host method it names
// (#[kt.override]) beside prev, an earlier func naming it in the same class
// (nil for none), or nil where it can. The funcs naming a method all run, so
// they say the same super; a method returning a value is the one func's,
// whose value it returns, and super cannot run after that.
func KtOverrideConflict(fn, prev *Func) error {
	method := fn.KtOverride
	switch {
	case fn.Return != nil && fn.KtOverrideSuper == "after":
		return fmt.Errorf("#[kt.override(%q)] returns a value, so super cannot run after it; say super=before or super=never", method)
	case prev == nil:
		return nil
	case prev.Return != nil || fn.Return != nil:
		return fmt.Errorf("#[kt.override(%q)] returns a value, so one func overrides it; %s overrides it too", method, prev.Name)
	case prev.KtOverrideSuper != fn.KtOverrideSuper:
		return fmt.Errorf("#[kt.override(%q)] is super=%s here and super=%s on %s", method, superName(fn.KtOverrideSuper), superName(prev.KtOverrideSuper), prev.Name)
	}
	return nil
}

// superName is a Func.KtOverrideSuper as #[kt.override] writes it.
func superName(super string) string {
	if super == "" {
		return "before"
	}
	return super
}
