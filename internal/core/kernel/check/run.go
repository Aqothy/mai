package check

import (
	"fmt"
	"os"
	"runtime/metrics"
	"strconv"
	"strings"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Guards that keep a run from taking the machine. A seeded bug that loops without repeating a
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
	type frame struct {
		key   [16]byte
		label string
		node  *Node
		succ  []Edge
		next  int
	}
	const (
		onPath = 1
		done   = 2
	)
	color := map[[16]byte]uint8{}
	var res Result
	trace := func(stack []frame, extra string) []string {
		var out []string
		for _, f := range stack[1:] {
			out = append(out, f.label)
		}
		if extra != "" {
			out = append(out, extra)
		}
		return out
	}

	root := Initial(&c)
	stack := []frame{{key: root.key(), node: root}}
	color[stack[0].key] = onPath
	stack[0].succ = Successors(&c, root)
	res.States = 1
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.next == len(top.succ) {
			if len(top.succ) == 0 {
				res.Terminal++
				if err := goals(&c, top.node); err != nil {
					res.Violation = err.Error()
					res.Trace = trace(stack, "")
					res.Journal = top.node.Segs
					return res
				}
			}
			color[top.key] = done
			stack = stack[:len(stack)-1]
			continue
		}
		e := top.succ[top.next]
		top.next++
		if e.Err != nil {
			res.Violation = e.Err.Error()
			res.Trace = trace(stack, e.Label)
			res.Journal = e.Next.Segs
			return res
		}
		key := e.Next.key()
		switch color[key] {
		case onPath:
			res.Violation = "cycle: a path can repeat a state forever"
			res.Trace = trace(stack, e.Label)
			res.Journal = e.Next.Segs
			return res
		case done:
			continue
		}
		color[key] = onPath
		res.States++
		if res.States > c.MaxStates {
			res.Violation = "state bound exceeded"
			return res
		}
		if len(stack) >= MaxPath {
			res.Violation = fmt.Sprintf("a path longer than %d steps: something repeats without bound", MaxPath)
			res.Trace = trace(stack, e.Label)
			res.Journal = e.Next.Segs
			return res
		}
		if res.States&(1<<10-1) == 0 && heapOver() {
			res.Violation = fmt.Sprintf("heap over %d GiB: stopped before it takes the machine", MaxHeap>>30)
			return res
		}
		stack = append(stack, frame{key: key, label: e.Label, node: e.Next, succ: Successors(&c, e.Next)})
		res.MaxDepth = max(res.MaxDepth, len(stack))
	}
	return res
}

// Walk runs seeded random walks to a terminal state, at scopes too large to exhaust.
// It checks the invariants on every step and the goals at every terminal state.
func Walk(c Config, seed uint64, walks, maxDepth int) Result {
	var res Result
	rng := seed | 1
	next := func(n int) int {
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		return int(rng % uint64(n))
	}
	for w := 0; w < walks; w++ {
		n := Initial(&c)
		var trace []string
		for depth := 0; ; depth++ {
			if depth&(1<<10-1) == 0 && heapOver() {
				res.Violation = fmt.Sprintf("heap over %d GiB: stopped before it takes the machine", MaxHeap>>30)
				return res
			}
			if depth > maxDepth {
				res.Violation = "walk did not terminate"
				res.Trace = trace
				return res
			}
			succ := Successors(&c, n)
			res.States++
			if len(succ) == 0 {
				res.Terminal++
				if err := goals(&c, n); err != nil {
					res.Violation = fmt.Sprintf("walk %d (seed %d): %v", w, seed, err)
					res.Trace = trace
					return res
				}
				res.MaxDepth = max(res.MaxDepth, depth)
				break
			}
			e := succ[next(len(succ))]
			trace = append(trace, e.Label)
			if e.Err != nil {
				res.Violation = fmt.Sprintf("walk %d (seed %d): %v", w, seed, e.Err)
				res.Trace = trace
				return res
			}
			n = e.Next
		}
	}
	return res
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

func findTurn(s *k.State, id model.TurnID) *model.Turn {
	for i := range s.Turns {
		if s.Turns[i].ID == id {
			return &s.Turns[i]
		}
	}
	return nil
}

func cmdInput(c Cmd, seq int) model.Input {
	to := c.To
	if to == 0 {
		to = model.ParticipantID(c.Thread)
	}
	in := model.Input{Kind: model.ICommand, Client: 0, Seq: seq, Cmd: c.Kind, Thread: c.Thread, Part: to, Delivery: c.Delivery,
		Steer: c.Steer, Tree: c.Tree, Force: c.Force, Archive: c.Archive, Fields: model.FieldArchive,
		Request: c.Request, Text: c.Text, Turn: c.Turn}
	switch {
	case c.Kind == model.CConfig:
		id, v, _ := strings.Cut(c.Text, "=")
		in.Text, in.Settings = "", []model.Setting{{ID: id, Value: v}}
	case c.Kind == model.CUpdate && c.Text != "":
		in.Fields = model.FieldTitle
	}
	return in
}

func cmdName(c Cmd) string {
	if c.Kind == model.CAnswer {
		return fmt.Sprintf("answer(r%d)", c.Request)
	}
	if c.Kind == model.CFork {
		return fmt.Sprintf("fork(turn %d into t%d, d%d)", c.Turn, c.Thread, c.Delivery)
	}
	if c.Kind == model.CImport {
		return fmt.Sprintf("import(t%d)", c.Thread)
	}
	if c.Kind == model.CConfig {
		return fmt.Sprintf("config(p%d, %s)", c.To, c.Text)
	}
	name := [...]string{"send", "stop", "sendNow", "cancel", "rebuild", "spawn", "archive", "create", "delete"}[c.Kind]
	switch {
	case c.Kind == model.CSend && c.Steer:
		name = "steer"
	case c.Kind == model.CStop && c.Tree && c.Force:
		name = "forceAll"
	case c.Kind == model.CStop && c.Tree:
		name = "stopAll"
	case c.Kind == model.CStop && c.Force:
		name = "force"
	case c.Kind == model.CUpdate && c.Text != "":
		name = "rename"
	}
	if c.Kind == model.CSend {
		return name + fmt.Sprintf("(t%d,p%d,d%d)", c.Thread, c.To, c.Delivery)
	}
	return name + fmt.Sprintf("(t%d,d%d)", c.Thread, c.Delivery)
}

func effectName(e model.Effect) string {
	name := e.Kind.String()
	if e.Kind == model.ERelease {
		name += [...]string{"", "(idle)", "(pressure)", "(stale)", "(warm)"}[e.Why]
	}
	if e.Steer {
		name += "(steer)"
	}
	return fmt.Sprintf("%s#%d(slot %d gen %d p%d d%d turn %d)", name, e.ID, e.Slot, e.Gen, e.Part, e.Delivery, e.Turn)
}

func inputName(in model.Input) string {
	switch in.Kind {
	case model.ICommand:
		return fmt.Sprintf("seq %d %s", in.Seq, cmdName(Cmd{Kind: in.Cmd, Thread: in.Thread, To: in.Part, Delivery: in.Delivery,
			Steer: in.Steer, Tree: in.Tree, Force: in.Force, Archive: in.Archive, Request: in.Request, Text: settingsText(in)}))
	case model.IEvent:
		ev := [...]string{"Opened", "Accepted", "Rejected", "TurnStarted", "TurnEnded", "Done", "Failed", "Probed",
			"TaskStarted", "TaskEnded", "Item", "Append", "Request", "RequestClosed", "Config", "Title"}[in.Ev]
		extra := ""
		switch {
		case in.Ev == model.EvProbed:
			extra = fmt.Sprintf(" taken %v finished %v", in.Probe == model.ProbeTaken, in.Finished)
		case in.Stale:
			extra = " stale"
		}
		return fmt.Sprintf("%s(effect %d p%d d%d turn %d gen %d%s)", ev, in.Effect, in.Part, in.Delivery, in.Turn, in.Gen, extra)
	case model.IProcStarted:
		return fmt.Sprintf("ProcStarted(slot %d gen %d)", in.Slot, in.Gen)
	case model.IProcExited:
		return fmt.Sprintf("ProcExited(slot %d gen %d)", in.Slot, in.Gen)
	case model.IAgent:
		return fmt.Sprintf("Spawn(p%d key %d gen %d)", in.Part, in.Key, in.Gen)
	case model.IRecovered:
		return "Recovered"
	case model.ITick:
		return "Tick"
	case model.IPressure:
		return "Pressure"
	case model.IView:
		return fmt.Sprintf("View(t%d open %v)", in.Thread, in.Open)
	}
	return "?"
}

// settingsText names a settings change as the world's Cmd writes it.
func settingsText(in model.Input) string {
	if in.Cmd == model.CConfig && len(in.Settings) == 1 {
		return in.Settings[0].ID + "=" + in.Settings[0].Value
	}
	return in.Text
}
