//go:build mutants

package journal

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
	"github.com/Aqothy/maiD/internal/core/model"
)

// TestReproduceSeededBugs runs the checker on each seeded bug with the journal on. It takes
// the journal of the violating path through the file format, then replays it with only
// what a daemon has. Where the replay catches the bug, the journal is minimized. The minimal
// journal must still fail with the bug and pass without it, so it isolates the bug.
func TestReproduceSeededBugs(t *testing.T) {
	defer func() { k.Mutation = "" }()
	var rows []string
	caught, reports := 0, 0
	for _, m := range check.Mutants {
		cfg := check.CaseByName(m.Config)
		cfg.Journal = true
		k.Mutation = m.Mutation
		res := check.Run(cfg)
		if res.Violation == "" {
			t.Fatalf("%s: the checker didn't find it", m.Mutation)
		}
		recorded := fromChecker(res.Journal)
		file := Encode(recorded)
		segs, err := Decode(file)
		if err != nil || !reflect.DeepEqual(segs, Redact(recorded)) {
			t.Fatalf("%s: the journal didn't survive its file format: %v", m.Mutation, err)
		}
		if !reflect.DeepEqual(Fingerprints(segs), Fingerprints(segs)) {
			t.Fatalf("%s: two replays disagree: the kernel isn't deterministic", m.Mutation)
		}
		how := ""
		v := Replay(segs, kernelChecks())
		newCheck := kernelChecks
		if v == nil {
			if v = Replay(segs, symptom()); v != nil {
				how, newCheck = " (with the reported symptom)", symptom
			}
		}
		if v == nil {
			rows = append(rows, fmt.Sprintf("| `%s` | %d | %d B | not from the journal alone: %s |",
				m.Mutation, inputs(segs), len(file), res.Violation))
			continue
		}
		caught++
		if how == "" && reported(t, m.Mutation, segs) {
			reports++
		}
		min := Minimize(segs, newCheck)
		if Replay(min, newCheck()) == nil {
			t.Fatalf("%s: the minimized journal no longer fails", m.Mutation)
		}
		k.Mutation = ""
		if w := Replay(min, newCheck()); w != nil {
			t.Fatalf("%s: the minimized journal fails without the bug too: %v", m.Mutation, w)
		}
		rows = append(rows, fmt.Sprintf("| `%s` | %d | %d B | %s%s; minimal: %d inputs |",
			m.Mutation, inputs(segs), len(file), v, how, inputs(min)))
	}
	k.Mutation = ""
	if reports == 0 {
		t.Fatal("no seeded bug wrote a bug report")
	}
	t.Logf("replayed from the journal: %d of %d seeded bugs, %d from the bug report a freeze writes\n| bug | inputs | file | replay |\n|---|---|---|---|\n%s",
		caught, len(check.Mutants), reports, strings.Join(rows, "\n"))
}

// symptom is what a maintainer writes from a bug report ("my message reached the agent
// twice"), in terms of the journal's inputs: the provider's own reports of what it took.
func symptom() Check {
	base := kernelChecks()
	taken := map[model.DeliveryID]int{}
	return func(s *k.State, in model.Input, b model.Batch) error {
		if err := base(s, in, b); err != nil {
			return err
		}
		if in.Kind == model.IEvent && in.Ev == model.EvAccepted && in.Delivery > 0 {
			taken[in.Delivery]++
			if taken[in.Delivery] > 1+s.Deliveries[in.Delivery].Resends {
				return fmt.Errorf("d%d taken %d times", in.Delivery, taken[in.Delivery])
			}
		}
		return nil
	}
}

func inputs(segs []Segment) int {
	n := 0
	for _, s := range segs {
		n += len(s.Inputs)
	}
	return n
}

// reported runs the journal as the daemon does, each step contained by its self-checks, and
// checks that the bug report the first failure writes replays to that failure, at its last
// input. It reports whether a step failed.
func reported(t *testing.T, bug string, segs []Segment) bool {
	t.Helper()
	for si, seg := range segs {
		s := seg.Snapshot.Clone()
		for i, in := range seg.Inputs {
			fb, err := s.Contained(in, (*k.State).Asserts)
			if err == nil {
				continue
			}
			r := Report{Check: err.Error(), Journal: append(slices.Clone(segs[:si]), Segment{seg.Snapshot, seg.Inputs[:i+1]})}
			for _, c := range fb.Changes {
				if c.Row == model.RowThread && s.Threads[c.Key].Hold == model.HoldFrozen {
					r.Frozen = append(r.Frozen, model.ThreadID(c.Key))
				}
			}
			got, derr := DecodeReport(r.Encode())
			v := Replay(got.Journal, func(s *k.State, _ model.Input, b model.Batch) error { return s.Asserts(b) })
			last := got.Journal[len(got.Journal)-1]
			if derr != nil || got.Check != r.Check || v == nil || v.Segment != len(got.Journal)-1 || v.Step != len(last.Inputs)-1 {
				t.Fatalf("%s: the bug report (%v) doesn't replay to its failure %q at its last input: %v", bug, derr, r.Check, v)
			}
			return true
		}
	}
	return false
}
