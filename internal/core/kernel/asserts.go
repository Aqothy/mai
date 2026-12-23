package kernel

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Asserts are the kernel's self-checks on one step: what it issued and created, given the
// state after the step, and its state's invariants. The daemon runs them before every commit
// (Contained); the checker and a journal replay run the same ones.
func (s *State) Asserts(b model.Batch) error {
	for _, e := range b.Effects {
		killing := s.Procs[e.Slot].KillGen == e.Gen
		stopping := s.Procs[e.Slot].StopGen == e.Gen
		switch e.Kind {
		case model.EKill:
			if !killing {
				return fmt.Errorf("kill issued on slot %d gen %d, which no Force stop named", e.Slot, e.Gen)
			}
		case model.EStop:
			if !stopping {
				return fmt.Errorf("stop issued on slot %d gen %d without StopGen", e.Slot, e.Gen)
			}
			for _, p := range s.onSlot(e.Slot) {
				if o := s.Parts[p]; o.Slot == e.Slot && (o.Session != model.SNone || o.Running != 0) {
					return fmt.Errorf("polite stop issued on slot %d while p%d has session %d or turn %d", e.Slot, p, o.Session, o.Running)
				}
			}
		case model.EOpen, model.EPrompt, model.EProbe, model.EStopTask, model.ERespond, model.EConfigure, model.ETitle:
			th := s.Threads[e.Thread]
			if killing || stopping {
				return fmt.Errorf("%v sent to slot %d gen %d, which is draining", e.Kind, e.Slot, e.Gen)
			}
			if th.Hold == model.HoldFrozen && (e.Kind != model.ERespond || s.Requests[e.Request].Answer != model.Cancelled) {
				return fmt.Errorf("%v sent for frozen t%d", e.Kind, e.Thread)
			}
			if e.Kind != model.EPrompt {
				break
			}
			if s.held(e.Thread) {
				return fmt.Errorf("prompt issued on held thread %d", e.Thread)
			}
			if e.Steer {
				tu := s.findTurn(e.Turn)
				if !s.caps(e.Part).Steer || tu == nil || !tu.Running || tu.Stopping || s.Parts[e.Part].Running != e.Turn {
					return fmt.Errorf("steer into t%d's turn %d, which is being stopped or has ended", e.Thread, e.Turn)
				}
				break
			}
			if r := s.running(e.Thread); r != 0 {
				return fmt.Errorf("prompt to p%d while turn %d runs in t%d", e.Part, r, e.Thread)
			}
			if byAgent(s.Deliveries[e.Delivery].Kind) && s.MaxRunning > 0 && s.agentLoad(s.root(e.Thread)) > s.MaxRunning {
				return fmt.Errorf("prompt to t%d past its tree's MaxRunning", e.Thread)
			}
			if s.overHops(e.Delivery) {
				return fmt.Errorf("prompt to t%d past the hop limit", e.Thread)
			}
		case model.EInterrupt:
			if tu := s.findTurn(e.Turn); tu == nil || !tu.Stopping {
				return fmt.Errorf("interrupt issued for t%d's turn %d, which isn't stopped", e.Thread, e.Turn)
			}
		case model.ERelease:
			// When a release is due is the checker's to judge: a later rule of the same step may change
			// what it read, and a false alarm here freezes a healthy chat.
			if pt := s.Parts[e.Part]; pt.Running != 0 || pt.Tasks != 0 && e.Why != model.WhyPerson {
				return fmt.Errorf("p%d's session released under turn %d and %d tasks", e.Part, pt.Running, pt.Tasks)
			}
		}
	}
	for d := s.undo.deliveries.n; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		switch dl.Kind {
		case model.DReply:
			// A reply carries the child's answer, so it may only appear once the child is quiet.
			ch := s.Threads[dl.From]
			if ch.Hold == model.HoldFrozen {
				break
			}
			busy := s.running(dl.From) != 0 || s.checking(dl.From) || s.taken(ch.Queue) > 0 ||
				len(ch.Queue) > 0 && !s.held(dl.From)
			if busy {
				return fmt.Errorf("reply from t%d created while it is still working", dl.From)
			}
			for _, x := range s.index().delivers[dl.Thread] {
				if o := s.Deliveries[x]; int(x) != d && o.Kind == model.DReply && o.From == dl.From {
					return fmt.Errorf("t%d replied twice", dl.From)
				}
			}
		case model.DContinue:
			if th := s.Threads[dl.Thread]; th.Hold >= model.HoldStopped {
				return fmt.Errorf("Continue created on t%d, which is stopped or frozen", dl.Thread)
			}
		}
	}
	return s.stepInvariants(b)
}

// Invariants are the assertions the kernel can make about its own state, without the world.
// They cover every row, so they run in tests, in the checker and once at startup; before each
// commit, Asserts runs the same checks over the rows the step touched.
func (s *State) Invariants() error {
	for p := range s.Parts {
		if err := s.partOK(model.ParticipantID(p)); err != nil {
			return err
		}
	}
	for t := range s.Threads {
		if err := s.threadOK(model.ThreadID(t)); err != nil {
			return err
		}
	}
	for d := 1; d < len(s.Deliveries); d++ {
		if err := s.deliveryOK(model.DeliveryID(d)); err != nil {
			return err
		}
	}
	for i := range s.Turns {
		if err := s.turnOK(i); err != nil {
			return err
		}
	}
	for i, it := range s.Items {
		if err := s.itemOK(i, it, &model.Item{}); err != nil {
			return err
		}
	}
	open := 0
	for r := range s.Requests {
		if err := s.requestOK(r); err != nil {
			return err
		}
		if s.Requests[r].Exists && s.Requests[r].State != model.ReqClosed {
			open++
		}
	}
	if open != len(s.Asking) {
		return fmt.Errorf("asking %v, but %d requests are open", s.Asking, open)
	}
	keys, children := map[int]bool{}, map[model.ThreadID]bool{}
	for _, sp := range s.Spawns {
		if keys[sp.Key] || children[sp.Child] {
			return fmt.Errorf("spawn key %d: more than one child, or child t%d spawned twice", sp.Key, sp.Child)
		}
		keys[sp.Key], children[sp.Child] = true, true
	}
	if err := s.indexOK(); err != nil {
		return err
	}
	replied := map[model.ThreadID]bool{}
	for _, dl := range s.Deliveries {
		if dl.Kind == model.DReply {
			if replied[dl.From] {
				return fmt.Errorf("t%d replied twice", dl.From)
			}
			replied[dl.From] = true
		}
	}
	for _, e := range s.Inflight {
		if err := s.fenced(e); err != nil {
			return err
		}
	}
	return nil
}

// stepInvariants runs Invariants' checks over what the last step touched: the rows it wrote
// or added, the threads and participants they belong to, and the effects it issued or
// settled. A row the step didn't touch keeps the invariants it had, so a delta costs the
// checks of its item.
func (s *State) stepInvariants(b model.Batch) error {
	u := &s.undo
	var threads, parts []int
	addThread := func(t model.ThreadID) {
		if t != model.NoThread && !slices.Contains(threads, int(t)) {
			threads = append(threads, int(t))
		}
	}
	for _, t := range touched(&u.threads, len(s.Threads)) {
		addThread(model.ThreadID(t))
	}
	for _, p := range touched(&u.parts, len(s.Parts)) {
		addThread(s.Parts[p].Thread)
	}
	for _, d := range touched(&u.deliveries, len(s.Deliveries)) {
		addThread(s.Deliveries[d].Thread)
		if err := s.deliveryOK(model.DeliveryID(d)); err != nil {
			return err
		}
	}
	for _, i := range touched(&u.turns, len(s.Turns)) {
		addThread(s.Turns[i].Thread)
		if err := s.turnOK(i); err != nil {
			return err
		}
	}
	for _, e := range b.Effects {
		addThread(e.Thread)
		if err := s.fenced(e); err != nil {
			return err
		}
	}
	for _, e := range u.inflight {
		if !slices.ContainsFunc(s.Inflight, func(x model.Effect) bool { return x.ID == e.ID }) {
			addThread(e.Thread) // settled or dropped
		}
	}
	for _, slot := range touched(&u.procs, len(s.Procs)) {
		for _, e := range s.Inflight {
			if e.Slot != slot {
				continue
			}
			if err := s.fenced(e); err != nil {
				return err
			}
		}
	}
	for _, t := range threads {
		if err := s.threadOK(model.ThreadID(t)); err != nil {
			return err
		}
		for _, p := range s.Threads[t].Parts {
			if !slices.Contains(parts, int(p)) {
				parts = append(parts, int(p))
			}
		}
	}
	for _, p := range parts {
		if err := s.partOK(model.ParticipantID(p)); err != nil {
			return err
		}
	}
	// A message taken out of a queue must have left the queued states with it; the message
	// itself may be untouched.
	for j, t := range u.threads.ids {
		for _, d := range u.threads.rows[j].Queue {
			if !slices.Contains(s.Threads[t].Queue, d) && queued(s.Deliveries[d].State) {
				return fmt.Errorf("thread %d: open d%d left its queue", t, d)
			}
		}
	}
	for j, i := range u.items.ids {
		if it := s.Items[model.ItemID(i)]; it != nil {
			if err := s.itemOK(model.ItemID(i), it, &u.items.rows[j]); err != nil {
				return err
			}
		}
	}
	for _, r := range touched(&u.requests, len(s.Requests)) {
		if err := s.requestOK(r); err != nil {
			return err
		}
	}
	return nil
}

func touched[T any](l *saved[T], n int) []int {
	if n == l.n {
		return l.ids
	}
	ids := slices.Clone(l.ids)
	for i := l.n; i < n; i++ {
		ids = append(ids, i)
	}
	return ids
}

func queued(st model.DState) bool {
	return st == model.DQueued || st == model.DDispatching || st == model.DUncertain
}

func (s *State) partOK(p model.ParticipantID) error {
	pt := s.Parts[p]
	if pt.Running != 0 {
		if tu := s.findTurn(pt.Running); tu == nil || !tu.Running || tu.Part != p {
			return fmt.Errorf("p%d names turn %d, which is not its running turn", p, pt.Running)
		}
	}
	for _, st := range []struct {
		s model.SState
		e model.EKind
	}{{model.SOpening, model.EOpen}, {model.SClosing, model.ERelease}} {
		if pt.Session == st.s && !s.inFlight(st.e, p) {
			return fmt.Errorf("p%d is in session state %d with no effect for it in flight", p, pt.Session)
		}
	}
	h := s.head(pt.Thread)
	uncertain := s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p
	if (pt.Cut == model.CutMessage || pt.Cut == model.CutCheckOnly) && !uncertain {
		return fmt.Errorf("p%d: cut %d with no message of its own on its way in to check", p, pt.Cut)
	}
	return nil
}

// turnOK checks the turn at index i; with partOK, a participant runs at most one turn.
func (s *State) turnOK(i int) error {
	tu := s.Turns[i]
	if pt := s.Parts[tu.Part]; tu.Thread != pt.Thread || tu.Running && pt.Running != tu.ID {
		return fmt.Errorf("turn %d, running %v in t%d, is of p%d, which runs %d in t%d", tu.ID, tu.Running, tu.Thread, tu.Part,
			pt.Running, pt.Thread)
	}
	return nil
}

func (s *State) threadOK(t model.ThreadID) error {
	th := s.Threads[t]
	for i, d := range th.Queue {
		dl := s.Deliveries[d]
		if slices.Contains(th.Queue[:i], d) || dl.Thread != t || s.Parts[dl.To].Thread != t {
			return fmt.Errorf("thread %d: queue %v malformed", t, th.Queue)
		}
		switch dl.State {
		case model.DQueued:
		case model.DDispatching, model.DUncertain:
			if i != 0 {
				return fmt.Errorf("thread %d: d%d is %d but not at the head", t, d, dl.State)
			}
		default:
			return fmt.Errorf("thread %d: d%d in queue with state %d", t, d, dl.State)
		}
	}
	if dl := s.Deliveries[s.head(t)]; dl.State == model.DUncertain && s.Parts[dl.To].Cut == model.CutNone {
		return fmt.Errorf("thread %d: d%d is uncertain with no check pending", t, s.head(t))
	}
	for _, c := range th.Children {
		if s.Threads[c].Parent != t {
			return fmt.Errorf("thread %d lists child %d, whose parent is %d", t, c, s.Threads[c].Parent)
		}
	}
	if th.Draft && (len(th.Log) > 0 || len(s.index().delivers[t]) > 0) {
		return fmt.Errorf("thread %d has a message but is still a draft", t)
	}
	if th.Origin.Kind != model.OriginNew && th.Origin.Via == model.ViaPending && len(th.Parts) > 0 && s.Parts[th.Parts[0]].Session == model.SLive {
		return fmt.Errorf("thread %d's session is open, but it still waits to open as a fork or import", t)
	}
	return nil
}

func (s *State) deliveryOK(d model.DeliveryID) error {
	dl := s.Deliveries[d]
	if queued(dl.State) && !slices.Contains(s.Threads[dl.Thread].Queue, d) {
		return fmt.Errorf("thread %d: open d%d missing from queue", dl.Thread, d)
	}
	if (dl.State == model.DHeld) != (dl.Held != model.HeldNo) {
		return fmt.Errorf("d%d: state %d with held reason %d", d, dl.State, dl.Held)
	}
	if tu := s.findTurn(dl.Turn); dl.State == model.DAccepted && dl.Turn != 0 && (tu == nil || tu.Part != dl.To) {
		return fmt.Errorf("d%d accepted into unknown turn %d", d, dl.Turn)
	}
	prompts := 0
	for _, e := range s.Inflight {
		if e.Kind == model.EPrompt && e.Delivery == d {
			prompts++
		}
	}
	if prompts > 1 {
		return fmt.Errorf("d%d has %d prompts in flight", d, prompts)
	}
	return nil
}

// itemOK checks item i, which may still change, and whose text grew from pre's.
func (s *State) itemOK(i model.ItemID, it, pre *model.Item) error {
	if s.settledItem(it) {
		return fmt.Errorf("item %d settled with turn %d, but is still in memory", i, it.Turn)
	}
	if s.Parts[it.Part].Thread != it.Thread || it.Len < pre.Len {
		return fmt.Errorf("item %d: thread %d, participant %d's thread %d, length %d from %d", i, it.Thread, it.Part,
			s.Parts[it.Part].Thread, it.Len, pre.Len)
	}
	if len(it.Segs) == 0 {
		return nil // a redacted journal's
	}
	n := pre.Len
	for _, seg := range it.Segs[min(len(pre.Segs), len(it.Segs)):] {
		n += len(seg)
	}
	if len(it.Segs) < len(pre.Segs) || n != it.Len {
		return fmt.Errorf("item %d: segments length %d != %d", i, n, it.Len)
	}
	return nil
}

func (s *State) requestOK(r int) error {
	rq := s.Requests[r]
	if open := rq.Exists && rq.State != model.ReqClosed; open != slices.Contains(s.Asking, model.RequestID(r)) {
		return fmt.Errorf("request %d: open %v, asking %v", r, open, s.Asking)
	}
	return nil
}

func (s *State) fenced(e model.Effect) error {
	if e.Gen != s.Procs[e.Slot].Gen {
		return fmt.Errorf("effect %d targets gen %d but slot %d is gen %d", e.ID, e.Gen, e.Slot, s.Procs[e.Slot].Gen)
	}
	return nil
}

// indexOK checks the index the steps kept against one built from the rows: the lookups equal,
// and live holds every participant that isn't dormant.
func (s *State) indexOK() error {
	if s.idx == nil {
		return nil
	}
	kept := s.idx
	s.idx = nil
	built := s.index()
	s.idx = kept
	if !reflect.DeepEqual(kept.turns, built.turns) || !reflect.DeepEqual(kept.spawns, built.spawns) ||
		!reflect.DeepEqual(kept.delivers, built.delivers) || !reflect.DeepEqual(kept.items, built.items) ||
		!reflect.DeepEqual(kept.folderSlots, built.folderSlots) {
		return fmt.Errorf("the kernel's index differs from its rows")
	}
	for _, p := range built.live {
		if !slices.Contains(kept.live, p) {
			return fmt.Errorf("p%d may have a session or work, but isn't live", p)
		}
	}
	return nil
}
