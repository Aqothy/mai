package check

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Aqothy/maiD/internal/core/effects"
	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

type Edge struct {
	Label label
	Next  *Node
	Err   error // an invariant broken by this transition
}

// Group is moves of one kind. A walk picks a kind first, so that the person's many commands
// don't crowd out what the world does, nor the commands on many things those on few.
type Group []func() Edge

// moves collects what may happen next in n. Each is only carried out when taken, so a walk
// pays for one, and the exhaustive search holds one successor of each state on its path.
type moves struct {
	c    *Config
	n    *Node
	all  bool
	out  []Group
	join bool // what is added joins the last group
}

// add offers a move: do carries it out on a copy of the node.
func (ms *moves) add(l label, do func(m *Node) error) {
	ms.addMask(cloneAll, l, do)
}

func (ms *moves) addMask(mask uint8, l label, do func(m *Node) error) {
	if !ms.join {
		ms.out = append(ms.out, nil)
	}
	g := &ms.out[len(ms.out)-1]
	*g = append(*g, func() Edge { return ms.n.edgeMask(ms.c, mask, l, do) })
}

// edgeMask carries out do on a copy of n, cloning only the slices in mask.
func (n *Node) edgeMask(c *Config, mask uint8, l label, do func(m *Node) error) Edge {
	m := n.clone(mask)
	err := do(m)
	if err == nil {
		err = invariants(c, m)
	}
	return Edge{l, m, err}
}

// ends is add, for the end of an agent's work.
func (ms *moves) ends(l label, do func(m *Node) error) {
	if ms.all {
		ms.add(l, do)
	}
}

// canSpend reports whether budget b can be spent in this enumeration; guarding spend calls
// avoids allocating labels and closures for budgets that are already zero.
func (ms *moves) canSpend(b int) bool { return ms.all && ms.n.Left[b] > 0 }

// spend is add, for a move that uses up one of budget b, if any is left.
func (ms *moves) spend(b int, l label, do func(m *Node) error) {
	ms.spendMask(cloneAll, b, l, do)
}

func (ms *moves) spendMask(mask uint8, b int, l label, do func(m *Node) error) {
	if ms.all && ms.n.Left[b] > 0 {
		ms.addMask(mask, l, func(m *Node) error {
			m.Left[b]--
			return do(m)
		})
	}
}

// Successors enumerates every action enabled in n or, if not all, those that can't wait: neither
// what uses up a budget nor the end of an agent's work.
func Successors(c *Config, n *Node, all bool) []Group {
	ms := &moves{c: c, n: n, all: all}
	ms.clients()
	if len(n.Pending) < c.MaxPending {
		ms.kernelTakes()
	}
	if len(n.Pending) > 0 { // the disk catches up, then the batches leave the process
		ms.addMask(cloneSlots|cloneDeliveries|cloneRest, labelf("commit"), commit)
	}
	for s, w := range n.Slots {
		if len(w.ToWorld) > 0 {
			ms.providerTakes(s, w.ToWorld[0])
		}
	}
	for p, w := range n.Parts {
		if p := model.ParticipantID(p); w.Open && !n.slot(p).Hung {
			ms.sessionActs(p, w)
		}
	}
	if ms.canSpend(ProcHangs) || ms.canSpend(ProcDeaths) {
		for s, w := range n.Slots {
			if !w.Alive {
				continue
			}
			if !w.Hung && ms.canSpend(ProcHangs) {
				ms.spend(ProcHangs, labelf("slot %d's process (gen %d) hangs: it answers nothing", s, w.Gen), func(m *Node) error {
					m.Slots[s].Hung = true
					return nil
				})
			}
			if ms.canSpend(ProcDeaths) {
				ms.spend(ProcDeaths, labelf("slot %d's process (gen %d) dies", s, w.Gen), func(m *Node) error {
					m.exit(c, s)
					return nil
				})
			}
		}
	}
	if ms.canSpend(Crashes) {
		restart := func(fault bool) func(m *Node) error {
			return func(m *Node) error {
				m.crash(c)
				return m.step(c, model.Input{Kind: model.IRecovered}, fault)
			}
		}
		ms.spend(Crashes, labelf("the daemon crashes and restarts"), restart(false))
		if n.Left[Faults] > 0 {
			ms.spend(Crashes, labelf("the daemon crashes and restarts, which fails its self-checks"), func(m *Node) error {
				m.Left[Faults]--
				return restart(true)(m)
			})
		}
	}
	if all && len(ms.out) == 0 && n.K.wake > 0 {
		ms.steps(labelf("the clock reaches the time the kernel asked to be woken at"), model.Input{Kind: model.ITick, At: n.K.wake})
	}
	return ms.out
}

func (ms *moves) steps(l label, in model.Input) {
	mask := uint8(0)
	if len(ms.n.Segs) > 0 {
		mask |= cloneRest
	}
	if ms.c.ActBeforeCommit {
		mask |= cloneSlots
	}
	ms.addMask(mask, l, func(m *Node) error { return m.step(ms.c, in, false) })
}

// clients act: the script's next command, a resend, what the person decides, and agents' calls.
func (ms *moves) clients() {
	c, n := ms.c, ms.n
	send := func(m *Node, seq int) {
		in := m.Script[seq-1]
		in.Kind, in.Seq = model.ICommand, seq
		push(&m.FromClient, in)
	}
	if n.Sent < len(n.Script) {
		ms.addMask(0, labelf("client sends %v", &n.Script[n.Sent]), func(m *Node) error {
			m.Sent++
			send(m, m.Sent)
			return nil
		})
	}
	if ms.canSpend(Retries) {
		for seq := 1; seq <= n.Sent; seq++ {
			ms.spendMask(0, Retries, labelf("client resends command %d", seq), func(m *Node) error {
				send(m, seq)
				return nil
			})
		}
	}
	// A client sends its commands in order, so another decision waits until the last one left.
	if ms.all && n.Sent >= len(n.Script) {
		for _, budget := range decisions {
			if n.Left[budget] == 0 {
				continue
			}
			all := n.offers(c, budget)
			// By command, so that each is one group.
			slices.SortStableFunc(all, func(a, b model.Input) int { return int(a.Cmd) - int(b.Cmd) })
			for i := range all {
				in := all[i]
				ms.join = i > 0 && all[i-1].Cmd == in.Cmd
				ms.spendMask(0, budget, labelf("person decides: %v", &in), func(m *Node) error {
					if len(in.Settings) > 0 || in.Cmd == model.CUpdate {
						m.NextValue++
					}
					push(&m.Script, in)
					m.Sent++
					send(m, m.Sent)
					return nil
				})
			}
			ms.join = false
		}
	}
	// Agents call spawn in a turn or from a background task; a retry repeats the call's key.
	for i, sc := range c.Spawns {
		if int(sc.Caller) >= len(n.Parts) || !n.Parts[sc.Caller].Open { // a child not spawned yet, or no session
			continue
		}
		if n.SpawnLeft[i] <= 0 && !ms.canSpend(Retries) {
			continue
		}
		slot := n.K.Parts[sc.Caller].Slot
		call := func(m *Node) error {
			// The daemon gives every call a new thread ID, a retry too: the key is what makes it one.
			push(&m.Slots[slot].FromMCP, model.Input{Kind: model.IAgent, Cmd: model.CSpawn, Part: sc.Caller,
				Key: sc.Key, Instance: c.instance(int(m.NextChild)), Thread: m.NextChild, Slot: slot, Gen: n.Slots[slot].Gen})
			m.NextChild++
			return nil
		}
		if n.SpawnLeft[i] > 0 {
			ms.add(labelf("p%d's agent calls spawn %d", sc.Caller, sc.Key), func(m *Node) error {
				m.SpawnLeft[i]--
				return call(m)
			})
		} else {
			ms.spend(Retries, labelf("p%d's agent repeats its call of spawn %d", sc.Caller, sc.Key), call)
		}
	}
}

// decisions are the budgets a person's commands use up.
var decisions = [...]int{Persons, Free, Configs, Titles}

// offers returns what a person may decide on one budget, from what the client shows: the
// committed state.
func (n *Node) offers(c *Config, budget int) []model.Input {
	var ins []model.Input
	switch budget {
	case Persons:
		return answers(n)
	case Free:
		return choices(c, n)
	case Configs:
		nextVal := strconv.Itoa(n.NextValue + 1)
		valC, valR := "c"+nextVal, "r"+nextVal
		for p := range n.D.Parts {
			for _, id := range settingIDs {
				ins = append(ins,
					model.Input{Cmd: model.CConfig, Part: model.ParticipantID(p), Settings: []model.Setting{{ID: id, Value: valC}}},
					model.Input{Cmd: model.CConfig, Part: model.ParticipantID(p), Settings: []model.Setting{{ID: id, Value: valR}}},
				)
			}
		}
	case Titles:
		valN := "n" + strconv.Itoa(n.NextValue+1)
		for t, th := range n.D.Threads {
			if th.Exists && !th.Deleted {
				ins = append(ins, model.Input{Cmd: model.CUpdate, Thread: model.ThreadID(t), Fields: model.FieldTitle, Text: valN})
			}
		}
	}
	return ins
}

// inputEqual compares two inputs without reflection.
func inputEqual(a, b model.Input) bool {
	return a.Kind == b.Kind && a.At == b.At && a.Client == b.Client && a.Seq == b.Seq &&
		a.Cmd == b.Cmd && a.Thread == b.Thread && a.Part == b.Part && a.Delivery == b.Delivery &&
		a.Slot == b.Slot && a.Gen == b.Gen && a.Ev == b.Ev && a.Effect == b.Effect &&
		a.Turn == b.Turn && a.New == b.New && a.Stale == b.Stale && a.Failed == b.Failed &&
		a.Key == b.Key && a.Open == b.Open && a.Steer == b.Steer && a.Tree == b.Tree &&
		a.Force == b.Force && a.Archive == b.Archive && a.Pin == b.Pin && a.Fields == b.Fields &&
		a.Text == b.Text && a.TextLen == b.TextLen && a.Path == b.Path && a.Index == b.Index &&
		a.Instance == b.Instance && a.Project == b.Project && a.Scope == b.Scope &&
		a.Provider == b.Provider && a.Caps == b.Caps && a.Item == b.Item &&
		a.ItemKind == b.ItemKind && a.Status == b.Status && a.Request == b.Request &&
		a.ReqKind == b.ReqKind && slices.Equal(a.Settings, b.Settings) && slices.Equal(a.Has, b.Has)
}

// commitsNext reports whether n's other moves can wait for the disk to catch up: the kernel
// takes nothing before it does, and whatever else could happen first ends in the same state if it
// happens after. Not so with a crash, which loses what isn't committed, or a decision the client
// offers only until then.
func (n *Node) commitsNext(c *Config) bool {
	if len(n.Pending) < c.MaxPending || n.Left[Crashes] > 0 {
		return false
	}
	after := *n
	after.D = n.K
	for _, b := range decisions {
		if n.Left[b] == 0 {
			continue
		}
		now := n.offers(c, b)
		if len(now) == 0 {
			continue
		}
		then := after.offers(c, b)
		for i := range now {
			found := false
			for j := range then {
				if inputEqual(now[i], then[j]) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	return true
}

// kernelTakes steps the kernel on what waits for it, from any source.
func (ms *moves) kernelTakes() {
	c, n := ms.c, ms.n
	canTicks, canFaults := ms.canSpend(Ticks), ms.canSpend(Faults)
	baseMask := uint8(0)
	if len(n.Segs) > 0 {
		baseMask |= cloneRest
	}
	if c.ActBeforeCommit {
		baseMask |= cloneSlots
	}
	take := func(mask uint8, in model.Input, popQ func(m *Node) model.Input) {
		if in.Delivery == newDelivery {
			in.Delivery = model.DeliveryID(max(1, len(n.K.Deliveries)))
		}
		mask |= baseMask
		ms.addMask(mask, labelf("kernel takes %v", &in), func(m *Node) error {
			popQ(m)
			return m.step(c, in, false)
		})
		// Any input may be the first to tell of time gone by: the machine slept.
		if canTicks {
			ms.spendMask(mask, Ticks, labelf("the clock moves, and kernel takes %v", &in), func(m *Node) error {
				late := popQ(m)
				late.Delivery, late.At = in.Delivery, m.K.Now+c.IdleAfter
				return m.step(c, late, false)
			})
		}
		if canFaults {
			ms.spendMask(mask, Faults, labelf("kernel takes %v, which fails its self-checks", &in), func(m *Node) error {
				popQ(m)
				return m.step(c, in, true)
			})
		}
	}
	for s := range n.Slots {
		w := &n.Slots[s]
		if len(w.FromMCP) > 0 {
			take(cloneSlots, w.FromMCP[0], func(m *Node) model.Input { return pop(&m.Slots[s].FromMCP) })
		}
		if len(w.ToKernel) > 0 {
			take(cloneSlots, w.ToKernel[0], func(m *Node) model.Input { return pop(&m.Slots[s].ToKernel) })
		}
		if len(w.FromSup) > 0 {
			take(cloneSlots, w.FromSup[0], func(m *Node) model.Input { return pop(&m.Slots[s].FromSup) })
		}
	}
	if len(n.FromClient) > 0 {
		take(0, n.FromClient[0], func(m *Node) model.Input { return pop(&m.FromClient) })
	}
	if ms.canSpend(Gone) {
		for p, w := range n.Parts {
			if w.Made && !w.Open && !w.Lost {
				ms.spendMask(cloneParts, Gone, labelf("the provider deletes p%d's session", p), func(m *Node) error {
					m.Parts[p].Lost = true
					return nil
				})
			}
		}
	}
	if canTicks {
		ms.spendMask(baseMask, Ticks, labelf("the clock ticks"), func(m *Node) error {
			return m.step(c, model.Input{Kind: model.ITick, At: n.K.Now + 1}, false)
		})
	}
	if ms.canSpend(Views) {
		for t, th := range n.D.Threads {
			if th.Exists {
				in := model.Input{Kind: model.IView, Thread: model.ThreadID(t), Open: !th.Open}
				ms.spendMask(baseMask, Views, labelf("a client shows t%d: %v", t, !th.Open), func(m *Node) error {
					return m.step(c, in, false)
				})
			}
		}
	}
}

// providerTakes hands e, the next effect of slot s, to its provider, which does what it says,
// refuses it, or takes a Prompt and dies.
func (ms *moves) providerTakes(s int, e model.Effect) {
	c, n := ms.c, ms.n
	take := func(do func(m *Node, x heard)) func(m *Node) error {
		return func(m *Node) error {
			pop(&m.Slots[s].ToWorld)
			x, err := m.hears(c, e)
			if err == nil {
				do(m, x)
			}
			return err
		}
	}
	ms.add(labelf("provider handles %v", &e), take(func(m *Node, x heard) { worldHandle(c, m, x) }))
	if ms.canSpend(Fails) && canRefuse(n, e) {
		ms.spend(Fails, labelf("provider refuses %v", &e), take(func(m *Node, x heard) { worldRefuses(m, x) }))
	}
	if e.Kind == model.EStart && ms.canSpend(ProcHangs) {
		ms.spend(ProcHangs, labelf("slot %d's process (gen %d) hangs as it starts", s, e.Gen), take(func(m *Node, x heard) {
			worldHandle(c, m, x)
			pop(&m.Slots[s].FromSup)
			m.Slots[s].Hung = true
		}))
	}
	if e.Kind == model.EPrompt && ms.canSpend(ProcDeaths) && promptTakeable(n, e) {
		ms.spend(ProcDeaths, labelf("provider takes %v and dies before acknowledging", &e), take(func(m *Node, x heard) {
			for _, u := range append(slices.Clip(m.Parts[e.Part].Unread), x) {
				takePrompt(m, u)
			}
			m.exit(c, s)
		}))
	}
}

// sessionActs is what p's open session w does by itself.
func (ms *moves) sessionActs(p model.ParticipantID, w partW) {
	if ms.all {
		for _, t := range w.Tasks {
			if !t.Serves {
				ms.ends(labelf("p%d's background task %d ends", p, t.Item), func(m *Node) error {
					m.endTask(p, t.Item)
					return nil
				})
			}
		}
	}
	// The agent changes one of its own settings, as Claude Code leaving plan mode does.
	if ms.canSpend(Configs) {
		for _, id := range settingIDs {
			ms.spend(Configs, labelf("p%d's agent sets its %s", p, id), func(m *Node) error {
				m.NextValue++
				st := model.Setting{ID: id, Value: "a" + strconv.Itoa(m.NextValue)}
				m.Parts[p].Settings = setSetting(w.Settings, st)
				m.emit(p, model.Input{Ev: model.EvConfig, Settings: []model.Setting{st}})
				return nil
			})
		}
	}
	if ms.canSpend(Titles) {
		ms.spend(Titles, labelf("p%d's agent names its session", p), func(m *Node) error {
			m.NextValue++
			m.Parts[p].Rec.Title = "a" + strconv.Itoa(m.NextValue)
			m.emit(p, model.Input{Ev: model.EvTitle, Text: m.Parts[p].Rec.Title})
			return nil
		})
	}
	if w.Item != 0 {
		// It may outlive its turn, as a command Codex runs on does.
		if ms.canSpend(Items) {
			ms.spend(Items, labelf("p%d's item %d streams its text", p, w.Item), func(m *Node) error {
				m.emit(p, model.Input{Ev: model.EvAppend, Item: w.Item, Text: "x"})
				return nil
			})
		}
		if ms.all {
			ms.ends(labelf("p%d's item %d ends", p, w.Item), func(m *Node) error {
				m.Parts[p].Item = 0
				m.emit(p, model.Input{Ev: model.EvItem, Item: w.Item, Turn: w.ItemTurn, Status: model.ItemDone})
				return nil
			})
		}
	}
	if ms.canSpend(Requests) {
		ms.spend(Requests, labelf("p%d's agent asks its person", p), func(m *Node) error {
			m.NextReq++
			push(&m.Parts[p].Reqs, reqW{m.NextReq, w.Turn})
			m.emit(p, model.Input{Ev: model.EvRequest, Request: m.NextReq, ReqKind: 1, Turn: w.Turn})
			return nil
		})
		for _, r := range w.Reqs {
			ms.spend(Requests, labelf("p%d's agent withdraws request %d", p, r.ID), func(m *Node) error {
				m.Parts[p].closes(r.ID)
				m.emit(p, model.Input{Ev: model.EvRequestClosed, Request: r.ID})
				m.interrupted(p)
				return nil
			})
		}
	}
	if w.Turn == 0 {
		if ms.canSpend(SelfTurns) {
			ms.spend(SelfTurns, labelf("p%d's provider starts a turn by itself", p), func(m *Node) error {
				m.NextTurn++
				m.Parts[p].Turn = m.NextTurn
				m.Parts[p].Rec = recW{Turn: m.NextTurn, Self: true, Title: w.Rec.Title}
				*at(&m.Had, m.NextTurn) = int8(len(w.Ctx))
				m.emit(p, model.Input{Ev: model.EvTurnStarted, Turn: m.NextTurn})
				return nil
			})
		}
		if !w.Stale && ms.canSpend(Outside) {
			// It finishes, and maiD learns of it only when it next sends (the adapter's stale
			// check) or opens the session.
			ms.spend(Outside, labelf("a turn runs on p%d's session outside maiD", p), func(m *Node) error {
				m.NextTurn++
				m.Parts[p].Stale = true
				m.Parts[p].Rec = recW{Turn: m.NextTurn, Done: true, Title: w.Rec.Title}
				return nil
			})
		}
		return
	}
	if !ms.c.NoResume && ms.canSpend(Tasks) { // ACP reports none
		for _, serves := range []bool{false, true} {
			ms.join = serves
			ms.spend(Tasks, labelf("turn %d starts a background task, which ends only when stopped: %v", w.Turn, serves), func(m *Node) error {
				m.NextItem++
				push(&m.Parts[p].Tasks, taskW{m.NextItem, serves})
				m.emit(p, model.Input{Ev: model.EvItem, ItemKind: model.ItemTask, Item: m.NextItem, Turn: w.Turn})
				return nil
			})
		}
		ms.join = false
	}
	if w.Item == 0 && ms.canSpend(Items) {
		ms.spend(Items, labelf("turn %d starts an item", w.Turn), func(m *Node) error {
			m.NextItem++
			m.Parts[p].Item, m.Parts[p].ItemTurn = m.NextItem, w.Turn
			m.emit(p, model.Input{Ev: model.EvItem, Item: m.NextItem, Turn: w.Turn, Text: "a tool"})
			return nil
		})
	}
	if !w.Hung {
		if !w.asks() {
			if ms.canSpend(Fails) {
				ms.spend(Fails, labelf("turn %d fails", w.Turn), func(m *Node) error {
					m.endTurn(p, false, true)
					return nil
				})
			}
			if ms.all {
				ms.ends(labelf("turn %d ends on its own", w.Turn), func(m *Node) error {
					m.endTurn(p, false, false)
					return nil
				})
				if len(w.Unread) > 0 {
					ms.ends(labelf("turn %d reads d%d", w.Turn, w.Unread[0].Delivery), func(m *Node) error {
						m.reads(p)
						return nil
					})
				}
			}
		}
		if ms.canSpend(Hangs) {
			ms.spend(Hangs, labelf("turn %d hangs: it ignores interrupt", w.Turn), func(m *Node) error {
				m.Parts[p].Hung = true
				return nil
			})
		}
	}
}

// stepped is what the kernel does with one input in one state, whatever its world: worlds
// that differ meet the same step again and again, so each is computed and checked once.
type stepped struct {
	k   *kstate
	b   model.Batch
	cut []model.ThreadID
	err error
}

type stepKey struct {
	k, in uint64
	fault bool
}

const maxSteps = 1 << 9 // remembered per run: a depth-first search meets the same steps close together

// step gives the kernel in, failing its first self-check if fault, and holds the result
// against the person's record.
func (n *Node) step(c *Config, in model.Input, fault bool) error {
	took := false
	if in.Kind == model.IEvent {
		// As the daemon's loop does. What the router drops the kernel is given all the same, to
		// change nothing.
		h := &host{pk: n.PK, s: &n.K.State}
		said, ok := effects.Event(h, h.s, in.Slot, in.Gen, says(in))
		said.At = in.At
		if ok != taken(&n.K.State, in) {
			return fmt.Errorf("the router passes on %v: %v", inputName(in), ok)
		}
		if !ok && h.named {
			return fmt.Errorf("the router drops %v, but numbers what it names", inputName(in))
		}
		if ok && !same(said, in, (*model.Enc).Input) {
			return fmt.Errorf("the router makes %v of %v", inputName(said), inputName(in))
		}
		took = ok && !fault
	}
	if len(n.Segs) > 0 && !fault {
		last := &n.Segs[len(n.Segs)-1]
		push(&last.Inputs, in)
	}
	old := n.K
	r, key := stepped{}, stepKey{old.key, hash(func(e *model.Enc) { e.Input(in) }), fault}
	ok := false
	if c.steps != nil {
		r, ok = c.steps[key]
	}
	if !ok {
		r.k, r.b, r.cut, r.err = kernelStep(old, in, fault)
		if c.steps != nil {
			if len(c.steps) >= maxSteps {
				clear(c.steps)
			}
			c.steps[key] = r
		}
	}
	if r.err != nil {
		return r.err
	}
	if n.Live != nil {
		// Where the checker copies the state for each step, the daemon keeps one, with what it
		// caches from step to step.
		var b model.Batch
		if fault {
			b, _ = failing(n.Live, in)
		} else {
			b = n.Live.Step(in)
		}
		if b.Wake != r.b.Wake || !sameStep(n.Live, b, &r.k.State, r.b) {
			return fmt.Errorf("a state that took every step before this one steps unlike a copy of it")
		}
		if err := n.Live.Invariants(); err != nil {
			return fmt.Errorf("in a state that took every step: %v", err)
		}
	}
	if c.Saw != nil {
		c.Saw(in, r.b)
	}
	n.K = r.k
	n.PK = n.PK.clone()
	n.PK.fit(&n.K.State)
	if took {
		(&host{pk: n.PK, s: &n.K.State}).Took(in)
	}
	n.fit()
	if err := n.note(c, old, in, fault, r.cut, r.b); err != nil {
		return err
	}
	push(&n.Pending, r.b)
	if c.ActBeforeCommit {
		n.release(r.b)
		n.Pending[len(n.Pending)-1] = model.Batch{Replies: r.b.Replies}
	}
	return nil
}

var errFault = errors.New("a fault the checker made")

// failing steps s on in, whose first self-check fails.
func failing(s *k.State, in model.Input) (model.Batch, error) {
	failed := false
	return s.Contained(in, func(s *k.State, b model.Batch) error {
		if !failed {
			failed = true
			return errFault
		}
		return s.Asserts(b)
	})
}

// nothing is an input's kind that no input has: a step that only runs the rules.
const nothing model.IKind = 254

// drops reports whether an input of kind is lost if taking it fails: whoever gave it is told, or, for
// an event, maiD ends the session it lost track of. The rest are facts maiD must take.
func drops(kind model.IKind) bool {
	return kind == model.IEvent || kind == model.IAgent || kind == model.IView
}

// losesTrack returns the threads maiD loses track of when taking in fails: those whose session it is
// from or ended, and those it would have changed. What was only asked of maiD loses it none.
func losesTrack(old *kstate, in model.Input) []model.ThreadID {
	after := old.Clone()
	var lost []model.ThreadID
	add := func(t model.ThreadID) {
		if int(t) < len(old.Threads) && old.Threads[t].Exists && !slices.Contains(lost, t) {
			lost = append(lost, t)
		}
	}
	switch in.Kind {
	case model.ICommand, model.IAgent, model.IView:
		return nil
	case model.IEvent:
		if !taken(&old.State, in) {
			return nil
		}
		add(old.Parts[in.Part].Thread)
	case model.IRecovered:
		for t := range after.Threads {
			after.Threads[t].Open = false // clients that left are no change to follow
		}
	}
	for p, pt := range old.Parts {
		ended := in.Kind == model.IProcExited && in.Slot == pt.Slot || in.Kind == model.IRecovered && old.Procs[pt.Slot].State != model.PDown
		if ended && (pt.Session != model.SNone || awaits(&old.State, model.ParticipantID(p))) {
			add(pt.Thread)
		}
	}
	for _, c := range after.Step(in).Changes {
		switch c.Row {
		case model.RowThread:
			add(model.ThreadID(c.Key))
		case model.RowPart:
			add(after.Parts[c.Key].Thread)
		case model.RowDelivery:
			add(after.Deliveries[c.Key].Thread)
		case model.RowTurn:
			add(after.Turns[c.Key].Thread)
		}
	}
	return lost
}

// kernelStep steps a copy of old and runs every check that needs only the kernel: its own
// asserts, reconciling the dirty set against reconciling everything, undoing the step, and the
// changes it reports against the rows that changed.
func kernelStep(old *kstate, in model.Input, fault bool) (out *kstate, b model.Batch, cut []model.ThreadID, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
		}
	}()
	s := old.Clone()
	if fault {
		if b, err = failing(&s, in); !errors.Is(err, errFault) || errors.Is(err, k.ErrStop) {
			return nil, b, nil, err
		}
		cut = losesTrack(old, in)
		if drops(in.Kind) {
			in = model.Input{Kind: nothing}
		}
		if err := checkChanges(&old.State, &s, in, b); err != nil {
			return nil, b, nil, err
		}
		if (in.Kind == model.ICommand || in.Kind == nothing) && len(cut) == 0 && (len(b.Effects) > 0 ||
			slices.ContainsFunc(b.Changes, func(c model.Change) bool { return c.Row != model.RowClient })) {
			return nil, b, nil, fmt.Errorf("a step that failed still changed %v and sent %v", b.Changes, b.Effects)
		}
	} else {
		full := old.Clone()
		fb := full.StepAll(in)
		b = s.Step(in)
		if !sameStep(&s, b, &full, fb) {
			return nil, b, nil, fmt.Errorf("reconciling the dirty set differs from reconciling everything")
		}
		if fb = full.StepAll(model.Input{Kind: nothing}); len(fb.Changes)+len(fb.Effects) > 0 {
			return nil, b, nil, fmt.Errorf("the rules weren't done: run again, they change %v and send %v", fb.Changes, fb.Effects)
		}
		u := s.Undone()
		if !same(&u, &old.State, encodeState) {
			return nil, b, nil, fmt.Errorf("undoing the step doesn't restore the state before it")
		}
		if err := checkChanges(&old.State, &s, in, b); err != nil {
			return nil, b, nil, err
		}
		if err := s.Asserts(b); err != nil {
			return nil, b, nil, err
		}
	}
	if err := s.Invariants(); err != nil {
		return nil, b, nil, fmt.Errorf("the step's self-checks, over what it touched, missed: %v", err)
	}
	return newState(s.Clone(), b.Wake), b, cut, nil
}

// commit lets the disk catch up with the kernel, then releases what waited for it.
func commit(m *Node) error {
	m.D, m.PD = m.K, m.PK
	if len(m.Segs) > 0 {
		m.Journaled = len(m.Segs[len(m.Segs)-1].Inputs)
	}
	for s, p := range m.D.Procs {
		if p.State == model.PKilling {
			m.Slots[s].Forced = p.Gen
		}
	}
	for d, dl := range m.D.Deliveries {
		m.Deliveries[d].Resends = max(m.Deliveries[d].Resends, int8(dl.Resends))
	}
	for _, b := range m.Pending {
		m.release(b)
		for _, r := range b.Replies {
			if r.Result == model.ROK && !r.Replay {
				a := at(&m.Acked, r.Seq)
				if *a++; *a > 1 {
					return fmt.Errorf("command seq %d acknowledged as applied twice", r.Seq)
				}
			}
		}
	}
	m.Pending = nil
	return nil
}

func (n *Node) release(b model.Batch) {
	for _, e := range b.Effects {
		push(&n.Slots[e.Slot].ToWorld, e)
	}
}

// crash ends the daemon: memory and everything not yet committed are gone; children die with
// it (supervisor containment); the client reconnects and learns lastSeq.
func (n *Node) crash(c *Config) {
	for s := range n.Slots {
		n.die(c, s)
		w := &n.Slots[s]
		w.ToWorld, w.ToKernel, w.FromSup, w.FromMCP = nil, nil, nil, nil
	}
	n.K, n.PK, n.Pending, n.FromClient = n.D, n.PD, nil, nil
	if n.Live != nil {
		s := n.D.Clone()
		n.Live = &s
	}
	n.Slots, n.Parts = n.Slots[:len(n.D.Procs)], n.Parts[:len(n.D.Parts)]
	n.Sent = n.D.Clients[0].LastSeq
	if len(n.Segs) > 0 {
		// The daemon journals what it commits: the inputs since are lost with it.
		last := &n.Segs[len(n.Segs)-1]
		last.Inputs = last.Inputs[:n.Journaled:n.Journaled]
		push(&n.Segs, Seg{Snapshot: n.D.Clone()})
		n.Journaled = 0
	}
}

// emit sends the kernel an event of p's session.
func (n *Node) emit(p model.ParticipantID, in model.Input) {
	slot := n.K.Parts[p].Slot
	in.Kind, in.Part, in.Slot, in.Gen = model.IEvent, p, slot, n.Slots[slot].Gen
	push(&n.Slots[slot].ToKernel, in)
}

// die ends slot's process and every session on it.
func (n *Node) die(c *Config, slot int) {
	n.Slots[slot].Alive, n.Slots[slot].Hung = false, false
	for p := range n.Parts {
		if n.K.Parts[p].Slot == slot {
			w := &n.Parts[p]
			w.sessW = sessW{Lost: w.Lost || c.NoResume && w.Open, Fresh: w.Fresh}
		}
	}
}

// exit is die, and the supervisor's word of it.
func (n *Node) exit(c *Config, slot int) {
	n.die(c, slot)
	push(&n.Slots[slot].FromSup, model.Input{Kind: model.IProcExited, Slot: slot, Gen: n.Slots[slot].Gen})
}

// reads has p's agent read the first of the messages that wait for it.
func (n *Node) reads(p model.ParticipantID) {
	e := pop(&n.Parts[p].Unread)
	n.emit(p, model.Input{Ev: model.EvAccepted, Effect: e.ID, Delivery: e.Delivery, Turn: takePrompt(n, e)})
}

// endTurn ends p's running turn in the world, by its own end or an interrupt, and records it. The
// messages it didn't read come back, but Claude Code goes on with them if nobody stopped it.
func (n *Node) endTurn(p model.ParticipantID, interrupted, failed bool) {
	w := &n.Parts[p]
	if w.Rec.Turn == w.Turn {
		w.Rec.Done = true
	}
	n.emit(p, model.Input{Ev: model.EvTurnEnded, Turn: w.Turn, Failed: failed})
	w.Turn, w.Interrupted = 0, false
	switch {
	case len(w.Unread) == 0:
	case !interrupted && folds(n, p):
		n.reads(p)
	default:
		for _, e := range w.Unread {
			n.emit(p, model.Input{Ev: model.EvRejected, Effect: e.ID})
		}
		w.Unread = nil
	}
}

// interrupted ends p's turn if an interrupt waited only for its requests.
func (n *Node) interrupted(p model.ParticipantID) {
	if w := &n.Parts[p]; w.Interrupted && !w.asks() {
		n.stopTurn(p)
	}
}

// stopTurn ends p's running turn by its interrupt, which Claude Code reports as an error
// (`error_during_execution`).
func (n *Node) stopTurn(p model.ParticipantID) { n.endTurn(p, true, folds(n, p)) }

func (n *Node) endTask(p model.ParticipantID, task model.ItemID) {
	n.emit(p, model.Input{Ev: model.EvItem, ItemKind: model.ItemTask, Item: task, Status: model.ItemDone})
	w := &n.Parts[p]
	w.Tasks = slices.DeleteFunc(slices.Clone(w.Tasks), func(t taskW) bool { return t.Item == task })
}

func promptTakeable(n *Node, e model.Effect) bool {
	s, w := n.Slots[e.Slot], n.Parts[e.Part]
	if !s.Alive || s.Hung || s.Gen != e.Gen || !w.Open {
		return false
	}
	if w.Turn == 0 {
		return !w.Stale && (!e.Steer || folds(n, e.Part))
	}
	return w.Turn == e.Turn || folds(n, e.Part)
}

// folds reports whether p's agent takes a message at any time, as Claude Code does: into the turn
// that runs, or as one of its own.
func folds(n *Node, p model.ParticipantID) bool {
	pt := n.K.Parts[p]
	return n.K.Procs[pt.Slot].Caps.Steer && n.K.Instances[pt.Instance].Scope == model.ScopeSession
}

// takePrompt gives e's message to its agent, and returns the turn it starts or joins.
func takePrompt(n *Node, e heard) model.TurnID {
	w := &n.Parts[e.Part]
	n.Deliveries[e.Delivery].Taken++
	n.Deliveries[e.Delivery].Key = w.Key
	w.Ctx = append(slices.Clip(w.Ctx), e.Missed...)
	if w.Turn != 0 {
		*at(&n.Had, w.Turn) = int8(len(w.Ctx))
		return w.Turn
	}
	n.NextTurn++
	*at(&n.Had, n.NextTurn) = int8(len(w.Ctx))
	w.Rec = recW{Turn: n.NextTurn, Delivery: e.Delivery, Title: w.Rec.Title}
	w.Turn = n.NextTurn
	return w.Turn
}

func worldHandle(c *Config, n *Node, e heard) {
	s := &n.Slots[e.Slot]
	switch e.Kind {
	case model.EStart:
		s.Gen, s.Alive, s.Hung = e.Gen, true, false
		push(&s.FromSup, model.Input{Kind: model.IProcStarted, Slot: e.Slot, Gen: e.Gen, Caps: c.caps()})
		return
	case model.EKill, model.EStop:
		if !s.Alive || s.Gen != e.Gen {
			return
		}
		// A kill ends only the generation it named, as committed before it left.
		if e.Kind == model.EKill && n.D.Procs[e.Slot].State != model.PKilling {
			push(&n.Violations, fmt.Sprintf("kill of slot %d gen %d, which nothing committed named", e.Slot, e.Gen))
		}
		n.exit(c, e.Slot)
		return
	}
	perSession := n.K.Instances[n.K.Parts[e.Part].Instance].Scope == model.ScopeSession
	if !s.Alive || s.Gen != e.Gen || s.Hung {
		if e.Kind == model.EOpen && perSession && s.Released == e.Gen {
			push(&n.Violations, fmt.Sprintf("open sent to per-session slot %d gen %d after its release already ended it", e.Slot, e.Gen))
		}
		return // that process is gone (the kernel voids the effect when it learns so), or hung
	}
	w := &n.Parts[e.Part]
	answer := func(in model.Input) {
		in.Effect = e.ID
		n.emit(e.Part, in)
	}
	switch e.Kind {
	case model.EOpen:
		if o := e.Origin; o.Kind == model.OriginFork {
			src := &n.Parts[o.From]
			if log := n.D.Threads[n.D.Parts[o.From].Thread].Log; src.Lost || slices.Index(log, o.At) < src.LostAt {
				worldRefuses(n, e) // the source's session no longer has the turn
				return
			}
		}
		if e.Origin.Kind == model.OriginImport && w.Lost && !c.NoResume {
			worldRefuses(n, e)
			return
		}
		if e.Origin.Kind == model.OriginNew && e.Session != sessionName(e.Part, w.Key) {
			w.Lost = true // maiD never recorded the last one: a crash came first
		}
		if w.Fresh || w.Lost {
			w.Ctx = nil
		}
		if w.Lost {
			w.LostAt = len(n.D.Threads[e.Thread].Log)
			w.Rec.Title = ""
		}
		opened := model.Input{Ev: model.EvOpened, New: e.Origin.Kind == model.OriginNew && (w.Lost || w.Fresh || !w.Made)}
		if opened.New || e.Origin.Kind != model.OriginNew {
			w.Key++
		}
		opened.Text = sessionName(e.Part, w.Key)
		for _, d := range e.Asks {
			switch {
			case c.NoResume || c.Vague || opened.New:
			case n.has(e.Part, d):
				push(&opened.Has, model.HasIt)
			default:
				push(&opened.Has, model.HasNot)
			}
		}
		w.sessW, w.Made = sessW{Open: true}, true
		if o := e.Origin; o.Kind == model.OriginFork {
			// The forked session holds what its source's did through turn At: the source's own
			// turns and the turns handed to it.
			w.Ctx, w.Rec.Title = nil, n.Parts[o.From].Rec.Title
			for _, id := range n.D.Threads[e.Thread].Log {
				if findTurn(&n.D.State, id).Part == o.From || slices.Contains(n.had(o), id) {
					push(&w.Ctx, id)
				}
			}
		}
		for _, st := range e.Settings {
			if strings.HasPrefix(st.Value, "r") {
				st.Value = defaultSetting
			}
			w.Settings = setSetting(w.Settings, st)
		}
		opened.Settings = w.Settings
		answer(opened)
		if w.Rec.Title != "" {
			n.emit(e.Part, model.Input{Ev: model.EvTitle, Text: w.Rec.Title})
		}
	case model.ETitle:
		w.Rec.Title = e.Text
		answer(model.Input{Ev: model.EvDone})
	case model.EConfigure:
		// A refusal changes nothing, as Codex refuses a settings update whole.
		result := model.EvDone
		if slices.ContainsFunc(e.Settings, func(st model.Setting) bool { return strings.HasPrefix(st.Value, "r") }) {
			result = model.EvFailed
		} else {
			for _, st := range e.Settings {
				w.Settings = setSetting(w.Settings, st)
			}
		}
		var has []model.Setting
		for _, st := range e.Settings {
			if v, ok := setting(w.Settings, st.ID); ok {
				has = append(has, model.Setting{ID: st.ID, Value: v})
			}
		}
		answer(model.Input{Ev: result, Settings: has})
	case model.EPrompt:
		if !promptTakeable(n, e.Effect) {
			// A steer whose turn has ended, or a session that ran turns outside maiD: the
			// adapter compares the session file with what maiD recorded, before sending.
			answer(model.Input{Ev: model.EvRejected, Stale: !e.Steer && w.Open && w.Turn == 0 && w.Stale})
			return
		}
		if w.Turn != 0 {
			push(&w.Unread, e)
			return
		}
		answer(model.Input{Ev: model.EvAccepted, Delivery: e.Delivery, Turn: takePrompt(n, e)})
	case model.EInterrupt:
		// An agent waiting on an answer can't end its turn: ACP requires the client to answer
		// open permission requests with cancelled.
		switch {
		case w.Turn != e.Turn || w.Hung:
		case w.asks():
			w.Interrupted = true
		default:
			n.stopTurn(e.Part)
		}
		answer(model.Input{Ev: model.EvDone})
	case model.ERespond:
		if !w.closes(e.Request) {
			answer(model.Input{Ev: model.EvFailed})
			return
		}
		n.Responds[e.Request]++
		answer(model.Input{Ev: model.EvDone})
		n.interrupted(e.Part)
	case model.EStopTask:
		if w.runs(e.Item) {
			n.endTask(e.Part, e.Item)
		}
		answer(model.Input{Ev: model.EvDone})
	case model.ERelease:
		switch {
		case e.Why == model.WhyCut:
			if w.Hung {
				return // its turn ignores the interrupt, so the session doesn't end
			}
		case w.Turn != 0 || len(w.Tasks) > 0 && e.Why != model.WhyPerson:
			// A session with work keeps it: Claude Code at stdin EOF finishes its work first. The
			// kernel learns it by the failure. A person who ends the session ends its task with it.
			answer(model.Input{Ev: model.EvFailed})
			return
		}
		w.sessW = sessW{Lost: w.Lost || c.NoResume && w.Open, Fresh: w.Fresh}
		// Its agent's calls go with it: their credential was the session's.
		s.FromMCP = slices.DeleteFunc(slices.Clone(s.FromMCP), func(in model.Input) bool { return in.Part == e.Part })
		answer(model.Input{Ev: model.EvDone})
		if perSession { // Claude Code exits once its session ends
			s.Released = e.Gen
			n.exit(c, e.Slot)
		}
	}
}

// canRefuse reports whether e's provider can turn it down: a process that never starts (the
// agent isn't installed), or anything a session is asked but to end when cut, or to change its
// settings, where the values that start with "r" are refused.
func canRefuse(n *Node, e model.Effect) bool {
	s := &n.Slots[e.Slot]
	return e.Kind == model.EStart || e.Part != model.NoPart && s.Alive && s.Gen == e.Gen && !s.Hung && e.Kind != model.EConfigure && e.Why != model.WhyCut
}

func worldRefuses(n *Node, e heard) {
	if e.Kind == model.EStart {
		push(&n.Slots[e.Slot].FromSup, model.Input{Kind: model.IProcExited, Slot: e.Slot, Gen: e.Gen})
		return
	}
	w, ev := &n.Parts[e.Part], model.EvFailed
	switch e.Kind {
	case model.EOpen:
		w.Fresh = w.Fresh || e.Origin.Kind == model.OriginFork
	case model.EPrompt:
		ev = model.EvRejected // too large a message, or a turn that takes no steer (Codex's review and compact turns)
	case model.EInterrupt:
		w.Hung = w.Turn == e.Turn // the turn goes on
	case model.ERespond:
		w.closes(e.Request) // the agent withdrew it
	}
	n.emit(e.Part, model.Input{Ev: ev, Effect: e.ID})
	if e.Kind == model.ERespond {
		n.interrupted(e.Part)
	}
}

// had is the others' turns o's source had been given when the turn forked at began, and still has.
func (n *Node) had(o model.Origin) []model.TurnID {
	ctx := n.Parts[o.From].Ctx
	return ctx[:min(len(ctx), int(n.Had[o.At]))]
}

func findTurn(s *k.State, id model.TurnID) *model.Turn {
	for i := range s.Turns {
		if s.Turns[i].ID == id {
			return &s.Turns[i]
		}
	}
	return nil
}
