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
	Stop   bool // the person's Stop applies, until they next act on the thread
	Frozen bool // a step that touched it failed its self-checks
	// MustWait: since the person last acted on the thread, something happened that only they
	// can decide: a message didn't arrive or may not have, a cut couldn't be checked or its
	// check was cut, or work maiD had already continued was cut again.
	MustWait   bool
	OpenFailed bool // opening a session failed, or its process ended first
	Archived   bool
	Hops       int // of its brief, then of the message each turn starts with; 0 once a person sends to it
}

type partP struct {
	AutoPending bool // maiD continued its work by itself, and no turn has ended since nor has the person acted
	// CutWork: a cut left its work unfinished, by the agent's own record, since the person last
	// acted on the thread, and the person neither stopped nor ended it.
	CutWork bool
	Opening bool         // its fork or import, which the provider can do, is to open its session
	CutAt   int64        // its latest cut, or, by a restart, the thread's last activity before
	Waived  model.TurnID // a cut turn the person left unfinished by acting on its thread
	Named   bool         // its agent is to have the thread's name, which a person chose after its own
	Untold  bool         // its agent refused that name
	Heard   string       // the name its session last reported, or was given
	Want    [len(settingIDs)]want
}

// want is what one of a participant's settings should end as: the person's latest choice, or
// the agent's own change made after that choice reached the session, or what the session kept
// when it refused the choice.
type want struct {
	Value   string
	Pending bool // the person's choice hasn't been answered by a session yet
}

type deliveryP struct {
	Held     bool // queued when its person pressed Stop: only send now sends it
	Stopped  bool // on its way in when its person pressed Stop: the turn it starts must end
	Canceled bool // by its person
	Hops     int  // the turns agents started one after another, since a person's message, that lead to its turn
}

type turnP struct {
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
	value := func(prefix string) string { return fmt.Sprintf("%s%d", prefix, n.NextValue+1) }
	newThread := model.ThreadID(len(s.Threads))
	room := len(s.Threads) < c.Threads+len(c.Setup)+2
	for t, th := range s.Threads {
		t := model.ThreadID(t)
		if th.Deleted {
			add(model.Input{Cmd: model.CStop, Thread: t, Force: true})
		}
		if !th.Exists || th.Deleted {
			continue
		}
		if th.Hold == model.HoldFrozen {
			add(model.Input{Cmd: model.CRebuild, Thread: t})
			add(model.Input{Cmd: model.CDelete, Thread: t})
			continue
		}
		for _, p := range th.Parts {
			pt := s.Parts[p]
			if pt.Removed {
				continue
			}
			add(model.Input{Cmd: model.CSend, Thread: t, Part: p, Delivery: newDelivery})
			add(model.Input{Cmd: model.CSend, Thread: t, Part: p, Delivery: newDelivery, Steer: true})
			add(model.Input{Cmd: model.CConfig, Part: p, Settings: []model.Setting{{ID: settingIDs[0], Value: value("c")}}})
			add(model.Input{Cmd: model.CConfig, Part: p, Settings: []model.Setting{{ID: settingIDs[0], Value: value("r")}}})
			if len(th.Parts) > 1 {
				add(model.Input{Cmd: model.CPartRemove, Part: p})
			}
			if pt.Session == model.SLive {
				add(model.Input{Cmd: model.CPartRelease, Part: p})
			}
			if p != th.Address {
				add(model.Input{Cmd: model.CHandoff, Thread: t, Part: p})
			}
			if room {
				add(model.Input{Cmd: model.CSpawn, Part: p, Thread: newThread})
			}
		}
		if len(th.Parts) < 2 {
			add(model.Input{Cmd: model.CPartAdd, Thread: t})
		}
		for _, tree := range []bool{false, true}[:1+min(1, len(th.Children))] {
			add(model.Input{Cmd: model.CStop, Thread: t, Tree: tree})
			add(model.Input{Cmd: model.CStop, Thread: t, Tree: tree, Force: true})
		}
		add(model.Input{Cmd: model.CUpdate, Thread: t, Fields: model.FieldTitle, Text: value("n")})
		add(model.Input{Cmd: model.CUpdate, Thread: t, Fields: model.FieldArchive | model.FieldPin, Archive: !th.Archived, Pin: !th.Archived})
		add(model.Input{Cmd: model.CDelete, Thread: t})
		if room && len(th.Log) > 0 {
			fork := model.Input{Cmd: model.CFork, Thread: newThread, Turn: th.Log[len(th.Log)-1], Text: value("n")}
			add(fork)
			fork.Delivery = newDelivery
			add(fork)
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
			add(model.Input{Cmd: model.CAnswer, Request: model.RequestID(r), Text: "yes"})
		}
	}
	for _, i := range slices.Sorted(maps.Keys(s.Items)) {
		if s.Items[i].Kind == model.ItemTask {
			add(model.Input{Cmd: model.CItemStop, Item: i})
		}
	}
	if room {
		create := model.Input{Cmd: model.CCreate, Thread: newThread, Project: model.NoProject}
		add(create)
		create.Text = value("n")
		create.Delivery, create.Settings = newDelivery, []model.Setting{{ID: settingIDs[0], Value: value("c")}}
		add(create)
		add(model.Input{Cmd: model.CImport, Thread: newThread, Project: model.NoProject, Text: "k"})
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
	if !hasInstance(s, 1) {
		add(model.Input{Cmd: model.CInstanceAdd, Instance: 1, Scope: model.ScopeInstanceFolder})
	}
	return out
}

// answers are what the person does about what waits for them: they send a held message now,
// answer a request, or continue a thread that waits, by a message of their own.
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
			out = append(out, &model.Input{Cmd: model.CAnswer, Request: model.RequestID(r), Text: "yes"})
		}
	}
	for t, th := range s.Threads {
		if th.Deleted {
			continue
		}
		switch th.Hold {
		case model.HoldFrozen:
			out = append(out, &model.Input{Cmd: model.CRebuild, Thread: model.ThreadID(t)})
		case model.HoldCut, model.HoldOpenFailed, model.HoldHops:
			// The person continues the participant whose work was cut, if one's was.
			to := th.Address
			for _, p := range th.Parts {
				if w := n.Parts[p]; !s.Parts[p].Removed && w.Rec.Turn != 0 && !w.Rec.Done && w.Turn == 0 {
					to = p
				}
			}
			out = append(out, &model.Input{Cmd: model.CSend, Thread: model.ThreadID(t), Part: to, Delivery: newDelivery, Steer: true})
		}
	}
	return out
}

// proceed records a person's go-ahead on t, by a message or by sending one now: what waited
// for them goes on, what agents queued goes on as theirs, so its hops start again, and a cut
// turn is theirs to leave unfinished, so it replaces a Continue the agent hasn't taken.
func (n *Node) proceed(old *kstate, t model.ThreadID) {
	pk := n.PK
	for _, d := range old.Threads[t].Queue {
		if n.K.Deliveries[d].Kind == model.DContinue && old.Deliveries[d].State <= model.DDispatching {
			pk.Deliveries[d].Canceled = true
		}
	}
	pk.Threads[t] = threadP{Frozen: pk.Threads[t].Frozen}
	for _, d := range n.K.Threads[t].Queue {
		pk.Deliveries[d].Hops = 0
	}
	for _, p := range n.K.Threads[t].Parts {
		pk.Parts[p].AutoPending, pk.Parts[p].CutWork = false, false
		n.waive(p)
	}
}

// waive records that the person leaves p's cut turn unfinished, if it has one.
func (n *Node) waive(p model.ParticipantID) {
	if w := n.Parts[p]; w.Rec.Turn != 0 && !w.Rec.Done && w.Turn == 0 {
		n.PK.Parts[p].Waived = w.Rec.Turn
	}
}

// stopped records that t's work must end: what runs in it, and what is on its way in. A Stop
// also takes back the messages queued there; a freeze leaves them for the rebuild.
func (n *Node) stopped(old *kstate, t model.ThreadID, hold bool) {
	if int(t) >= len(old.Threads) {
		return
	}
	for _, d := range old.Threads[t].Queue {
		switch dl := old.Deliveries[d]; {
		case dl.State != model.DQueued:
			n.PK.Deliveries[d].Stopped = true
		case hold && dl.Kind != model.DReply:
			n.PK.Deliveries[d].Held = true
		}
	}
	for _, p := range old.Threads[t].Parts {
		n.PK.Parts[p].CutWork = false
		n.waive(p)
		if r := old.Parts[p].Running; r != 0 {
			n.PK.Turns[r].Stopped = true
		}
	}
}

// note updates the person's record for a step the kernel took from old, and checks what it did
// against it.
func (n *Node) note(c *Config, old *kstate, in model.Input, fault bool, b model.Batch) error {
	pk := n.PK
	for t := range old.Threads {
		if t := model.ThreadID(t); n.K.Threads[t].Hold == model.HoldFrozen && old.Threads[t].Hold != model.HoldFrozen {
			n.stopped(old, t, false)
			tk := &pk.Threads[t]
			*tk = threadP{Frozen: true, Stop: tk.Stop, Archived: tk.Archived, Hops: tk.Hops}
		}
	}
	n.noteCuts(c, old, in)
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
		if p := old.Procs[in.Slot]; in.Gen == p.Gen && p.State == model.PUp {
			if in.Ev == model.EvAppend && old.Items[in.Item] == nil && c.Budget[Faults] == 0 {
				return fmt.Errorf("text for item %d, which maiD forgot", in.Item)
			}
			n.noteEvent(old, in)
		}
	}
	if err := n.noteNew(c, old); err != nil {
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
	if err := n.stepOK(c, old, in, b); err != nil {
		return err
	}
	return n.stopEnforced()
}

func (n *Node) noteCommand(c *Config, old *kstate, in model.Input) {
	pk := n.PK
	switch in.Cmd {
	case model.CSend:
		n.proceed(old, n.K.Parts[in.Part].Thread)
	case model.CSendNow:
		n.proceed(old, n.K.Deliveries[in.Delivery].Thread)
		pk.Deliveries[in.Delivery] = deliveryP{Hops: pk.Deliveries[in.Delivery].Hops}
	case model.CCancel:
		pk.Deliveries[in.Delivery].Canceled = true
		if d := old.Deliveries[in.Delivery]; d.Kind == model.DContinue {
			n.waive(d.To)
		}
	case model.CPartRemove:
		n.waive(in.Part)
	case model.CRebuild:
		n.checkAgain(old, in.Thread)
		pk.Threads[in.Thread] = threadP{Archived: pk.Threads[in.Thread].Archived, Hops: pk.Threads[in.Thread].Hops}
		for _, p := range n.K.Threads[in.Thread].Parts {
			pk.Parts[p].AutoPending = false
			n.Parts[p].Told = n.Parts[p].Open // the open that brings back what the thread missed is still to come
		}
	case model.CUpdate:
		if in.Fields&model.FieldArchive != 0 {
			pk.Threads[in.Thread].Archived = in.Archive
		}
		if in.Fields&model.FieldTitle != 0 {
			for _, p := range n.K.Threads[in.Thread].Parts {
				if !n.K.Parts[p].Removed {
					pk.Parts[p].Named, pk.Parts[p].Untold = true, false
				}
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
	case model.CStop:
		for u := range model.ThreadID(len(n.K.Threads)) {
			if u == in.Thread || in.Tree && inTree(&n.K.State, u, in.Thread) {
				n.stopped(old, u, true)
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

// checkAgain allows a frozen thread's cut message another check once the person acts: the freeze
// may have come between the first and its answer.
func (n *Node) checkAgain(old *kstate, t model.ThreadID) {
	if old.Threads[t].Hold == model.HoldFrozen {
		for _, d := range old.Threads[t].Queue {
			n.Deliveries[d].Probes = 0
		}
	}
}

func (n *Node) deleted(old *kstate, t model.ThreadID) {
	if old.Threads[t].Deleted {
		return
	}
	n.stopped(old, t, true)
	n.checkAgain(old, t)
	n.PK.Threads[t] = threadP{Stop: true, Archived: true}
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
	case model.EvAccepted:
		if d := n.K.Deliveries[in.Delivery]; d.Turn != in.Turn {
			push(&n.Violations, fmt.Sprintf("d%d went into turn %d, not %d", in.Delivery, in.Turn, d.Turn))
		}
		if e.ID != 0 && !e.Steer {
			at(&pk.Turns, in.Turn).Stopped = pk.Deliveries[in.Delivery].Stopped || pk.Threads[pt.Thread].Stop
		}
	case model.EvDone:
		if e.Kind == model.ETitle {
			pk.Parts[p].Heard = e.Text
		}
	case model.EvTurnStarted:
		// What starts on a process being killed ends with it.
		at(&pk.Turns, in.Turn).Stopped = pk.Threads[pt.Thread].Stop || pk.Threads[pt.Thread].Frozen ||
			old.Procs[in.Slot].KillGen == in.Gen
	case model.EvRequest:
		if r := n.K.Requests[in.Request]; r.Thread != pt.Thread || r.Part != p || r.Turn != in.Turn || r.Kind != in.ReqKind {
			push(&n.Violations, fmt.Sprintf("request %d is recorded as %+v", in.Request, r))
		}
	case model.EvTurnEnded:
		if pt.Running == in.Turn {
			pk.Parts[p].AutoPending = false
		}
	case model.EvFailed:
		switch {
		case e.Kind == model.EOpen && e.Origin.Kind == model.OriginFork:
			pk.Parts[p].Opening = false // the provider can't fork it, so a new session is maiD's to open
		case e.Kind == model.EOpen && !pt.Removed && !pk.Threads[pt.Thread].Frozen && !old.Threads[pt.Thread].Deleted:
			pk.Threads[e.Thread].OpenFailed = true
			if e.Origin.Kind == model.OriginImport { // an import that fails leaves nothing
				n.deletedTree(old, e.Thread)
			}
		case e.Kind == model.EProbe:
			n.undecided(old, p)
		case e.Kind == model.ETitle && e.Text == th.Title:
			pk.Parts[p].Untold = true
		}
	case model.EvProbed:
		if in.Finished && in.Probe != model.ProbeUnknown {
			pk.Parts[p].AutoPending = false
		}
		if c := pt.Cut; pk.Parts[p].CutWork && pk.Threads[pt.Thread].Archived && (c == model.CutTurn || c == model.CutMessage) {
			pk.Threads[pt.Thread].MustWait = true // it isn't continued while archived
		}
	case model.EvRejected:
		if e.ID != 0 {
			d := &pk.Deliveries[e.Delivery]
			switch {
			case d.Stopped:
				d.Held = d.Held || old.Deliveries[e.Delivery].Kind != model.DReply
			case d.Canceled:
			case !e.Steer && !in.Stale && pt.Running == 0:
				pk.Threads[e.Thread].MustWait = true // the provider refused it: sent again, it would again
			}
			d.Stopped = false
		}
		if in.Stale && n.Parts[p].Open && n.Parts[p].Stale {
			n.Parts[p].Told = true
		}
	case model.EvTitle:
		was, repeat := old.Threads[pt.Thread].Title, in.Text == pk.Parts[p].Heard
		if (repeat || pt.PendingTitle || pt.Removed) && th.Title != was {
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
			w := &pk.Parts[p].Want[slices.Index(settingIDs[:], st.ID)]
			if v, _ := setting(has, st.ID); !w.Pending && v == st.Value {
				w.Value = v
			}
		}
	}
	// An answered change leaves what the session reports. A failed open answers nothing: its
	// settings go with the next one.
	if e.Kind == model.EConfigure || e.Kind == model.EOpen && in.Ev == model.EvOpened {
		for _, st := range e.Settings {
			w := &pk.Parts[p].Want[slices.Index(settingIDs[:], st.ID)]
			if w.Pending && w.Value == st.Value {
				v, _ := setting(has, st.ID)
				*w = want{Value: v}
			}
		}
	}
}

func (n *Node) deletedTree(old *kstate, t model.ThreadID) {
	for u := range model.ThreadID(len(old.Threads)) {
		if inTree(&old.State, u, t) {
			n.deleted(old, u)
		}
	}
	n.PK.Threads[t].OpenFailed = true
}

// undecided records that p's one check gave no answer: its person decides, unless they acted
// since the cut.
func (n *Node) undecided(old *kstate, p model.ParticipantID) {
	if c := old.Parts[p].Cut; c == model.CutTurn || c == model.CutMessage {
		n.PK.Threads[old.Parts[p].Thread].MustWait = true
	}
}

// noteCuts records, from the world's truth and the state before the kernel took a process's
// end, what was cut and what only the person can decide now.
func (n *Node) noteCuts(c *Config, old *kstate, in model.Input) {
	var lost []int
	switch {
	case in.Kind == model.IProcExited && in.Gen == old.Procs[in.Slot].Gen:
		lost = []int{in.Slot}
	case in.Kind == model.IRecovered:
		for slot := range old.Procs {
			if old.Procs[slot].State != model.PDown {
				lost = append(lost, slot)
			}
		}
	}
	for _, slot := range lost {
		proc := old.Procs[slot]
		died := in.Kind == model.IProcExited && proc.KillGen != proc.Gen && proc.StopGen != proc.Gen
		for p := range model.ParticipantID(len(old.Parts)) {
			pt := old.Parts[p]
			t, pk := pt.Thread, &n.PK.Parts[p]
			th, tk := old.Threads[t], &n.PK.Threads[t]
			if pt.Slot != slot {
				continue
			}
			// Whether a session was opening, or the process starting for one.
			var head model.Delivery
			if len(th.Queue) > 0 {
				head = old.Deliveries[th.Queue[0]]
			}
			importing := pk.Opening && th.Origin.Kind == model.OriginImport && !th.Deleted && (!tk.Stop || pt.Session == model.SOpening)
			opening := pt.Session == model.SOpening || proc.State == model.PStarting && (importing ||
				th.Hold == model.HoldNone && !checking(&old.State, t) && (head.State == model.DQueued && head.To == p ||
					len(th.Queue) == 0 && th.Draft && th.Open && !th.Archived && th.Address == p))
			if died && opening && !pt.Removed && !tk.Frozen && !th.Deleted {
				tk.OpenFailed = true
				if importing {
					n.deletedTree(old, t)
				}
			}
			if tk.Stop || tk.Frozen || pt.Removed {
				continue
			}
			if died && pt.Session == model.SLive && n.idleWork(old, slot, p) {
				// One that dies whenever it is idle isn't started forever.
				tk.OpenFailed, pk.AutoPending = tk.OpenFailed || pk.AutoPending, true
			}
			// The world's truth: whether the agent's record has the message on its way in, and
			// whether its last turn is unfinished. What the person stopped isn't cut.
			var d model.DeliveryID
			if head.To == p && head.State == model.DDispatching && !n.PK.Deliveries[th.Queue[0]].Stopped {
				d = th.Queue[0]
			}
			running := pt.Running != 0 && !n.PK.Turns[pt.Running].Stopped
			untaken := d != 0 && n.Deliveries[d].Taken == 0
			rec := n.Parts[p].Rec
			work := (running || d != 0 && !untaken) && rec.Turn != 0 && !rec.Done
			n.undecided(old, p) // the check's own process ended
			if untaken || (running || d != 0) && c.NoHistory || work && pk.AutoPending {
				tk.MustWait = true
			}
			if running || d != 0 {
				if pk.CutAt = n.K.Now; in.Kind == model.IRecovered {
					pk.CutAt = th.LastActive
				}
			}
			if work {
				pk.CutWork = true
			}
		}
	}
}

// idleWork reports whether p, idle as slot's process ends, is to be started again: for a message
// next in its thread, or as a draft a client shows.
func (n *Node) idleWork(old *kstate, slot int, p model.ParticipantID) bool {
	th := old.Threads[old.Parts[p].Thread]
	cut := slices.ContainsFunc(th.Parts, func(q model.ParticipantID) bool {
		r := old.Parts[q].Running
		return r != 0 && (q == p || old.Parts[q].Slot == slot && !n.PK.Turns[r].Stopped && !old.Parts[q].Removed)
	})
	if cut || th.Hold != model.HoldNone || checking(&old.State, old.Parts[p].Thread) {
		return false
	}
	if len(th.Queue) == 0 {
		return th.Draft && th.Open && !th.Archived && th.Address == p
	}
	d := old.Deliveries[th.Queue[0]]
	return d.To == p && d.State == model.DQueued
}

// checking reports whether one of t's sessions has cut work waiting for its check.
func checking(s *k.State, t model.ThreadID) bool {
	return slices.ContainsFunc(s.Threads[t].Parts, func(p model.ParticipantID) bool {
		return s.Parts[p].Cut == model.CutTurn || s.Parts[p].Cut == model.CutMessage
	})
}

// noteNew records the messages and threads the kernel made, and checks them: maiD's own
// Continue only once, only for unfinished work, never after a Stop, and never for a cut older
// than ContinueWithin; a child's answer to the agent that asked, once; and no message gone
// that nobody canceled.
func (n *Node) noteNew(c *Config, old *kstate) error {
	s := &n.K.State
	for d := 1; d < len(s.Deliveries); d++ {
		dl := s.Deliveries[d]
		var was model.DState
		if d < len(old.Deliveries) {
			was = old.Deliveries[d].State
		}
		p := &n.PK.Deliveries[d]
		if dl.State == model.DCanceled && was != model.DCanceled && dl.Kind == model.DContinue && !p.Canceled && !s.Parts[dl.To].Removed && n.outdated(c, dl.Thread, dl.To) {
			p.Canceled, n.PK.Threads[dl.Thread].MustWait = true, true
		}
		if dl.State == model.DCanceled && was != model.DCanceled && !p.Canceled && !s.Threads[dl.Thread].Deleted &&
			(!s.Parts[dl.To].Removed || dl.Kind == model.DReply) {
			return fmt.Errorf("d%d to p%d is gone, though nobody canceled it", d, dl.To)
		}
		if dl.State == model.DHeld && was != model.DHeld && dl.Held == model.HeldStopped && !p.Held {
			return fmt.Errorf("d%d is held as stopped, though no Stop held it", d)
		}
		if was != model.DNone || dl.State == model.DNone {
			continue
		}
		if !dl.Steer && (dl.Kind == model.DReply || dl.Kind == model.DContinue) {
			return fmt.Errorf("d%d, a reply or a Continue, isn't a steer", d)
		}
		if s.Threads[dl.Thread].LastActive != s.Now {
			return fmt.Errorf("d%d came to t%d, which wasn't active then", d, dl.Thread)
		}
		switch dl.Kind {
		case model.DBrief:
			for _, sp := range s.Spawns {
				if sp.Child == dl.Thread {
					p.Hops = n.PK.Threads[s.Parts[s.Threads[sp.Child].By].Thread].Hops + 1
					n.PK.Threads[sp.Child].Hops = p.Hops
				}
			}
		case model.DReply:
			p.Hops = n.PK.Threads[dl.From].Hops + 1
			if u := works(s, dl.From); u != model.NoThread && s.Threads[dl.From].Hold != model.HoldFrozen {
				return fmt.Errorf("t%d replied, though t%d under it still works", dl.From, u)
			}
			by := s.Threads[dl.From].By
			if s.Parts[by].Removed {
				by = s.Threads[dl.Thread].Address
			}
			if dl.To != by {
				return fmt.Errorf("t%d's reply goes to p%d, not p%d", dl.From, dl.To, by)
			}
		case model.DContinue:
			p.Hops = n.PK.Threads[dl.Thread].Hops
			if err := n.mayContinue(c, dl.Thread, dl.To); err != nil {
				return err
			}
			n.PK.Parts[dl.To].AutoPending, n.PK.Parts[dl.To].CutWork = true, false
		}
	}
	for d := len(old.Deliveries); d < len(s.Deliveries); d++ {
		if err := n.answerJoins(model.DeliveryID(d)); err != nil {
			return err
		}
	}
	for _, sp := range s.Spawns[len(old.Spawns):] {
		if by := s.Threads[sp.Child].By; !slices.Contains(c.Spawns, SpawnCall{by, sp.Key}) {
			return fmt.Errorf("t%d, made by spawn call %d, is to answer p%d, which didn't make it", sp.Child, sp.Key, by)
		}
	}
	return nil
}

// answerJoins checks that a child's answer d waits behind no message meant for after a turn
// it could join.
func (n *Node) answerJoins(d model.DeliveryID) error {
	s := n.K
	dl := s.Deliveries[d]
	r := s.Parts[dl.To].Running
	if dl.Kind != model.DReply || dl.State != model.DQueued || r == 0 || n.PK.Turns[r].Stopped || !s.Procs[s.Parts[dl.To].Slot].Caps.Steer {
		return nil
	}
	for _, x := range s.Threads[dl.Thread].Queue {
		if x == d {
			break
		}
		if o := s.Deliveries[x]; o.State == model.DQueued && !o.Steer {
			return fmt.Errorf("d%d, an answer for the turn that runs, waits behind d%d, which is for after it", d, x)
		}
	}
	return nil
}

// works returns a thread under t that still owes its answer or runs a turn, or NoThread.
func works(s *k.State, t model.ThreadID) model.ThreadID {
	for _, c := range s.Threads[t].Children {
		if s.Threads[c].Owes || s.Threads[c].Hold != model.HoldFrozen && slices.ContainsFunc(s.Threads[c].Parts, func(p model.ParticipantID) bool { return s.Parts[p].Running != 0 }) {
			return c
		}
		if s.Threads[c].Hold != model.HoldFrozen {
			if u := works(s, c); u != model.NoThread {
				return u
			}
		}
	}
	return model.NoThread
}

// outdated reports whether p's cut work is no longer maiD's to continue.
func (n *Node) outdated(c *Config, t model.ThreadID, p model.ParticipantID) bool {
	return n.PK.Threads[t].Archived || n.K.Now-n.PK.Parts[p].CutAt >= c.ContinueWithin
}

func (n *Node) mayContinue(c *Config, t model.ThreadID, p model.ParticipantID) error {
	tk, pk, rec := n.PK.Threads[t], n.PK.Parts[p], n.Parts[p].Rec
	why := ""
	switch {
	case tk.Stop || tk.Frozen:
		why = "which its person stopped or a failed step froze"
	case tk.Archived:
		why = "which its person archived"
	case !pk.CutWork:
		why = "though no unfinished work of it was cut since its person last acted"
	case pk.AutoPending:
		why = "again before the continued work ended or its person acted"
	case rec.Turn == 0 || rec.Done:
		why = "whose agent had finished its turn"
	case n.K.Now-pk.CutAt >= c.ContinueWithin:
		why = "after a cut older than ContinueWithin"
	default:
		return nil
	}
	return fmt.Errorf("maiD continued t%d by itself, %s", t, why)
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
	case n.K.Parts[e.Part].Removed && (e.Kind == model.EPrompt || e.Kind == model.EOpen || e.Kind == model.EProbe):
		why = "whose agent its person removed"
	case tk.Frozen && (e.Kind != model.ERelease || !n.K.Threads[e.Thread].Deleted) && e.Kind != model.EInterrupt && e.Kind != model.ERespond:
		why = "which is frozen"
	case (e.Kind == model.EPrompt || e.Kind == model.EOpen) && tk.Stop:
		why = "after its person stopped it"
	case e.Kind == model.EPrompt && !e.Steer && slices.ContainsFunc(n.K.Threads[e.Thread].Parts, func(p model.ParticipantID) bool {
		return n.K.Parts[p].Running != 0
	}):
		why = "while a turn runs in it"
	case (e.Kind == model.EPrompt || e.Kind == model.EOpen && e.Origin.Kind != model.OriginImport) && (tk.MustWait || tk.OpenFailed):
		why = "before its person decided what a cut or a failed open left"
	case e.Kind == model.EPrompt && e.Steer && !n.K.Deliveries[e.Delivery].Steer:
		why = "into its running turn, with a message that was to wait for the next"
	case e.Kind == model.EPrompt && dk.Canceled:
		why = "with a message its person canceled or replaced"
	case e.Kind == model.EPrompt && n.K.Deliveries[e.Delivery].Kind == model.DContinue && n.outdated(c, e.Thread, e.Part):
		why = "with a Continue, though it is archived or was cut too long ago"
	case e.Kind == model.EPrompt && dk.Held:
		why = "with a message that was queued when its person pressed Stop"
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
	switch {
	case e.Kind == model.EInterrupt:
		n.PK.Turns[e.Turn].Interrupted = true
	case e.Kind == model.EPrompt && !e.Steer:
		n.PK.Threads[e.Thread].Hops = dk.Hops
	}
	return nil
}

// stopEnforced checks that a stopped thread shows it is, and that everything a Stop applies to
// is being ended, as soon as its process can take it: each turn interrupted, and none left
// waiting on an answer.
func (n *Node) stopEnforced() error {
	for t, th := range n.K.Threads {
		if n.PK.Threads[t].Stop && th.Hold < model.HoldStopped && !th.Deleted {
			return fmt.Errorf("t%d's person stopped it, and nothing since, but its hold is %d", t, th.Hold)
		}
	}
	for p, pt := range n.K.Parts {
		proc := n.K.Procs[pt.Slot]
		if pt.Running == 0 || !n.PK.Turns[pt.Running].Stopped || proc.State != model.PUp ||
			proc.KillGen == proc.Gen || proc.StopGen == proc.Gen {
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

// overHops reports whether t's next message would start a turn past the hop limit.
func overHops(c *Config, n *Node, t model.ThreadID) bool {
	q := n.D.Threads[t].Queue
	return c.HopLimit > 0 && len(q) > 0 && n.D.Deliveries[q[0]].Kind != model.DPerson && n.PD.Deliveries[q[0]].Hops > c.HopLimit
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
