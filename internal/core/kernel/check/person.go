package check

import (
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strings"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// person is the checker's own record of what the person asked for and what only they can
// decide, kept beside the kernel's state: PK follows the inputs the kernel takes, PD is what
// was committed with them. What the kernel does is judged against it, and against the world's
// record of each turn, never against the kernel's own flags.
type person struct {
	Threads    []threadP
	Parts      []partP
	Deliveries []deliveryP
	Turns      []turnP
	k          uint64
}

type threadP struct {
	Stop    bool // the person's Stop applies, until they next act on the thread
	Deleted bool // by its person, or an import that failed
	// MustWait: since the person last acted on the thread, something happened that only they
	// can decide: a session ended under a turn or a message on its way in; or a turn failed; or the
	// agent refused a message, or began it and was cut, or can't tell.
	MustWait   bool
	OpenFailed bool   // opening a session failed, or its process ended first
	Why        string // what was said of that
	Archived   bool
}

type partP struct {
	Key     int    // which of its sessions (partW.Key) maiD is to have on record
	Kept    string // the one it has: the daemon's router keeps it (host)
	Opening bool   // its fork or import, which the provider can do, is to open its session
	Named   bool   // its agent is to have the thread's name, which a person chose after its own
	Untold  bool   // its agent refused that name
	Heard   string // the name its session last reported, or was given
	Want    [len(settingIDs)]want
}

// want is what one of a participant's settings should end as: the person's latest choice, or
// the agent's own change made after that choice reached the session, or what the session kept
// when it refused the choice.
type want struct {
	Value   string
	Pending bool // the person's choice hasn't been answered by a session yet
}

func (p *partP) want(setting string) *want {
	if k := slices.Index(settingIDs[:], setting); k >= 0 {
		return &p.Want[k]
	}
	return &want{} // an agent has others too, which nobody here changes
}

type deliveryP struct {
	Steer    bool // its person sent it as a steer, or sent it now
	Now      bool // it went before all that waited: sent now, moved there, or the first since a Stop or a cut
	Top      bool // it still does: no steer came since, nor did another go before all
	Stopped  bool // on its way in when its person pressed Stop: the turn it starts must end
	Canceled bool // by its person
	Unsure   bool // its session ended as it was on its way in, and no other has opened since
	// After is a message this one, a steer, goes behind: when it came, that one was on its way in
	// or about to start a turn.
	After model.DeliveryID
	Leads bool // a steer went behind it that way
}

type turnP struct {
	NoSteer     bool // its agent refused a steer
	Stopped     bool // a Stop applies to it
	Interrupted bool // its interrupt went out
}

// settingIDs are the settings the world's people and agents change: two, so a change to one
// is seen to leave the other alone.
var settingIDs = [...]string{"mode", "model"}

// A value the person chooses that starts with "r" is one the agent refuses (a model the
// account can't use); a refused value at open leaves the session on its default.
const defaultSetting = "d"

func (p *person) clone() *person {
	return &person{Threads: slices.Clone(p.Threads), Parts: slices.Clone(p.Parts),
		Deliveries: slices.Clone(p.Deliveries), Turns: slices.Clone(p.Turns)}
}

func (p *person) fit(s *k.State) {
	grow(&p.Threads, len(s.Threads))
	grow(&p.Parts, len(s.Parts))
	grow(&p.Deliveries, len(s.Deliveries))
	for _, tu := range s.Turns {
		grow(&p.Turns, int(tu.ID)+1)
	}
}

func (p *person) key() uint64 {
	if p.k == 0 {
		var h maphash.Hash
		h.SetSeed(seed)
		for _, x := range p.Threads {
			maphash.WriteComparable(&h, x)
		}
		h.WriteByte(1)
		for _, x := range p.Parts {
			maphash.WriteComparable(&h, x)
		}
		h.WriteByte(2)
		for _, x := range p.Deliveries {
			maphash.WriteComparable(&h, x)
		}
		h.WriteByte(3)
		for _, x := range p.Turns {
			maphash.WriteComparable(&h, x)
		}
		p.k = h.Sum64()
	}
	return p.k
}

// newDelivery is a message that gets the next free ID when the kernel takes it, as the daemon
// gives it.
const newDelivery model.DeliveryID = -1

// choices are the commands a client offers its person in state s: every command there is, on
// everything it applies to.
func choices(c *Config, n *Node) []*model.Input {
	s := &n.D.State
	out := make([]*model.Input, 0, 64)
	add := func(in model.Input) { out = append(out, &in) }
	inst := c.instance(len(s.Parts))
	value := func(prefix string) string { return fmt.Sprintf("%s%d", prefix, n.NextValue+1) }
	newThread := model.ThreadID(len(s.Threads))
	if gap := slices.IndexFunc(s.Threads, func(th model.Thread) bool { return !th.Exists }); gap >= 0 {
		newThread = model.ThreadID(gap)
	} else if c.Gaps {
		newThread++
	}
	room := int(newThread) < c.Threads+2
	for t, th := range s.Threads {
		t := model.ThreadID(t)
		if !th.Exists || th.Deleted {
			continue
		}
		for _, p := range th.Parts {
			pt := s.Parts[p]
			add(model.Input{Cmd: model.CSend, Thread: t, Part: p, Delivery: newDelivery})
			add(model.Input{Cmd: model.CSend, Thread: t, Part: p, Delivery: newDelivery, Steer: true})
			add(model.Input{Cmd: model.CConfig, Part: p, Settings: []model.Setting{{ID: settingIDs[0], Value: value("c")}}})
			add(model.Input{Cmd: model.CConfig, Part: p, Settings: []model.Setting{{ID: settingIDs[0], Value: value("r")}}})
			if pt.Session == model.SLive {
				add(model.Input{Cmd: model.CPartRelease, Part: p})
			}
			if room {
				add(model.Input{Cmd: model.CSpawn, Part: p, Thread: newThread, Instance: inst})
			}
		}
		if len(th.Parts) < 2 {
			add(model.Input{Cmd: model.CPartAdd, Thread: t, Instance: inst})
		}
		for _, tree := range []bool{false, true}[:1+min(1, len(th.Children))] {
			add(model.Input{Cmd: model.CStop, Thread: t, Tree: tree})
			add(model.Input{Cmd: model.CStop, Thread: t, Tree: tree, Force: true})
		}
		add(model.Input{Cmd: model.CUpdate, Thread: t, Fields: model.FieldTitle, Text: value("n")})
		add(model.Input{Cmd: model.CUpdate, Thread: t, Fields: model.FieldArchive | model.FieldPin, Archive: !th.Archived, Pin: !th.Archived})
		add(model.Input{Cmd: model.CDelete, Thread: t})
		if room && len(th.Log) > 0 {
			fork := model.Input{Cmd: model.CFork, Thread: newThread, Turn: th.Log[len(th.Log)-1], Instance: inst, Text: value("n")}
			add(fork)
			fork.Delivery = newDelivery
			add(fork)
			if len(th.Log) > 1 {
				fork.Turn = th.Log[0]
				add(fork)
			}
		}
		if len(th.Queue) > 1 {
			add(model.Input{Cmd: model.CMove, Delivery: th.Queue[len(th.Queue)-1]})
		}
	}
	for d, dl := range s.Deliveries {
		if dl.State == model.DQueued || dl.State == model.DHeld {
			add(model.Input{Cmd: model.CSendNow, Delivery: model.DeliveryID(d)})
			add(model.Input{Cmd: model.CCancel, Delivery: model.DeliveryID(d)})
		}
	}
	for r, rq := range s.Requests {
		if rq.Exists && rq.State == model.ReqOpen && rq.Answer == "" {
			add(model.Input{Cmd: model.CAnswer, Request: model.RequestID(r), Text: answerText("yes")})
			add(model.Input{Cmd: model.CAnswer, Request: model.RequestID(r), Text: answerText("no"), Stop: true})
		}
	}
	for _, i := range slices.Sorted(maps.Keys(s.Items)) {
		if s.Items[i].Kind == model.ItemTask {
			add(model.Input{Cmd: model.CItemStop, Item: i})
		}
	}
	if room {
		create := model.Input{Cmd: model.CCreate, Thread: newThread, Instance: inst, Project: model.NoProject}
		add(create)
		create.Text = value("n")
		create.Delivery, create.Settings = newDelivery, []model.Setting{{ID: settingIDs[0], Value: value("c")}}
		add(create)
		add(model.Input{Cmd: model.CImport, Thread: newThread, Instance: inst, Project: model.NoProject, Text: "k"})
	}
	for p, pr := range s.Projects {
		if pr.Exists {
			add(model.Input{Cmd: model.CProjectUpdate, Project: model.ProjectID(p), Text: "q", Path: "/q"})
			add(model.Input{Cmd: model.CProjectRemove, Project: model.ProjectID(p)})
			add(model.Input{Cmd: model.CProjectRemove, Project: model.ProjectID(p), Force: true})
			for i, in := range s.Instances {
				if in.Exists && room {
					add(model.Input{Cmd: model.CCreate, Thread: newThread, Project: model.ProjectID(p),
						Instance: model.InstanceID(i), Delivery: newDelivery})
				}
			}
		}
	}
	if !hasProject(s, 0) {
		add(model.Input{Cmd: model.CProjectAdd, Text: "p", Path: "/p"})
	}
	for i, in := range s.Instances {
		if in.Exists {
			add(model.Input{Cmd: model.CInstanceUpdate, Instance: model.InstanceID(i), Text: "v2"})
			add(model.Input{Cmd: model.CInstanceRemove, Instance: model.InstanceID(i)})
		}
	}
	if i := c.instance(1) + 1; !hasInstance(s, i) {
		add(model.Input{Cmd: model.CInstanceAdd, Instance: i, Scope: model.ScopeInstanceFolder})
	}
	return out
}

// answers are what the person does about what waits for them: they send a held message now,
// answer a request, continue a thread that has work waiting, by a message of their own, or Force stop or
// delete one whose agent ignored their Stop.
func answers(n *Node) []*model.Input {
	var out []*model.Input
	s := n.D
	for d, dl := range s.Deliveries {
		if dl.State == model.DHeld {
			out = append(out, &model.Input{Cmd: model.CSendNow, Delivery: model.DeliveryID(d)})
		}
	}
	for r, rq := range s.Requests {
		if rq.Exists && rq.State == model.ReqOpen && rq.Answer == "" {
			out = append(out, &model.Input{Cmd: model.CAnswer, Request: model.RequestID(r), Text: answerText("yes")})
		}
	}
	for t, th := range s.Threads {
		if th.Deleted {
			continue
		}
		if th.Hold == model.HoldCut || th.Hold == model.HoldOpenFailed || th.Hold == model.HoldStopped && len(th.Queue) > 0 {
			// The person continues the participant whose work was cut, if one's was.
			to := th.Address
			for _, p := range th.Parts {
				if w := n.Parts[p]; w.Rec.Turn != 0 && !w.Rec.Done && w.Turn == 0 {
					to = p
				}
			}
			out = append(out, &model.Input{Cmd: model.CSend, Thread: model.ThreadID(t), Part: to, Delivery: newDelivery, Steer: true})
		}
		if hung(n, model.ThreadID(t)) {
			out = append(out, &model.Input{Cmd: model.CStop, Thread: model.ThreadID(t), Force: true},
				&model.Input{Cmd: model.CDelete, Thread: model.ThreadID(t)})
		}
	}
	return out
}

// sent records the message a person sent with in, to a thread that was there.
func (n *Node) sent(old *kstate, in model.Input) {
	t := n.K.Parts[in.Part].Thread
	th, tk, d := old.Threads[t], n.PK.Threads[t], &n.PK.Deliveries[in.Delivery]
	first := tk.Stop || tk.MustWait
	if !in.Steer && !first {
		return
	}
	n.first(t, in.Delivery)
	d.Steer, d.Now, d.Top = in.Steer, first, first
	// A stopped turn takes nothing more, so what waits first starts the next one.
	works := slices.ContainsFunc(th.Parts, func(p model.ParticipantID) bool {
		r := old.Parts[p].Running
		return r != 0 && !n.PK.Turns[r].Stopped
	})
	// theirs reports whether message x is a person's, or an agent's answer they sent themselves.
	theirs := func(x model.DeliveryID) bool {
		return old.Deliveries[x].Kind != model.DReply || n.PK.Deliveries[x].Steer
	}
	switch {
	case first:
	case !works && len(th.Queue) > 0 && theirs(th.Queue[0]):
		d.After = th.Queue[0]
	}
	for _, x := range th.Queue {
		if !first && sent(&old.State, x) && theirs(x) {
			d.After = x
		}
	}
	if d.After != 0 {
		n.PK.Deliveries[d.After].Leads = true
	}
}

// first records that d went before all that waited in t.
func (n *Node) first(t model.ThreadID, d model.DeliveryID) {
	for _, x := range n.K.Threads[t].Queue {
		n.PK.Deliveries[x].Top = false
	}
	pk := &n.PK.Deliveries[d]
	pk.Now, pk.Top, pk.After = true, true, 0
}

// overtaken returns a message still waiting in e's thread that was to go before the one e sends,
// or 0: a steer, unless e's led one; one its person sent earlier, unless only e's is a steer; and any
// of theirs before an agent's answer. One that joins a turn passes those that can't.
func (n *Node) overtaken(e model.Effect) model.DeliveryID {
	s, pk := n.K, n.PK.Deliveries
	d := pk[e.Delivery]
	// report is an agent's answer that its person hasn't sent themselves.
	report := func(x model.DeliveryID) bool { return s.Deliveries[x].Kind == model.DReply && !pk[x].Steer }
	for _, x := range s.Threads[e.Thread].Queue {
		o := pk[x]
		switch {
		case x == e.Delivery, sent(&s.State, x), report(x), d.Now && !o.Top, e.Steer && (!o.Steer || s.Deliveries[x].To != e.Part):
		case report(e.Delivery), o.Top, x == d.After, !d.Steer && (o.Steer && !d.Leads || x < e.Delivery), d.Steer && o.Steer && x < e.Delivery:
			return x
		}
	}
	return 0
}

// proceed records a person's go-ahead on t, by a message or by sending one now.
func (n *Node) proceed(t model.ThreadID) {
	n.takenOut(t)
	n.PK.Threads[t] = threadP{}
}

// takenOut records that t, if archived, comes back with all under it, since its person works there.
func (n *Node) takenOut(t model.ThreadID) {
	if n.PK.Threads[t].Archived {
		n.archived(t, false)
	}
}

// archived records that t, with all under it, is put away or taken out.
func (n *Node) archived(t model.ThreadID, on bool) {
	for u := range n.PK.Threads {
		if u := model.ThreadID(u); !n.PK.Threads[u].Deleted && inTree(&n.K.State, u, t) {
			n.PK.Threads[u].Archived = on
		}
	}
}

// stopped records that t's work must end: what runs in it, and what is on its way in.
func (n *Node) stopped(old *kstate, t model.ThreadID) {
	if int(t) >= len(old.Threads) {
		return
	}
	for _, d := range old.Threads[t].Queue {
		if sent(&old.State, d) {
			n.PK.Deliveries[d].Stopped = true
		}
	}
	for _, p := range old.Threads[t].Parts {
		if r := old.Parts[p].Running; r != 0 {
			n.PK.Turns[r].Stopped = true
		}
	}
}

// note updates the person's record for a step the kernel took from old, and checks what it did
// against it. If it failed first (fault), cut are the threads maiD lost track of by that.
func (n *Node) note(c *Config, old *kstate, in model.Input, fault bool, cut []model.ThreadID, b model.Batch) error {
	pk := n.PK
	if fault && drops(in.Kind) {
		in = model.Input{Kind: nothing}
	}
	n.noteCuts(old, in, cut)
	switch in.Kind {
	case model.ICommand:
		if r := b.Replies[0]; !r.Replay && r.Result != model.ROutOfOrder {
			if err := n.answered(old, in, fault, b); err != nil {
				return err
			}
			if r.Result == model.ROK {
				n.noteCommand(c, old, in)
			}
		}
	case model.IEvent:
		if taken(&old.State, in) {
			if in.Ev == model.EvAppend && old.Items[in.Item] == nil {
				return fmt.Errorf("text for item %d, which maiD forgot", in.Item)
			}
			n.noteEvent(old, in)
		}
		if p := in.Part; pk.Parts[p].Kept != sessionName(p, pk.Parts[p].Key) {
			return fmt.Errorf("maiD has session %q on record for p%d, not its number %d", pk.Parts[p].Kept, p, pk.Parts[p].Key)
		}
	}
	if err := n.noteNew(c, old, in); err != nil {
		return err
	}
	for p := range pk.Parts {
		if n.K.Threads[n.K.Parts[p].Thread].Origin.Via == model.ViaNative {
			pk.Parts[p].Opening = false
		}
	}
	for _, e := range b.Effects {
		if err := n.allowed(c, e); err != nil {
			return err
		}
	}
	if err := n.stepOK(c, old, in, cut, b); err != nil {
		return err
	}
	return n.stopEnforced()
}

func (n *Node) noteCommand(c *Config, old *kstate, in model.Input) {
	pk := n.PK
	switch in.Cmd {
	case model.CSend:
		n.sent(old, in)
		n.proceed(n.K.Parts[in.Part].Thread)
	case model.CSendNow:
		n.proceed(n.K.Deliveries[in.Delivery].Thread)
		was := pk.Deliveries[in.Delivery]
		pk.Deliveries[in.Delivery] = deliveryP{Steer: true, Unsure: was.Unsure}
		n.first(n.K.Deliveries[in.Delivery].Thread, in.Delivery)
	case model.CSpawn:
		n.takenOut(n.K.Parts[in.Part].Thread)
	case model.CMove:
		n.first(n.K.Deliveries[in.Delivery].Thread, in.Delivery)
	case model.CCancel:
		pk.Deliveries[in.Delivery].Canceled = true
	case model.CUpdate:
		if in.Fields&model.FieldArchive != 0 && (in.Archive || pk.Threads[in.Thread].Archived) {
			for u := range model.ThreadID(len(old.Threads)) {
				if in.Archive && inTree(&n.K.State, u, in.Thread) && working(&old.State, u) != model.NoThread {
					n.stopped(old, u)
					pk.Threads[u].Stop = true
				}
			}
			n.archived(in.Thread, in.Archive)
		}
		if in.Fields&model.FieldTitle != 0 {
			for _, p := range n.K.Threads[in.Thread].Parts {
				pk.Parts[p].Named, pk.Parts[p].Untold = true, false
			}
		}
	case model.CConfig:
		for _, st := range in.Settings {
			pk.Parts[in.Part].Want[slices.Index(settingIDs[:], st.ID)] = want{Value: st.Value, Pending: true}
		}
	case model.CPartAdd:
		added := &pk.Parts[len(pk.Parts)-1]
		added.Named = n.K.Threads[in.Thread].Title != ""
	case model.CCreate, model.CFork, model.CImport:
		pk.Parts[n.K.Threads[in.Thread].Address].Named = n.K.Threads[in.Thread].Title != ""
		for _, st := range in.Settings {
			pk.Parts[n.K.Threads[in.Thread].Address].Want[slices.Index(settingIDs[:], st.ID)] = want{Value: st.Value, Pending: true}
		}
		if in.Cmd == model.CCreate {
			break
		}
		th := n.K.Threads[in.Thread]
		lacks := func(id model.TurnID) bool {
			return findTurn(&n.K.State, id).Part != th.Origin.From && !slices.Contains(n.had(th.Origin), id)
		}
		pk.Parts[th.Address].Opening = in.Cmd == model.CImport || c.Fork && !slices.ContainsFunc(th.Log, lacks)
	case model.CAnswer:
		if stopsBy(&old.State, in) {
			t := old.Requests[in.Request].Thread
			n.stopped(old, t)
			pk.Threads[t].Stop = true
		}
	case model.CStop:
		for u := range model.ThreadID(len(n.K.Threads)) {
			if u == in.Thread || in.Tree && inTree(&n.K.State, u, in.Thread) {
				n.stopped(old, u)
				pk.Threads[u].Stop = true
			}
		}
	}
	// Delete is a Stop that also releases the thread's sessions and cancels its messages.
	for u := range model.ThreadID(len(old.Threads)) {
		if in.Cmd == model.CDelete && inTree(&n.K.State, u, in.Thread) ||
			in.Cmd == model.CProjectRemove && old.Threads[u].Exists && old.Threads[u].Project == in.Project {
			n.deleted(old, u)
		}
	}
}

func (n *Node) deleted(old *kstate, t model.ThreadID) {
	if old.Threads[t].Deleted {
		return
	}
	n.stopped(old, t)
	n.PK.Threads[t] = threadP{Stop: true, Archived: true, Deleted: true}
}

func (n *Node) noteEvent(old *kstate, in model.Input) {
	pk, p := n.PK, in.Part
	pt, th := old.Parts[p], n.K.Threads[old.Parts[p].Thread]
	var e model.Effect // the one the event answers
	if i := slices.IndexFunc(old.Inflight, func(e model.Effect) bool { return e.ID == in.Effect }); i >= 0 && in.Effect != 0 {
		e = old.Inflight[i]
	}
	has := n.K.Parts[p].Settings
	switch in.Ev {
	case model.EvOpened:
		pk.Parts[p].Key = n.Parts[p].Key
		for _, d := range e.Asks {
			if !pk.Deliveries[d].Unsure {
				continue // its person canceled it meanwhile
			}
			pk.Deliveries[d].Unsure = false
			// What its person put before it is their decision.
			if q := old.Threads[pt.Thread].Queue; len(q) > 0 && q[0] == d && said(e, in, d) != model.HasNot {
				pk.Threads[pt.Thread].MustWait = true
			}
		}
	case model.EvAccepted:
		if d := n.K.Deliveries[in.Delivery]; d.Turn != in.Turn {
			push(&n.Violations, fmt.Sprintf("d%d went into turn %d, not %d", in.Delivery, in.Turn, d.Turn))
		}
		tu := at(&pk.Turns, in.Turn)
		tu.Stopped = tu.Stopped || pk.Deliveries[in.Delivery].Stopped || pk.Threads[pt.Thread].Stop || pk.Threads[pt.Thread].Archived
	case model.EvDone:
		if e.Kind == model.ETitle {
			pk.Parts[p].Heard = e.Text
		}
	case model.EvTurnStarted:
		// What starts on a process being killed ends with it.
		at(&pk.Turns, in.Turn).Stopped = pk.Threads[pt.Thread].Stop || pk.Threads[pt.Thread].Archived ||
			old.Procs[in.Slot].State == model.PKilling
	case model.EvTurnEnded:
		if in.Failed && !pk.Turns[in.Turn].Stopped {
			pk.Threads[pt.Thread].MustWait = true // the next message would likely fail too
		}
	case model.EvRequest:
		if r := n.K.Requests[in.Request]; r.Thread != pt.Thread || r.Part != p || r.Turn != in.Turn || r.Kind != in.ReqKind {
			push(&n.Violations, fmt.Sprintf("request %d is recorded as %+v", in.Request, r))
		}
	case model.EvFailed:
		switch {
		case e.Kind == model.EOpen && e.Origin.Kind == model.OriginFork:
			pk.Parts[p].Opening = false // the provider can't fork it, so a new session is maiD's to open
		case e.Kind == model.EOpen && !old.Threads[pt.Thread].Deleted &&
			(e.Origin.Kind == model.OriginImport && !pk.Threads[pt.Thread].Stop || n.awaited(old, p)):
			pk.Threads[e.Thread].OpenFailed, pk.Threads[e.Thread].Why = true, in.Text
			if e.Origin.Kind == model.OriginImport { // an import that fails leaves nothing
				n.deletedTree(old, e.Thread, in.Text)
			}
		case e.Kind == model.ETitle && e.Text == th.Title:
			pk.Parts[p].Untold = true
		}
	case model.EvRejected:
		if e.ID != 0 {
			d := &pk.Deliveries[e.Delivery]
			if e.Steer {
				pk.Turns[e.Turn].NoSteer = true
			}
			if !d.Stopped && !e.Steer && !in.Stale && pt.Running == 0 {
				pk.Threads[e.Thread].MustWait = true // the provider refused it: sent again, it would again
			}
			d.Stopped = false
		}
		if in.Stale && n.Parts[p].Open && n.Parts[p].Stale {
			n.Parts[p].Told = true
		}
	case model.EvTitle:
		was, repeat := old.Threads[pt.Thread].Title, in.Text == pk.Parts[p].Heard
		if (repeat || pt.PendingTitle) && th.Title != was {
			push(&n.Violations, fmt.Sprintf("t%d was renamed %q over %q, the later name", pt.Thread, th.Title, was))
		}
		pk.Parts[p].Heard = in.Text
		if th.Title == in.Text && !repeat {
			pk.Parts[p].Untold = false
			for _, q := range th.Parts {
				pk.Parts[q].Named = false
			}
		}
	case model.EvConfig:
		// Settings follow the provider's order, which is the order maiD takes its events in. Each
		// stands alone: the agent's change to one stays unless the person's change to it is still
		// on its way. Every value is new, so maiD's record shows which events it took.
		for _, st := range in.Settings {
			w := pk.Parts[p].want(st.ID)
			if v, _ := setting(has, st.ID); !w.Pending && v == st.Value {
				w.Value = v
			}
		}
	}
	// An answered change leaves what the session reports. A failed open answers nothing: its
	// settings go with the next one.
	if e.Kind == model.EConfigure || e.Kind == model.EOpen && in.Ev == model.EvOpened {
		for _, st := range e.Settings {
			w := pk.Parts[p].want(st.ID)
			if w.Pending && w.Value == st.Value {
				v, _ := setting(has, st.ID)
				*w = want{Value: v}
			}
		}
	}
}

func (n *Node) deletedTree(old *kstate, t model.ThreadID, why string) {
	for u := range model.ThreadID(len(old.Threads)) {
		if inTree(&old.State, u, t) {
			n.deleted(old, u)
		}
	}
	n.PK.Threads[t].OpenFailed, n.PK.Threads[t].Why = true, why
}

// noteCuts records what the end of a process, or of a cut thread's sessions, left for the person to
// decide: the work it cut that they hadn't stopped, or an agent that ended by itself with nothing
// running, while something waited for it.
func (n *Node) noteCuts(old *kstate, in model.Input, cut []model.ThreadID) {
	exited := func(slot int) bool {
		return in.Kind == model.IProcExited && in.Slot == slot && in.Gen == old.Procs[slot].Gen
	}
	worked := map[model.ParticipantID]bool{}
	for i, pt := range old.Parts {
		p, tk := model.ParticipantID(i), &n.PK.Threads[pt.Thread]
		if in.Kind != model.IRecovered && !exited(pt.Slot) && !slices.Contains(cut, pt.Thread) {
			continue
		}
		if r := pt.Running; r != 0 {
			worked[p] = true
			tk.MustWait = tk.MustWait || !n.PK.Turns[r].Stopped
		}
		for _, d := range old.Threads[pt.Thread].Queue {
			if sent(&old.State, d) && old.Deliveries[d].To == p {
				worked[p] = true
				dk := &n.PK.Deliveries[d]
				tk.MustWait = tk.MustWait || !dk.Stopped
				dk.Stopped, dk.Unsure = false, true
			}
		}
	}
	for i, pt := range old.Parts {
		p, th, tk, proc := model.ParticipantID(i), old.Threads[pt.Thread], &n.PK.Threads[pt.Thread], old.Procs[pt.Slot]
		died := exited(pt.Slot) && proc.State != model.PKilling &&
			(proc.State == model.PStarting || pt.Session == model.SOpening || pt.Session == model.SLive)
		if worked[p] || !died && !slices.Contains(cut, pt.Thread) || th.Deleted || tk.Stop {
			continue
		}
		importing := n.PK.Parts[p].Opening && th.Origin.Kind == model.OriginImport
		if importing || n.awaited(old, p) {
			tk.OpenFailed, tk.Why = true, "" // maiD's own fault, unless
			if !slices.Contains(cut, pt.Thread) {
				tk.Why = in.Text
			}
			if importing {
				n.deletedTree(old, pt.Thread, tk.Why)
			}
		}
	}
}

// awaited reports whether something is to happen once p's session opens: a message goes, or a
// shown draft has its options.
func (n *Node) awaited(old *kstate, p model.ParticipantID) bool {
	th, tk := old.Threads[old.Parts[p].Thread], n.PK.Threads[old.Parts[p].Thread]
	if tk.Stop || tk.MustWait || tk.OpenFailed {
		return false
	}
	if len(th.Queue) > 0 {
		return old.Deliveries[th.Queue[0]].To == p
	}
	return th.Draft && th.Open && !th.Archived && th.Address == p
}

// noteNew records the messages and threads the kernel made, and checks them: a child's answer to
// the agent that asked, once; and no message gone that nobody canceled.
func (n *Node) noteNew(c *Config, old *kstate, in model.Input) error {
	s := &n.K.State
	for d := 1; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		var was model.DState
		if d < len(old.Deliveries) {
			was = old.Deliveries[d].State
		}
		p := &n.PK.Deliveries[d]
		has := model.HasNot // what a session that opened said of it, if it was asked
		if i := slices.IndexFunc(old.Inflight, func(e model.Effect) bool { return e.ID == in.Effect && slices.Contains(e.Asks, model.DeliveryID(d)) }); i >= 0 && in.Ev == model.EvOpened {
			has = said(old.Inflight[i], in, model.DeliveryID(d))
		}
		if dl.State == model.DAccepted && was == model.DQueued && has != model.HasIt {
			return fmt.Errorf("d%d is on record as taken, though no agent said so", d)
		}
		if dl.State == model.DCanceled && was != model.DCanceled && !p.Canceled && !s.Threads[dl.Thread].Deleted {
			return fmt.Errorf("d%d to p%d is gone, though nobody canceled it", d, dl.To)
		}
		if dl.State == model.DHeld && was != model.DHeld {
			// Its agent can't tell if it has it, or refused it at rest.
			why, ok := model.HeldMaybe, has == model.HasUnknown
			if !ok {
				why = model.HeldNotArrived
				ok = in.Ev == model.EvRejected && !in.Stale && old.Parts[dl.To].Running == 0 && !slices.ContainsFunc(old.Inflight, func(e model.Effect) bool {
					return e.ID == in.Effect && e.Steer
				})
			}
			if !ok || dl.Held != why {
				return fmt.Errorf("d%d is held for reason %d after %v", d, dl.Held, in.Kind)
			}
		}
		if was != model.DNone || dl.State == model.DNone {
			continue
		}
		if s.Threads[dl.Thread].LastActive != s.Now {
			return fmt.Errorf("d%d came to t%d, which wasn't active then", d, dl.Thread)
		}
		if dl.Kind == model.DReply {
			if u := working(s, dl.From); u != model.NoThread {
				return fmt.Errorf("t%d replied, though t%d still works", dl.From, u)
			}
			if by := s.Threads[dl.From].By; dl.To != by {
				return fmt.Errorf("t%d's reply goes to p%d, not p%d", dl.From, dl.To, by)
			}
		}
	}
	for _, sp := range s.Spawns[len(old.Spawns):] {
		if by := s.Threads[sp.Child].By; !slices.Contains(c.Spawns, SpawnCall{by, sp.Key}) {
			return fmt.Errorf("t%d, made by spawn call %d, is to answer p%d, which didn't make it", sp.Child, sp.Key, by)
		}
	}
	return nil
}

// working returns a thread, t or one under it, that runs a turn, has a message to go or owes an
// answer to one of these, or NoThread.
func working(s *k.State, t model.ThreadID) model.ThreadID {
	th := s.Threads[t]
	if th.Deleted {
		return model.NoThread
	}
	if slices.ContainsFunc(th.Queue, func(d model.DeliveryID) bool { return th.Hold == model.HoldNone || sent(s, d) }) ||
		slices.ContainsFunc(th.Parts, func(p model.ParticipantID) bool { return s.Parts[p].Running != 0 }) {
		return t
	}
	for _, c := range th.Children {
		if s.Threads[c].Owes {
			return c
		}
		if u := working(s, c); u != model.NoThread {
			return u
		}
	}
	return model.NoThread
}

// allowed checks an effect against the person's record: nothing goes to an agent that its
// person stopped or must decide on first.
func (n *Node) allowed(c *Config, e model.Effect) error {
	if e.Part == model.NoPart {
		return nil
	}
	tk, pk, dk := n.PK.Threads[e.Thread], n.PK.Parts[e.Part], deliveryP{}
	if e.Kind == model.EPrompt {
		dk = n.PK.Deliveries[e.Delivery]
	}
	why := ""
	switch {
	case (e.Kind == model.EPrompt || e.Kind == model.EOpen) && tk.Stop:
		why = "after its person stopped it"
	case e.Kind == model.EPrompt && !e.Steer && slices.ContainsFunc(n.K.Threads[e.Thread].Parts, func(p model.ParticipantID) bool {
		return n.K.Parts[p].Running != 0
	}):
		why = "while a turn runs in it"
	case (e.Kind == model.EPrompt || e.Kind == model.EOpen && e.Origin.Kind != model.OriginImport) && (tk.MustWait || tk.OpenFailed):
		why = "before its person decided what a cut or a failed open left"
	case e.Kind == model.EPrompt && e.Steer && !dk.Steer && n.K.Deliveries[e.Delivery].Kind != model.DReply:
		why = "into its running turn, with a message that was to wait for the next"
	case e.Kind == model.EPrompt && e.Steer && n.PK.Turns[e.Turn].NoSteer:
		why = "into its running turn, which takes none"
	case e.Kind == model.EPrompt && n.overtaken(e) != 0:
		why = fmt.Sprintf("with d%d, ahead of d%d", e.Delivery, n.overtaken(e))
	case e.Kind == model.EPrompt && n.untold(e.Part):
		why = "before the settings its person chose"
	case e.Kind == model.EPrompt && blocked(&n.K.State, e.Thread, e.Steer, e.ID):
		why = "while another message is on its way in"
	case e.Kind == model.EPrompt && dk.Unsure:
		why = fmt.Sprintf("with d%d, which its agent may have", e.Delivery)
	case e.Kind == model.EOpen && !slices.Equal(e.Asks, n.unsure(e.Part)):
		why = fmt.Sprintf("asking about messages %v, but it may have %v", e.Asks, n.unsure(e.Part))
	case e.Kind == model.EPrompt && dk.Canceled:
		why = "with a message its person canceled"
	case e.Kind == model.EPrompt && n.Parts[e.Part].Told:
		why = "whose session has turns maiD lacks, without reopening it"
	case e.Kind == model.EInterrupt && !n.PK.Turns[e.Turn].Stopped:
		why = "whose turn nobody stopped"
	case e.Kind == model.EOpen && pk.Opening && e.Origin.Kind == model.OriginNew:
		why = "as a new session, though its provider can open its fork or import"
	case e.Kind == model.EOpen && e.Origin.Kind == model.OriginFork && !c.Fork:
		why = "asking a provider that can't fork to"
	}
	if why != "" {
		return fmt.Errorf("%v to t%d, %s", e.Kind, e.Thread, why)
	}
	if e.Kind == model.EInterrupt {
		n.PK.Turns[e.Turn].Interrupted = true
	}
	return nil
}

// said returns what in, which answers e, says of message d.
func said(e model.Effect, in model.Input, d model.DeliveryID) model.Has {
	if i := slices.Index(e.Asks, d); i < len(in.Has) {
		return in.Has[i]
	}
	return model.HasUnknown
}

// unsure returns the messages p's agent may have, in the order they wait.
func (n *Node) unsure(p model.ParticipantID) []model.DeliveryID {
	return slices.DeleteFunc(slices.Clone(n.K.Threads[n.K.Parts[p].Thread].Queue), func(d model.DeliveryID) bool {
		return n.K.Deliveries[d].To != p || !n.PK.Deliveries[d].Unsure
	})
}

// blocked reports whether a message on its way in to t, but for effect id's, keeps another from going:
// one that may start a turn, or hands over turns the session lacks. Steers wait in the running turn together.
func blocked(s *k.State, t model.ThreadID, steer bool, id model.EffectID) bool {
	return slices.ContainsFunc(s.Inflight, func(e model.Effect) bool {
		return e.Kind == model.EPrompt && e.Thread == t && e.ID < id && (!steer || !e.Steer || e.Lo < e.Own ||
			slices.ContainsFunc(s.Threads[t].Log[e.Lo:e.Hi], func(u model.TurnID) bool { return findTurn(s, u).Part != e.Part }))
	})
}

// untold reports whether a setting p's person chose hasn't gone to its session.
func (n *Node) untold(p model.ParticipantID) bool {
	for k, id := range settingIDs {
		if w := n.PK.Parts[p].Want[k]; w.Pending && !slices.ContainsFunc(n.K.Inflight, func(e model.Effect) bool {
			v, ok := setting(e.Settings, id)
			return e.Part == p && ok && v == w.Value
		}) {
			return true
		}
	}
	return false
}

// stopEnforced checks that a thread waits for its person exactly when the record says so, and that everything a Stop applies to
// is being ended, as soon as its process can take it: each turn interrupted, and none left
// waiting on an answer.
func (n *Node) stopEnforced() error {
	for t, th := range n.K.Threads {
		tk, want, why := n.PK.Threads[t], model.HoldNone, ""
		switch {
		case tk.Stop:
			want = model.HoldStopped
		case tk.MustWait:
			want = model.HoldCut
		case tk.OpenFailed:
			want, why = model.HoldOpenFailed, tk.Why
		}
		if th.Deleted != tk.Deleted {
			return fmt.Errorf("t%d is deleted: %v, want %v", t, th.Deleted, tk.Deleted)
		}
		if th.Archived != tk.Archived && !th.Deleted {
			return fmt.Errorf("t%d is archived: %v, want %v", t, th.Archived, tk.Archived)
		}
		if th.Hold != want && !th.Deleted {
			return fmt.Errorf("t%d's hold is to be %d, but it is %d", t, want, th.Hold)
		}
		if th.Why != why && !th.Deleted {
			return fmt.Errorf("t%d is held because of %q, but it says %q", t, why, th.Why)
		}
	}
	for p, pt := range n.K.Parts {
		proc := n.K.Procs[pt.Slot]
		if pt.Running == 0 || !n.PK.Turns[pt.Running].Stopped || proc.State != model.PUp {
			continue
		}
		if !n.PK.Turns[pt.Running].Interrupted {
			return fmt.Errorf("p%d's turn %d was stopped, but not interrupted", p, pt.Running)
		}
		for _, r := range n.K.Asking {
			if rq := n.K.Requests[r]; rq.Turn == pt.Running && rq.Answer == "" {
				return fmt.Errorf("p%d's turn %d was stopped, but waits on request %d", p, pt.Running, r)
			}
		}
	}
	return nil
}

func inTree(s *k.State, u, root model.ThreadID) bool {
	for ; u != model.NoThread; u = s.Threads[u].Parent {
		if u == root {
			return true
		}
	}
	return false
}

func setting(ss []model.Setting, id string) (string, bool) {
	i := slices.IndexFunc(ss, func(s model.Setting) bool { return s.ID == id })
	if i < 0 {
		return "", false
	}
	return ss[i].Value, true
}

// setSetting returns ss with st set, in a new slice.
func setSetting(ss []model.Setting, st model.Setting) []model.Setting {
	out := slices.DeleteFunc(slices.Clone(ss), func(x model.Setting) bool { return x.ID == st.ID })
	out = append(out, st)
	slices.SortFunc(out, func(a, b model.Setting) int { return strings.Compare(a.ID, b.ID) })
	return out
}
