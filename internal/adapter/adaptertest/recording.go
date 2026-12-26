// Package adaptertest is the bench for adapters: people chat through maiD's own loop with the agent an adapter
// speaks for, everything at random, and what happened is judged afterwards from a recording. So a chat that
// fails can be judged again, though nothing would make it happen twice.
package adaptertest

import (
	"encoding/gob"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/journal"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Recording is all that Judge needs to know of a chat.
type Recording struct {
	Caps     model.Caps
	Segments []journal.Segment // what the loop took. A step that failed ends one
	End      kernel.State      // where that led
	Crash    string            // what the loop panicked with
	Replies  []model.Reply
	Crossed  []Crossing
	Panics   bool // as Agent has it
	// Real says that Sessions are from what the agent keeps of them for itself. That has no settings, has
	// only the requests that were answered, and doesn't say which turn a message was sent for, or which turns were told
	// of with it.
	Real     bool
	Stuck    bool               // the chat never ended, so there is nothing else here but Crossed
	Left     int                // how much of the adapter still ran after all was closed
	Sessions map[string]Session // by the agent's name for each
}

// Process is one agent process.
type Process struct {
	Slot int
	Gen  model.Gen
}

// Crossing is something that crossed the line between maiD and an adapter: a command, an event, a panic, or,
// with none of them, the end of Close.
type Crossing struct {
	Process
	Command *adapter.Command
	Event   *adapter.Event
	Broke   string        // the panic, with its stack
	Took    time.Duration // Command: how long Submit blocked. For good is -1
	Amid    bool          // Event: another Emit of the process was under way
	Ahead   int           // Event: how many bytes the adapter read of its agent's output while Emit blocked
}

// Session is what an agent itself has of one of its sessions, whatever its adapter said.
type Session struct {
	Title    string
	Settings []model.Setting
	Copied   []string // the turns it was forked with
	Turns    []Turn
	Notices  []Item    // those of no turn
	Requests []Request // in the order it made them
	Refused  []Refused
	Lost     bool // it ended before its adapter had read all of this, so maiD may lack the last
}

// Refused is a message that a session got and didn't take.
type Refused struct {
	Delivery model.DeliveryID
	Stale    bool
}

type Turn struct {
	Name   string           // "" if a real program doesn't keep it, as of a turn that it began by itself
	Read   []adapter.Prompt // the messages it took
	Items  []Item           // in the order they began
	Failed bool
}

type Request struct {
	Kind   model.ReqKind
	Ask    string // as its row is to have it
	Answer string // as the agent got it, and its row has it; or, of a real program, what it keeps of that (kept)
	Open   bool   // it still waits
}

type Item struct {
	adapter.ItemUpsert // the last
	Text               string
}

func (c Crossing) String() string {
	at := fmt.Sprintf("%d.%d ", c.Slot, c.Gen)
	switch {
	case c.Command != nil:
		return at + fmt.Sprintf("<- p%d #%d %s", c.Command.Session, c.Command.ID, do(c.Command.Do))
	case c.Event != nil:
		return at + fmt.Sprintf("-> p%d #%d %s", c.Event.Session, c.Event.Command, do(c.Event.Says))
	}
	if c.Broke != "" {
		return at + "panics: " + c.Broke
	}
	return at + "closed"
}

func do(x any) string { return strings.TrimPrefix(fmt.Sprintf("%T%+v", x, x), "adapter.") }

// Save writes r to a new file.
func (r *Recording) Save() (path string, err error) {
	f, err := os.CreateTemp("", "chat-*.recording")
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.Name(), gob.NewEncoder(f).Encode(r)
}

func Load(path string) (*Recording, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := &Recording{}
	return r, gob.NewDecoder(f).Decode(r)
}

func init() {
	for _, x := range []any{
		adapter.Open{}, adapter.Prompt{}, adapter.Interrupt{}, adapter.Release{}, adapter.StopTask{}, adapter.Respond{},
		adapter.Configure{}, adapter.Rename{},
		adapter.SessionOpened{}, adapter.InputAccepted{}, adapter.InputRejected{}, adapter.Done{}, adapter.Failed{},
		adapter.TurnStarted{}, adapter.TurnEnded{}, adapter.ItemUpsert{}, adapter.ItemAppend{}, adapter.RequestOpened{},
		adapter.RequestClosed{}, adapter.ConfigChanged{}, adapter.Title{},
	} {
		gob.Register(x)
	}
}
