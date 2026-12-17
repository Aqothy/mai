package check

import (
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

// TestMain collects garbage less often. The checker's live heap is small and it allocates
// fast, so at the default a collection stops every parallel case every few milliseconds,
// and on macOS those stops spin in usleep. At GOMAXPROCS=5 the package takes 47 s instead
// of 85 s, and peaks at 800 MB.
func TestMain(m *testing.M) {
	debug.SetGCPercent(400)
	// Near the cap the collector works harder instead of letting garbage count toward it.
	debug.SetMemoryLimit(int64(MaxHeap))
	os.Exit(m.Run())
}

// The guards hold: a heap cap stops a run, and so does a path past MaxPath, with the journal
// on.
func TestGuards(t *testing.T) {
	old := MaxHeap
	MaxHeap = 1
	r := Run(CaseByName("v2-crash-exactly-once"))
	MaxHeap = old
	if !strings.Contains(r.Violation, "heap over") {
		t.Fatalf("heap cap didn't stop the run: %s", r)
	}
	oldPath := MaxPath
	MaxPath = 20
	c := CaseByName("v2-crash-exactly-once")
	c.Journal = true
	r = Run(c)
	MaxPath = oldPath
	if !strings.Contains(r.Violation, "a path longer than 20 steps") || len(r.Journal) == 0 {
		t.Fatalf("path cap didn't stop the run with its journal: %s", r)
	}
}

// Cases share no state, so they run in parallel, up to -parallel (GOMAXPROCS) at once.
func TestModel(t *testing.T) {
	for _, tc := range Cases {
		t.Run(tc.Cfg.Name, func(t *testing.T) {
			t.Parallel()
			r := Run(tc.Cfg)
			t.Logf("%s: %s", tc.Cfg.Name, r)
			switch {
			case tc.Want == "" && r.Violation != "":
				t.Fatalf("unexpected violation")
			case tc.Want != "" && !strings.Contains(r.Violation, tc.Want):
				t.Fatalf("expected a violation containing %q", tc.Want)
			}
		})
	}
}
