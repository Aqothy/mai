package claude

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// takes does what maiD asks for.
func (c *chat) takes(cmd adapter.Command) {
	c.session = cmd.Session
	switch do := cmd.Do.(type) {
	case adapter.Open:
		c.opens(cmd.ID, do)
	case adapter.Prompt:
		c.prompted(cmd.ID, do)
	case adapter.Interrupt:
		c.interrupted(cmd.ID, do)
	case adapter.Respond:
		q, open := c.requests[do.Request]
		if !open {
			c.says(cmd.ID, adapter.Failed{})
			return
		}
		delete(c.requests, do.Request)
		c.send(answers(do.Request, q.answer(do.Answer, c.marks)))
		c.says(cmd.ID, adapter.Done{})
	case adapter.Release:
		c.released(cmd.ID, do.Why)
	case adapter.Configure:
		has := slices.Clone(do.Settings)
		for i := range has {
			has[i].Value = "" // it takes none so far
		}
		c.says(cmd.ID, adapter.Failed{Settings: has})
	default:
		c.says(cmd.ID, adapter.Failed{})
	}
}

// opens starts Claude Code with the session it is to have.
func (c *chat) opens(id model.EffectID, do adapter.Open) {
	if do.How != adapter.OpenNew && do.How != adapter.OpenResume {
		c.says(id, adapter.Failed{})
		return
	}
	opened := adapter.SessionOpened{Session: do.Session, Has: make([]model.Has, len(do.Asks))}
	start := adapter.Rest{Args: []string{"--resume=" + do.Session}}
	history, err := readTranscript(c.process.Env, do.Session)
	if err != nil { // it isn't to be taken for one that is gone
		c.says(id, adapter.Failed{Why: fmt.Sprintf("its session can't be read: %v", err)})
		return
	}
	if do.How == adapter.OpenNew || !history.resumable {
		opened.Session, opened.New = newUUID(), true
		start.Args = []string{"--session-id=" + opened.Session}
	} else if _, set := lookup(c.process.Env, "MCP_CONNECTION_NONBLOCKING"); !set {
		// Else the first request goes out before the MCP servers that take some seconds to start are there, and the agent
		// is told that they are gone. t3code does the same (claudeQueryEnvironment).
		start.Env = []string{"MCP_CONNECTION_NONBLOCKING=0"}
	}
	for i, d := range do.Asks {
		opened.Has[i] = model.HasNot
		if history.has[d] {
			opened.Has[i] = model.HasIt
		}
	}
	c.todo.add(func() { _ = c.process.Start(start) })
	hooks := map[string][]hookMatcher{"Stop": {{Callbacks: []string{"hook_0"}}}} // named as the SDK does
	c.ask(initialize{Subtype: "initialize", PerTaskStop: true, Hooks: hooks}, func(r response) {
		if r.Subtype != "success" {
			c.says(id, adapter.Failed{Why: r.Error})
			return
		}
		c.open = true
		c.says(id, opened)
		c.tellsEarly()
	})
}

func (c *chat) prompted(id model.EffectID, do adapter.Prompt) {
	content, ok := contentOf(do)
	// These go on in a new session, which maiD doesn't know of: the next Open would bring back the old one, and what was
	// said since would be lost.
	words := strings.Fields(strings.ToLower(do.Message.Text))
	clears := len(words) > 0 && slices.Contains([]string{"/clear", "/reset", "/new"}, words[0])
	// Claude Code would run a message for a turn that was stopped as a turn of its own.
	if !ok || clears || do.Join != "" && do.Join == c.stopped {
		c.says(id, adapter.InputRejected{})
		return
	}
	m := message{command: id, delivery: do.Delivery, uuid: uuidOf(do.Delivery)}
	c.waiting = append(c.waiting, m)
	send := userMessage{Type: "user", UUID: m.uuid, Message: userContent{"user", content}}
	switch {
	case do.Join == "":
	case slices.ContainsFunc(slices.Collect(maps.Values(c.requests)), func(q request) bool { return q.turn != "" }):
		send.Priority = "later" // after the turn, as next would close the request (claude-agent-acp, steeringPriority)
	default:
		send.Priority = "next" // with the next result of a tool, if there is one
	}
	c.send(send)
}

func (c *chat) interrupted(id model.EffectID, do adapter.Interrupt) {
	if do.Turn != c.turn {
		c.says(id, adapter.Failed{})
		return
	}
	c.stopped = c.turn
	c.ask(interrupt{Subtype: "interrupt", CancelQueued: true}, func(response) { c.says(id, adapter.Done{}) })
}

func (c *chat) released(id model.EffectID, why model.Why) {
	switch busy := c.turn != "" || (len(c.tasks) > 0 || c.scheduled) && why != model.WhyPerson; {
	case why == model.WhyCut: // it voids what came before it
		clear(c.asked)
		c.leaves(id)
	case busy:
		c.says(id, adapter.Failed{})
	case len(c.tasks) == 0:
		c.leaves(id)
	default: // Claude Code would wait for them
		left := len(c.tasks)
		for _, task := range c.tasks {
			c.ask(stopTask{Subtype: "stop_task", Task: task.ID}, func(response) {
				if left--; left > 0 {
					return
				}
				if c.turn != "" { // it has gone on with what came of one already
					c.ends(false)
				}
				c.leaves(id)
			})
		}
	}
}

// leaves ends the session, and Claude Code with it. At the end of its input alone, that would first have its agent go on with
// what came of background tasks, also of one that was stopped just now and takes a moment to end. An interrupt only drops
// what it knows of by then.
func (c *chat) leaves(id model.EffectID) {
	c.says(id, adapter.Done{})
	if c.open { // else Claude Code hasn't started, or has nothing to do
		c.ask(endSession{"end_session"}, func(response) {})
	}
	c.open, c.turnState = false, turnState{soFar: nothing()}
	c.todo.add(func() { c.process.Input.Close() })
}

// reads takes the message out of those that wait, if it is one.
func (c *chat) reads(uuid string) (message, bool) {
	i := slices.IndexFunc(c.waiting, func(m message) bool { return m.uuid == uuid })
	if i < 0 {
		return message{}, false
	}
	m := c.waiting[i]
	c.waiting = slices.Delete(c.waiting, i, i+1)
	return m, true
}
