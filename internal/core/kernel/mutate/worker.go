package main

import "github.com/Aqothy/maiD/internal/core/kernel/check"

// withMutant does a task with its mutant switched on. switchSource, which joins this program to
// the mutated kernel, sets it: without, there are no mutants to run.
var withMutant func(check.Task) check.Answer

const switchSource = `package main

import (
	"slices"

	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
)

func init() {
	withMutant = func(t check.Task) check.Answer {
		kernel.Mutant, kernel.Passed = t.Mutant, 0
		a := t.Do()
		if t.Mutant == 0 {
			a.Differs = slices.Clone(kernel.Differs[:])
			clear(kernel.Differs[:])
		}
		return a
	}
}
`
