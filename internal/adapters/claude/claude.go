// Package claude is the adapter for Claude Code. There is no SDK of it for Go, so this speaks the stream-json protocol
// of the ones there are, as they do: claude-agent-sdk-python has the source of it, and the TypeScript one the types.
// claude-agent-acp and t3code are clients built on that one.
//
// A process of Claude Code has one session, which it is given as it starts.
package claude

import (
	"bufio"
	"encoding/json"
	"sync"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

type Driver struct{}

func (Driver) Describe(string) adapter.Descriptor {
	return adapter.Descriptor{
		Command: "claude",
		Late:    true,
		Args: []string{
			"--output-format", "stream-json", "--verbose", "--input-format", "stream-json",
			"--include-partial-messages",     // text as it is written
			"--replay-user-messages",         // each message, once it is read
			"--include-hook-events",          // what a hook said that Claude Code only shows in its own terminal
			"--permission-prompt-tool=stdio", // it asks us, and doesn't refuse by itself
			"--thinking-display=summarized",  // else it has no text of its thoughts to show
		},
		Env: []string{
			// The name on its requests. Without it that is sdk-cli, which uses up a plan's limits faster
			// (https://github.com/anthropics/claude-code/issues/97074).
			"CLAUDE_CODE_ENTRYPOINT=mai",
			"CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1", // session_state_changed, as in claude-agent-acp
			"CLAUDE_CODE_STARTUP_FAILURE_RESULTS=1",   // it says why it can't start, as in claude-agent-acp and t3code
			// Not documented. Without it a message is in the transcript only 100 ms after Claude Code said that it read
			// it, and is lost if it is killed before that. One that a running turn reads still is.
			"CLAUDE_CODE_EAGER_FLUSH=1",
			"BUN_ENABLE_CRASH_REPORTING=0", // as in the TypeScript SDK
		},
		Without: []string{
			// What Claude Code gives the programs it runs. One of them that is Claude Code too would take itself for a part
			// of the same session. t3code removes them (CLAUDE_HOST_SESSION_VARIABLES).
			"CLAUDECODE", "CLAUDE_AGENT_SDK_VERSION", "CLAUDE_CODE_CHILD_NOTES_DIR", "CLAUDE_CODE_CHILD_SESSION",
			"CLAUDE_CODE_DESKTOP_APP_VERSION", "CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_HOST_SESSION_ID",
			"CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_SESSION_ATTENDED",
			"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_STARTER_READS_FOLDER_SETTINGS", "CLAUDE_EFFORT", "CLAUDE_PID",
			"NODE_OPTIONS", "DEBUG", // as in the TypeScript SDK
		},
	}
}

func (Driver) Attach(p adapter.Process, out adapter.Stream) (adapter.Instance, model.Caps, error) {
	c := newChat(p)
	c.out = out
	c.over.Add(2)
	p.Go(func() {
		defer c.over.Done()
		for do, ok := c.todo.next(); ok; do, ok = c.todo.next() {
			do()
		}
	})
	p.Go(func() {
		defer c.over.Done()
		defer c.todo.close()
		// A line can have many megabytes. The next one isn't read before this one is dealt with, so that a flood waits in
		// Claude Code.
		for lines := bufio.NewReader(p.Output); ; {
			line, err := lines.ReadBytes('\n')
			c.hears(line)
			if err != nil {
				return
			}
		}
	})
	return c, model.Caps{Steer: true, Resumable: true}, nil
}

func newChat(p adapter.Process) *chat {
	c := &chat{process: p, asked: map[string]func(response){}, requests: map[string]request{}, turnState: turnState{soFar: nothing()}}
	c.todo.more.L = &c.todo.mu
	return c
}

// chat is a process and its session.
type chat struct {
	process adapter.Process
	out     adapter.Stream
	over    sync.WaitGroup
	todo    queue // commands to take and lines to write, neither of which may keep anyone else waiting

	mu        sync.Mutex // guards what is below, and has one event come after the other
	session   model.ParticipantID
	open      bool
	waiting   []message                 // sent, and not read yet
	asked     map[string]func(response) // what to do with the answers to our requests
	requests  map[string]request        // that Claude Code has open
	tasks     []task                    // that run in the background
	scheduled bool                      // a turn is to begin by itself later, as for a /loop
	marks     bool                      // it takes a mark on each question that a person left out
	mode      string                    // which calls it asks for
	early     []adapter.ItemUpsert      // notices that came before the session, or the message they are about
	turnState
}

// message is a Prompt's.
type message struct {
	command  model.EffectID
	delivery model.DeliveryID
	uuid     string // what Claude Code calls it
	started  bool   // it is the next that Claude Code runs, or one of them
}

// queue is things to do, in order.
type queue struct {
	mu     sync.Mutex
	more   sync.Cond
	todo   []func()
	closed bool
}

func (q *queue) add(do func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.todo = append(q.todo, do)
	q.more.Signal()
}

func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.more.Signal()
}

// next waits for the next thing to do, unless the queue is closed.
func (q *queue) next() (do func(), ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.todo) == 0 && !q.closed {
		q.more.Wait()
	}
	if q.closed {
		return nil, false
	}
	do = q.todo[0]
	q.todo = q.todo[1:]
	return do, true
}

func (c *chat) Submit(cmd adapter.Command) {
	c.todo.add(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.takes(cmd)
	})
}

func (c *chat) Close() { c.over.Wait() }

// says is for whoever has mu.
func (c *chat) says(command model.EffectID, x adapter.Says) {
	c.out.Emit(adapter.Event{Session: c.session, Command: command, Says: x})
}

// send writes v as a line, after what is to be written already.
func (c *chat) send(v any) {
	c.todo.add(func() {
		_ = json.NewEncoder(c.process.Input).Encode(v) // it fails if the process has gone, which its Output tells
	})
}

// ask sends a request, and has answered called with the answer, unless the process ends first.
func (c *chat) ask(what any, answered func(response)) {
	id := newUUID()
	c.asked[id] = answered
	c.send(controlRequest{Type: "control_request", ID: id, Request: what})
}
