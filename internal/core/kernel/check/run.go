package check

import (
	"fmt"
	"os"
	"reflect"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Guards that keep a run from taking the machine. A bug that loops without repeating a
// state (a counter that grows each time round) makes the state space infinite: depth-first
// search then follows one endless path, every frame on it keeps its successors, and with the
// journal on each holds the whole input history, so memory grows with the square of the depth.
// Real paths are under 200 steps, so a longer one is reported as the violation it is: an
// automatic loop with no bound, whatever rule causes it. The heap cap covers everything else,
// across every run in the process (cases run in parallel).
var MaxPath = 1000

// MaxHeap is the live heap, in bytes, at which every run stops; MAID_CHECK_HEAP_GB overrides it.
var MaxHeap = heapCap()

func heapCap() uint64 {
	if gb, err := strconv.ParseUint(os.Getenv("MAID_CHECK_HEAP_GB"), 10, 64); err == nil && gb > 0 {
		return gb << 30
	}
	return 6 << 30
}

func heapOver() bool {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64() > MaxHeap
}

type Result struct {
	States    int
	Terminal  int
	MaxDepth  int
	Violation string
	Trace     []string
	Journal   []Seg // Config.Journal: the runs that led to the violation
}

// Run explores every reachable state depth-first. A back edge to a state on the current
// path is a cycle, reported as a violation: the goals are then checked on every
// maximal path, because every maximal path is finite and ends in a terminal state.
func Run(c Config) Result {
	if c.MaxStates == 0 {
		c.MaxStates = 20_000_000
	}
	c.steps = map[stepKey]stepped{}
	type frame struct {
		key   uint64
		label label
		node  *Node
		succ  []func() Edge // not taken yet
	}
	var (
		res   Result
		stack []frame
		enc   = model.Enc{NoRevs: true}
		done  = map[uint64]bool{} // whether every path from a state seen was followed
	)
	fail := func(n *Node, l label, format string, args ...any) Result {
		res.Violation = fmt.Sprintf(format, args...)
		for _, f := range append(stack, frame{label: l})[1:] {
			if f.label.format != "" {
				res.Trace = append(res.Trace, f.label.String())
			}
		}
		res.Journal = n.Segs
		return res
	}
	next := Edge{Next: Initial(&c)}
	for {
		n := next.Next
		if next.Err != nil {
			return fail(n, next.Label, "%v", next.Err)
		}
		if n.commitsNext(&c) {
			next = n.edge(&c, label{next.Label.format + ", and commits", next.Label.args}, commit)
			if n = next.Next; next.Err != nil {
				return fail(n, next.Label, "%v", next.Err)
			}
		}
		key := n.key(&enc)
		over, seen := done[key]
		switch {
		case seen && !over:
			return fail(n, next.Label, "cycle: a path can repeat a state forever")
		case !seen:
			done[key] = false
			if res.States++; res.States > c.MaxStates {
				return fail(n, label{}, "state bound exceeded")
			}
			if len(stack) >= MaxPath {
				return fail(n, next.Label, "a path longer than %d steps: something repeats without bound", MaxPath)
			}
			if res.States&(1<<10-1) == 0 && heapOver() {
				return fail(n, label{}, "heap over %d GiB: stopped before it takes the machine", MaxHeap>>30)
			}
			succ := All(Successors(&c, n))
			stack = append(stack, frame{key, next.Label, n, succ})
			res.MaxDepth = max(res.MaxDepth, len(stack))
			if len(succ) == 0 {
				res.Terminal++
				if err := goals(&c, n); err != nil {
					return fail(n, label{}, "%v", err)
				}
			}
		}
		for len(stack) > 0 && len(stack[len(stack)-1].succ) == 0 {
			done[stack[len(stack)-1].key] = true
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			return res
		}
		top := &stack[len(stack)-1]
		next = top.succ[0]()
		top.succ[0], top.succ = nil, top.succ[1:]
	}
}

// Walk takes one path to its end, pick choosing among the moves at each state, for configs too
// large to exhaust. It checks the invariants at every step and the goals at the end.
func Walk(c Config, pick func(n int) int) Result {
	c.steps = nil // a path rarely meets a step twice
	var res Result
	var path []label
	n := Initial(&c)
	live := n.K.Clone()
	n.Live = &live
	fail := func(err error) Result {
		res.Violation = err.Error()
		for _, l := range path {
			res.Trace = append(res.Trace, l.String())
		}
		return res
	}
	for {
		succ := Successors(&c, n)
		if len(succ) == 0 {
			res.Terminal++
			if err := goals(&c, n); err != nil {
				return fail(err)
			}
			return res
		}
		if late, goes := split(succ); len(late) > 0 && len(goes) > 0 {
			if succ = goes; pick(1+c.Patience) == 0 {
				succ = late
			}
		}
		g := succ[pick(len(succ))].Moves
		e := g[pick(len(g))]()
		path = append(path, e.Label)
		res.States++
		if e.Err != nil {
			return fail(e.Err)
		}
		if res.States > MaxPath {
			return fail(fmt.Errorf("a path longer than %d steps", MaxPath))
		}
		n = e.Next
	}
}

// split parts the moves that can wait from the rest.
func split(gs []Group) (late, goes []Group) {
	for _, g := range gs {
		if g.Late {
			late = append(late, g)
		} else {
			goes = append(goes, g)
		}
	}
	return late, goes
}

func (r Result) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "states=%d terminal=%d maxDepth=%d", r.States, r.Terminal, r.MaxDepth)
	if r.Violation != "" {
		fmt.Fprintf(&b, "\nVIOLATION: %s\n", r.Violation)
		for i, l := range r.Trace {
			fmt.Fprintf(&b, "  %2d. %s\n", i+1, l)
		}
	}
	return b.String()
}

// label says what a transition does. Only a trace needs the words, so they are made then: an
// input or an effect, given by pointer, shows as its kind and every field that is set.
type label struct {
	format string
	args   []any
}

func labelf(format string, args ...any) label { return label{format, args} }

func (l label) String() string {
	args := slices.Clone(l.args)
	for i, a := range args {
		switch a := a.(type) {
		case *model.Input:
			args[i] = inputName(*a)
		case *model.Effect:
			args[i] = effectName(*a)
		}
	}
	return fmt.Sprintf(l.format, args...)
}

func inputName(in model.Input) string {
	kind := in.Kind.String()
	switch in.Kind {
	case model.ICommand:
		kind = in.Cmd.String()
	case model.IEvent:
		kind = in.Ev.String()
	}
	in.Kind, in.Cmd, in.Ev = 0, 0, 0
	return kind + fieldsOf(in)
}

func effectName(e model.Effect) string {
	kind := e.Kind.String()
	e.Kind = 0
	return kind + fieldsOf(e)
}

func fieldsOf(x any) string {
	var fields []string
	for f, v := range reflect.ValueOf(x).Fields() {
		if !v.IsZero() {
			fields = append(fields, fmt.Sprintf("%s:%v", f.Name, v))
		}
	}
	return "(" + strings.Join(fields, " ") + ")"
}
