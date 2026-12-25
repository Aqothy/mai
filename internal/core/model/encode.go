package model

import "encoding/binary"

// Enc appends a canonical encoding: equal states encode to equal bytes.
type Enc struct {
	B []byte
	// NoRevs leaves revisions out. No rule reads a revision's value, so states that differ
	// only in their revisions behave alike: the checker merges them.
	NoRevs bool
}

func (e *Enc) Rev(r Rev) {
	if !e.NoRevs {
		e.I(int(r))
	}
}

func (e *Enc) I(v int) {
	ux := uint64(v) << 1
	if v < 0 {
		ux = ^ux
	}
	if ux < 0x80 {
		e.B = append(e.B, byte(ux))
		return
	}
	e.B = binary.AppendUvarint(e.B, ux)
}

func (e *Enc) I64(v int64) {
	ux := uint64(v) << 1
	if v < 0 {
		ux = ^ux
	}
	if ux < 0x80 {
		e.B = append(e.B, byte(ux))
		return
	}
	e.B = binary.AppendUvarint(e.B, ux)
}
func (e *Enc) U(v uint8)   { e.B = append(e.B, v) }
func (e *Enc) S(v string) {
	e.I(len(v))
	e.B = append(e.B, v...)
}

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
	e.I(len(x.Asks))
	for _, d := range x.Asks {
		e.I(int(d))
	}
	e.I(int(x.Turn))
	e.Bool(x.Steer)
	e.I(x.Lo)
	e.I(x.Hi)
	e.I(x.Own)
	e.U(uint8(x.Why))
	e.S(x.Text)
	e.I(int(x.Item))
	e.I(int(x.Request))
	e.Origin(x.Origin)
	e.Settings(x.Settings)
}

func (e *Enc) Input(in Input) {
	e.U(uint8(in.Kind))
	e.I64(in.At)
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
	e.Bool(in.New)
	e.I(len(in.Has))
	for _, h := range in.Has {
		e.U(uint8(h))
	}
	e.Bool(in.Stale)
	e.Bool(in.Failed)
	e.I(in.Key)
	e.Bool(in.Open)
	e.Bool(in.Steer)
	e.Bool(in.Tree)
	e.Bool(in.Force)
	e.Bool(in.Archive)
	e.Bool(in.Pin)
	e.U(uint8(in.Fields))
	e.S(in.Text)
	e.I(in.TextLen)
	e.S(in.Path)
	e.I(in.Index)
	e.I(int(in.Instance))
	e.I(int(in.Project))
	e.U(uint8(in.Scope))
	e.S(in.Provider)
	e.Caps(in.Caps)
	e.Settings(in.Settings)
	e.I(int(in.Item))
	e.U(uint8(in.ItemKind))
	e.U(uint8(in.Status))
	e.I(int(in.Request))
	e.U(uint8(in.ReqKind))
}

func (e *Enc) Batch(b Batch) {
	e.Rev(b.Rev)
	e.I(len(b.Changes))
	for _, c := range b.Changes {
		e.Rev(c.Rev)
		e.U(uint8(c.Row))
		e.I(c.Key)
		e.U(uint8(c.Op))
		if c.Item != nil {
			e.Item(*c.Item)
		}
		e.I(c.Offset)
		e.S(c.Text)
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
		e.Rev(r.Rev)
		e.Bool(r.Replay)
	}
	e.I64(b.Wake)
}

func (e *Enc) Thread(th Thread) {
	e.Bool(th.Exists)
	e.Bool(th.Deleted)
	e.S(th.Title)
	e.Bool(th.Pinned)
	e.Bool(th.Draft)
	e.I(int(th.Project))
	e.I(int(th.Address))
	e.I(len(th.Parts))
	for _, p := range th.Parts {
		e.I(int(p))
	}
	e.I(len(th.Queue))
	for _, d := range th.Queue {
		e.I(int(d))
	}
	e.I(len(th.Children))
	for _, c := range th.Children {
		e.I(int(c))
	}
	e.U(uint8(th.Hold))
	e.I(int(th.Parent))
	e.I(int(th.By))
	e.Bool(th.Owes)
	e.Bool(th.Open)
	e.I64(th.LastActive)
	e.Bool(th.Archived)
	e.I(len(th.Log))
	for _, id := range th.Log {
		e.I(int(id))
	}
	e.Origin(th.Origin)
	e.Rev(th.Rev)
}

func (e *Enc) Part(p Participant) {
	e.I(int(p.Thread))
	e.I(int(p.Instance))
	e.I(p.Slot)
	e.U(uint8(p.Session))
	e.I(int(p.Running))
	e.I(p.Seen)
	e.I(p.Lost)
	e.I(p.Tasks)
	e.Bool(p.Stale)
	e.Bool(p.Refused)
	e.Settings(p.Settings)
	e.Settings(p.Pending)
	e.Bool(p.PendingTitle)
	e.S(p.SessionTitle)
	e.Rev(p.Rev)
}

func (e *Enc) Delivery(d Delivery) {
	e.I(int(d.Thread))
	e.I(int(d.To))
	e.U(uint8(d.State))
	e.U(uint8(d.Held))
	e.Bool(d.Steer)
	e.Bool(d.Stopping)
	e.Bool(d.Unsure)
	e.I(d.Resends)
	e.I(int(d.Turn))
	e.U(uint8(d.Kind))
	e.I(int(d.From))
	e.I(d.Lo)
	e.I(d.Hi)
	e.Rev(d.Rev)
}

func (e *Enc) Turn(t Turn) {
	e.I(int(t.ID))
	e.I(int(t.Thread))
	e.I(int(t.Part))
	e.Bool(t.Running)
	e.Bool(t.Stopping)
	e.Bool(t.Interrupted)
	e.Bool(t.NoSteer)
	e.I(t.Seen)
	e.Rev(t.Rev)
}

func (e *Enc) Proc(p Proc) {
	e.I(int(p.Instance))
	e.I(int(p.Project))
	e.I(len(p.Parts))
	for _, q := range p.Parts {
		e.I(int(q))
	}
	e.U(uint8(p.State))
	e.I(int(p.Gen))
	e.Caps(p.Caps)
	e.Rev(p.Rev)
}

func (e *Enc) Client(c Client) {
	e.I(c.LastSeq)
	e.I(len(c.Results))
	for _, r := range c.Results {
		e.I(r.Seq)
		e.U(uint8(r.Result))
		e.Rev(r.Rev)
	}
	e.Rev(c.Rev)
}

func (e *Enc) Spawn(sp Spawn) {
	e.I(sp.Key)
	e.I(int(sp.Child))
	e.Rev(sp.Rev)
}

func (e *Enc) Instance(in Instance) {
	e.Bool(in.Exists)
	e.S(in.Provider)
	e.U(uint8(in.Scope))
	e.I(in.Slot)
	e.S(in.Settings)
	e.Rev(in.Rev)
}

func (e *Enc) Caps(c Caps) {
	e.Bool(c.Steer)
	e.Bool(c.Resumable)
	e.Bool(c.StopTask)
	e.Bool(c.Fork)
}

func (e *Enc) Project(p Project) {
	e.Bool(p.Exists)
	e.S(p.Name)
	e.S(p.Path)
	e.Rev(p.Rev)
}

func (e *Enc) Item(it Item) {
	e.Bool(it.Exists)
	e.I(int(it.Thread))
	e.I(int(it.Part))
	e.I(int(it.Turn))
	e.U(uint8(it.Kind))
	e.U(uint8(it.Status))
	e.S(it.Fields)
	e.I(len(it.Segs))
	for _, seg := range it.Segs {
		e.S(seg)
	}
	e.I(it.Len)
	e.Rev(it.MetaRev)
	e.Rev(it.Rev)
}

func (e *Enc) Request(r Request) {
	e.Bool(r.Exists)
	e.I(int(r.Thread))
	e.I(int(r.Part))
	e.I(int(r.Turn))
	e.U(uint8(r.Kind))
	e.U(uint8(r.State))
	e.S(r.Answer)
	e.Rev(r.Rev)
}

func (e *Enc) Settings(ss []Setting) {
	e.I(len(ss))
	for _, s := range ss {
		e.S(s.ID)
		e.S(s.Value)
	}
}

func (e *Enc) Origin(o Origin) {
	e.U(uint8(o.Kind))
	e.I(int(o.From))
	e.I(int(o.At))
	e.S(o.Key)
	e.U(uint8(o.Via))
}
