package adaptertest

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/kernel/check"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Judge says what went wrong in the chat, if anything did: an adapter broke the contract, the kernel did what
// the checker of its own runs forbids, or what maiD shows isn't what the agent has. It is the same each time.
func (r *Recording) Judge() error {
	for _, c := range r.Crossed {
		if c.Broke != "" && !r.Panics {
			return fmt.Errorf("the adapter of %v", c)
		}
	}
	if err := r.Contract(); err != nil {
		return err
	}
	if r.Stuck {
		return errors.New("the chat never ends, though no Submit blocks")
	}
	if r.Left > 0 {
		return fmt.Errorf("%d calls or goroutines of the adapter never end", r.Left)
	}
	if r.Crash != "" {
		return errors.New("the loop crashed: " + r.Crash)
	}
	j := newJudge(r)
	for i, seg := range r.Segments {
		if !same(j.run.State(), &seg.Snapshot) {
			return fmt.Errorf("segment %d starts where the last one doesn't end", i)
		}
		for k, in := range seg.Inputs {
			fault := k == len(seg.Inputs)-1 && i < len(r.Segments)-1
			if err := j.step(in, fault); err != nil {
				return fmt.Errorf("segment %d, input %d, %s: %w", i, k, check.InputName(in), err)
			}
		}
	}
	if !same(j.run.State(), &r.End) {
		return errors.New("what the loop took doesn't lead to where it ended")
	}
	for _, c := range r.Crossed {
		if left := j.commands[c.Process]; len(left) > 0 {
			return fmt.Errorf("the adapter of %v got %+v, which the kernel never sent", c.Process, left[0])
		}
	}
	return j.rest()
}

type judge struct {
	*Recording
	run      *check.Followed
	host     *effects.Memory               // as the loop's, whose names and numbers it has again
	commands map[Process][]adapter.Command // which no effect has asked for yet
	events   map[Process][]adapter.Event   // which the kernel hasn't taken yet
	replies  map[[2]int][]model.Reply      // by client and seq

	// What maiD shows, but for what is in the kernel's state at the end.
	items    map[model.ItemID]*shown
	read     map[model.TurnID][]model.DeliveryID
	failed   map[model.TurnID]bool        // of those that ended
	requests map[string][]model.RequestID // by session
	asks     map[model.RequestID]string

	sent    map[model.DeliveryID][]adapter.Prompt // each time
	opens   map[model.EffectID]adapter.Open
	holds   map[string]model.ParticipantID  // who had each session last: a deleted chat's can be imported again
	stops   map[model.EffectID]model.ItemID // the task each ends, if it's Done
	ended   []model.ItemID
	forks   map[string]adapter.Open // by the session that came of it
	refused map[Refused]int         // how often an adapter said so
	broke   map[Process]bool
	lossy   map[string]bool // sessions that maiD may lack the last of, through no fault of their adapter's
}

type shown struct {
	model.Item // the row last shown
	text       strings.Builder
}

func newJudge(r *Recording) *judge {
	j := &judge{
		Recording: r, run: check.Follow(&r.Segments[0].Snapshot, r.Caps), host: effects.NewMemory(),
		commands: map[Process][]adapter.Command{}, events: map[Process][]adapter.Event{}, replies: map[[2]int][]model.Reply{},
		items: map[model.ItemID]*shown{}, read: map[model.TurnID][]model.DeliveryID{}, failed: map[model.TurnID]bool{},
		requests: map[string][]model.RequestID{}, asks: map[model.RequestID]string{}, sent: map[model.DeliveryID][]adapter.Prompt{},
		opens: map[model.EffectID]adapter.Open{}, holds: map[string]model.ParticipantID{}, stops: map[model.EffectID]model.ItemID{},
		forks: map[string]adapter.Open{}, refused: map[Refused]int{}, broke: map[Process]bool{}, lossy: map[string]bool{},
	}
	prompts := map[model.EffectID]model.DeliveryID{}
	for _, c := range r.Crossed {
		switch {
		case c.Command != nil:
			j.commands[c.Process] = append(j.commands[c.Process], *c.Command)
			if p, ok := c.Command.Do.(adapter.Prompt); ok {
				prompts[c.Command.ID] = p.Delivery
			}
		case c.Event != nil:
			j.events[c.Process] = append(j.events[c.Process], *c.Event)
			if x, ok := c.Event.Says.(adapter.InputRejected); ok {
				j.refused[Refused{prompts[c.Event.Command], x.Stale}]++
			}
		case c.Broke != "":
			j.broke[c.Process] = true
		}
	}
	for name, s := range r.Sessions {
		j.lossy[name] = s.Lost
	}
	for _, x := range r.Replies {
		at := [2]int{x.Client, x.Seq}
		j.replies[at] = append(j.replies[at], x)
	}
	return j
}

// step does again what the loop did with in.
func (j *judge) step(in model.Input, fault bool) error {
	switch in.Kind {
	case model.IEvent:
		if err := j.said(in); err != nil {
			return err
		}
	case model.IProcExited:
		for p, pt := range j.run.State().Parts {
			if (j.broke[Process{in.Slot, in.Gen}] || j.Real) && pt.Slot == in.Slot && pt.Session != model.SNone {
				j.lossy[j.host.Session(model.ParticipantID(p))] = true
			}
		}
	}
	if fault { // made by the bench, or the kernel's own
		again := j.run.State().Clone()
		if _, err := again.Contained(in, (*kernel.State).Asserts); err != nil {
			return fmt.Errorf("the kernel fails: %w", err)
		}
	}
	b, err := j.run.Step(in, fault)
	if err != nil {
		return err
	}
	s := j.run.State()
	switch in.Kind {
	case model.ICommand:
		if got := j.replies[[2]int{in.Client, in.Seq}]; !slices.Equal(got, b.Replies) {
			return fmt.Errorf("it is answered %+v, not %+v", got, b.Replies)
		}
		for _, c := range b.Changes {
			if d := model.DeliveryID(c.Key); c.Row == model.RowDelivery && s.Deliveries[d].Kind == model.DPerson {
				j.host.Keep(d, message(in))
			}
		}
	case model.IEvent:
		if fault {
			if in.Ev == model.EvOpened {
				j.lossy[in.Text] = true // and its agent may have said more by now
			}
			break
		}
		j.host.Took(in)
		switch in.Ev {
		case model.EvOpened:
			j.holds[in.Text] = in.Part
			if open := j.opens[in.Effect]; open.How == adapter.OpenFork {
				j.forks[in.Text] = open
			}
		case model.EvAccepted:
			j.read[in.Turn] = append(j.read[in.Turn], in.Delivery)
		case model.EvTurnEnded:
			j.failed[in.Turn] = in.Failed
		case model.EvDone:
			if item, ok := j.stops[in.Effect]; ok {
				j.ended = append(j.ended, item)
			}
		case model.EvRequest:
			session := j.host.Session(in.Part)
			j.requests[session], j.asks[in.Request] = append(j.requests[session], in.Request), in.Text
		}
	}
	for p, pt := range s.Parts {
		if pt.Session == model.SCut {
			j.lossy[j.host.Session(model.ParticipantID(p))] = true
		}
	}
	for _, c := range b.Changes {
		if c.Row != model.RowItem {
			continue
		}
		it := j.items[model.ItemID(c.Key)]
		switch {
		case it == nil:
			it = &shown{}
			j.items[model.ItemID(c.Key)] = it
			fallthrough
		case c.Op == model.OpPut:
			it.Item = *c.Item
		default:
			it.text.WriteString(c.Text)
		}
	}
	for _, e := range b.Effects {
		if e.Part == model.NoPart {
			continue
		}
		at, want := Process{e.Slot, e.Gen}, effects.Command(j.host, s, e)
		switch do := want.Do.(type) {
		case adapter.Open:
			j.opens[e.ID] = do
		case adapter.StopTask:
			j.stops[e.ID] = e.Item
		case adapter.Prompt:
			j.sent[do.Delivery] = append(j.sent[do.Delivery], do)
		}
		got := j.commands[at]
		if len(got) == 0 {
			continue // an adapter that panicked gets no more (adapter.Contained)
		}
		if fmt.Sprint(got[0]) != fmt.Sprint(want) {
			return fmt.Errorf("the adapter of %v is to get %+v, but got %+v", at, want, got[0])
		}
		j.commands[at] = got[1:]
	}
	return nil
}

// said checks that in is what its process said next, but for what the kernel takes nothing from.
func (j *judge) said(in model.Input) error {
	at := Process{in.Slot, in.Gen}
	for len(j.events[at]) > 0 {
		ev := j.events[at][0]
		j.events[at] = j.events[at][1:]
		x, ok := effects.Event(j.host, j.run.State(), in.Slot, in.Gen, ev)
		if !ok {
			continue
		}
		x.At = in.At
		var a, b model.Enc
		a.Input(x)
		b.Input(in)
		if !bytes.Equal(a.B, b.B) {
			return fmt.Errorf("its agent said %+v", ev)
		}
		return nil
	}
	return errors.New("no agent said so")
}

// rest judges the end, when nothing moves anymore.
func (j *judge) rest() error {
	// A program may keep only what it finished, and that not at once.
	reached, refused, told := map[model.DeliveryID]int{}, map[Refused]int{}, map[Refused]int{}
	for name, s := range j.Sessions {
		for _, t := range s.Turns {
			for _, m := range t.Read {
				reached[m.Delivery]++
			}
		}
		for _, m := range s.Refused {
			refused[m]++
			if !j.lossy[name] {
				told[m]++
			}
		}
	}
	if j.Real {
		for _, late := range j.events { // it began a turn by itself as the chat ended
			for _, ev := range late {
				j.lossy[j.host.Session(ev.Session)] = true
			}
		}
		for t, read := range j.read {
			if _, ended := j.failed[t]; !ended {
				j.read[t] = slices.DeleteFunc(read, func(d model.DeliveryID) bool {
					if d == read[0] || reached[d] > 0 {
						return false
					}
					reached[d]++ // it died soon after it read this steer
					return true
				})
			}
		}
	}
	if err := j.run.Rest(func(d model.DeliveryID) int { return reached[d] }); err != nil {
		return err
	}
	for _, d := range slices.Sorted(maps.Keys(j.sent)) {
		got := reached[d]
		for _, stale := range []bool{true, false} {
			m := Refused{d, stale}
			if j.refused[m] < told[m] {
				return fmt.Errorf("the agent refused message %d (stale: %v), but its adapter never said so", d, stale)
			}
			got += refused[m]
		}
		if got > len(j.sent[d]) { // fewer is right: the adapter may refuse one by itself
			return fmt.Errorf("message %d was sent %d times, but its agent got it %d times", d, len(j.sent[d]), got)
		}
	}
	s := j.run.State()
	for _, i := range j.ended {
		if it := s.Items[i]; it != nil && it.Status == model.ItemRunning {
			return fmt.Errorf("item %d still runs, though its stop is Done", i)
		}
	}
	live := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(j.holds)) {
		p := j.holds[name]
		pt, title, has := s.Parts[p], j.run.Title(p), j.Sessions[name]
		if j.host.Session(p) != name {
			continue // it has another by now
		}
		if live[name] = pt.Session == model.SLive; !live[name] && j.lossy[name] {
			continue
		}
		if !j.Real && !slices.Equal(pt.Settings, has.Settings) {
			return fmt.Errorf("session %q has %v, but maiD shows %v", name, has.Settings, pt.Settings)
		}
		if title != has.Title {
			return fmt.Errorf("session %q is named %q, but maiD heard %q", name, has.Title, title)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(j.forks)) {
		open := j.forks[name]
		from := j.Sessions[open.Session]
		all := slices.Clone(from.Copied)
		for _, t := range from.Turns {
			all = append(all, t.Name)
		}
		if want := all[:1+slices.Index(all, open.Through)]; !slices.Equal(j.Sessions[name].Copied, want) {
			return fmt.Errorf("session %q is forked with %v, but should have %v", name, j.Sessions[name].Copied, want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(j.requests)) {
		if j.Real {
			if err := j.told(j.Sessions[name].Requests, j.requests[name], j.lossy[name]); err != nil {
				return fmt.Errorf("session %q: %w", name, err)
			}
			continue
		}
		if err := j.asked(j.Sessions[name].Requests, j.requests[name], j.lossy[name], live[name]); err != nil {
			return fmt.Errorf("session %q: %w", name, err)
		}
	}
	turns := map[string][]model.TurnID{}
	for _, t := range s.Turns {
		session, _ := j.host.Name(effects.Turn, int(t.ID))
		turns[session] = append(turns[session], t.ID)
	}
	for _, name := range slices.Sorted(maps.Keys(turns)) {
		if err := j.agrees(j.Sessions[name], turns[name], j.lossy[name]); err != nil {
			return fmt.Errorf("session %q: %w", name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(j.holds)) {
		if j.Real {
			break // it keeps no notices
		}
		if err := j.notices(name); err != nil {
			return fmt.Errorf("session %q: %w", name, err)
		}
	}
	return nil
}

// asked checks that what maiD shows as a session's requests is what its agent has.
func (j *judge) asked(has []Request, ids []model.RequestID, lossy, live bool) error {
	if len(ids) > len(has) || len(ids) < len(has) && !lossy {
		return fmt.Errorf("its agent made %d requests, but maiD shows %d", len(has), len(ids))
	}
	if lossy {
		return nil // which of them it lacks isn't known
	}
	for i, id := range ids {
		ours, theirs := j.run.State().Requests[id], has[i]
		if ours.Kind != theirs.Kind || j.asks[id] != theirs.Ask || theirs.Answer != "" && ours.Answer != theirs.Answer ||
			live && theirs.Open != (ours.State != model.ReqClosed) {
			return fmt.Errorf("maiD shows request %d as %+v, asking %s, but its agent has %+v", id, ours, j.asks[id], theirs)
		}
	}
	return nil
}

// told checks that a real program was told what people answered, and nothing else. It keeps only what was answered, in no
// order, and not the answers for work that it was stopped amid.
func (j *judge) told(has []Request, ids []model.RequestID, lossy bool) error {
	s := j.run.State()
	stopped := map[model.TurnID]bool{0: true} // which a subagent's has
	for _, t := range s.Turns {
		stopped[t.ID] = t.Interrupted
	}
	answers, lost := map[string]int{}, map[string]int{}
	for _, id := range ids {
		q := s.Requests[id]
		if q.Answer == "" || q.Answer == model.Cancelled {
			continue
		}
		answer := kept(effects.AskOf(j.asks[id]), effects.AnswerOf(q.Answer))
		answers[answer]++
		if _, ended := j.failed[q.Turn]; lossy || stopped[q.Turn] || !ended {
			lost[answer]++
		}
	}
	for _, q := range has {
		if answers[q.Answer]--; answers[q.Answer] < 0 {
			return fmt.Errorf("its agent was told %q, which nobody answered", q.Answer)
		}
	}
	for answer, left := range answers {
		if left > lost[answer] {
			return fmt.Errorf("its agent was never told %q", answer)
		}
	}
	return nil
}

// kept is what a real program keeps of an answer to a: what its person wrote and picked, or else the first word of the
// button's label, and whether it lasts. Questions that are all left out are the same with any button.
func kept(a adapter.Ask, x adapter.Answer) string {
	said := []string{x.Text}
	for i, g := range x.Answers {
		for _, p := range g.Picks {
			said = append(said, a.Questions[i].Options[p].Label)
		}
		said = append(said, g.Text)
	}
	if said = slices.DeleteFunc(said, func(s string) bool { return s == "" }); len(said) > 0 {
		return strings.Join(said, "|")
	}
	if len(a.Questions) > 0 {
		return "nothing"
	}
	c := a.Choices[slices.IndexFunc(a.Choices, func(c adapter.Choice) bool { return c.ID == x.Choice })]
	first, _, _ := strings.Cut(c.Label, ",")
	if c.Lasts {
		first += ", for good"
	}
	return first
}

// agrees checks that what maiD shows as a session's turns is what its agent has.
func (j *judge) agrees(has Session, ids []model.TurnID, lossy bool) error {
	items := map[string]Item{}
	for _, t := range has.Turns {
		for _, it := range t.Items {
			items[it.Item] = it
		}
	}
	// A real program can begin a turn by itself, and be stopped before it says so.
	said := func(t Turn) bool { return !j.Real || t.Name != "" || len(t.Items) > 0 }
	left := has.Turns
	for _, id := range ids {
		_, name := j.host.Name(effects.Turn, int(id))
		i := slices.IndexFunc(left, func(t Turn) bool { return t.Name == name })
		if i < 0 && j.Real {
			i = j.unnamed(left, id)
		}
		if i < 0 && lossy && len(j.itemsOf(id)) == 0 {
			continue // it died as that began
		}
		if i < 0 || !lossy && slices.ContainsFunc(left[:i], said) {
			return fmt.Errorf("maiD shows turn %q, but next its agent has %+v", name, left[:min(1, len(left))])
		}
		t := left[i]
		left = left[i+1:]
		var read []model.DeliveryID
		for _, m := range t.Read {
			read = append(read, m.Delivery)
			if !slices.ContainsFunc(j.sent[m.Delivery], func(p adapter.Prompt) bool {
				if j.Real {
					p.Join, p.Missed = "", nil
				}
				return fmt.Sprint(p) == fmt.Sprint(m)
			}) {
				return fmt.Errorf("turn %q took %+v, but maiD sent %+v", name, m, j.sent[m.Delivery])
			}
		}
		if !alike(j.read[id], read, lossy) {
			return fmt.Errorf("turn %q took messages %v, but maiD shows %v", name, read, j.read[id])
		}
		failed, ended := j.failed[id]
		if ended && failed != t.Failed {
			return fmt.Errorf("turn %q failed: %v, but maiD heard %v", name, t.Failed, failed)
		}
		var ours []string
		for _, i := range j.itemsOf(id) {
			it := j.items[i]
			_, called := j.host.Name(effects.Item, int(i))
			theirs, kept := items[called]
			if !kept && j.Real && (!ended || it.Status == model.ItemFailed || it.Status == model.ItemHidden || it.Kind == model.ItemNotice) {
				continue // a program may keep only what it finished, and that not at once
			}
			ours = append(ours, called)
			if j.Real && !ended && lossy && theirs.Status == model.ItemRunning {
				theirs.Text = it.text.String()
			}
			if err := j.shows(i, theirs, lossy); err != nil {
				return err
			}
		}
		var began []string
		for _, it := range t.Items {
			began = append(began, it.Item)
		}
		if !alike(ours, began, lossy) {
			return fmt.Errorf("maiD shows turn %q with items %v, but its agent has %v", name, ours, began)
		}
	}
	if !lossy && slices.ContainsFunc(left, said) {
		return fmt.Errorf("maiD never showed all of %+v", left)
	}
	return nil
}

// notices checks that what maiD shows of a session between its turns is what its agent has.
func (j *judge) notices(name string) error {
	left := j.Sessions[name].Notices
	for _, i := range j.itemsOf(0) {
		session, called := j.host.Name(effects.Item, int(i))
		if session != name {
			continue
		}
		at := slices.IndexFunc(left, func(it Item) bool { return it.Item == called })
		if at < 0 || at > 0 && !j.lossy[name] { // the last of any of its processes may be lost
			return fmt.Errorf("maiD shows notice %q of no turn, but next its agent has %+v", called, left[:min(1, len(left))])
		}
		if err := j.shows(i, left[at], j.lossy[name]); err != nil {
			return err
		}
		left = left[at+1:]
	}
	if len(left) > 0 && !j.lossy[name] {
		return fmt.Errorf("maiD never showed %+v, of no turn", left)
	}
	return nil
}

// shows checks that item i is as its agent has it, or, if maiD may lack the last, how that begins.
func (j *judge) shows(i model.ItemID, theirs Item, lossy bool) error {
	it := j.items[i]
	text := it.text.String()
	same := strings.HasPrefix(theirs.Text, text)
	if !lossy { // one that still ran ended with its session
		same = text == theirs.Text && it.Fields == effects.Fields(theirs.ItemUpsert) && (it.Status == theirs.Status || theirs.Status == model.ItemRunning)
	}
	if !same || it.Kind != theirs.Kind {
		return fmt.Errorf("maiD shows item %d as %+v, saying %q, but its agent has %+v", i, it.Item, text, theirs)
	}
	return nil
}

// unnamed finds id among turns whose names their agent doesn't keep: by an item, or else as one that has none.
func (j *judge) unnamed(turns []Turn, id model.TurnID) int {
	ours := map[string]bool{}
	for _, i := range j.itemsOf(id) {
		_, called := j.host.Name(effects.Item, int(i))
		ours[called] = true
	}
	if i := slices.IndexFunc(turns, func(t Turn) bool {
		return t.Name == "" && slices.ContainsFunc(t.Items, func(it Item) bool { return ours[it.Item] })
	}); i >= 0 {
		return i
	}
	return slices.IndexFunc(turns, func(t Turn) bool { return t.Name == "" && len(t.Items) == 0 })
}

func (j *judge) itemsOf(t model.TurnID) (ids []model.ItemID) {
	for i, it := range j.items {
		if it.Turn == t {
			ids = append(ids, i)
		}
	}
	slices.Sort(ids)
	return ids
}

// alike reports whether ours is theirs, or, if maiD may lack the last, how that begins.
func alike[T comparable](ours, theirs []T, lossy bool) bool {
	return slices.Equal(ours, theirs) || lossy && len(ours) < len(theirs) && slices.Equal(ours, theirs[:len(ours)])
}

// message is what a person's command says, which no other does.
func message(in model.Input) adapter.Message {
	return adapter.Message{Text: fmt.Sprintf("%d says %d", in.Client, in.Seq)}
}

func same(a, b *kernel.State) bool {
	var x, y model.Enc
	a.Encode(&x)
	b.Encode(&y)
	return bytes.Equal(x.B, y.B)
}
