//go:build race || asan || msan

package build_test

// A sanitizer allocates for the program it watches, and the race detector
// empties a sync.Pool at random, so what a compile allocates under one is not
// what the budget records (TestAllocBudget).
const allocBudgetSanitized = true
