//go:build mutants

package kernel

// Mutation seeds a known bug, so tests can show the checker catches it. It exists only in
// builds with the mutants tag: a production build has no test hooks,
// and mut is a constant false there.
var Mutation string

func mut(name string) bool { return Mutation == name }
