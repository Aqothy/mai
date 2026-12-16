package kernel

import "encoding/binary"

// Enc appends a canonical encoding: equal states encode to equal bytes.
type Enc struct {
	B []byte
	// NoRevs leaves revisions out. No rule reads a revision's value, so states that differ
	// only in their revisions behave alike: the checker merges them.
	NoRevs bool
}

func (e *Enc) rev(r Rev) {
	if !e.NoRevs {
		e.I(int(r))
	}
}

func (e *Enc) I(v int)   { e.B = binary.AppendVarint(e.B, int64(v)) }
func (e *Enc) U(v uint8) { e.B = append(e.B, v) }
func (e *Enc) Bool(v bool) {
	if v {
		e.B = append(e.B, 1)
	} else {
		e.B = append(e.B, 0)
	}
}

func (e *Enc) Effect(x Effect) {
	e.I(int(x.ID))
	e.U(uint8(x.Kind))
	e.I(x.Slot)
	e.I(int(x.Gen))
	e.I(int(x.Part))
	e.I(int(x.Thread))
	e.I(int(x.Delivery))
	e.I(int(x.Turn))
	e.Bool(x.Steer)
	e.I(x.Lo)
	e.I(x.Hi)
	e.U(uint8(x.Why))
}

// Input writes the fields in declaration order; the journal's decoder reads them back.
func (e *Enc) Input(in Input) {
	e.U(uint8(in.Kind))
	e.I(in.Client)
	e.I(in.Seq)
	e.U(uint8(in.Cmd))
	e.I(int(in.Thread))
	e.I(int(in.Part))
	e.I(int(in.Delivery))
	e.I(in.Slot)
	e.I(int(in.Gen))
	e.U(uint8(in.Ev))
	e.I(int(in.Effect))
	e.I(int(in.Turn))
	e.U(uint8(in.Probe))
	e.Bool(in.Finished)
	e.Bool(in.Stale)
	e.I(in.Key)
	e.Bool(in.Open)
	e.Bool(in.Steer)
	e.Bool(in.Tree)
	e.Bool(in.Force)
	e.Bool(in.Archive)
}

func (e *Enc) Batch(b Batch) {
	e.rev(b.Rev)
	e.I(len(b.Changes))
	for _, c := range b.Changes {
		e.rev(c.Rev)
		e.U(uint8(c.Row))
		e.I(c.Key)
	}
	e.I(len(b.Effects))
	for _, x := range b.Effects {
		e.Effect(x)
	}
	e.I(len(b.Replies))
	for _, r := range b.Replies {
		e.I(r.Client)
		e.I(r.Seq)
		e.U(uint8(r.Result))
	}
}

func (e *Enc) Thread(th Thread) {
	e.Bool(th.Exists)
	e.I(len(th.Parts))
	for _, p := range th.Parts {
		e.I(int(p))
	}
	e.I(len(th.Queue))
	for _, d := range th.Queue {
		e.I(int(d))
	}
	e.U(uint8(th.Hold))
	e.Bool(th.Force)
	e.I(int(th.Parent))
	e.I(int(th.By))
	e.Bool(th.Owes)
	e.I(th.Hops)
	e.Bool(th.Open)
	e.I(th.LastActive)
	e.Bool(th.Archived)
	e.I(len(th.Log))
	for _, id := range th.Log {
		e.I(int(id))
	}
	e.rev(th.Rev)
}

func (e *Enc) Part(p Participant) {
	e.I(int(p.Thread))
	e.U(uint8(p.Session))
	e.I(int(p.Running))
	e.I(p.Seen)
	e.I(p.Tasks)
	e.Bool(p.Stale)
	e.I(int(p.ForceGen))
	e.U(uint8(p.Cut))
	e.I(p.CutAt)
	e.Bool(p.AutoContinued)
	e.rev(p.Rev)
}

func (e *Enc) Delivery(d Delivery) {
	e.I(int(d.Thread))
	e.I(int(d.To))
	e.U(uint8(d.State))
	e.U(uint8(d.Held))
	e.Bool(d.Steer)
	e.I(d.Resends)
	e.I(int(d.Turn))
	e.U(uint8(d.Kind))
	e.I(int(d.From))
	e.I(d.Lo)
	e.I(d.Hi)
	e.I(d.Hops)
	e.rev(d.Rev)
}

func (e *Enc) Turn(t Turn) {
	e.I(int(t.ID))
	e.I(int(t.Thread))
	e.I(int(t.Part))
	e.Bool(t.Running)
	e.Bool(t.Stopping)
	e.Bool(t.Interrupted)
	e.Bool(t.ByAgent)
	e.rev(t.Rev)
}

func (e *Enc) Proc(p Proc) {
	e.U(uint8(p.State))
	e.I(int(p.Gen))
	e.I(int(p.KillGen))
	e.I(int(p.StopGen))
	e.rev(p.Rev)
}

func (e *Enc) Client(c Client) {
	e.I(c.LastSeq)
	e.rev(c.Rev)
}

func (e *Enc) Spawn(sp Spawn) {
	e.I(sp.Key)
	e.I(int(sp.Child))
	e.rev(sp.Rev)
}

func (e *Enc) State(s *State) {
	encodeAll(e, s.Threads, e.Thread)
	encodeAll(e, s.Parts, e.Part)
	encodeAll(e, s.Deliveries, e.Delivery)
	encodeAll(e, s.Turns, e.Turn)
	encodeAll(e, s.Procs, e.Proc)
	encodeAll(e, s.Inflight, e.Effect)
	encodeAll(e, s.Clients, e.Client)
	encodeAll(e, s.Spawns, e.Spawn)
	e.I(int(s.NextEffect))
	e.Bool(s.Shared)
	e.Bool(s.V1Stop)
	e.Bool(s.Resumable)
	e.Bool(s.NoHistory)
	e.Bool(s.Steer)
	e.I(s.IdleAfter)
	e.I(s.WarmMax)
	e.I(s.ContinueWithin)
	e.I(s.MaxDepth)
	e.I(s.MaxRunning)
	e.I(s.HopLimit)
	e.I(s.Now)
	e.rev(s.Rev)
}

func encodeAll[T any](e *Enc, rows []T, row func(T)) {
	e.I(len(rows))
	for _, r := range rows {
		row(r)
	}
}
