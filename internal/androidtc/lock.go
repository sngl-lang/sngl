package androidtc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// LockName is the file, beside a program, pinning the Maven libraries its
// android build reaches beyond a combo's own: what `sngl tool android-libs`
// resolved their coordinates to. It is committed, as libs_gen.go is, so a
// build downloads exactly these and resolves nothing.
const LockName = "android-libs.lock"

// Lock is the lock file: for each combo, the coordinates the program asked
// for and what they add to the combo's libraries.
type Lock struct {
	Version int                    `json:"version"`
	Combos  map[string]LockedCombo `json:"combos"`
}

// LockedCombo is one combo's entry. Roots are the coordinates resolved,
// sorted; Libs is what resolving them beside the combo's roots has beyond
// the combo's table: a library it lacks, or one of its own at the higher
// version a root needs, which stands in for the table's.
type LockedCombo struct {
	Roots []string `json:"roots"`
	Libs  []Lib    `json:"libs"`
}

// ReadLock reads the lock in dir. No file is a lock pinning nothing.
func ReadLock(dir string) (Lock, error) {
	data, err := os.ReadFile(filepath.Join(dir, LockName))
	if errors.Is(err, fs.ErrNotExist) {
		return Lock{}, nil
	}
	if err != nil {
		return Lock{}, err
	}
	var l Lock
	if err := json.Unmarshal(data, &l); err != nil {
		return Lock{}, fmt.Errorf("%s: %w", LockName, err)
	}
	return l, nil
}

// Write writes the lock in dir: indented, its combos by name, so the same
// lock is the same bytes.
func (l Lock) Write(dir string) error {
	l.Version = 1
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, LockName), append(data, '\n'), 0o644)
}

// Libs is what the lock pins for combo when the program reaches roots, and an
// error where it pins another set: a root it lacks, or one the program no
// longer reaches, either of which a resolve would answer differently.
func (l Lock) Libs(combo string, roots []string) ([]Lib, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	locked := l.Combos[combo]
	for _, r := range roots {
		if !slices.Contains(locked.Roots, r) {
			return nil, fmt.Errorf("%s does not pin %s for the %s toolchain; run sngl tool android-libs", LockName, r, combo)
		}
	}
	for _, r := range locked.Roots {
		if !slices.Contains(roots, r) {
			return nil, fmt.Errorf("%s pins %s for the %s toolchain, which the program no longer reaches; run sngl tool android-libs", LockName, r, combo)
		}
	}
	return locked.Libs, nil
}
