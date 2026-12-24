package optimize

import (
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// Finish makes a lowered and optimized package ready for a generator. Every
// way of building a program runs it, a test's and a snapshot's included, so
// that what is tested or drawn is what is generated.
func Finish(pkg *ir.Package, cfg *Config, feats lower.Features, opts lower.Options) error {
	if lower.SettleTemps(pkg) {
		lower.SpliceCalledLambdas(pkg)
	}
	if err := lower.DropUnreadLocals(pkg, feats); err != nil {
		return err
	}
	dropped := lower.DropEmptyFuncs(pkg)
	if err := Shake(pkg, cfg); err != nil {
		return err
	}
	lower.ShareCopyKeys(pkg)
	lower.ShareUpdates(pkg, feats, opts)
	lower.ShareLiterals(pkg, feats, opts)
	lower.SettleNames(pkg, feats, opts)
	copied := lower.SnapshotOffloadedReads(pkg, feats)
	if dropped || copied {
		if err := lower.DropUnreadLocals(pkg, feats); err != nil {
			return err
		}
	}
	// A backend follows references by hand, so every body the build names is
	// its own before one starts.
	ir.ResolveLists(pkg)
	lower.DropUnreadLoopNames(pkg)
	return nil
}
