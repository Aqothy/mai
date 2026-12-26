// Package sim has an agent that is made up, with its adapter: it does whatever the adapter contract allows, at
// random from a seed, slowly and in any order.
package sim

import (
	"encoding/gob"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Agent is the program, and what it keeps on disk. Each of its processes ends by itself what it began, but for
// endless turns, unless it hangs.
type Agent struct {
	Caps  model.Caps
	Dies  bool // some processes don't start, or die at any moment
	Hangs bool // some answer nothing from some moment on

	mu       sync.Mutex
	r        *rand.Rand
	sessions map[string]*record
}

func New(seed uint64) *Agent {
	return &Agent{r: rand.New(rand.NewPCG(seed, 0)), sessions: map[string]*record{}}
}

// record is a session as its agent keeps it, whatever process runs it.
type record struct {
	adaptertest.Session
	name  string
	named int // how many things in it have a name
	read  map[model.DeliveryID]bool
	gone  bool // the provider has it no more
}

// Sessions is what the agent has, by name.
func (a *Agent) Sessions() map[string]adaptertest.Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := map[string]adaptertest.Session{}
	for name, s := range a.sessions {
		all[name] = s.Session
	}
	return all
}

// session is a record that a process has open.
type session struct {
	*record
	id          model.ParticipantID
	turn        string // the one that runs
	endless     bool   // it ends only by an interrupt, and reads nothing
	interrupted bool   // it is about to end
	unread      []adapter.Command
	items       []item               // those that run
	ended       []adapter.ItemUpsert // in this process, and not taken back
	asks        []ask
}

// has is what the session has for the settings named, which are sorted.
func (s *session) has(ids []string) (out []model.Setting) {
	return slices.DeleteFunc(slices.Clone(s.Settings), func(x model.Setting) bool { return !slices.Contains(ids, x.ID) })
}

func (s *session) set(settings []model.Setting) {
	s.Settings = slices.Clone(s.Settings)
	for _, x := range settings {
		s.Settings[slices.IndexFunc(s.Settings, func(has model.Setting) bool { return has.ID == x.ID })] = x
	}
}

type item struct {
	adapter.ItemUpsert
	serves bool // it ends only by a StopTask, as a dev server does
}

type ask struct {
	name, turn string
	at         int  // in Session.Requests
	waits      bool // for an answer, or its turn's end
}

// closes takes the i-th request from those that are open.
func (s *session) closes(i int) ask {
	q := s.asks[i]
	s.asks = slices.Delete(s.asks, i, i+1)
	s.Requests[q.at].Open = false
	return q
}

// process is one agent process. Its goroutine has all but what mu guards.
type process struct {
	a        *Agent
	out      *gob.Encoder
	in       model.Instance
	r        *rand.Rand
	sessions map[model.ParticipantID]*session
	asked    int // requests are counted from 0 in each process, as Codex does
	whims    int // how many more things it does that nobody asked for

	mu    sync.Mutex
	more  sync.Cond
	todo  []adapter.Command
	ended bool
}

// run is a process's life: it reads commands from in and writes events to out. It ends with in, or by itself.
func (a *Agent) run(as model.Instance, in io.Reader, out io.Writer) {
	a.mu.Lock()
	p := &process{a: a, out: gob.NewEncoder(out), in: as, r: rand.New(rand.NewPCG(a.r.Uint64(), 0)), sessions: map[model.ParticipantID]*session{},
		whims: a.r.IntN(30)}
	a.mu.Unlock()
	p.more.L = &p.mu
	go func() {
		defer p.end()
		for in := gob.NewDecoder(in); ; {
			var c adapter.Command
			if in.Decode(&c) != nil {
				return
			}
			p.mu.Lock()
			p.todo = append(p.todo, c)
			p.more.Signal()
			p.mu.Unlock()
		}
	}()
	p.dawdle()
	if p.a.Dies && p.oneIn(10) || p.out.Encode(a.Caps) != nil {
		return
	}
	for p.wait() {
		switch {
		case p.a.Dies && p.oneIn(200):
			return
		case p.a.Hangs && p.oneIn(100):
			p.mu.Lock()
			for !p.ended {
				p.more.Wait()
			}
			p.mu.Unlock()
		default:
			p.act()
			p.dawdle()
		}
	}
}

func (p *process) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = true
	p.more.Signal()
}

func (p *process) over() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

// wait waits until there is something to do, or the process ends.
func (p *process) wait() bool {
	acts := p.acts()
	p.mu.Lock()
	defer p.mu.Unlock()
	for !p.ended && len(p.todo) == 0 && len(acts) == 0 {
		p.more.Wait()
	}
	return !p.ended
}

func (p *process) oneIn(n int) bool { return p.r.IntN(n) == 0 }

func (p *process) dawdle() {
	if p.oneIn(3) {
		time.Sleep(time.Duration(p.r.IntN(20)) * time.Millisecond)
	}
}

// act does one of the things there are to do.
func (p *process) act() {
	acts := p.acts()
	p.mu.Lock()
	n := p.r.IntN(len(p.todo) + len(acts))
	if own := n - len(p.todo); own >= 0 {
		p.mu.Unlock()
		acts[own]()
		return
	}
	// Commands are done in any order, but a session reads its messages in theirs.
	c := p.todo[n]
	if _, ok := c.Do.(adapter.Prompt); ok {
		n = slices.IndexFunc(p.todo, func(x adapter.Command) bool {
			_, ok := x.Do.(adapter.Prompt)
			return ok && x.Session == c.Session
		})
		c = p.todo[n]
	}
	p.todo = slices.Delete(p.todo, n, n+1)
	cut := c.Do == adapter.Release{Why: model.WhyCut}
	if cut {
		// Not what came after it: maiD may have cut the session again, and waits for that answer.
		p.todo = append(slices.DeleteFunc(p.todo[:n], func(x adapter.Command) bool { return x.Session == c.Session }), p.todo[n:]...)
	}
	p.mu.Unlock()
	if cut { // whatever the session does, and also if it isn't open yet
		p.closes(&session{id: c.Session}, c.ID)
		return
	}
	if x, ok := c.Do.(adapter.Open); ok {
		p.open(c, x)
		return
	}
	s := p.sessions[c.Session]
	if s == nil {
		p.say(&session{id: c.Session}, c.ID, adapter.Failed{})
		return
	}
	p.do(s, c)
}

func (p *process) say(s *session, id model.EffectID, x adapter.Says) {
	if p.out.Encode(adapter.Event{Session: s.id, Command: id, Says: x}) != nil {
		p.end()
		if s.record != nil {
			s.Lost = true
		}
	}
}

func (p *process) refuse(s *session, c adapter.Command, stale bool) {
	s.Refused = append(s.Refused, adaptertest.Refused{Delivery: c.Do.(adapter.Prompt).Delivery, Stale: stale})
	p.say(s, c.ID, adapter.InputRejected{Stale: stale})
	if p.a.Dies && p.oneIn(20) {
		p.end() // its last word
	}
}

func (p *process) open(c adapter.Command, do adapter.Open) {
	s := &session{id: c.Session}
	if p.oneIn(10) {
		p.say(s, c.ID, adapter.Failed{})
		return
	}
	a := p.a
	a.mu.Lock()
	from := a.sessions[do.Session]
	if do.How == adapter.OpenFork && (from == nil || from.gone) {
		a.mu.Unlock()
		p.say(s, c.ID, adapter.Failed{})
		return
	}
	anew := do.How == adapter.OpenNew || do.How == adapter.OpenResume && (from == nil || from.gone || !a.Caps.Resumable || p.oneIn(10))
	if anew && from != nil {
		from.gone = true
	}
	if s.record = from; anew || do.How == adapter.OpenFork || from == nil {
		s.record = &record{name: fmt.Sprint("session-", len(a.sessions)), read: map[model.DeliveryID]bool{}}
		for _, id := range adaptertest.Settings {
			s.Settings = append(s.Settings, model.Setting{ID: id, Value: "default"})
		}
		if do.How == adapter.OpenImport {
			s.name = do.Session
		}
		if do.How == adapter.OpenFork {
			s.named, s.read, s.Title = from.named, maps.Clone(from.read), from.Title
			s.Copied = slices.Clone(from.Copied)
			for _, t := range from.Turns {
				if s.Copied = append(s.Copied, t.Name); t.Name == do.Through {
					break
				}
			}
		}
		a.sessions[s.name] = s.record
	}
	vague := p.oneIn(5)
	var has []model.Has
	for _, d := range do.Asks {
		switch {
		case vague || anew:
			has = append(has, model.HasUnknown)
		case s.read[d]:
			has = append(has, model.HasIt)
		default:
			has = append(has, model.HasNot)
		}
	}
	a.mu.Unlock()
	s.set(do.Settings)
	for i := range s.Requests {
		s.Requests[i].Open = false // it was the last process that waited
	}
	p.sessions[s.id] = s
	p.say(s, c.ID, adapter.SessionOpened{Session: s.name, New: anew, Has: has, Settings: s.Settings})
	if s.Title != "" {
		p.say(s, 0, adapter.Title{Text: s.Title})
	}
}

// closes ends the session, which release id asked for.
func (p *process) closes(s *session, id model.EffectID) {
	delete(p.sessions, s.id)
	p.say(s, id, adapter.Done{})
	if p.in.Scope == model.ScopeSession {
		p.end() // as Claude Code does
	}
}

func (p *process) do(s *session, c adapter.Command) {
	done := func() { p.say(s, c.ID, adapter.Done{}) }
	failed := func() { p.say(s, c.ID, adapter.Failed{}) }
	switch do := c.Do.(type) {
	case adapter.Prompt:
		switch {
		case p.oneIn(15):
			p.refuse(s, c, do.Join == "" && s.turn == "" && p.oneIn(2))
		case s.turn != "":
			s.unread = append(s.unread, c)
		default:
			p.read(s, c)
		}
	case adapter.Interrupt:
		switch {
		case s.turn != do.Turn && p.oneIn(2):
			failed()
		case s.turn != do.Turn:
			done()
		case len(s.asks) == 0 && p.oneIn(2):
			p.endTurn(s, true, p.oneIn(2))
			done()
		default:
			s.interrupted = true
			done()
		}
	case adapter.Release:
		task := func(i item) bool { return i.Kind == model.ItemTask }
		if s.turn != "" || do.Why != model.WhyPerson && slices.ContainsFunc(s.items, task) {
			failed()
			return
		}
		p.closes(s, c.ID)
	case adapter.StopTask:
		i := slices.IndexFunc(s.items, func(i item) bool { return i.Item == do.Item })
		after := p.oneIn(2)
		if after {
			done()
		}
		if i >= 0 {
			p.endItem(s, i)
		}
		if !after {
			done()
		}
	case adapter.Respond:
		i := slices.IndexFunc(s.asks, func(q ask) bool { return q.name == do.Request })
		if i < 0 {
			failed()
			return
		}
		s.Requests[s.closes(i).at].Answer = effects.AnswerText(do.Answer)
		done()
	case adapter.Configure:
		var ids []string
		for _, x := range do.Settings {
			ids = append(ids, x.ID)
		}
		if p.oneIn(4) {
			p.say(s, c.ID, adapter.Failed{Settings: s.has(ids)})
			return
		}
		s.set(do.Settings)
		p.say(s, c.ID, adapter.Done{Settings: s.has(ids)})
	case adapter.Rename:
		if p.oneIn(4) {
			failed()
			return
		}
		s.Title = do.Title
		done()
	}
}

// acts is what the process may do by itself now.
func (p *process) acts() (acts []func()) {
	// In one order, so that the seed decides.
	for _, id := range slices.Sorted(maps.Keys(p.sessions)) {
		s := p.sessions[id]
		whim := func(act func()) {
			if p.whims > 0 && !s.interrupted {
				acts = append(acts, func() {
					p.whims--
					act()
				})
			}
		}
		for i, it := range s.items {
			if !it.serves {
				acts = append(acts, func() { p.endItem(s, i) })
			}
			if it.Kind != model.ItemNotice {
				whim(func() { p.write(s, it.Item) })
			}
		}
		for i, it := range s.ended {
			whim(func() {
				s.ended = slices.Delete(s.ended, i, i+1)
				it.Status = model.ItemHidden
				s.kept(it.Item).ItemUpsert = it
				p.say(s, 0, it)
			})
		}
		whim(func() { p.begins(s, model.ItemNotice, "") })
		for i, q := range s.asks {
			if !q.waits {
				acts = append(acts, func() { p.say(s, 0, adapter.RequestClosed{Request: s.closes(i).name}) })
			}
		}
		whim(func() {
			s.Title = p.name(s, "title")
			p.say(s, 0, adapter.Title{Text: s.Title})
		})
		whim(func() {
			changed := []model.Setting{{ID: "model", Value: s.name + p.name(s, "-choice")}}
			s.set(changed)
			p.say(s, 0, adapter.ConfigChanged{Settings: changed})
		})
		whim(func() {
			q, kind := ask{fmt.Sprint(p.asked), s.turn, len(s.Requests), p.oneIn(2)}, model.ReqKind(p.r.IntN(2))
			p.asked++
			s.asks = append(s.asks, q)
			asks := p.ask(p.name(s, "asks"), q.turn != "")
			s.Requests = append(s.Requests, adaptertest.Request{Kind: kind, Ask: effects.AskText(asks), Open: true})
			p.say(s, 0, adapter.RequestOpened{Request: q.name, Turn: q.turn, Kind: kind, Ask: asks})
		})
		if s.turn == "" {
			whim(func() {
				p.start(s)
				p.say(s, 0, adapter.TurnStarted{Turn: s.turn})
			})
			continue
		}
		whim(func() {
			p.begins(s, model.ItemKind(p.r.IntN(int(model.ItemNotice)+1)), s.turn)
		})
		if len(s.unread) > 0 && !s.interrupted && !s.endless {
			acts = append(acts, func() { p.readNext(s) })
		}
		if !s.endless || s.interrupted {
			acts = append(acts, func() { p.endTurn(s, s.interrupted, p.oneIn(6)) })
		}
	}
	return acts
}

// ask is something to ask with text, which a turn waits for if stops.
func (p *process) ask(text string, stops bool) adapter.Ask {
	a := adapter.Ask{Text: text, Choices: []adapter.Choice{{ID: "yes", Label: "Yes"}, {ID: "always", Label: "Yes, always", Lasts: true}}}
	for i := range p.r.IntN(3) {
		q := adapter.Question{Text: fmt.Sprint(text, "?", i), Many: p.oneIn(2), Own: p.oneIn(2)}
		for o := range p.r.IntN(4) {
			q.Options = append(q.Options, adapter.Option{Label: fmt.Sprint(text, "-", i, o)})
		}
		a.Questions, a.Choices[0].Answers = append(a.Questions, q), true
	}
	a.Choices = append(a.Choices, adapter.Choice{ID: "no", Label: "No", Comment: true, Stops: stops})
	return a
}

// name makes up a name that nothing in the session has had.
func (p *process) name(s *session, of string) string {
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	s.named++
	return fmt.Sprint(of, "-", s.named)
}

// start starts a turn.
func (p *process) start(s *session) {
	s.turn, s.endless = p.name(s, "turn"), p.oneIn(10)
	p.a.mu.Lock()
	defer p.a.mu.Unlock() // another process may fork it now
	s.Turns = append(s.Turns, adaptertest.Turn{Name: s.turn})
}

// kept is what the session's record has of an item.
func (s *session) kept(item string) *adaptertest.Item {
	of := [][]adaptertest.Item{s.Notices}
	for _, t := range s.Turns {
		of = append(of, t.Items)
	}
	for _, items := range of {
		for i := range items {
			if items[i].Item == item {
				return &items[i]
			}
		}
	}
	panic("no item " + item)
}

// begins starts an item.
func (p *process) begins(s *session, kind model.ItemKind, turn string) {
	it := adapter.ItemUpsert{Item: p.name(s, "item"), Turn: turn, Kind: kind}
	p.fills(s, &it, "began")
	s.items = append(s.items, item{it, kind == model.ItemTask && p.oneIn(2)})
	items := &s.Notices
	if turn != "" {
		items = &s.Turns[len(s.Turns)-1].Items
	}
	*items = append(*items, adaptertest.Item{ItemUpsert: it})
	p.say(s, 0, it)
}

// fills gives it other fields.
func (p *process) fills(s *session, it *adapter.ItemUpsert, with string) {
	if it.Kind == model.ItemNotice {
		levels := []adapter.Level{adapter.Note, adapter.Warning, adapter.Error}
		it.Notice = adapter.Notice{Level: levels[p.r.IntN(len(levels))], Text: p.name(s, with)}
		return
	}
	it.Fields = p.name(s, with)
}

// write streams some text, and sometimes floods.
func (p *process) write(s *session, item string) {
	n := 1 + p.r.IntN(5)
	if p.oneIn(15) {
		n = 1000 + p.r.IntN(2000)
	}
	kept := s.kept(item)
	for ; n > 0 && !p.over(); n-- {
		text := fmt.Sprint("é", p.r.IntN(1000)) // differing, so that their order shows
		kept.Text += text
		p.say(s, 0, adapter.ItemAppend{Item: item, Text: text})
	}
}

func (p *process) endItem(s *session, i int) {
	it := s.items[i].ItemUpsert
	s.items = slices.Delete(s.items, i, i+1)
	it.Status = model.ItemDone + model.ItemStatus(p.r.IntN(3))
	if it.Kind == model.ItemNotice && it.Status == model.ItemFailed {
		it.Status = model.ItemDone
	}
	p.fills(s, &it, "ended")
	s.kept(it.Item).ItemUpsert = it
	if it.Status != model.ItemHidden {
		s.ended = append(s.ended, it)
	}
	p.say(s, 0, it)
}

// read has the agent read a message, in the turn that runs or a new one.
func (p *process) read(s *session, c adapter.Command) {
	do := c.Do.(adapter.Prompt)
	if s.turn == "" {
		p.start(s)
	}
	t := &s.Turns[len(s.Turns)-1]
	t.Read = append(t.Read, do)
	p.a.mu.Lock()
	s.read[do.Delivery] = true
	p.a.mu.Unlock()
	if p.a.Dies && p.oneIn(20) {
		p.end() // and maiD never learns that it was read
		s.Lost = true
		return
	}
	p.say(s, c.ID, adapter.InputAccepted{Delivery: do.Delivery, Turn: s.turn})
}

func (p *process) readNext(s *session) {
	c := s.unread[0]
	s.unread = s.unread[1:]
	p.read(s, c)
}

func (p *process) endTurn(s *session, interrupted, failed bool) {
	for i := len(s.asks) - 1; i >= 0; i-- {
		if s.asks[i].turn == s.turn {
			p.say(s, 0, adapter.RequestClosed{Request: s.closes(i).name})
		}
	}
	s.Turns[len(s.Turns)-1].Failed = failed
	p.say(s, 0, adapter.TurnEnded{Turn: s.turn, Failed: failed})
	s.turn, s.interrupted = "", false
	if len(s.unread) > 0 && !interrupted && p.oneIn(2) {
		p.readNext(s) // as Claude Code goes on with them
		return
	}
	for _, c := range s.unread {
		p.refuse(s, c, false)
	}
	s.unread = nil
}
