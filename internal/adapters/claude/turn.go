package claude

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// turnState is where the session is.
type turnState struct {
	turn     string // the one that runs
	last     string // the one that ran last
	stopped  string // the last one that maiD interrupted
	idleOwed bool   // the last turn has ended, but its idle hasn't come yet

	reply  string   // the API's message that is being written
	blocks int      // how many of its blocks have begun
	block  *written // the last of them, until it is whole
	soFar
}

// soFar is what the turn has.
type soFar struct {
	tools  map[string]*call              // the calls that run
	items  map[string]adapter.ItemUpsert // what the agent said and did, as it was shown last
	made   map[string][]string           // which of the items each message of Claude Code's made
	retry  adapter.ItemUpsert            // the notice of it, while Claude Code tries again
	denied map[string]denied             // the calls that it denied by itself
	told   map[string]adapter.Level      // what was shown of what failed, by its text
	hooks
}

func nothing() soFar {
	return soFar{tools: map[string]*call{}, items: map[string]adapter.ItemUpsert{}, made: map[string][]string{}, denied: map[string]denied{}, told: map[string]adapter.Level{}}
}

// call is one of a tool, that runs.
type call struct {
	adapter.ItemUpsert
	has callFields
}

// callFields are what its item's row has.
type callFields struct {
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input,omitempty"`
	Denied string          `json:"denied,omitempty"` // why Claude Code did, if it did so by itself
	Retry  string          `json:"retry,omitempty"`  // that the subagent it runs tries something again
}

// written is a block that is being written.
type written struct {
	adapter.ItemUpsert        // what shows it. A tool's is in tools
	shown              bool   // it has text by now
	half               string // of a character, which its last piece ended with
}

// hears deals with a line that Claude Code wrote.
func (c *chat) hears(line []byte) {
	var f frame
	if json.Unmarshal(line, &f) != nil {
		return // something else wrote it. The SDKs skip such a line too
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch f.name() {
	case "control_response":
		r := read[struct{ Response response }](line).Response
		if answered := c.asked[r.ID]; answered != nil {
			delete(c.asked, r.ID)
			answered(r)
		}
	case "control_request":
		c.asks(f.ID, read[struct {
			Request asked `json:"request"`
		}](line).Request)
	default:
		if f.Type == "result" {
			if r := read[result](line); r.StartupFailure != "" {
				c.wontStart(r)
			}
		}
		switch {
		case f.name() == "system/hook_response": // one of the session's start comes before that is open
			c.hooked(read[hookResponse](line))
		case !c.open:
		case !known[f.name()] && f.Type != "result":
			c.notes(f, line)
		case f.Type == "tool_progress":
			c.progresses(f.Parent, read[toolProgress](line))
		case f.Parent == "": // a subagent's own work isn't shown
			c.shows(f, line)
		}
	}
}

// read is what a line has of T's fields.
func read[T any](line []byte) (x T) {
	_ = json.Unmarshal(line, &x) // a field of another type than its own is left out
	return x
}

func (c *chat) shows(f frame, line []byte) {
	for _, uuid := range f.UserMessages {
		c.accepts(uuid)
	}
	c.takesBack(f.Retracted, nil)
	switch f.name() {
	case "command_lifecycle":
		x := read[lifecycle](line)
		i := slices.IndexFunc(c.waiting, func(m message) bool { return m.uuid == x.Message })
		switch {
		case i < 0 || x.State == "queued":
		case x.State == "started":
			c.waiting[i].started = true
		default: // it is done with one that it never read: a Stop dropped it, or a hook refused it
			m, _ := c.reads(x.Message)
			c.says(m.command, adapter.InputRejected{})
			c.tellsEarly()
		}
	case "system/init":
		x := read[initialized](line)
		c.mode = x.Mode
		c.marks = slices.Contains(x.Capabilities, "ask_user_question_unanswered_v1")
	case "system/status":
		x := read[status](line)
		c.mode = cmp.Or(x.Mode, c.mode)
		switch x.Status {
		case "requesting": // the API, each time. It names the messages that it is for
			c.begins(f.UUID)
		case "compacting":
			c.works(f.UUID)
		}
	case "stream_event":
		c.streams(f, read[streamEvent](line))
	case "assistant":
		c.replies(f, read[said](line))
	case "user":
		m := read[said](line)
		if m.Replay {
			if c.turn != "" { // else a hook can still refuse it, and the transcript hasn't got it
				c.accepts(f.UUID)
			}
			return
		}
		if m.Feedback.Event != "" {
			text := m.Message.Content.text()
			if at := m.Feedback.At; at > 0 && at < len(text) {
				text = text[at:]
			}
			c.tells(adapter.Note, strings.TrimSuffix("A hook had Claude go on: "+c.ofHook(text), ": "))
		}
		for _, b := range m.Message.Content {
			c.returns(b, m.Results)
		}
	case "system/permission_denied":
		x := read[denied](line)
		c.denied[x.ToolUse] = x
	case "system/api_retry":
		c.retries(read[apiRetry](line))
	case "system/informational":
		c.informs(read[informational](line))
	case "system/model_fallback", "system/model_refusal_fallback":
		if x := read[modelFallback](line); x.Scope != "local" { // else a subagent's
			c.tells(adapter.Warning, x.Content)
		}
	case "system/session_state_changed":
		if read[sessionState](line).State != "idle" {
			return
		}
		// It names no turn, and that of one with a result can come after the next one has begun (claude-agent-acp,
		// claudeCodeIdle). Any other ends a turn that has no result.
		if !c.idleOwed && c.turn != "" {
			c.ends(false)
		}
		c.idleOwed = false
	case "system/background_tasks_changed":
		c.tasks = read[backgroundTasks](line).Tasks
	case "control_cancel_request":
		if _, open := c.requests[f.ID]; open {
			delete(c.requests, f.ID)
			c.says(0, adapter.RequestClosed{Request: f.ID})
		}
	default:
		if f.Type == "result" {
			c.idleOwed = true
			if x := read[result](line); c.turn != "" {
				if x.Terminal == "hook_stopped" || x.Terminal == "stop_hook_prevented" {
					c.tells(adapter.Warning, strings.TrimSuffix("A hook stopped the reply: "+strings.Join(c.stops, "\n"), ": "))
				}
				failed := x.failed(f.Subtype)
				if failed {
					c.failed(x)
				}
				c.ends(failed)
			}
		}
	}
}

// notes shows a message that nobody knows as it is.
func (c *chat) notes(f frame, line []byte) {
	if c.last == "" { // there is no turn yet to show it in
		log.Printf("Claude Code says %s", line)
		return
	}
	c.says(0, adapter.ItemUpsert{Item: cmp.Or(f.UUID, newUUID()), Turn: c.last, Kind: model.ItemExt, Status: model.ItemDone, Fields: strings.TrimSpace(string(line))})
}

// known has every message that Claude Code publishes, and those that it sends without.
var known = func() map[string]bool {
	names := map[string]bool{
		"command_lifecycle":              true, // where a message is in its queue
		"system/per_turn_effort_changed": true, // whether another effort costs it the API's cache
		"system/model_fallback":          true, // another model after an error, as model_refusal_fallback after a refusal
	}
	for line := range strings.Lines(features) {
		if name, ok := strings.CutPrefix(line, "    "); ok {
			names[strings.TrimSpace(name)] = true
		}
	}
	return names
}()

//go:embed features.txt
var features string

// accepts says that Claude Code has read the message, if it was still waiting.
func (c *chat) accepts(uuid string) {
	m, ok := c.reads(uuid)
	if !ok {
		return
	}
	if c.turn == "" {
		c.turn, c.last = m.uuid, m.uuid
	}
	c.says(m.command, adapter.InputAccepted{Delivery: m.delivery, Turn: c.turn})
	c.tellsEarly()
}

// begins makes name the turn if none runs: Claude Code began it by itself, as when a background task has ended.
func (c *chat) begins(name string) {
	if c.turn != "" {
		return
	}
	c.turn, c.last = name, name
	c.says(0, adapter.TurnStarted{Turn: name})
}

// works is for what comes of a turn. Of a command such as /compact Claude Code only says at the end that it has read
// it.
func (c *chat) works(name string) {
	if i := slices.IndexFunc(c.waiting, func(m message) bool { return m.started }); i >= 0 && c.turn == "" {
		c.accepts(c.waiting[i].uuid)
	}
	c.begins(name)
	c.goesOn()
}

// failed reports whether a turn didn't do what it was to. claude-agent-acp also looks for a refusal and too long an answer
// (resultEnd), which are errors by now.
func (r result) failed(subtype string) bool {
	if strings.HasPrefix(r.Terminal, "aborted_") {
		return false // by a person
	}
	// A turn that did all but what auto mode couldn't check has is_error too.
	unchecked := slices.ContainsFunc(r.Denials, func(d denial) bool { return d.Unchecked })
	return subtype != "success" || r.IsError && (r.Terminal != "completed" || !unchecked)
}

func (c *chat) ends(failed bool) {
	c.finishes(model.ItemFailed)
	for _, tool := range c.tools {
		c.returned(tool, model.ItemFailed)
	}
	c.goesOn()
	c.soFar = nothing()
	for id, q := range c.requests {
		if q.turn == c.turn {
			delete(c.requests, id)
			c.says(0, adapter.RequestClosed{Request: id})
		}
	}
	turn := c.turn
	c.turn = ""
	c.says(0, adapter.TurnEnded{Turn: turn, Failed: failed})
}

// streams shows a reply as it is written.
func (c *chat) streams(f frame, x streamEvent) {
	c.works(f.UUID)
	switch e := x.Event; e.Type {
	case "message_start":
		c.reply, c.blocks = e.Message.ID, 0
	case "content_block_start":
		c.starts(e.Block)
	case "content_block_delta":
		if c.block != nil {
			c.writes(c.block.whole(append(e.Delta.Text, e.Delta.Thinking...)))
		}
	}
}

// replies has a whole block. It comes before its content_block_stop, and alone for a reply that isn't streamed.
func (c *chat) replies(f frame, x said) {
	c.works(f.UUID)
	if x.APIError {
		c.finishes(model.ItemFailed)
		c.tellsOnce(adapter.Error, x.Message.Content.text())
		return
	}
	if x.Message.ID != c.reply {
		c.finishes(model.ItemFailed)
		c.reply, c.blocks = x.Message.ID, 0
	}
	c.takesBack(f.Supersedes, x.Message.Content)
	for _, b := range x.Message.Content {
		if tool, ok := c.tools[b.ID]; ok && c.block != nil {
			tool.has.Input = b.Input
			c.calls(tool)
		}
		if c.block == nil {
			c.starts(b)
			c.writes(b.Text + b.Thinking)
		}
		if c.block.Kind == model.ItemExt {
			c.block.Fields, c.block.shown = string(b.raw), true
		}
		c.made[f.UUID] = append(c.made[f.UUID], c.block.Item, b.ID)
		c.finishes(model.ItemDone)
	}
}

// starts shows the next block of the reply.
func (c *chat) starts(b block) {
	c.finishes(model.ItemFailed) // if the connection to the API broke amid one, and Claude Code tries again
	c.block = &written{ItemUpsert: adapter.ItemUpsert{Item: fmt.Sprintf("%s/%d", c.reply, c.blocks), Turn: c.turn}}
	c.blocks++
	switch {
	case b.Type == "text":
	case b.Type == "thinking":
		c.block.Kind = model.ItemReasoning
	case strings.HasSuffix(b.Type, "tool_use"): // also server_tool_use and mcp_tool_use
		tool := &call{adapter.ItemUpsert{Item: b.ID, Turn: c.turn, Kind: model.ItemTool}, callFields{Name: b.Name, Input: b.Input}}
		c.tools[b.ID] = tool
		c.calls(tool)
	case strings.HasSuffix(b.Type, "tool_result"):
		c.returns(b, nil)
	case b.Type == "redacted_thinking": // only the API can read it
	default: // nobody knows it, so it is shown as it is
		c.block.Kind = model.ItemExt
	}
}

// writes adds text to the block. One without any isn't shown.
func (c *chat) writes(text string) {
	if text == "" {
		return
	}
	if !c.block.shown {
		c.block.shown = true
		c.says(0, c.block.ItemUpsert)
	}
	c.says(0, adapter.ItemAppend{Item: c.block.Item, Text: text})
}

// finishes ends the block, if there is one.
func (c *chat) finishes(how model.ItemStatus) {
	if c.block != nil && c.block.shown {
		c.block.Status = how
		c.puts(c.block.ItemUpsert)
	}
	c.block = nil
}

// puts shows an item that Claude Code can take back.
func (c *chat) puts(it adapter.ItemUpsert) {
	c.items[it.Item] = it
	c.says(0, it)
}

func (c *chat) calls(tool *call) {
	tool.Fields = tool.has.json()
	c.puts(tool.ItemUpsert)
}

func (x callFields) json() string {
	fields, _ := json.Marshal(x)
	return string(fields)
}

// returns ends a tool's call, if b is its result.
func (c *chat) returns(b block, about []toolResult) {
	tool, ok := c.tools[b.ToolUse]
	if !ok {
		return
	}
	text := b.Content.text()
	if tool.has.Denied = c.why(b.ToolUse, text, about); tool.has.Denied == "" && text != "" {
		c.says(0, adapter.ItemAppend{Item: tool.Item, Text: text})
	}
	how := model.ItemDone
	switch {
	case b.IsError:
		how = model.ItemFailed
	case tool.has.Name == "CronCreate" || tool.has.Name == "ScheduleWakeup" && !read[wakeup](tool.has.Input).Stop: // no hook tells, if the turn is stopped or fails
		c.scheduled = true
	}
	c.returned(tool, how)
}

// returned ends a call.
func (c *chat) returned(tool *call, how model.ItemStatus) {
	delete(c.tools, tool.Item)
	tool.Status, tool.has.Retry = how, ""
	c.calls(tool)
}

// takesBack hides what these messages of Claude Code's made. It asked the model again without them, as when that refused
// to go on, or when a call of a tool in them couldn't be read. A call that instead has is the same one, given anew.
func (c *chat) takesBack(messages []string, instead []block) {
	for _, uuid := range messages {
		for _, item := range c.made[uuid] {
			it, shown := c.items[item]
			switch tool := c.tools[item]; {
			case !shown || slices.ContainsFunc(instead, func(b block) bool { return b.ID == item }):
			case tool != nil:
				c.returned(tool, model.ItemHidden)
			default:
				it.Status = model.ItemHidden
				c.puts(it)
			}
		}
		delete(c.made, uuid)
	}
}

// whole is the text of a piece, a string in JSON. JavaScript's strings can be cut inside a character, and Go's can't
// have half of one, so that waits for the next piece.
func (w *written) whole(piece json.RawMessage) (text string) {
	if len(piece) < 2 {
		return ""
	}
	in := w.half + string(piece[1:len(piece)-1])
	w.half = ""
	if at := len(in) - len(`\ud83d`); at >= 0 && in[at] == '\\' && in[at+1] == 'u' && (in[at+2] == 'd' || in[at+2] == 'D') &&
		strings.ContainsRune("89abAB", rune(in[at+3])) && (at-len(strings.TrimRight(in[:at], `\`)))%2 == 0 {
		in, w.half = in[:at], in[at:]
	}
	_ = json.Unmarshal([]byte(`"`+in+`"`), &text)
	return text
}
