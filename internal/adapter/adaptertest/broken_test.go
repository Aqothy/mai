package adaptertest_test

import (
	"bytes"
	"cmp"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/model"
	"github.com/Aqothy/maiD/internal/sim"
)

// breaks are adapters that each break a rule of the contract, by what they do that the made-up agent's doesn't,
// and what the bench has to say of them.
var breaks = map[string]struct {
	broken
	says string
}{
	"R1, outcomes from another goroutine": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if ev.Command == 0 {
			b.out.Emit(ev)
			return
		}
		b.late.Go(func() { b.out.Emit(ev) })
	}}, "two things at once"},
	"R2, a steer is accepted once it is sent": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if p, ok := c.Do.(adapter.Prompt); ok && p.Join != "" {
			b.late.Go(func() { b.say(c, adapter.InputAccepted{Delivery: p.Delivery, Turn: p.Join}) })
		}
		b.Instance.Submit(c)
	}, emit: func(b *brokenInstance, ev adapter.Event) {
		if ev.Command == 0 || b.asked(ev.Command) {
			b.emit(ev)
		}
	}}, "reached its agent 0 times"},
	"R2, a turn's first event comes before its acceptance": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(adapter.InputAccepted); ok && b.held == nil {
			b.held = &ev
			return
		}
		b.emit(ev)
		if b.held != nil {
			b.emit(*b.held)
			b.held = nil
		}
	}}, "which can't be"},
	"R3, an outcome is lost": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, opened := ev.Says.(adapter.SessionOpened); opened || ev.Command == 0 || rand.IntN(10) > 0 {
			b.emit(ev)
		}
	}}, "never answered"},
	"R3, no word of a task's stop": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		c, _ := b.command(ev.Command)
		if _, ok := c.Do.(adapter.StopTask); !ok {
			b.emit(ev)
		}
	}}, "never answered"},
	"R3, an outcome comes twice": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		b.emit(ev)
		if ev.Command != 0 {
			b.emit(ev)
		}
	}}, "has its outcome"},
	"R4, a word after Close": {broken{closes: func(b *brokenInstance) {
		b.Instance.Close()
		go func() {
			time.Sleep(time.Minute)
			b.emit(adapter.Event{Says: adapter.ConfigChanged{}})
		}()
	}}, "after Close"},
	"R5, Submit waits for the outcome": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		b.Instance.Submit(c)
		for b.asked(c.ID) && !b.isOver() {
			time.Sleep(2 * time.Second)
		}
	}}, "has Submit block"},
	"R5, an interrupt waits behind a message": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if _, ok := c.Do.(adapter.Interrupt); !ok || !b.prompts(c.Session) {
			b.Instance.Submit(c)
			return
		}
		b.late.Go(func() {
			for b.prompts(c.Session) && !b.isOver() {
				time.Sleep(time.Second)
			}
			b.Instance.Submit(c)
		})
	}}, "never answered"},
	"R6, a refused message is sent again": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		c, asked := b.command(ev.Command)
		if ev.Command != 0 && !asked {
			return // its own
		}
		b.emit(ev)
		if x, ok := ev.Says.(adapter.InputRejected); ok && !x.Stale {
			c.ID += 1 << 20
			b.Instance.Submit(c)
		}
	}}, "reached its agent"},
	"R6, a refused message is sent again, and nobody hears of it": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.InputRejected); ok && !x.Stale {
			c, _ := b.command(ev.Command)
			b.Instance.Submit(c)
			return
		}
		b.emit(ev)
	}}, "but its agent got it"},
	"R6, a message refused as stale is sent again, and nobody hears of it": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.InputRejected); ok && x.Stale {
			c, _ := b.command(ev.Command)
			b.Instance.Submit(c)
			return
		}
		b.emit(ev)
	}}, "but its agent got it"},
	"every refusal is said to be stale": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(adapter.InputRejected); ok {
			ev.Says = adapter.InputRejected{Stale: true}
		}
		b.emit(ev)
	}}, "never said so"},
	"no refusal is said to be stale": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(adapter.InputRejected); ok {
			ev.Says = adapter.InputRejected{}
		}
		b.emit(ev)
	}}, "never said so"},
	"what the agent said last is lost":    {late[adapter.Says](), "but its agent has"},
	"the title it gave last is lost":      {late[adapter.Title](), "but maiD heard"},
	"the setting it changed last is lost": {late[adapter.ConfigChanged](), "but maiD shows"},
	"the message it refused last is lost": {late[adapter.InputRejected](), "never said so"},
	"R7, a panic in Attach":               {broken{attach: func(adapter.Process) { trips() }}, "a bug"},
	"R7, a panic in Submit": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		trips()
		b.Instance.Submit(c)
	}}, "a bug"},
	"R7, a panic in Close": {broken{closes: func(b *brokenInstance) {
		b.Instance.Close()
		trips()
	}}, "a bug"},
	"R7, a panic in a goroutine of its own": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		trips()
		b.emit(ev)
	}}, "a bug"},
	"R6, a message has a deadline": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		b.Instance.Submit(c)
		if _, ok := c.Do.(adapter.Prompt); ok {
			b.late.Go(func() {
				if time.Sleep(20 * time.Millisecond); b.asked(c.ID) && !b.isOver() {
					b.say(c, adapter.InputRejected{})
				}
			})
		}
	}, emit: func(b *brokenInstance, ev adapter.Event) {
		if ev.Command == 0 || b.asked(ev.Command) {
			b.emit(ev)
		}
	}}, "reached its agent"},
	"R7, what ends one silences all": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		b.shared.mu.Lock()
		over := b.shared.over
		b.shared.mu.Unlock()
		if !over {
			b.emit(ev)
		}
	}}, "never answered"},
	"R8, a flood is kept": {broken{output: func(r io.Reader) io.Reader {
		kept := &flood{more: make(chan struct{}, 1)}
		go func() {
			_, _ = io.Copy(kept, r)
			kept.end()
		}()
		return kept
	}}, "bytes ahead"},
	"half a character": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.ItemAppend); ok {
			ev.Says = adapter.ItemAppend{Item: x.Item, Text: x.Text[:1]}
			b.emit(ev)
			ev.Says = adapter.ItemAppend{Item: x.Item, Text: x.Text[1:]}
		}
		b.emit(ev)
	}}, "cuts a character"},
	"text is lost": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(adapter.ItemAppend); !ok || rand.IntN(20) > 0 {
			b.emit(ev)
		}
	}}, "maiD shows item"},
	"an item is lost": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		x, item := ev.Says.(adapter.ItemUpsert)
		text, append := ev.Says.(adapter.ItemAppend)
		if item && strings.HasSuffix(x.Item, "3") || append && strings.HasSuffix(text.Item, "3") {
			return
		}
		b.emit(ev)
	}}, "with items"},
	"an item is something else": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.ItemUpsert); ok && x.Kind == model.ItemTool {
			x.Fields = "something else"
			ev.Says = x
		}
		b.emit(ev)
	}}, "maiD shows item"},
	"an item is of another kind": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.ItemUpsert); ok && x.Kind == model.ItemTool {
			x.Kind = model.ItemExt
			ev.Says = x
		}
		b.emit(ev)
	}}, "maiD shows item"},
	"a message says something else": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if p, ok := c.Do.(adapter.Prompt); ok {
			p.Message.Text += "!"
			c.Do = p
		}
		b.Instance.Submit(c)
	}}, "but maiD sent"},
	"a session isn't told what it missed": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if p, ok := c.Do.(adapter.Prompt); ok {
			p.Missed = nil
			c.Do = p
		}
		b.Instance.Submit(c)
	}}, "but maiD sent"},
	"an answer is another": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if x, ok := c.Do.(adapter.Respond); ok {
			x.Answer += "!"
			c.Do = x
		}
		b.Instance.Submit(c)
	}}, "maiD shows request"},
	"a Stop never arrives": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if _, ok := c.Do.(adapter.Interrupt); ok {
			b.late.Go(func() { b.say(c, adapter.Done{}) })
			return
		}
		b.Instance.Submit(c)
	}}, "still runs in a stopped thread"},
	"a task's stop never arrives": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if _, ok := c.Do.(adapter.StopTask); ok {
			b.late.Go(func() { b.say(c, adapter.Done{}) })
			return
		}
		b.Instance.Submit(c)
	}}, "still runs, though"},
	"an answer never arrives": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if _, ok := c.Do.(adapter.Respond); ok {
			b.late.Go(func() { b.say(c, adapter.Done{}) })
			return
		}
		b.Instance.Submit(c)
	}}, "maiD shows request"},
	"a question is of another kind": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.RequestOpened); ok {
			x.Kind = 1 - x.Kind
			ev.Says = x
		}
		b.emit(ev)
	}}, "maiD shows request"},
	"a fork has all": {broken{submit: func(b *brokenInstance, c adapter.Command) {
		if x, ok := c.Do.(adapter.Open); ok {
			x.Through = ""
			c.Do = x
		}
		b.Instance.Submit(c)
	}}, "is forked with"},
	"a turn that failed didn't": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.TurnEnded); ok {
			x.Failed = false
			ev.Says = x
		}
		b.emit(ev)
	}}, "failed: true, but"},
	"a title is lost": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(adapter.Title); !ok {
			b.emit(ev)
		}
	}}, "but maiD heard"},
	"a setting it doesn't have": {broken{emit: func(b *brokenInstance, ev adapter.Event) {
		if x, ok := ev.Says.(adapter.ConfigChanged); ok {
			x.Settings = []model.Setting{{ID: "model", Value: x.Settings[0].Value + "?"}}
			ev.Says = x
		}
		b.emit(ev)
	}}, "but maiD shows"},
}

func trips() {
	if rand.IntN(20) == 0 {
		panic("a bug")
	}
}

func TestBroken(t *testing.T) {
	for name, x := range breaks {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var other error
			for range 1000 {
				err := failing(t, rand.Uint64(), x.broken)
				if err != nil && strings.Contains(err.Error(), x.says) {
					return
				}
				other = cmp.Or(err, other)
			}
			t.Fatalf("no chat fails by %q, but by: %v", x.says, other)
		})
	}
}

// An adapter may refuse a steer without asking its agent, which knows of no refusal then.
func TestRefusesByItself(t *testing.T) {
	x := broken{submit: func(b *brokenInstance, c adapter.Command) {
		if p, ok := c.Do.(adapter.Prompt); !ok || p.Join == "" || rand.IntN(2) == 0 {
			b.Instance.Submit(c)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if !b.over { // or this crossed Close, after which it says nothing
			b.late.Go(func() { b.say(c, adapter.InputRejected{}) })
		}
	}, closes: func(b *brokenInstance) {
		b.mu.Lock()
		b.over = true
		b.mu.Unlock()
		b.Instance.Close()
	}}
	for range 100 {
		seed := rand.Uint64()
		if err := failing(t, seed, x); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

// An adapter that hangs for good, or leaves something running, ends the test at once, with a recording that says so.
func TestStuck(t *testing.T) {
	var never chan bool
	var mu sync.Mutex
	hangs := map[string]struct {
		broken
		says string
	}{
		"Submit":      {broken{submit: func(*brokenInstance, adapter.Command) { <-never }}, "has Submit block"},
		"Close":       {broken{closes: func(*brokenInstance) { <-never }}, "never ends"},
		"a lock":      {broken{submit: func(*brokenInstance, adapter.Command) { mu.Lock() }}, "adaptertest_test.TestStuck"},
		"a goroutine": {broken{attach: func(p adapter.Process) { p.Go(func() { <-never }) }}, "never end"},
		"a bug that leaves one": {broken{attach: func(p adapter.Process) {
			p.Go(func() { <-never })
			panic("a bug")
		}}, "panics: a bug"},
	}
	const variable = "ADAPTERTEST_HANGS"
	if x, ok := hangs[os.Getenv(variable)]; ok {
		synctest.Test(t, func(t *testing.T) {
			x.Driver, x.shared = sim.Driver{}, &shared{}
			a := through(x.broken, sim.New(1))
			a.Patience = time.Second
			adaptertest.Test(t, 1, a)
		})
		return
	}
	for name, x := range hangs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStuck$")
			cmd.Env = append(os.Environ(), variable+"="+name)
			out, err := cmd.CombinedOutput()
			path := regexp.MustCompile(`-recording (\S+)`).FindSubmatch(out)
			if err == nil || path == nil || !strings.Contains(string(out), x.says) {
				t.Fatalf("%v: %s", err, out)
			}
			defer os.Remove(string(path[1]))
			if r, err := adaptertest.Load(string(path[1])); err != nil || r.Judge() == nil {
				t.Fatalf("the recording: %v", err)
			}
		})
	}
}

// failing has a chat through a broken adapter, and judges its recording twice: as it is, and from the file.
func failing(t *testing.T, seed uint64, x broken) (judged error) {
	synctest.Test(t, func(t *testing.T) {
		x.Driver, x.shared = sim.Driver{}, &shared{}
		a := sim.New(seed)
		a.Caps = model.Caps{Steer: true, Resumable: true, StopTask: true, Fork: true} // so that all of it is used
		a.Dies = seed%2 == 0
		r := adaptertest.Chat(seed, through(x, a))
		judged = r.Judge()
		if judged == nil {
			return
		}
		path, err := r.Save()
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(path)
		again, err := adaptertest.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := again.Judge(); err == nil || err.Error() != judged.Error() {
			t.Errorf("judged again: %v\nfirst: %v", err, judged)
		}
	})
	return judged
}

// broken is a driver with something of it replaced.
type broken struct {
	adapter.Driver
	shared *shared
	attach func(adapter.Process)
	emit   func(*brokenInstance, adapter.Event)
	submit func(*brokenInstance, adapter.Command)
	closes func(*brokenInstance)
	output func(io.Reader) io.Reader
}

// shared is what the instances of a driver share, which a good one's don't.
type shared struct {
	mu   sync.Mutex
	over bool // a process ended
}

type brokenInstance struct {
	adapter.Instance
	broken
	out  adapter.Stream
	held *adapter.Event // the reader's
	late sync.WaitGroup

	saying chan bool // has room for who speaks, so that only R1 says two things at once
	mu     sync.Mutex
	open   map[model.EffectID]adapter.Command // without an outcome
	over   bool
}

func (x broken) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	b := &brokenInstance{broken: x, out: out, saying: make(chan bool, 1), open: map[model.EffectID]adapter.Command{}}
	if x.attach != nil {
		x.attach(p)
	}
	p.Output = ending{p.Output, b}
	if x.output != nil {
		p.Output = x.output(p.Output)
	}
	i, caps, err := x.Driver.Attach(p, b)
	b.Instance = i
	return b, caps, err
}

// ending tells b when its agent's output ends.
type ending struct {
	io.Reader
	b *brokenInstance
}

func (e ending) Read(p []byte) (int, error) {
	n, err := e.Reader.Read(p)
	if err != nil {
		e.b.mu.Lock()
		e.b.over = true
		e.b.mu.Unlock()
		e.b.shared.mu.Lock()
		e.b.shared.over = true
		e.b.shared.mu.Unlock()
	}
	return n, err
}

func (b *brokenInstance) Submit(c adapter.Command) {
	b.mu.Lock()
	b.open[c.ID] = c
	b.mu.Unlock()
	if b.submit != nil {
		b.submit(b, c)
	} else {
		b.Instance.Submit(c)
	}
}

func (b *brokenInstance) Emit(ev adapter.Event) {
	if b.broken.emit != nil {
		b.broken.emit(b, ev)
	} else {
		b.emit(ev)
	}
}

func (b *brokenInstance) Close() {
	if b.closes != nil {
		b.closes(b)
	} else {
		b.Instance.Close()
	}
	b.late.Wait()
}

func (b *brokenInstance) emit(ev adapter.Event) {
	b.saying <- true // not a Mutex, which would stop synctest's clock
	defer func() { <-b.saying }()
	b.mu.Lock()
	delete(b.open, ev.Command)
	b.mu.Unlock()
	b.out.Emit(ev)
}

func (b *brokenInstance) say(c adapter.Command, x adapter.Says) {
	b.emit(adapter.Event{Session: c.Session, Command: c.ID, Says: x})
}

func (b *brokenInstance) command(id model.EffectID) (adapter.Command, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.open[id]
	return c, ok
}

// asked reports whether command id waits for its outcome.
func (b *brokenInstance) asked(id model.EffectID) bool {
	_, ok := b.command(id)
	return ok
}

func (b *brokenInstance) prompts(p model.ParticipantID) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.ContainsFunc(slices.Collect(maps.Values(b.open)), func(c adapter.Command) bool {
		_, ok := c.Do.(adapter.Prompt)
		return ok && c.Session == p
	})
}

func (b *brokenInstance) isOver() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

// late has an adapter that drops each T if its process has ended by the time it gets to it.
func late[T adapter.Says]() broken {
	return broken{output: func(r io.Reader) io.Reader {
		out, in := io.Pipe()
		go func() {
			_, _ = io.Copy(in, r) // reads ahead, so it knows of the end first
			in.Close()
		}()
		return out
	}, emit: func(b *brokenInstance, ev adapter.Event) {
		if _, ok := ev.Says.(T); ok {
			if time.Sleep(20 * time.Millisecond); b.isOver() {
				return
			}
		}
		b.emit(ev)
	}}
}

// flood keeps all that is written to it until it is read.
type flood struct {
	mu    sync.Mutex
	kept  bytes.Buffer
	ended bool
	more  chan struct{}
}

func (f *flood) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wake()
	return f.kept.Write(b)
}

func (f *flood) end() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ended = true
	f.wake()
}

func (f *flood) wake() {
	select {
	case f.more <- struct{}{}:
	default:
	}
}

func (f *flood) Read(b []byte) (int, error) {
	for {
		f.mu.Lock()
		n, _ := f.kept.Read(b)
		ended := f.ended
		f.mu.Unlock()
		if n > 0 {
			return n, nil
		}
		if ended {
			return 0, io.EOF
		}
		<-f.more
	}
}
