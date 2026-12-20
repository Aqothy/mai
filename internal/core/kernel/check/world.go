// Package check exhaustively explores the kernel together with a simulated world: a
// client that retries, a person who answers what the client shows, a provider that may hang
// (one turn, or the whole process at any instant), take a message and die, start turns or
// background tasks on its own, run turns outside maiD, a supervisor, a clock, memory
// pressure, a disk the kernel may run ahead of, and daemon crashes at any point. Every
// reachable state is checked against the invariants; every terminal state against the
// goals; and the state graph must be acyclic, which makes the goals hold on every path with
// no fairness assumption.
package check

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

type Cmd struct {
	Kind     model.CKind
	Thread   model.ThreadID
	To       model.ParticipantID // CSend's recipient; 0: the thread's first participant
	Delivery model.DeliveryID
	Steer    bool // CSend's mode
	Tree     bool // CStop: Stop all
	Force    bool // CStop: Force stop
	Archive  bool // CUpdate's archive
	Request  model.RequestID
	Turn     model.TurnID // CFork's turn
	Text     string       // CAnswer's answer, CConfig's settings
}

// SpawnCall is an agent's spawn tool call, made while its turn runs.
type SpawnCall struct {
	Caller model.ParticipantID
	Key    int
}

type Config struct {
	Name    string
	Threads int
	// Extra adds a participant to each thread listed, after the threads' first ones: thread
	// t's first participant is t, and Extra[i]'s is Threads+i.
	Extra      []model.ThreadID
	Spawns     []SpawnCall
	Deliveries int // client-made delivery IDs the script uses: 1..Deliveries
	Shared     bool
	Steer      bool // the agent takes a message into its running turn
	Script     []Cmd
	MaxPending int // kernel steps that may run ahead of the disk (group commit)

	// Persons: answers the person gives to what the client shows (send a held message now,
	// Continue a thread that waits for them), each a command the client sends in order.
	Crashes, ProcDeaths, Hangs, SelfTurns, Retries, Persons int
	// ProcHangs: a whole process stops answering at any instant (starting, opening,
	// taking a Prompt); OpenFails: EOpen returns EvFailed; Tasks: background tasks a turn
	// starts; Ticks, Pressures: clock ticks and memory-pressure reports from the edge;
	// Outside: a turn runs on an open session outside maiD (`claude --resume` in a terminal);
	// Views: a client starts or stops showing a thread.
	ProcHangs, OpenFails, Tasks, Ticks, Pressures, Outside, Views int
	// Items: item events a running turn emits: its message item, then text appended to it.
	// Requests: questions a running turn asks its person; it can't end until one is answered.
	// Configs: settings the person chooses for a participant, or an open session's agent
	// chooses itself.
	Items, Requests, Configs int
	// DiesOnOpen: the provider's process exits whenever a session opens on it (a broken
	// install, a bad flag), as often as it is started.
	DiesOnOpen bool

	NaturalEnd bool // a turn may end on its own; false = agents run until stopped
	// NoHistory: the agent can't show its history (ACP v1), so a cut can't be checked.
	NoHistory bool
	Fork      bool // the provider forks a session through a turn
	// NoResume: the provider can't reopen a session (ACP without session/load or
	// session/resume), so one that ends is gone. Claude Code and Codex reopen theirs.
	NoResume  bool
	IdleAfter int64 // kernel's idle release, in ticks/ms; 0 = off
	// The tree's ceilings, 0 = none: how deep spawns go, how many turns agents started may
	// run at once, and how many turns agents may start one after another without a person.
	MaxDepth, MaxRunning, HopLimit int
	WarmMax                        int    // kernel's warm set: quiet unshown sessions kept open; 0 = no bound
	ContinueWithin                 int64  // kernel's age limit for continuing a cut by itself, in ticks/ms; 0 = none
	Open                           []bool // threads a client shows
	CheckProgress                  bool   // every message the person didn't stop reaches a final state
	// ActBeforeCommit releases effects as soon as the kernel steps, before the commit.
	// It exists to show that commit-then-act is necessary.
	ActBeforeCommit bool
	MaxStates       int
	// Journal records every kernel input along each path, as the daemon's repro journal does,
	// so a violation comes with what is needed to replay it (internal/core/journal). Off by default:
	// it makes every node carry its history.
	Journal bool
}

// Seg is one daemon run as the repro journal holds it: the state the run started from (the
// recovered state, after a crash) and every input the kernel stepped, in order.
type Seg struct {
	Snapshot k.State
	Inputs   []model.Input
}

type budgets struct {
	Crashes, ProcDeaths, Hangs, SelfTurns, Retries, Persons       int
	ProcHangs, OpenFails, Tasks, Ticks, Pressures, Outside, Views int
	Items, Requests, Configs                                      int
}

// person is the checker's own record of what the person asked for and what they must
// decide, kept the way the kernel keeps its state: K follows the inputs the kernel takes, D
// is copied at each commit, and a daemon crash returns K to D. The kernel's holds and its
// automatic Continue are judged against it, and against the world's own record of each turn.
type person struct {
	Stop      []bool      // the person's Stop applies to the thread, until they next act on it
	ForcedGen []model.Gen // per participant
	// MustWait: since the person last acted on the thread, something happened that only
	// they can decide: a message didn't arrive or may not have, a cut couldn't be checked or
	// its check was cut, or work maiD had already continued was cut again.
	MustWait   []bool
	OpenFailed []bool // opening the session failed, or its process ended first
	// AutoPending, per participant: maiD continued its work by itself, and no turn has ended
	// since nor has the person acted.
	AutoPending []bool
	// CutWork, per participant: a cut left its work unfinished, by the agent's own record,
	// since the person last acted on the thread, and the person neither stopped nor ended it.
	CutWork  []bool
	CutAt    []int64 // per participant: the thread's last activity before its latest cut
	StopHeld []bool  // per delivery: queued when its person pressed Stop; only send now sends it
	Archived []bool
	// Hops per delivery: how many turns agents started one after another, since a person's
	// message, lead to the turn it would start.
	Hops []int
	// Waived, per participant: a cut turn the person left unfinished by acting on its thread.
	Waived  []model.TurnID
	Opening []bool  // per participant: its fork or import, which the provider can do, is to open its session
	Want    []wants // per participant
}

func (p person) clone() person {
	return person{
		append([]bool(nil), p.Stop...),
		append([]model.Gen(nil), p.ForcedGen...),
		append([]bool(nil), p.MustWait...),
		append([]bool(nil), p.OpenFailed...),
		append([]bool(nil), p.AutoPending...),
		append([]bool(nil), p.CutWork...),
		append([]int64(nil), p.CutAt...),
		append([]bool(nil), p.StopHeld...),
		append([]bool(nil), p.Archived...),
		append([]int(nil), p.Hops...),
		append([]model.TurnID(nil), p.Waived...),
		append([]bool(nil), p.Opening...),
		append([]wants(nil), p.Want...),
	}
}

// proceed records a person's go-ahead on t: a message, or a message sent now.
func (p person) proceed(s *k.State, t model.ThreadID) {
	p.Stop[t], p.MustWait[t], p.OpenFailed[t], p.Archived[t] = false, false, false, false
	for _, q := range s.Threads[t].Parts {
		p.AutoPending[q], p.CutWork[q] = false, false
	}
}

type wproc struct {
	Gen   model.Gen
	Alive bool
	Hung  bool // answers nothing; only a kill ends it
}

type wsess struct {
	Open  bool
	Turn  model.TurnID
	Hung  bool // this turn ignores interrupt
	Self  bool // the provider started this turn by itself
	Tasks int  // background tasks running
	Stale bool // a turn ran on this session outside maiD since it opened
	Told  bool // the kernel took a stale rejection from this session
	// ByAgent: an agent's brief or reply started this turn, so it counts toward the tree's
	// MaxRunning.
	ByAgent bool
	Item    model.ItemID // this turn's message item, once it has one
	Task    model.ItemID // the running background task's item
	Req     model.RequestID
	// Interrupted: an interrupt came while the turn waited on its request; it ends once the
	// request is answered.
	Interrupted bool
	Settings    []model.Setting // what the session has
	// Fresh: the provider couldn't fork this participant's source, so the session that opens
	// next is new, without what a fork maiD lost in a crash was given.
	Fresh bool
	// Lost: the session ended on a provider that can't reopen one, so the next one is empty.
	Lost bool
}

// settingIDs are the settings the world's people and agents change: two, so a change to one
// is seen to leave the other alone.
var settingIDs = [2]string{"model", "mode"}

// A value the person chooses that starts with "r" is one the agent refuses (a model the
// account can't use); a refused value at open leaves the session on its default.
const defaultSetting = "d"

// want is what one of a participant's settings should end as: the person's latest choice, or
// the agent's own change made after that choice reached the session, or what the session
// kept when it refused the choice.
type want struct {
	Value   string
	Pending bool // the person's choice hasn't been answered by a session yet
}

type wants [2]want

func setting(ss []model.Setting, id string) (string, bool) {
	i := slices.IndexFunc(ss, func(s model.Setting) bool { return s.ID == id })
	if i < 0 {
		return "", false
	}
	return ss[i].Value, true
}

func settingIndex(id string) int { return slices.Index(settingIDs[:], id) }

// wrec is the agent's own record of a session's last turn (Claude Code's session file,
// Codex's rollout): it survives the process, and the check after a cut reads it.
type wrec struct {
	Turn  model.TurnID
	Done  bool
	Self  bool // the provider started it by itself
	Title string
}

type Node struct {
	K, D       k.State
	Pending    []model.Batch
	ToWorld    [][]model.Effect
	ToKernel   [][]model.Input // the adapter's ordered stream, per slot
	FromSup    [][]model.Input // the supervisor's process notices, per slot: a separate source
	FromClient []model.Input
	FromMCP    [][]model.Input // agents' tool calls, per caller slot
	SpawnLeft  []int
	WCtx       [][]model.TurnID // per participant: the thread's turns its provider was given, in order
	// WLost: per participant, the thread's log length when its provider last opened a session
	// after losing one (NoResume): its own turns before it are gone, and are handed over.
	WLost       []int
	ForcedGen   []model.Gen // per slot: the latest generation a committed Force stop named
	ReleasedGen []model.Gen // per slot (!Shared): generation whose ERelease already ended the process
	WProcs      []wproc
	WSess       []wsess
	WRec        []wrec
	WHops       []int // per thread: the hops of its latest turn
	CallHops    []int // per spawn key: the hops of the brief the call makes
	Taken       []int // per delivery: times the provider took it
	NextTurn    model.TurnID
	NextItem    model.ItemID
	NextReq     model.RequestID
	Responds    []int // per request: answers the provider got
	NextConfig  int
	NextChild   model.ThreadID // the thread ID the daemon gives the next spawn call
	Script      []Cmd
	Sent        int
	PersonMsgs  int // delivery IDs the person used for new messages, after the script's
	Acked       []int
	MaxResends  []int
	Probes      []int // checks the provider answered, per delivery
	PK, PD      person
	Left        budgets
	Violations  []string // found while the world acted
	Segs        []Seg    // Config.Journal only
	Journaled   int      // the last segment's inputs committed so far
}

func (n *Node) clone() *Node {
	c := *n
	c.K, c.D = n.K.Clone(), n.D.Clone()
	c.Pending = append([]model.Batch(nil), n.Pending...)
	c.ToWorld = cloneAll(n.ToWorld)
	c.ToKernel = cloneAll(n.ToKernel)
	c.FromSup = cloneAll(n.FromSup)
	c.FromClient = append([]model.Input(nil), n.FromClient...)
	c.FromMCP = cloneAll(n.FromMCP)
	c.SpawnLeft = append([]int(nil), n.SpawnLeft...)
	c.WCtx = cloneAll(n.WCtx)
	c.WLost = append([]int(nil), n.WLost...)
	c.ForcedGen = append([]model.Gen(nil), n.ForcedGen...)
	c.ReleasedGen = append([]model.Gen(nil), n.ReleasedGen...)
	c.WProcs = append([]wproc(nil), n.WProcs...)
	c.WSess = append([]wsess(nil), n.WSess...)
	c.WRec = append([]wrec(nil), n.WRec...)
	c.WHops = append([]int(nil), n.WHops...)
	c.CallHops = append([]int(nil), n.CallHops...)
	c.Taken = append([]int(nil), n.Taken...)
	c.Responds = append([]int(nil), n.Responds...)
	c.Script = append([]Cmd(nil), n.Script...)
	c.Acked = append([]int(nil), n.Acked...)
	c.MaxResends = append([]int(nil), n.MaxResends...)
	c.Probes = append([]int(nil), n.Probes...)
	c.PK, c.PD = n.PK.clone(), n.PD.clone()
	c.Violations = append([]string(nil), n.Violations...)
	c.Segs = append([]Seg(nil), n.Segs...)
	return &c
}

func cloneAll[T any](s [][]T) [][]T {
	out := make([][]T, len(s))
	for i := range s {
		out[i] = append([]T(nil), s[i]...)
	}
	return out
}

func (n *Node) key() [16]byte {
	e := model.Enc{NoRevs: true}
	n.K.Encode(&e)
	n.D.Encode(&e)
	e.I(len(n.Pending))
	for _, b := range n.Pending {
		e.Batch(b)
	}
	for _, q := range n.ToWorld {
		e.I(len(q))
		for _, x := range q {
			e.Effect(x)
		}
	}
	for _, qs := range [][][]model.Input{n.ToKernel, n.FromSup, {n.FromClient}, n.FromMCP} {
		for _, q := range qs {
			e.I(len(q))
			for _, in := range q {
				e.Input(in)
			}
		}
	}
	for _, l := range n.SpawnLeft {
		e.I(l)
	}
	for _, w := range n.WCtx {
		e.I(len(w))
		for _, id := range w {
			e.I(int(id))
		}
	}
	for _, l := range n.WLost {
		e.I(l)
	}
	for _, g := range n.ForcedGen {
		e.I(int(g))
	}
	for _, g := range n.ReleasedGen {
		e.I(int(g))
	}
	for _, p := range n.WProcs {
		e.I(int(p.Gen))
		e.Bool(p.Alive)
		e.Bool(p.Hung)
	}
	for _, s := range n.WSess {
		e.Bool(s.Open)
		e.I(int(s.Turn))
		e.Bool(s.Hung)
		e.Bool(s.Self)
		e.I(s.Tasks)
		e.Bool(s.Stale)
		e.Bool(s.Told)
		e.Bool(s.ByAgent)
		e.I(int(s.Item))
		e.I(int(s.Task))
		e.I(int(s.Req))
		e.Bool(s.Interrupted)
		e.Settings(s.Settings)
		e.Bool(s.Fresh)
		e.Bool(s.Lost)
	}
	e.I(n.NextConfig)
	e.I(int(n.NextChild))
	for _, r := range n.WRec {
		e.I(int(r.Turn))
		e.Bool(r.Done)
		e.Bool(r.Self)
		e.S(r.Title)
	}
	ints := func(xs []int) {
		e.I(len(xs))
		for _, x := range xs {
			e.I(x)
		}
	}
	ints(n.Taken)
	ints(n.Responds)
	ints(n.WHops)
	ints(n.CallHops)
	e.I(int(n.NextTurn))
	e.I(int(n.NextItem))
	e.I(int(n.NextReq))
	e.I(len(n.Script))
	for _, c := range n.Script {
		e.U(uint8(c.Kind))
		e.I(int(c.Thread))
		e.I(int(c.Delivery))
		e.Bool(c.Steer)
		e.Bool(c.Tree)
		e.Bool(c.Force)
		e.Bool(c.Archive)
		e.I(int(c.To))
		e.I(int(c.Request))
		e.S(c.Text)
	}
	e.I(n.Sent)
	e.I(n.PersonMsgs)
	ints(n.Acked)
	ints(n.MaxResends)
	ints(n.Probes)
	for _, p := range []person{n.PK, n.PD} {
		for _, bs := range [][]bool{p.Stop, p.MustWait, p.OpenFailed, p.AutoPending, p.CutWork, p.StopHeld, p.Archived, p.Opening} {
			e.I(len(bs))
			for _, b := range bs {
				e.Bool(b)
			}
		}
		for _, g := range p.ForcedGen {
			e.I(int(g))
		}
		e.I(len(p.CutAt))
		for _, x := range p.CutAt {
			e.I64(x)
		}
		ints(p.Hops)
		for _, w := range p.Waived {
			e.I(int(w))
		}
		e.I(len(p.Want))
		for _, ws := range p.Want {
			for _, w := range ws {
				e.S(w.Value)
				e.Bool(w.Pending)
			}
		}
	}
	l := n.Left
	for _, v := range []int{l.Crashes, l.ProcDeaths, l.Hangs, l.SelfTurns, l.Retries, l.Persons,
		l.ProcHangs, l.OpenFails, l.Tasks, l.Ticks, l.Pressures, l.Outside, l.Views, l.Items, l.Requests, l.Configs} {
		e.I(v)
	}
	sum := sha256.Sum256(e.B)
	var out [16]byte
	copy(out[:], sum[:16])
	return out
}

func (c *Config) slot(p model.ParticipantID) int {
	if c.Shared {
		return 0
	}
	return int(p)
}

// parts is the number of participants: one per thread, and the extra ones.
func (c *Config) parts() int { return c.Threads + len(c.Extra) }

func Initial(c *Config) *Node {
	s := k.New(c.Threads, c.Deliveries+c.Persons, 1, c.Shared)
	s.IdleAfter, s.WarmMax, s.ContinueWithin = c.IdleAfter, c.WarmMax, c.ContinueWithin
	s.MaxDepth, s.MaxRunning, s.HopLimit = c.MaxDepth, c.MaxRunning, c.HopLimit
	for t, open := range c.Open {
		s.Threads[t].Open = open
	}
	for _, t := range c.Extra {
		s.AddPart(t, 0)
	}
	slots := len(s.Procs)
	left := make([]int, len(c.Spawns))
	for i := range left {
		left[i] = 1
	}
	var segs []Seg
	if c.Journal {
		segs = []Seg{{Snapshot: s.Clone()}}
	}
	pk := person{
		make([]bool, c.Threads),
		make([]model.Gen, c.parts()),
		make([]bool, c.Threads),
		make([]bool, c.Threads),
		make([]bool, c.parts()),
		make([]bool, c.parts()),
		make([]int64, c.parts()),
		nil,
		make([]bool, c.Threads),
		nil,
		make([]model.TurnID, c.parts()),
		make([]bool, c.parts()),
		make([]wants, c.parts()),
	}
	return &Node{
		NextChild: model.ThreadID(c.Threads),
		PK:        pk, PD: pk.clone(),
		Segs:        segs,
		FromMCP:     make([][]model.Input, slots),
		SpawnLeft:   left,
		WCtx:        make([][]model.TurnID, c.parts()),
		WLost:       make([]int, c.parts()),
		ForcedGen:   make([]model.Gen, slots),
		ReleasedGen: make([]model.Gen, slots),
		K:           s, D: s.Clone(),
		ToWorld:    make([][]model.Effect, slots),
		ToKernel:   make([][]model.Input, slots),
		FromSup:    make([][]model.Input, slots),
		WProcs:     make([]wproc, slots),
		WSess:      make([]wsess, c.parts()),
		WRec:       make([]wrec, c.parts()),
		WHops:      make([]int, c.Threads),
		Taken:      make([]int, len(s.Deliveries)),
		Script:     append([]Cmd(nil), c.Script...),
		Acked:      make([]int, len(c.Script)+c.Persons+c.Configs+1),
		MaxResends: make([]int, len(s.Deliveries)),
		Left: budgets{c.Crashes, c.ProcDeaths, c.Hangs, c.SelfTurns, c.Retries, c.Persons,
			c.ProcHangs, c.OpenFails, c.Tasks, c.Ticks, c.Pressures, c.Outside, c.Views, c.Items, c.Requests, c.Configs},
	}
}

type Edge struct {
	Label string
	Next  *Node
	Err   error // an invariant broken by this transition
}

// Successors enumerates every action enabled in n.
func Successors(c *Config, n *Node) []Edge {
	var out []Edge
	add := func(label string, m *Node, err error) {
		if err == nil {
			err = invariants(c, m)
		}
		out = append(out, Edge{label, m, err})
	}

	// Client.
	if n.Sent < len(n.Script) {
		m := n.clone()
		m.FromClient = append(m.FromClient, cmdInput(m.Script[m.Sent], m.Sent+1))
		m.Sent++
		add(fmt.Sprintf("client sends seq %d %s", m.Sent, cmdName(m.Script[m.Sent-1])), m, nil)
	}
	if n.Left.Retries > 0 {
		for seq := 1; seq <= n.Sent; seq++ {
			m := n.clone()
			m.Left.Retries--
			m.FromClient = append(m.FromClient, cmdInput(m.Script[seq-1], seq))
			add(fmt.Sprintf("client resends seq %d", seq), m, nil)
		}
	}
	// The person answers what the client shows: they send a held message now, or Continue a
	// thread that waits for them (a message of their own, which goes first).
	if n.Left.Persons > 0 {
		for d := 1; d < len(n.D.Deliveries); d++ {
			if n.D.Deliveries[d].State == model.DHeld {
				m := n.clone()
				m.Left.Persons--
				m.Script = append(m.Script, Cmd{Kind: model.CSendNow, Delivery: model.DeliveryID(d)})
				add(fmt.Sprintf("person sends d%d now", d), m, nil)
			}
		}
		for r, rq := range n.D.Requests {
			if rq.Exists && rq.State == model.ReqOpen && rq.Answer == "" {
				m := n.clone()
				m.Left.Persons--
				m.Script = append(m.Script, Cmd{Kind: model.CAnswer, Request: model.RequestID(r), Text: "yes"})
				add(fmt.Sprintf("person answers request %d", r), m, nil)
			}
		}

		for t, th := range n.D.Threads {
			if th.Hold == model.HoldCut || th.Hold == model.HoldOpenFailed || th.Hold == model.HoldHops {
				// The person continues the participant whose work was cut, if one's was.
				to := th.Parts[0]
				for _, p := range th.Parts {
					if r := n.WRec[p]; r.Turn != 0 && !r.Done && n.WSess[p].Turn == 0 {
						to = p
					}
				}
				m := n.clone()
				m.Left.Persons--
				m.PersonMsgs++
				m.Script = append(m.Script, Cmd{Kind: model.CSend, Thread: model.ThreadID(t), To: to,
					Delivery: model.DeliveryID(c.Deliveries + m.PersonMsgs), Steer: true})
				add(fmt.Sprintf("person continues t%d", t), m, nil)
			}
		}
	}

	if n.Left.Configs > 0 {
		for p := range model.ParticipantID(c.parts()) {
			for _, id := range settingIDs {
				for _, v := range []string{"c", "r"} {
					m := n.clone()
					m.Left.Configs--
					m.NextConfig++
					v = fmt.Sprintf("%s%d", v, m.NextConfig)
					m.Script = append(m.Script, Cmd{Kind: model.CConfig, To: p, Text: id + "=" + v})
					add(fmt.Sprintf("person sets p%d's %s to %s", p, id, v), m, nil)
				}
			}
		}
	}

	// Agents call spawn while their turn runs; a retry repeats the call's key.
	for i, sc := range c.Spawns {
		if int(sc.Caller) >= len(n.WSess) {
			continue // a child not spawned yet
		}
		ws, s := n.WSess[sc.Caller], c.slot(sc.Caller)
		if ws.Turn == 0 || !n.WProcs[s].Alive {
			continue
		}
		retry := n.SpawnLeft[i] == 0
		if retry && n.Left.Retries == 0 {
			continue
		}
		m := n.clone()
		if retry {
			m.Left.Retries--
		} else {
			m.SpawnLeft[i]--
		}
		*at(&m.CallHops, sc.Key) = n.WHops[n.K.Parts[sc.Caller].Thread] + 1
		// The daemon gives every call a new thread ID, a retry too: the key is what makes it one.
		m.FromMCP[s] = append(m.FromMCP[s], model.Input{Kind: model.IAgent, Cmd: model.CSpawn, Part: sc.Caller,
			Key: sc.Key, Thread: m.NextChild, Slot: s, Gen: n.WProcs[s].Gen})
		m.NextChild++
		add(fmt.Sprintf("agent p%d calls spawn key %d (retry %v)", sc.Caller, sc.Key, retry), m, nil)
	}

	// Kernel steps.
	if len(n.Pending) < c.MaxPending {
		for s := range n.FromMCP {
			if len(n.FromMCP[s]) > 0 {
				m := n.clone()
				in := m.FromMCP[s][0]
				m.FromMCP[s] = m.FromMCP[s][1:]
				add(fmt.Sprintf("kernel takes agent spawn key %d from p%d", in.Key, in.Part), m, step(c, m, in))
			}
		}
		if len(n.FromClient) > 0 {
			m := n.clone()
			in := m.FromClient[0]
			m.FromClient = m.FromClient[1:]
			add("kernel takes command "+inputName(in), m, step(c, m, in))
		}
		for s := range n.ToKernel {
			if len(n.ToKernel[s]) > 0 {
				m := n.clone()
				in := m.ToKernel[s][0]
				m.ToKernel[s] = m.ToKernel[s][1:]
				add("kernel takes event "+inputName(in), m, step(c, m, in))
			}
			if len(n.FromSup[s]) > 0 {
				m := n.clone()
				in := m.FromSup[s][0]
				m.FromSup[s] = m.FromSup[s][1:]
				add("kernel takes supervisor "+inputName(in), m, step(c, m, in))
			}
		}
		if n.Left.Ticks > 0 {
			m := n.clone()
			m.Left.Ticks--
			add("clock ticks", m, step(c, m, model.Input{Kind: model.ITick}))
		}
		if n.Left.Pressures > 0 {
			m := n.clone()
			m.Left.Pressures--
			add("OS reports memory pressure", m, step(c, m, model.Input{Kind: model.IPressure}))
		}
		if n.Left.Views > 0 {
			for t, th := range n.D.Threads {
				if !th.Exists {
					continue
				}
				m := n.clone()
				m.Left.Views--
				in := model.Input{Kind: model.IView, Thread: model.ThreadID(t), Open: !th.Open}
				add("client "+inputName(in), m, step(c, m, in))
			}
		}
	}

	// Commit: the disk catches up, then the batches leave the process.
	if len(n.Pending) > 0 {
		m := n.clone()
		add("commit", m, commit(m))
	}

	// World: the adapter takes the next command of each process slot.
	for s := range n.ToWorld {
		if len(n.ToWorld[s]) == 0 {
			continue
		}
		e := n.ToWorld[s][0]
		m := n.clone()
		m.ToWorld[s] = m.ToWorld[s][1:]
		worldHandle(c, m, e, false)
		add("provider handles "+effectName(e), m, nil)
		if e.Kind == model.EOpen && n.Left.OpenFails > 0 {
			if wp := n.WProcs[s]; wp.Alive && !wp.Hung && wp.Gen == e.Gen {
				m := n.clone()
				m.ToWorld[s] = m.ToWorld[s][1:]
				m.Left.OpenFails--
				m.WSess[e.Part].Fresh = e.Origin.Kind == model.OriginFork
				m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvFailed, Effect: e.ID, Part: e.Part})
				add("provider fails "+effectName(e), m, nil)
			}
		}
		if e.Kind == model.EPrompt && n.Left.ProcDeaths > 0 && promptTakeable(n, e) {
			m := n.clone()
			m.ToWorld[s] = m.ToWorld[s][1:]
			m.Left.ProcDeaths--
			worldHandle(c, m, e, true)
			add("provider takes "+effectName(e)+" and dies before acknowledging", m, nil)
		}
	}
	for p := range n.WSess {
		ws := n.WSess[p]
		part := model.ParticipantID(p)
		s := c.slot(part)
		if n.WProcs[s].Hung {
			continue
		}
		if ws.Turn != 0 && ws.Tasks == 0 && n.Left.Tasks > 0 {
			m := n.clone()
			m.Left.Tasks--
			m.WSess[p].Tasks++
			m.NextItem++
			m.WSess[p].Task = m.NextItem
			m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvTaskStarted, Part: part, Item: m.NextItem, Turn: ws.Turn})
			add(fmt.Sprintf("turn %d starts a background task", ws.Turn), m, nil)
		}
		if ws.Tasks > 0 {
			m := n.clone()
			m.WSess[p].Tasks--
			m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvTaskEnded, Part: part, Item: ws.Task})
			add(fmt.Sprintf("a background task of p%d ends", p), m, nil)
		}
		if ws.Turn != 0 && n.Left.Items > 0 {
			m := n.clone()
			m.Left.Items--
			in := model.Input{Kind: model.IEvent, Ev: model.EvAppend, Part: part, Item: ws.Item, Text: "x"}
			if ws.Item == 0 {
				m.NextItem++
				m.WSess[p].Item = m.NextItem
				in = model.Input{Kind: model.IEvent, Ev: model.EvItem, Part: part, Item: m.NextItem, Turn: ws.Turn}
			}
			m.emit(s, in)
			add(fmt.Sprintf("turn %d streams item %d", ws.Turn, m.WSess[p].Item), m, nil)
		}
		if ws.Open && n.Left.Configs > 0 {
			// The agent changes one of its own settings, as Claude Code leaving plan mode does.
			for _, id := range settingIDs {
				m := n.clone()
				m.Left.Configs--
				m.NextConfig++
				st := model.Setting{ID: id, Value: fmt.Sprintf("a%d", m.NextConfig)}
				m.WSess[p].Settings = setSetting(m.WSess[p].Settings, st)
				m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvConfig, Part: part, Settings: []model.Setting{st}})
				add(fmt.Sprintf("p%d's agent sets its %s to %s", p, id, st.Value), m, nil)
			}
		}
		if ws.Turn != 0 && ws.Req == 0 && n.Left.Requests > 0 {
			m := n.clone()
			m.Left.Requests--
			m.NextReq++
			m.WSess[p].Req = m.NextReq
			m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvRequest, Part: part, Request: m.NextReq, Turn: ws.Turn})
			add(fmt.Sprintf("turn %d asks request %d", ws.Turn, m.NextReq), m, nil)
		}
		if ws.Turn != 0 && ws.Req == 0 && c.NaturalEnd && !ws.Hung {
			m := n.clone()
			m.endTurn(s, part)
			add(fmt.Sprintf("turn %d ends on its own", ws.Turn), m, nil)
		}
		if ws.Turn != 0 && !ws.Hung && n.Left.Hangs > 0 {
			m := n.clone()
			m.Left.Hangs--
			m.WSess[p].Hung = true
			add(fmt.Sprintf("turn %d hangs: it ignores interrupt", ws.Turn), m, nil)
		}
		if ws.Open && ws.Turn == 0 && n.Left.SelfTurns > 0 {
			m := n.clone()
			m.Left.SelfTurns--
			m.NextTurn++
			m.WSess[p].Turn, m.WSess[p].Self = m.NextTurn, true
			m.WRec[p].Turn, m.WRec[p].Done, m.WRec[p].Self = m.NextTurn, false, true
			m.emit(s, model.Input{Kind: model.IEvent, Ev: model.EvTurnStarted, Part: part, Turn: m.NextTurn})
			add(fmt.Sprintf("provider starts turn %d by itself", m.NextTurn), m, nil)
		}
		if ws.Open && ws.Turn == 0 && !ws.Stale && n.Left.Outside > 0 {
			// A turn runs on the session outside maiD and finishes; maiD learns of it only
			// when it next sends (the adapter's stale check) or opens the session.
			m := n.clone()
			m.Left.Outside--
			m.NextTurn++
			m.WSess[p].Stale = true
			m.WRec[p].Turn, m.WRec[p].Done, m.WRec[p].Self = m.NextTurn, true, false
			add(fmt.Sprintf("turn %d runs on p%d's session outside maiD", m.NextTurn, p), m, nil)
		}
	}
	for s, p := range n.WProcs {
		if p.Alive && !p.Hung && n.Left.ProcHangs > 0 {
			m := n.clone()
			m.Left.ProcHangs--
			m.WProcs[s].Hung = true
			add(fmt.Sprintf("process slot %d gen %d hangs: it answers nothing", s, p.Gen), m, nil)
		}
		if p.Alive && n.Left.ProcDeaths > 0 {
			m := n.clone()
			m.Left.ProcDeaths--
			m.die(c, s)
			m.emit(s, model.Input{Kind: model.IProcExited, Slot: s, Gen: p.Gen})
			add(fmt.Sprintf("process slot %d gen %d dies", s, p.Gen), m, nil)
		}
	}

	// Daemon crash: memory and everything not yet committed are gone; children die with
	// the daemon (supervisor containment); the client reconnects and learns lastSeq.
	if n.Left.Crashes > 0 {
		m := n.clone()
		m.Left.Crashes--
		m.K = m.D.Clone()
		m.PK = m.PD.clone()
		m.Pending = nil
		for s := range m.WProcs {
			m.die(c, s)
		}
		for s := range m.ToWorld {
			m.ToWorld[s] = nil
			m.ToKernel[s] = nil
			m.FromSup[s] = nil
			m.FromMCP[s] = nil
		}
		m.FromClient = nil
		m.Sent = m.D.Clients[0].LastSeq
		if c.Journal {
			// The daemon journals what it commits: the inputs since are lost with it.
			last := &m.Segs[len(m.Segs)-1]
			last.Inputs = last.Inputs[:m.Journaled:m.Journaled]
			m.Segs, m.Journaled = append(m.Segs, Seg{Snapshot: m.D.Clone()}), 0
		}
		add("daemon crashes and restarts", m, step(c, m, model.Input{Kind: model.IRecovered}))
	}
	return out
}

func step(c *Config, m *Node, in model.Input) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
		}
	}()
	if c.Journal {
		last := &m.Segs[len(m.Segs)-1]
		last.Inputs = append(last.Inputs[:len(last.Inputs):len(last.Inputs)], in)
	}
	pre := snapshot(&m.K, in)
	m.noteCuts(c, in)
	var before model.Enc
	m.K.Encode(&before)
	full := m.K.Clone()
	fb := full.StepAll(in)
	b := m.K.Step(in)
	var got, want, undone model.Enc
	m.K.Encode(&got)
	got.Batch(b)
	full.Encode(&want)
	want.Batch(fb)
	if !bytes.Equal(got.B, want.B) {
		return fmt.Errorf("reconciling the dirty set differs from reconciling everything after %s", inputName(in))
	}
	u := m.K.Undone()
	u.Encode(&undone)
	if !bytes.Equal(undone.B, before.B) {
		return fmt.Errorf("undoing %s doesn't restore the state before it", inputName(in))
	}
	if err := checkChanges(&u, &m.K, b); err != nil {
		return fmt.Errorf("after %s: %v", inputName(in), err)
	}
	if err := m.K.Asserts(b); err != nil {
		return err
	}
	if err := m.K.Invariants(); err != nil {
		return fmt.Errorf("the step's self-checks, over what it touched, missed: %v", err)
	}
	m.fit()
	if err := m.notePerson(c, in, b, pre); err != nil {
		return err
	}
	if in.Kind == model.IEvent && in.Ev == model.EvRejected && in.Stale {
		if ws := &m.WSess[in.Part]; ws.Open && ws.Stale {
			ws.Told = true
		}
	}
	m.Pending = append(m.Pending, b)
	if c.ActBeforeCommit {
		release(m, b)
		m.Pending[len(m.Pending)-1] = model.Batch{Replies: b.Replies}
	}
	return nil
}

// checkChanges checks that b's Changes name exactly the rows that differ between before and
// after, in collection and key order, with the revisions that follow before's.
func checkChanges(before, after *k.State, b model.Batch) error {
	var want []model.Change
	diffRows(&want, before.Rev, model.RowThread, before.Threads, after.Threads, (*model.Enc).Thread, func(th model.Thread) bool { return th.Exists || th.Deleted })
	for i, c := range want {
		if after.Threads[c.Key].Deleted {
			want[i].Op = model.OpDelete
		}
	}
	diffRows(&want, before.Rev, model.RowPart, before.Parts, after.Parts, (*model.Enc).Part, nil)
	diffRows(&want, before.Rev, model.RowDelivery, before.Deliveries, after.Deliveries, (*model.Enc).Delivery, func(d model.Delivery) bool { return d.State != model.DNone })
	diffRows(&want, before.Rev, model.RowTurn, before.Turns, after.Turns, (*model.Enc).Turn, nil)
	diffRows(&want, before.Rev, model.RowProc, before.Procs, after.Procs, (*model.Enc).Proc, nil)
	diffRows(&want, before.Rev, model.RowClient, before.Clients, after.Clients, (*model.Enc).Client, func(c model.Client) bool { return c.LastSeq != 0 || len(c.Results) > 0 })
	diffRows(&want, before.Rev, model.RowSpawn, before.Spawns, after.Spawns, (*model.Enc).Spawn, nil)
	diffItems(&want, before, after)
	diffRows(&want, before.Rev, model.RowRequest, before.Requests, after.Requests, (*model.Enc).Request, func(r model.Request) bool { return r.Exists })
	diffRows(&want, before.Rev, model.RowInstance, before.Instances, after.Instances, (*model.Enc).Instance, func(in model.Instance) bool { return in.Exists })
	for i, c := range want {
		if c.Row == model.RowInstance && !after.Instances[c.Key].Exists {
			want[i].Op = model.OpDelete
		}
	}
	diffRows(&want, before.Rev, model.RowProject, before.Projects, after.Projects, (*model.Enc).Project, func(p model.Project) bool { return p.Exists })
	for i, c := range want {
		if c.Row == model.RowProject && !after.Projects[c.Key].Exists {
			want[i].Op = model.OpDelete
		}
	}
	if !slices.Equal(want, b.Changes) || b.Rev != before.Rev+model.Rev(len(want)) || after.Rev != b.Rev {
		return fmt.Errorf("changes %v (rev %d), but the rows that changed are %v", b.Changes, b.Rev, want)
	}
	return nil
}

// diffItems expects a put for each item that is new or whose fields changed, and an append
// from its old length for each whose text grew.
func diffItems(want *[]model.Change, before, after *k.State) {
	for i, it := range after.Items {
		var pre model.Item
		if i < len(before.Items) {
			pre = before.Items[i]
		}
		pre.Segs, pre.Len, pre.Rev, pre.MetaRev = it.Segs, it.Len, it.Rev, it.MetaRev
		var x, y model.Enc
		x.Item(pre)
		y.Item(it)
		if !bytes.Equal(x.B, y.B) {
			*want = append(*want, model.Change{Rev: before.Rev + model.Rev(len(*want)+1), Row: model.RowItem, Key: i})
		}
		if i < len(before.Items) && it.Len > before.Items[i].Len {
			var delta string
			if added := it.Segs[min(len(before.Items[i].Segs), len(it.Segs)):]; len(added) == 1 {
				delta = added[0]
			} else if len(added) > 1 {
				delta = strings.Join(added, "")
			}
			*want = append(*want, model.Change{Rev: before.Rev + model.Rev(len(*want)+1), Row: model.RowItem, Key: i,
				Op: model.OpAppend, Offset: before.Items[i].Len, Text: delta})
		}
	}
}

func diffRows[T any](want *[]model.Change, rev model.Rev, row model.Row, before, after []T, enc func(*model.Enc, T), present func(T) bool) {
	for i := range after {
		if i >= len(before) && present != nil && !present(after[i]) {
			continue
		}
		var x, y model.Enc
		enc(&y, after[i])
		if i < len(before) {
			enc(&x, before[i])
		}
		if i >= len(before) || !bytes.Equal(x.B, y.B) {
			*want = append(*want, model.Change{Rev: rev + model.Rev(len(*want)+1), Row: row, Key: i})
		}
	}
}

// pre is what notePerson needs from the state before a step.
type pre struct {
	deliveries int
	answers    bool                 // IEvent: it answers a settings change, or opens a session, in flight
	sent       []model.Setting      // the settings that effect carried
	running    model.TurnID         // IEvent: the session's running turn
	queues     [][]model.DeliveryID // CStop: every thread's queued messages that aren't replies
}

func snapshot(s *k.State, in model.Input) pre {
	p := pre{deliveries: len(s.Deliveries)}
	if in.Kind == model.IEvent {
		p.running = s.Parts[in.Part].Running
		if i := slices.IndexFunc(s.Inflight, func(e model.Effect) bool {
			// A failed open answers nothing: its settings go with the next one.
			return e.ID == in.Effect && (e.Kind == model.EOpen && in.Ev == model.EvOpened || e.Kind == model.EConfigure)
		}); i >= 0 {
			p.answers, p.sent = true, s.Inflight[i].Settings
		}
	}
	if in.Kind == model.ICommand && (in.Cmd == model.CStop || in.Cmd == model.CDelete) {
		for _, th := range s.Threads {
			var q []model.DeliveryID
			for _, d := range th.Queue {
				if dl := s.Deliveries[d]; dl.State == model.DQueued && dl.Kind != model.DReply {
					q = append(q, d)
				}
			}
			p.queues = append(p.queues, q)
		}
	}
	return p
}

// noteCuts records, from the world's truth and the state before the kernel takes a process
// loss or an open failure, what only the person can decide now.
func (n *Node) noteCuts(c *Config, in model.Input) {
	s := &n.K
	var lost []int
	switch in.Kind {
	case model.IProcExited:
		if in.Gen == s.Procs[in.Slot].Gen {
			lost = []int{in.Slot}
		}
	case model.IRecovered:
		for slot := range s.Procs {
			if s.Procs[slot].State != model.PDown {
				lost = append(lost, slot)
			}
		}
	case model.IEvent:
		p := s.Procs[in.Slot]
		if in.Ev == model.EvFailed && in.Gen == p.Gen && p.State == model.PUp {
			for _, e := range s.Inflight {
				if e.ID == in.Effect && e.Kind == model.EOpen {
					if e.Origin.Kind == model.OriginFork {
						n.PK.Opening[e.Part] = false // the provider can't fork it, so a new session is maiD's to open
					} else {
						n.PK.OpenFailed[e.Thread] = true
					}
					break
				}
			}
		}
	}
	for _, slot := range lost {
		p := s.Procs[slot]
		lostGen := p.Gen
		unexpected := in.Kind == model.IProcExited && p.KillGen != lostGen && p.StopGen != lostGen
		for part := range model.ParticipantID(len(s.Parts)) {
			pt := s.Parts[part]
			t := pt.Thread
			th := s.Threads[t]
			if c.slot(part) != slot || !th.Exists {
				continue
			}
			forced := n.PK.ForcedGen[part] != 0 && n.PK.ForcedGen[part] == lostGen
			n.PK.ForcedGen[part] = 0
			if forced || n.PK.Stop[t] {
				continue
			}
			var d model.DeliveryID
			head := model.DeliveryID(0)
			if len(th.Queue) > 0 && s.Deliveries[th.Queue[0]].To == part {
				head = th.Queue[0]
			}
			if head != 0 && s.Deliveries[head].State == model.DDispatching {
				d = head
			}
			// The world's truth: whether the agent's record has the message, and whether its
			// last turn is unfinished.
			untaken := d != 0 && *at(&n.Taken, d) == 0
			running := pt.Running != 0
			rec := n.WRec[part]
			work := (running || d != 0 && !untaken) && rec.Turn != 0 && !rec.Done
			switch {
			case pt.Cut == model.CutTurn || pt.Cut == model.CutMessage: // the check's own process ended
				n.PK.MustWait[t] = true
			case d != 0 && (c.NoHistory || untaken), running && c.NoHistory:
				n.PK.MustWait[t] = true
			case work && (n.PK.AutoPending[part] || n.PK.Archived[t]): // continued work cut again, or archived
				n.PK.MustWait[t] = true
			}
			if running || d != 0 {
				n.PK.CutAt[part] = th.LastActive
			}
			if work {
				n.PK.CutWork[part] = true
			}
			waiting := head != 0 && th.Hold == model.HoldNone && !checking(s, t)
			if unexpected && (pt.Session == model.SOpening || p.State == model.PStarting && waiting) {
				n.PK.OpenFailed[t] = true
			}
		}
	}
}

// checking reports whether one of t's sessions has cut work waiting for its check.
func checking(s *k.State, t model.ThreadID) bool {
	for _, p := range s.Threads[t].Parts {
		if c := s.Parts[p].Cut; c == model.CutTurn || c == model.CutMessage {
			return true
		}
	}
	return false
}

// notePerson records the person's commands the kernel applied, and checks what the kernel
// did against the person's record and the world's: nothing sent that the person stopped or
// must decide, and maiD's own Continue only once, only for unfinished work, never after a
// Stop, and never for a cut older than ContinueWithin.
func (n *Node) notePerson(c *Config, in model.Input, b model.Batch, pre pre) error {
	if in.Kind == model.ICommand {
		for _, r := range b.Replies {
			if r.Seq != in.Seq || r.Result != model.ROK || r.Replay {
				continue
			}
			switch in.Cmd {
			case model.CSend:
				t := n.K.Parts[in.Part].Thread
				n.PK.proceed(&n.K, t)
				n.personTakesOver(t)
			case model.CUpdate:
				if in.Fields&model.FieldArchive != 0 {
					n.PK.Archived[in.Thread] = in.Archive
				}
			case model.CConfig:
				for _, st := range in.Settings {
					at(&n.PK.Want, in.Part)[settingIndex(st.ID)] = want{Value: st.Value, Pending: true}
				}
			case model.CFork, model.CImport:
				n.PK.Opening[n.K.Threads[in.Thread].Address] = in.Cmd == model.CImport || c.Fork
			case model.CDelete:
				// Delete is a Stop that also releases the thread's sessions and cancels its messages.
				for u := range model.ThreadID(len(n.K.Threads)) {
					if u == in.Thread || n.K.Threads[u].Exists && inTree(&n.K, u, in.Thread) {
						n.PK.Stop[u], n.PK.Archived[u] = true, true
						for _, d := range pre.queues[u] {
							*at(&n.PK.StopHeld, d) = true
						}
					}
				}
			case model.CSendNow:
				t := n.K.Deliveries[in.Delivery].Thread
				n.PK.proceed(&n.K, t)
				n.personTakesOver(t)
				*at(&n.PK.StopHeld, in.Delivery) = false
			case model.CStop:
				for u := range model.ThreadID(len(n.K.Threads)) {
					if stopped := u == in.Thread || in.Tree && n.K.Threads[u].Exists && inTree(&n.K, u, in.Thread); !stopped {
						continue
					}
					n.PK.Stop[u] = true
					for _, d := range pre.queues[u] {
						*at(&n.PK.StopHeld, d) = true
					}
					for _, q := range n.K.Threads[u].Parts {
						if p := n.K.Procs[c.slot(q)]; in.Force && p.State != model.PDown {
							n.PK.ForcedGen[q] = p.Gen
						}
					}
				}
			}
		}
	}
	for d := pre.deliveries; d < len(n.K.Deliveries); d++ {
		dl := n.K.Deliveries[d]
		hops := 0
		switch dl.Kind {
		case model.DBrief:
			for _, sp := range n.K.Spawns {
				if sp.Child == dl.Thread {
					hops = *at(&n.CallHops, sp.Key)
				}
			}
		case model.DReply:
			hops = n.WHops[dl.From] + 1
			for _, sp := range n.K.Spawns {
				if caller := spawnCaller(c, sp.Key); sp.Child == dl.From && dl.To != caller {
					return fmt.Errorf("t%d's reply goes to p%d, not p%d, which spawned it", dl.From, dl.To, caller)
				}
			}
		case model.DContinue:
			hops = n.WHops[dl.Thread]
		}
		*at(&n.PK.Hops, d) = hops
		if dl.Kind != model.DContinue {
			continue
		}
		t, p := dl.Thread, dl.To
		switch r := n.WRec[p]; {
		case !n.PK.CutWork[p]:
			return fmt.Errorf("maiD continued t%d by itself, though no unfinished work of it was cut since its person last acted", t)
		case n.PK.Stop[t]:
			return fmt.Errorf("maiD continued t%d by itself, which its person stopped", t)
		case n.PK.Archived[t]:
			return fmt.Errorf("maiD continued t%d by itself, which its person archived", t)
		case n.PK.AutoPending[p]:
			return fmt.Errorf("maiD continued t%d by itself again before the continued work ended or its person acted", t)
		case r.Turn == 0 || r.Done:
			return fmt.Errorf("maiD continued t%d by itself, whose agent had finished its turn", t)
		case c.ContinueWithin > 0 && n.K.Now-n.PK.CutAt[p] >= c.ContinueWithin:
			return fmt.Errorf("maiD continued t%d by itself after a cut older than ContinueWithin", t)
		}
		n.PK.AutoPending[p], n.PK.CutWork[p] = true, false
	}
	for p, o := range n.PK.Opening {
		if o && n.K.Threads[n.K.Parts[p].Thread].Origin.Via == model.ViaNative {
			n.PK.Opening[p] = false
		}
	}
	if in.Kind == model.IEvent && in.Ev == model.EvTurnEnded && pre.running != 0 && pre.running == in.Turn {
		n.PK.AutoPending[in.Part] = false
	}
	// Settings follow the provider's order, which is the order maiD takes its events in. Each
	// stands alone: the agent's change to one stays unless the person's change to it is still
	// on its way, and an answered change leaves what the session reports. Every value is new,
	// so maiD's record shows which events it took.
	if in.Kind == model.IEvent {
		w, has := at(&n.PK.Want, in.Part), n.K.Parts[in.Part].Settings
		switch {
		case in.Ev == model.EvConfig:
			for _, st := range in.Settings {
				if k := settingIndex(st.ID); !w[k].Pending {
					if v, _ := setting(has, st.ID); v == st.Value {
						w[k].Value = st.Value
					}
				}
			}
		case pre.answers && !slices.ContainsFunc(n.K.Inflight, func(e model.Effect) bool { return e.ID == in.Effect }):
			for _, st := range pre.sent {
				if k := settingIndex(st.ID); w[k].Pending && w[k].Value == st.Value {
					v, _ := setting(has, st.ID)
					w[k] = want{Value: v}
				}
			}
		}
	}
	for _, e := range b.Effects {
		switch e.Kind {
		case model.EPrompt:
			if n.PK.Stop[e.Thread] {
				return fmt.Errorf("prompt to t%d after its person stopped it", e.Thread)
			}
			if n.PK.MustWait[e.Thread] || n.PK.OpenFailed[e.Thread] {
				return fmt.Errorf("prompt to t%d before its person decided what a cut or failed open left", e.Thread)
			}
			if *at(&n.PK.StopHeld, e.Delivery) {
				return fmt.Errorf("d%d was queued when its person pressed Stop, and was sent without them", e.Delivery)
			}
			if n.WSess[e.Part].Told {
				return fmt.Errorf("prompt to p%d's session after it was rejected as changed outside maiD, without reopening it", e.Part)
			}
		case model.EInterrupt:
			if !n.PK.Stop[e.Thread] {
				return fmt.Errorf("interrupt to t%d, which its person didn't stop", e.Thread)
			}
		case model.EOpen:
			if n.PK.Opening[e.Part] && e.Origin.Kind == model.OriginNew {
				return fmt.Errorf("opened a new session for p%d, whose fork or import its provider can open", e.Part)
			}
			if e.Origin.Kind == model.OriginFork && !c.Fork {
				return fmt.Errorf("asked p%d's provider, which can't fork, to fork", e.Part)
			}
			// An agent that died opening is tried again only when its person says so; else a
			// provider that dies on every start would restart forever.
			if n.PK.OpenFailed[e.Thread] {
				return fmt.Errorf("opened t%d again after its open failed or its agent died opening, without its person", e.Thread)
			}
		}
	}
	return nil
}

func spawnCaller(c *Config, key int) model.ParticipantID {
	for _, sc := range c.Spawns {
		if sc.Key == key {
			return sc.Caller
		}
	}
	return model.NoPart
}

// personTakesOver records a person's go-ahead on t: what agents queued there goes on as the
// person's, so its hops start again, and a cut turn is theirs to leave unfinished.
func (n *Node) personTakesOver(t model.ThreadID) {
	for _, d := range n.K.Threads[t].Queue {
		*at(&n.PK.Hops, d) = 0
	}
	for _, p := range n.K.Threads[t].Parts {
		if r := n.WRec[p]; r.Turn != 0 && !r.Done && n.WSess[p].Turn == 0 {
			n.PK.Waived[p] = r.Turn
		}
	}
}

// overHops reports whether t's next message would start a turn past the hop limit.
func overHops(c *Config, n *Node, t model.ThreadID) bool {
	q := n.D.Threads[t].Queue
	return c.HopLimit > 0 && len(q) > 0 && n.D.Deliveries[q[0]].Kind != model.DPerson && *at(&n.PD.Hops, q[0]) > c.HopLimit
}

func inTree(s *k.State, u, root model.ThreadID) bool {
	for ; u != model.NoThread; u = s.Threads[u].Parent {
		if u == root {
			return true
		}
	}
	return false
}

func commit(m *Node) error {
	m.D = m.K.Clone()
	if len(m.Segs) > 0 {
		m.Journaled = len(m.Segs[len(m.Segs)-1].Inputs)
	}
	m.PD = m.PK.clone()
	for s, p := range m.D.Procs {
		m.ForcedGen[s] = max(m.ForcedGen[s], p.KillGen)
	}
	for d := range m.D.Deliveries {
		*at(&m.MaxResends, model.DeliveryID(d)) = max(*at(&m.MaxResends, model.DeliveryID(d)), m.D.Deliveries[d].Resends)
	}
	for _, b := range m.Pending {
		release(m, b)
		for _, r := range b.Replies {
			if r.Result == model.ROK && !r.Replay {
				m.Acked[r.Seq]++
				if m.Acked[r.Seq] > 1 {
					return fmt.Errorf("command seq %d acknowledged as applied twice", r.Seq)
				}
			}
		}
	}
	m.Pending = nil
	return nil
}

func release(m *Node, b model.Batch) {
	for _, e := range b.Effects {
		m.ToWorld[e.Slot] = append(m.ToWorld[e.Slot], e)
	}
}

func (n *Node) emit(slot int, in model.Input) {
	if in.Kind != model.IEvent {
		n.FromSup[slot] = append(n.FromSup[slot], in)
		return
	}
	in.Slot, in.Gen = slot, n.WProcs[slot].Gen
	n.ToKernel[slot] = append(n.ToKernel[slot], in)
}

func (n *Node) die(c *Config, slot int) {
	n.WProcs[slot].Alive, n.WProcs[slot].Hung = false, false
	for p := range n.WSess {
		if c.slot(model.ParticipantID(p)) == slot {
			n.WSess[p] = wsess{Lost: c.NoResume}
		}
	}
}

// endTurn ends p's running turn in the world, by its own end or an interrupt, and records it.
func (n *Node) endTurn(slot int, p model.ParticipantID) {
	ws := &n.WSess[p]
	if n.WRec[p].Turn == ws.Turn {
		n.WRec[p].Done = true
	}
	turn := ws.Turn
	ws.Turn, ws.Self, ws.ByAgent, ws.Item, ws.Req, ws.Interrupted = 0, false, false, 0, 0, false
	n.emit(slot, model.Input{Kind: model.IEvent, Ev: model.EvTurnEnded, Part: p, Turn: turn})
}

func promptTakeable(n *Node, e model.Effect) bool {
	p := n.WProcs[e.Slot]
	ws := n.WSess[e.Part]
	if !p.Alive || p.Hung || p.Gen != e.Gen || !ws.Open {
		return false
	}
	if e.Steer {
		return ws.Turn == e.Turn
	}
	return ws.Turn == 0 && !ws.Stale
}

func worldHandle(c *Config, n *Node, e model.Effect, dieAfterTaking bool) {
	p := n.WProcs[e.Slot]
	switch e.Kind {
	case model.EStart:
		n.WProcs[e.Slot] = wproc{Gen: e.Gen, Alive: true}
		caps := model.Caps{Steer: c.Steer, Resumable: !c.NoResume, NoHistory: c.NoHistory, Fork: c.Fork}
		n.emit(e.Slot, model.Input{Kind: model.IProcStarted, Slot: e.Slot, Gen: e.Gen, Caps: caps})
		return
	case model.EKill:
		if p.Alive && p.Gen == e.Gen {
			// Only a Force stop ends a process, and only the generation it named, as
			// committed before the kill left.
			if n.D.Procs[e.Slot].KillGen != e.Gen {
				n.Violations = append(n.Violations,
					fmt.Sprintf("kill of slot %d gen %d, which no committed Force stop named", e.Slot, e.Gen))
			}
			n.die(c, e.Slot)
			n.emit(e.Slot, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
		}
		return
	case model.EStop:
		if p.Alive && p.Gen == e.Gen {
			n.die(c, e.Slot)
			n.emit(e.Slot, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
		}
		return
	}
	if !p.Alive || p.Gen != e.Gen || p.Hung {
		if e.Kind == model.EOpen && !c.Shared && n.ReleasedGen[e.Slot] == e.Gen {
			n.Violations = append(n.Violations,
				fmt.Sprintf("open sent to per-session slot %d gen %d after its release already ended it", e.Slot, e.Gen))
		}
		return // that process is gone (the kernel voids the effect when it learns so), or hung
	}
	ws := &n.WSess[e.Part]
	ev := func(in model.Input) { in.Kind = model.IEvent; in.Effect = e.ID; in.Part = e.Part; n.emit(e.Slot, in) }
	switch e.Kind {
	case model.EOpen:
		if c.DiesOnOpen {
			n.die(c, e.Slot)
			n.emit(e.Slot, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
			return
		}
		if ws.Fresh || ws.Lost {
			n.WCtx[e.Part] = nil
		}
		if ws.Lost {
			n.WLost[e.Part] = len(n.D.Threads[e.Thread].Log)
			n.WRec[e.Part].Title = ""
		}
		*ws = wsess{Open: true}
		if o := e.Origin; o.Kind == model.OriginFork {
			// The forked session holds what its source's did through turn At: the source's own
			// turns and the turns handed to it.
			n.WCtx[e.Part] = nil
			for _, id := range n.D.Threads[e.Thread].Log {
				if findTurn(&n.D, id).Part == o.From || slices.Contains(n.WCtx[o.From], id) {
					n.WCtx[e.Part] = append(n.WCtx[e.Part], id)
				}
			}
		}
		for _, st := range e.Settings {
			if strings.HasPrefix(st.Value, "r") {
				st.Value = defaultSetting
			}
			ws.Settings = setSetting(ws.Settings, st)
		}
		ev(model.Input{Ev: model.EvOpened, Settings: ws.Settings})
	case model.ETitle:
		n.WRec[e.Part].Title = e.Text
		ev(model.Input{Ev: model.EvDone})
	case model.EConfigure:
		// A refusal changes nothing, as Codex refuses a settings update whole.
		result := model.EvDone
		if slices.ContainsFunc(e.Settings, func(st model.Setting) bool { return strings.HasPrefix(st.Value, "r") }) {
			result = model.EvFailed
		} else {
			for _, st := range e.Settings {
				ws.Settings = setSetting(ws.Settings, st)
			}
		}
		var has []model.Setting
		for _, st := range e.Settings {
			if v, ok := setting(ws.Settings, st.ID); ok {
				has = append(has, model.Setting{ID: st.ID, Value: v})
			}
		}
		ev(model.Input{Ev: result, Settings: has})
	case model.EPrompt:
		if !promptTakeable(n, e) {
			// A steer whose turn has ended, or a session that ran turns outside maiD: the
			// adapter compares the session file with what maiD recorded, before sending.
			ev(model.Input{Ev: model.EvRejected, Stale: !e.Steer && ws.Open && ws.Turn == 0 && ws.Stale})
			return
		}
		*at(&n.Taken, e.Delivery)++
		for _, id := range n.D.Threads[e.Thread].Log[e.Lo:e.Hi] {
			if findTurn(&n.D, id).Part != e.Part || e.All {
				n.WCtx[e.Part] = append(n.WCtx[e.Part], id)
			}
		}
		turn := e.Turn
		if !e.Steer {
			n.NextTurn++
			turn = n.NextTurn
			n.WRec[e.Part].Turn, n.WRec[e.Part].Done, n.WRec[e.Part].Self = turn, false, false
			// Only a Prompt released before its commit (ActBeforeCommit) names a delivery the
			// committed state doesn't have yet; that case has no agents.
			kind, hops := model.DPerson, *at(&n.PD.Hops, e.Delivery)
			if int(e.Delivery) < len(n.D.Deliveries) {
				kind = n.D.Deliveries[e.Delivery].Kind
			}
			n.WHops[e.Thread] = hops
			if c.HopLimit > 0 && kind != model.DPerson && hops > c.HopLimit {
				n.Violations = append(n.Violations, fmt.Sprintf("t%d started a turn %d hops from a person, past the limit %d",
					e.Thread, hops, c.HopLimit))
			}
			ws.ByAgent = kind == model.DBrief || kind == model.DReply
		}
		if dieAfterTaking {
			n.die(c, e.Slot)
			n.emit(e.Slot, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
			return
		}
		ws.Turn = turn
		ev(model.Input{Ev: model.EvAccepted, Delivery: e.Delivery, Turn: turn})
	case model.EInterrupt:
		// An agent waiting on an answer can't end its turn: ACP requires the client to answer
		// open permission requests with cancelled.
		switch {
		case ws.Turn != e.Turn || ws.Hung:
		case ws.Req != 0:
			ws.Interrupted = true
		default:
			n.endTurn(e.Slot, e.Part)
		}
		ev(model.Input{Ev: model.EvDone})
	case model.ERespond:
		if ws.Req != e.Request {
			ev(model.Input{Ev: model.EvFailed})
			return
		}
		*at(&n.Responds, e.Request)++
		ws.Req = 0
		ev(model.Input{Ev: model.EvDone})
		if ws.Interrupted {
			n.endTurn(e.Slot, e.Part)
		}
	case model.ERelease:
		// A session with work keeps it: Codex unloads only an idle thread, and Claude
		// Code at stdin EOF finishes its work first. The kernel learns it by the failure.
		if ws.Turn != 0 || ws.Tasks > 0 {
			ev(model.Input{Ev: model.EvFailed})
			return
		}
		*ws = wsess{Lost: c.NoResume}
		ev(model.Input{Ev: model.EvDone})
		if !c.Shared {
			// A per-session process (Claude Code) exits once its session ends.
			n.ReleasedGen[e.Slot] = e.Gen
			n.die(c, e.Slot)
			n.emit(e.Slot, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
		}
	case model.EProbe:
		r := model.ProbeNotTaken
		if e.Delivery != 0 {
			*at(&n.Probes, e.Delivery)++
			if *at(&n.Taken, e.Delivery) > 0 {
				r = model.ProbeTaken
			}
		}
		rec := n.WRec[e.Part]
		ev(model.Input{Ev: model.EvProbed, Probe: r, Finished: rec.Turn == 0 || rec.Done})
	}
}

// at returns &(*s)[i], growing the slice: deliveries made by the kernel (briefs, replies,
// Continues) have IDs the configuration didn't list.
// fit grows the world's records to the kernel's threads, participants and process slots: a
// fork adds one of each.
func (n *Node) fit() {
	t, p, s := len(n.K.Threads), len(n.K.Parts), len(n.K.Procs)
	for _, xs := range []*[][]model.Input{&n.ToKernel, &n.FromSup, &n.FromMCP} {
		grow(xs, s)
	}
	grow(&n.ToWorld, s)
	grow(&n.ForcedGen, s)
	grow(&n.ReleasedGen, s)
	grow(&n.WProcs, s)
	grow(&n.WHops, t)
	grow(&n.WSess, p)
	grow(&n.WRec, p)
	grow(&n.WCtx, p)
	grow(&n.WLost, p)
	pk := &n.PK
	for _, xs := range []*[]bool{&pk.Stop, &pk.MustWait, &pk.OpenFailed, &pk.Archived} {
		grow(xs, t)
	}
	for _, xs := range []*[]bool{&pk.AutoPending, &pk.CutWork, &pk.Opening} {
		grow(xs, p)
	}
	grow(&pk.ForcedGen, p)
	grow(&pk.CutAt, p)
	grow(&pk.Waived, p)
	grow(&pk.Want, p)
}

func grow[T any](s *[]T, n int) {
	if len(*s) < n {
		*s = append(*s, make([]T, n-len(*s))...)
	}
}

func at[T any, I ~int](s *[]T, i I) *T {
	if n := int(i) + 1 - len(*s); n > 0 {
		*s = append(*s, make([]T, n)...)
	}
	return &(*s)[i]
}

// setSetting returns ss with st set, in a new slice.
func setSetting(ss []model.Setting, st model.Setting) []model.Setting {
	out := slices.DeleteFunc(slices.Clone(ss), func(x model.Setting) bool { return x.ID == st.ID })
	out = append(out, st)
	slices.SortFunc(out, func(a, b model.Setting) int { return strings.Compare(a.ID, b.ID) })
	return out
}
