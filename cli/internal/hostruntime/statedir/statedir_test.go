package statedir

// setBaseForTest points Base() and RunDir() at temporary directories and returns a restore function.
// It is the test-only form of the deleted exported SetBaseForTest: only this package's tests need it,
// and they keep the exact base/run paths some layouts (a linked parent, a nonexistent root) require.
func setBaseForTest(base, run string) (restore func()) {
	oldBase, oldRun := baseOverride, runOverride
	baseOverride, runOverride = base, run
	return func() { baseOverride, runOverride = oldBase, oldRun }
}
