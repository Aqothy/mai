package adaptertest_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/journal"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

type crossings = []adaptertest.Crossing

// gets is a command that process 1 gets for p0, and says an event of p0.
func gets(id model.EffectID, do adapter.Do) adaptertest.Crossing {
	return adaptertest.Crossing{Process: adaptertest.Process{Gen: 1}, Command: &adapter.Command{ID: id, Do: do}}
}

func says(id model.EffectID, x adapter.Says) adaptertest.Crossing {
	return adaptertest.Crossing{Process: adaptertest.Process{Gen: 1}, Event: &adapter.Event{Command: id, Says: x}}
}

// again is c in the next process.
func again(cs ...adaptertest.Crossing) crossings {
	for i := range cs {
		cs[i].Gen = 2
	}
	return cs
}

// Every other thing that the contract rules out is found, whatever chats run into.
func TestContract(t *testing.T) {
	begin := crossings{
		gets(1, adapter.Open{}), says(1, adapter.SessionOpened{Session: "s", New: true}),
		gets(2, adapter.Prompt{Delivery: 1}), says(2, adapter.InputAccepted{Delivery: 1, Turn: "t"}),
		says(0, adapter.ItemUpsert{Item: "i", Turn: "t"}),
	}
	resume := again(gets(9, adapter.Open{How: adapter.OpenResume, Session: "s"}), says(9, adapter.SessionOpened{Session: "s"}))
	slow, never := gets(3, adapter.Interrupt{}), gets(3, adapter.Interrupt{})
	slow.Took, never.Took = 2*time.Second, -1
	amid, other := says(0, adapter.Title{}), says(0, adapter.Title{})
	amid.Amid, other.Event.Session = true, 1
	otherAnswer := says(3, adapter.Done{})
	otherAnswer.Event.Session = 1
	settings := []model.Setting{{ID: "mode", Value: "a"}}
	notice := adapter.Notice{Level: adapter.Note, Text: "x"}
	for _, c := range []struct {
		then crossings
		says string
	}{
		{crossings{slow}, "has Submit block"},
		{crossings{never}, "has Submit block"},
		{crossings{amid}, "two things at once"},
		{crossings{other}, "p1, which has none"},
		{crossings{gets(3, adapter.Rename{}), otherAnswer}, "answers command 3"},
		{again(gets(3, adapter.Prompt{})), "isn't open"},
		{again(gets(3, adapter.Open{}), says(3, adapter.SessionOpened{Session: "s2"})), "answers Open"},
		{again(gets(3, adapter.Open{}), says(3, adapter.SessionOpened{New: true})), "answers Open"},
		{again(gets(3, adapter.Open{}), says(3, adapter.Done{})), "answers Open"},
		{again(gets(3, adapter.Open{How: adapter.OpenResume, Session: "s"}), says(3, adapter.SessionOpened{Session: "s2"})), "answers Open"},
		{crossings{gets(3, adapter.Prompt{Delivery: 2}), says(3, adapter.InputAccepted{Delivery: 1, Turn: "t"})}, "answers Prompt"},
		{crossings{gets(3, adapter.Prompt{Delivery: 2}), says(3, adapter.InputAccepted{Delivery: 2})}, "answers Prompt"},
		{crossings{gets(3, adapter.Prompt{Delivery: 2}), says(3, adapter.Done{})}, "answers Prompt"},
		{crossings{gets(3, adapter.Prompt{Delivery: 2}), says(3, adapter.InputAccepted{Delivery: 2, Turn: "u"})}, `starts turn "u"`},
		{crossings{says(0, adapter.TurnStarted{Turn: "u"})}, `starts turn "u"`},
		{append(resume[:2:2], again(says(0, adapter.TurnStarted{Turn: "t"}))...), `starts turn "t"`},
		{crossings{gets(3, adapter.Interrupt{Turn: "t"}), says(3, adapter.Failed{})}, "but it runs"},
		{crossings{gets(3, adapter.Interrupt{Turn: "t"}), says(3, adapter.Title{})}, "answers Interrupt"},
		{crossings{gets(3, adapter.Release{Why: model.WhyCut}), says(3, adapter.Failed{})}, "answers Release"},
		{crossings{gets(3, adapter.Release{}), says(3, adapter.Done{}), says(0, adapter.Title{})}, "which has none"},
		{crossings{gets(3, adapter.StopTask{}), gets(4, adapter.Release{Why: model.WhyCut}), says(4, adapter.Done{}), says(3, adapter.Done{})}, "answers command 3"},
		{crossings{gets(3, adapter.Configure{Settings: settings}), says(3, adapter.Done{})}, "answers Configure"},
		{crossings{gets(3, adapter.Configure{Settings: settings}), says(3, adapter.Failed{})}, "answers Configure"},
		{crossings{says(0, adapter.RequestOpened{Request: "r", Turn: "t"}), says(0, adapter.TurnEnded{Turn: "t"})}, "before its requests"},
		{crossings{says(0, adapter.TurnEnded{Turn: "u"})}, "says TurnEnded"},
		{crossings{says(0, adapter.TurnEnded{Turn: "t"}), says(0, adapter.TurnEnded{})}, "says TurnEnded"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Turn: "u"})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Kind: model.ItemTool})}, "says ItemUpsert"},
		{crossings{says(0, adapter.TurnEnded{Turn: "t"}), says(0, adapter.TurnStarted{Turn: "u"}), says(0, adapter.ItemUpsert{Item: "i", Turn: "u"})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemDone}), says(0, adapter.ItemUpsert{Item: "i", Turn: "t"})}, "says ItemUpsert"},
		{append(resume[:2:2], again(says(0, adapter.ItemUpsert{Item: "i", Turn: "t"}))...), "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemDone}), says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemFailed})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemHidden}), says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemHidden})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j"})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Turn: "t", Notice: notice})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Kind: model.ItemNotice})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Kind: model.ItemNotice, Notice: notice, Fields: "x"})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Kind: model.ItemNotice, Notice: notice, Status: model.ItemFailed})}, "says ItemUpsert"},
		{crossings{says(0, adapter.ItemUpsert{Item: "j", Kind: model.ItemNotice, Notice: notice}), says(0, adapter.ItemAppend{Item: "j"})}, "says ItemAppend"},
		{crossings{says(0, adapter.ItemAppend{Item: "j"})}, "says ItemAppend"},
		{crossings{says(0, adapter.ItemUpsert{Item: "i", Turn: "t", Status: model.ItemDone}), says(0, adapter.ItemAppend{Item: "i"})}, "says ItemAppend"},
		{crossings{says(0, adapter.RequestOpened{Request: "r"}), says(0, adapter.RequestOpened{Request: "r"})}, "says RequestOpened"},
		{crossings{says(0, adapter.RequestOpened{Request: "r", Turn: "u"})}, "says RequestOpened"},
		{crossings{says(0, adapter.RequestClosed{Request: "r"})}, "says RequestClosed"},
		{crossings{says(0, adapter.Done{})}, "of no command"},
	} {
		s := kernel.New(1, 0, 1, true)
		r := adaptertest.Recording{Segments: []journal.Segment{{Snapshot: s}}, End: s, Crossed: slices.Concat(begin, c.then)}
		err := r.Judge()
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%v: judged %v, not %q", c.then, err, c.says)
			continue
		}
		if story := fmt.Sprintf("\n\t%v\n\t%v", begin[4], c.then[0]); c.then[0].Gen == 1 && !strings.Contains(err.Error(), story) {
			t.Errorf("%v doesn't show %s", err, story)
		}
	}
}

// What the loop, the kernel and the agent did has to agree, wherever in a recording that is.
func TestTampered(t *testing.T) {
	event := func(r *adaptertest.Recording) int {
		return slices.IndexFunc(r.Crossed, func(c adaptertest.Crossing) bool {
			if c.Event == nil {
				return false
			}
			_, ok := c.Event.Says.(adapter.Title)
			return ok
		})
	}
	for name, x := range map[string]struct {
		tamper func(r *adaptertest.Recording) bool // or it isn't a recording to try this on
		says   string
	}{
		"a reply is lost": {func(r *adaptertest.Recording) bool {
			r.Replies = r.Replies[1:]
			return true
		}, "it is answered"},
		"a reply comes twice": {func(r *adaptertest.Recording) bool {
			r.Replies = append(r.Replies, r.Replies[0])
			return true
		}, "it is answered"},
		"a message says something else": {func(r *adaptertest.Recording) bool {
			for _, c := range r.Crossed {
				if c.Command == nil {
					continue
				}
				if p, ok := c.Command.Do.(adapter.Prompt); ok {
					p.Message.Text += "!"
					c.Command.Do = p
					return true
				}
			}
			return false
		}, "is to get"},
		"a command nobody sent": {func(r *adaptertest.Recording) bool {
			r.Crossed = append(r.Crossed, adaptertest.Crossing{Command: &adapter.Command{Do: adapter.Interrupt{}}})
			return true
		}, "never sent"},
		"an event is changed": {func(r *adaptertest.Recording) bool {
			i := event(r)
			if i >= 0 {
				r.Crossed[i].Event.Says = adapter.Title{Text: "another"}
			}
			return i >= 0
		}, "its agent said"},
		"the last events are missing": {func(r *adaptertest.Recording) bool {
			i := event(r)
			if i >= 0 {
				r.Crossed = r.Crossed[:i]
			}
			return i >= 0
		}, "no agent said so"},
		"a segment starts elsewhere": {func(r *adaptertest.Recording) bool {
			if len(r.Segments) < 2 {
				return false
			}
			r.Segments[1].Snapshot.Rev++
			return true
		}, "where the last one doesn't end"},
		"it ends elsewhere": {func(r *adaptertest.Recording) bool {
			r.End.Rev++
			return true
		}, "to where it ended"},
		"the kernel fails": {func(r *adaptertest.Recording) bool {
			r.Segments = append(r.Segments, journal.Segment{Snapshot: r.End})
			last := &r.Segments[len(r.Segments)-2]
			last.Inputs = append(last.Inputs, model.Input{Kind: model.IProcStarted, Slot: 1 << 10})
			return true
		}, "the kernel fails"},
		"the loop crashes": {func(r *adaptertest.Recording) bool {
			r.Crash = "why"
			return true
		}, "crashed: why"},
		"a turn maiD never heard of": {func(r *adaptertest.Recording) bool {
			for name, s := range r.Sessions {
				s.Turns = append(s.Turns, adaptertest.Turn{Name: "another"})
				r.Sessions[name] = s
			}
			return len(r.Sessions) > 0
		}, "never showed"},
		"a turn its agent hasn't": {func(r *adaptertest.Recording) bool {
			for name, s := range r.Sessions {
				if len(s.Turns) > 0 && len(s.Turns[0].Read) == 0 {
					s.Turns = s.Turns[1:]
					r.Sessions[name] = s
					return true
				}
			}
			return false
		}, "but next its agent has"},
		"a message in another turn": {func(r *adaptertest.Recording) bool {
			for _, s := range r.Sessions {
				if len(s.Turns) > 1 && len(s.Turns[0].Read) > 0 {
					s.Turns[1].Read, s.Turns[0].Read = append(s.Turns[1].Read, s.Turns[0].Read...), nil
					return true
				}
			}
			return false
		}, "took messages"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var other error
			for range 100 {
				seed := rand.Uint64()
				synctest.Test(t, func(t *testing.T) {
					r := adaptertest.Chat(seed, madeUp(seed))
					if x.tamper(r) {
						other = r.Judge()
					}
				})
				if other != nil && strings.Contains(other.Error(), x.says) {
					return
				}
			}
			t.Fatalf("judged %v, not %q", other, x.says)
		})
	}
}
