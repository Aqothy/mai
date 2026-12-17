//go:build !mutants

package kernel

// mut reports whether a seeded bug is on. Without the mutants tag none is, and every branch
// it guards compiles away.
func mut(string) bool { return false }
