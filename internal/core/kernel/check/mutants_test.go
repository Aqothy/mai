//go:build mutants

package check

import (
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
)

// Each seeded bug must be caught. A checker that passes everything proves nothing.
// k.Mutation is global, so mutants run one at a time, and no top-level test is parallel.
func TestMutations(t *testing.T) {
	defer func() { k.Mutation = "" }()
	for _, m := range Mutants {
		t.Run(m.Mutation, func(t *testing.T) {
			k.Mutation = m.Mutation
			r := Run(CaseByName(m.Config))
			k.Mutation = ""
			if r.Violation == "" {
				t.Fatalf("mutation %q survived %s (%d states)", m.Mutation, m.Config, r.States)
			}
			t.Logf("caught by %s after %d states: %s (trace %d steps)", m.Config, r.States, r.Violation, len(r.Trace))
		})
	}
}
