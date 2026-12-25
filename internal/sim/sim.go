// Package sim has agents that are made up: they do whatever the adapter contract allows, at random
// from a seed, slowly and in any order.
package sim

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Agents starts made-up agent processes. Each ends by itself what it began, unless it hangs.
type Agents struct {
	Caps  model.Caps
	Dies  bool // some don't start, or die at any moment
	Hangs bool // some answer nothing from some moment on
	// Heard, if set, is told of every command as its process gets it.
	Heard func(adapter.Command)

	mu       sync.Mutex
	r        *rand.Rand
	procs    map[int]*process   // the last of each slot
	sessions map[string]*record // what the provider keeps on disk
}

func New(seed uint64) *Agents {
	return &Agents{r: rand.New(rand.NewPCG(seed, 0)), procs: map[int]*process{}, sessions: map[string]*record{}}
}

// record is a session as its provider keeps it, whatever process runs it.
type record struct {
	name  string
	named int // how many of its turns and items have a name
	read  map[model.DeliveryID]bool
}

// session is a record that a process has open.
type session struct {
	*record
	id          model.ParticipantID
	settings    map[string]string
	turn        string // the one that runs
	interrupted bool   // it is about to end
	unread      []adapter.Command
	items       []item // those that run
	asks        []ask
}

// settings are what every session has, by ID.
var settings = []string{"effort", "model"}

// has is what the session has for the settings named, which are sorted.
func (s *session) has(ids []string) (out []model.Setting) {
	for _, id := range ids {
		if v, ok := s.settings[id]; ok {
			out = append(out, model.Setting{ID: id, Value: v})
		}
	}
	return out
}

func (s *session) set(settings []model.Setting) {
	for _, x := range settings {
		s.settings[x.ID] = x.Value
	}
}

type item struct {
	name, turn string
	kind       model.ItemKind
}

type ask struct{ name, turn string }

// process is an agent process and its adapter. Its goroutine has all but what mu guards.
type process struct {
	a        *Agents
	out      *effects.Process
	in       model.Instance
	r        *rand.Rand
	sessions map[model.ParticipantID]*session
	asked    int // requests are counted from 0 in each process, as Codex does
	whims    int // how many more things it does that nobody asked for
	gone     chan struct{}

	mu    sync.Mutex
	more  sync.Cond
	todo  []adapter.Command
	ended bool
}

func (a *Agents) Start(in model.Instance, out *effects.Process) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := &process{a: a, out: out, in: in, r: rand.New(rand.NewPCG(a.r.Uint64(), 0)), sessions: map[model.ParticipantID]*session{},
		whims: a.r.IntN(30), gone: make(chan struct{})}
	p.more.L = &p.mu
	a.procs[out.Slot] = p
	go p.run()
}

func (a *Agents) Kill(slot int, gen model.Gen) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.procs[slot]; p.out.Gen == gen {
		p.end()
	}
}

func (a *Agents) Stop(slot int, gen model.Gen) { a.Kill(slot, gen) }

// Close ends every process and waits until they are gone.
func (a *Agents) Close() {
	a.mu.Lock()
	procs := slices.Collect(maps.Values(a.procs))
	a.mu.Unlock()
	for _, p := range procs {
		p.Close()
	}
}

func (p *process) Submit(c adapter.Command) {
	if p.a.Heard != nil {
		p.a.Heard(c)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.todo = append(p.todo, c)
	p.more.Signal()
}

func (p *process) Close() {
	p.end()
	<-p.gone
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

func (p *process) run() {
	defer p.out.Exited()
	defer close(p.gone)
	p.dawdle()
	if p.over() || p.a.Dies && p.oneIn(10) {
		return
	}
	p.out.Started(p, p.a.Caps)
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
		switch c.Do.(type) {
		case adapter.Interrupt, adapter.Respond, adapter.StopTask:
			s = &session{id: c.Session} // sent before maiD heard that the session closed
		default:
			panic(fmt.Sprintf("p%d has no session for %#v", c.Session, c.Do))
		}
	}
	p.do(s, c)
}

func (p *process) say(s *session, id model.EffectID, x adapter.Says) {
	p.out.Emit(adapter.Event{Session: s.id, Command: id, Says: x})
}

func (p *process) open(c adapter.Command, do adapter.Open) {
	s := &session{id: c.Session, settings: map[string]string{}}
	for _, id := range settings {
		s.settings[id] = "default"
	}
	s.set(do.Settings)
	if p.oneIn(10) {
		p.say(s, c.ID, adapter.Failed{})
		return
	}
	a := p.a
	a.mu.Lock()
	from := a.sessions[do.Session]
	anew := do.How == adapter.OpenNew || do.How == adapter.OpenResume && (from == nil || !a.Caps.Resumable || p.oneIn(10))
	if s.record = from; anew || do.How == adapter.OpenFork || from == nil {
		s.record = &record{name: fmt.Sprint("session-", len(a.sessions)), read: map[model.DeliveryID]bool{}}
		if do.How == adapter.OpenImport {
			s.name = do.Session
		}
		if do.How == adapter.OpenFork {
			s.named, s.read = from.named, maps.Clone(from.read)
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
	p.sessions[s.id] = s
	p.say(s, c.ID, adapter.SessionOpened{Session: s.name, New: anew, Has: has, Settings: s.has(settings)})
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
			p.say(s, c.ID, adapter.InputRejected{Stale: do.Join == "" && s.turn == "" && p.oneIn(2)})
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
		task := func(i item) bool { return i.kind == model.ItemTask }
		if s.turn != "" || do.Why != model.WhyPerson && slices.ContainsFunc(s.items, task) {
			failed()
			return
		}
		p.closes(s, c.ID)
	case adapter.StopTask:
		i := slices.IndexFunc(s.items, func(i item) bool { return i.name == do.Item })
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
		s.asks = slices.Delete(s.asks, i, i+1)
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
			acts = append(acts, func() { p.endItem(s, i) })
			whim(func() { p.write(s, it.name) })
		}
		for i, q := range s.asks {
			acts = append(acts, func() {
				s.asks = slices.Delete(s.asks, i, i+1)
				p.say(s, 0, adapter.RequestClosed{Request: q.name})
			})
		}
		whim(func() { p.say(s, 0, adapter.Title{Text: fmt.Sprint("title-", p.whims)}) })
		whim(func() {
			changed := []model.Setting{{ID: "model", Value: fmt.Sprint(p.whims)}}
			s.set(changed)
			p.say(s, 0, adapter.ConfigChanged{Settings: changed})
		})
		whim(func() {
			s.asks = append(s.asks, ask{fmt.Sprint(p.asked), s.turn})
			p.say(s, 0, adapter.RequestOpened{Request: fmt.Sprint(p.asked), Turn: s.turn, Kind: model.ReqKind(p.r.IntN(2))})
			p.asked++
		})
		if s.turn == "" {
			whim(func() {
				s.turn = p.name(s, "turn")
				p.say(s, 0, adapter.TurnStarted{Turn: s.turn})
			})
			continue
		}
		whim(func() {
			it := item{p.name(s, "item"), s.turn, model.ItemKind(p.r.IntN(int(model.ItemExt) + 1))}
			s.items = append(s.items, it)
			p.say(s, 0, adapter.ItemUpsert{Item: it.name, Turn: it.turn, Kind: it.kind, Fields: "fields"})
		})
		if len(s.unread) > 0 && !s.interrupted {
			acts = append(acts, func() { p.readNext(s) })
		}
		acts = append(acts, func() { p.endTurn(s, s.interrupted, p.oneIn(6)) })
	}
	return acts
}

// name makes up a name that nothing in the session has had.
func (p *process) name(s *session, of string) string {
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	s.named++
	return fmt.Sprint(of, "-", s.named)
}

// write streams some text, and sometimes floods.
func (p *process) write(s *session, item string) {
	n := 1 + p.r.IntN(5)
	if p.oneIn(4) {
		n = 1000 + p.r.IntN(2000)
	}
	for ; n > 0 && !p.over(); n-- {
		p.say(s, 0, adapter.ItemAppend{Item: item, Text: strings.Repeat("é", 1+p.r.IntN(3))})
	}
}

func (p *process) endItem(s *session, i int) {
	it := s.items[i]
	s.items = slices.Delete(s.items, i, i+1)
	p.say(s, 0, adapter.ItemUpsert{Item: it.name, Turn: it.turn, Kind: it.kind,
		Status: model.ItemDone + model.ItemStatus(p.r.IntN(2)), Fields: "fields"})
}

// read has the agent read a message, in the turn that runs or a new one.
func (p *process) read(s *session, c adapter.Command) {
	d := c.Do.(adapter.Prompt).Delivery
	p.a.mu.Lock()
	s.read[d] = true
	p.a.mu.Unlock()
	if p.a.Dies && p.oneIn(20) {
		p.end() // and maiD never learns that it was read
		return
	}
	if s.turn == "" {
		s.turn = p.name(s, "turn")
	}
	p.say(s, c.ID, adapter.InputAccepted{Delivery: d, Turn: s.turn})
}

func (p *process) readNext(s *session) {
	c := s.unread[0]
	s.unread = s.unread[1:]
	p.read(s, c)
}

func (p *process) endTurn(s *session, interrupted, failed bool) {
	s.asks = slices.DeleteFunc(s.asks, func(q ask) bool {
		if q.turn != s.turn {
			return false
		}
		p.say(s, 0, adapter.RequestClosed{Request: q.name})
		return true
	})
	p.say(s, 0, adapter.TurnEnded{Turn: s.turn, Failed: failed})
	s.turn, s.interrupted = "", false
	if len(s.unread) > 0 && !interrupted && p.oneIn(2) {
		p.readNext(s) // as Claude Code goes on with them
		return
	}
	for _, c := range s.unread {
		p.say(s, c.ID, adapter.InputRejected{})
	}
	s.unread = nil
}
