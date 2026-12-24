package fyne

import (
	"testing"

	"duckfam.us/sngl/codegen"
)

func TestPlacingCapabilitiesMatchTheTranslator(t *testing.T) {
	caps := codegen.CapsOrNone("go", "fyne")
	if _, ok := any((*fyneTranslator)(nil)).(codegen.ChildInserter); caps.InsertBefore != ok {
		t.Errorf("insertBefore is %v but fyneTranslator implementing codegen.ChildInserter is %v", caps.InsertBefore, ok)
	}
	if _, ok := any((*fyneTranslator)(nil)).(codegen.SlotPlacer); caps.PlaceSlot != ok {
		t.Errorf("placeSlot is %v but fyneTranslator implementing codegen.SlotPlacer is %v", caps.PlaceSlot, ok)
	}
}
