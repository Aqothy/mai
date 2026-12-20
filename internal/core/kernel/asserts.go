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
			for _, p := range s.slotView(e.Slot) {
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
			if e.Kind == model.ERespond {
				if rq := s.Requests[e.Request]; rq.State != model.ReqAnswering || rq.Answer == "" {
					return fmt.Errorf("request %d answered in state %d, empty answer %v", e.Request, rq.State, rq.Answer == "")
				}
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
			}
			for _, p := range s.Threads[e.Thread].Parts { // one turn per thread
				if p != e.Part && s.Parts[p].Running != 0 {
					return fmt.Errorf("prompt to p%d while p%d's turn runs in t%d", e.Part, p, e.Thread)
				}
			}
			if k := s.Deliveries[e.Delivery].Kind; !e.Steer && (k == model.DBrief || k == model.DReply) &&
				s.MaxRunning > 0 && s.agentLoad(e.Thread) > s.MaxRunning {
				return fmt.Errorf("prompt to t%d past its tree's MaxRunning", e.Thread)
			}
			if !e.Steer && s.overHops(e.Delivery) {
				return fmt.Errorf("prompt to t%d past the hop limit", e.Thread)
			}
		case model.EInterrupt:
			if h := s.Threads[e.Thread].Hold; h != model.HoldStopped && h != model.HoldFrozen {
				return fmt.Errorf("interrupt issued on t%d, which isn't stopped", e.Thread)
			}
		case model.ERelease:
			if err := s.releaseAsserts(e); err != nil {
				return err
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
			busy := s.running(dl.From) != 0 || s.checking(dl.From)
			for _, e := range s.Inflight {
				busy = busy || (e.Thread == dl.From && (e.Kind == model.EPrompt || e.Kind == model.EProbe))
			}
			if len(ch.Queue) > 0 {
				st := s.Deliveries[ch.Queue[0]].State
				busy = busy || st == model.DDispatching || st == model.DUncertain || ch.Hold == model.HoldNone
			}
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

// releaseAsserts checks an automatic release against the state after the step: the session
// had nothing a release would cut or lose, an idle release only touched an unwatched thread
// quiet for IdleAfter, and pressure took a watched one only when no unwatched one was idle.
func (s *State) releaseAsserts(e model.Effect) error {
	pt, th := s.Parts[e.Part], s.Threads[e.Thread]
	switch e.Why {
	case model.WhyPerson:
		return nil
	case model.WhyStale:
		if pt.Running != 0 || pt.Tasks != 0 {
			return fmt.Errorf("stale session of p%d released under a turn or task", e.Part)
		}
		return nil
	}
	quiet := func(p model.ParticipantID) bool {
		pt := s.Parts[p]
		// A session that can't be reopened may go only while its thread has no message.
		empty := len(s.index().delivers[pt.Thread]) == 0 && len(s.Threads[pt.Thread].Log) == 0
		return (s.caps(p).Resumable || empty) && pt.Running == 0 && !s.waiting(p) && pt.Tasks == 0 &&
			pt.Cut == model.CutNone
	}
	// another reports whether a session the rule should have taken first is warm: open, quiet,
	// unwatched, and matching better.
	another := func(better func(o model.Thread) bool) (model.ParticipantID, bool) {
		for _, p := range s.liveParts() {
			o := s.Parts[p]
			ot := s.Threads[o.Thread]
			if p != e.Part && ot.Exists && !ot.Open && o.Session == model.SLive && ot.Hold != model.HoldFrozen &&
				quiet(p) && better(ot) {
				return p, true
			}
		}
		return 0, false
	}
	if !quiet(e.Part) {
		return fmt.Errorf("released p%d's session while it has work (turn %d, queue %v, tasks %d, resumable %v)",
			e.Part, pt.Running, th.Queue, pt.Tasks, s.caps(e.Part).Resumable)
	}
	switch e.Why {
	case model.WhyIdle:
		if th.Open || s.Now-th.LastActive < s.IdleAfter {
			return fmt.Errorf("idle release of p%d, which a client shows or was active %d ticks ago", e.Part, s.Now-th.LastActive)
		}
	case model.WhyWarm:
		if th.Open {
			return fmt.Errorf("warm set released p%d, which a client shows", e.Part)
		}
		if p, ok := another(func(o model.Thread) bool { return o.LastActive < th.LastActive }); ok {
			return fmt.Errorf("warm set released p%d before the less recently active p%d", e.Part, p)
		}
	case model.WhyPressure:
		if p, ok := another(func(model.Thread) bool { return true }); th.Open && ok {
			return fmt.Errorf("pressure released p%d, which a client shows, while unwatched p%d was idle", e.Part, p)
		}
	}
	return nil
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
	for i := range s.Items {
		if err := s.itemOK(i, model.Item{}); err != nil {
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
	for _, i := range touched(&u.items, len(s.Items)) {
		var pre model.Item
		if j := slices.Index(u.items.ids, i); j >= 0 {
			pre = u.items.rows[j]
		}
		if err := s.itemOK(i, pre); err != nil {
			return err
		}
	}
	for _, r := range touched(&u.requests, len(s.Requests)) {
		if err := s.requestOK(r); err != nil {
			return err
		}
	}
	return nil
}

// touched lists the rows of a collection of length n that the step wrote or added.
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
	uncertain := h != 0 && s.Deliveries[h].State == model.DUncertain && s.Deliveries[h].To == p
	if (pt.Cut == model.CutMessage || pt.Cut == model.CutCheckOnly) && !uncertain && s.Threads[pt.Thread].Hold != model.HoldFrozen {
		return fmt.Errorf("p%d: cut %d with no message of its own on its way in to check", p, pt.Cut)
	}
	return nil
}

// turnOK checks the turn at index i; with partOK, a participant runs at most one turn.
func (s *State) turnOK(i int) error {
	if tu := s.Turns[i]; tu.Running && s.Parts[tu.Part].Running != tu.ID {
		return fmt.Errorf("p%d: turn %d runs but the participant names %d", tu.Part, tu.ID, s.Parts[tu.Part].Running)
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
	if h := s.head(t); h != 0 && th.Hold != model.HoldFrozen {
		if dl := s.Deliveries[h]; dl.State == model.DUncertain && s.Parts[dl.To].Cut == model.CutNone {
			return fmt.Errorf("thread %d: d%d is uncertain with no check pending", t, h)
		}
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

// itemOK checks item i, whose text grew from pre's.
func (s *State) itemOK(i int, pre model.Item) error {
	it := s.Items[i]
	if !it.Exists {
		return nil
	}
	if s.Parts[it.Part].Thread != it.Thread || it.Len < pre.Len {
		return fmt.Errorf("item %d: thread %d, participant %d's thread %d, length %d from %d", i, it.Thread, it.Part,
			s.Parts[it.Part].Thread, it.Len, pre.Len)
	}
	if len(it.Segs) == 0 {
		return nil // settled turn's text freed or redacted snapshot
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
		!reflect.DeepEqual(kept.delivers, built.delivers) || !reflect.DeepEqual(kept.tasks, built.tasks) ||
		!reflect.DeepEqual(kept.turnItems, built.turnItems) || !reflect.DeepEqual(kept.folderSlots, built.folderSlots) {
		return fmt.Errorf("the kernel's index differs from its rows")
	}
	for _, p := range built.live {
		if !slices.Contains(kept.live, p) {
			return fmt.Errorf("p%d may have a session or work, but isn't live", p)
		}
	}
	return nil
}
