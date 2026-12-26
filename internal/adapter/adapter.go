// Package adapter is the contract between maiD's core and what speaks one provider's protocol:
// commands go to an Instance, and everything it has to say comes back on one Stream, in the order
// the provider produced it.
//
// Sessions, turns, items and requests go by the agent's own names here. A turn's or an item's is unique
// in its session for good, whatever process the session runs on: an adapter whose agent gives none
// makes one up that is. A request's is unique while the request is open. "" is none.
package adapter

import (
	"encoding/json"
	"io"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Driver is what speaks one provider's protocol.
type Driver interface {
	// Describe says how to run the agent of an instance with these settings.
	Describe(settings string) Descriptor
	// Attach makes an instance of a process that has just started, and says what the agent can do, once it has
	// answered if that is its to say. If the process ends first, so does its Output, and Attach fails.
	Attach(p Process, out Stream) (Instance, model.Caps, error)
}

type Descriptor struct {
	Command string   // a name to find in PATH, or an absolute path
	Args    []string // what follows it
	Env     []string // "NAME=value", on top of the environment the person's shell has
	Without []string // the names of variables in that environment which the agent isn't to have
	// Late is for an agent that is told its session as it starts: it does so once Process.Start is called.
	Late bool
}

// Rest is what a Late agent starts with after its Descriptor's Args and Env.
type Rest struct{ Args, Env []string }

// Process is a running agent, as its Instance has it.
type Process struct {
	// Input is its stdin. Closing it has the agent finish and exit, and one that doesn't is ended all the same.
	Input io.WriteCloser
	// Output is its stdout. It ends once the agent and what it started have, with all they wrote.
	Output io.Reader
	// Env is all that the agent has when it starts, but for a Rest's. The last of a name counts.
	Env []string
	// Go runs what the adapter does at its own pace, in a goroutine of its own. A bare one would take the
	// daemon down with its bug (Contained).
	Go func(func())
}

// Start starts a Late agent. It comes before anything else that goes to Input, and is a line there, for what the
// supervisor has in the agent's place until then.
func (p Process) Start(r Rest) error { return json.NewEncoder(p.Input).Encode(r) }

// Instance is one provider process, or a connection to its service.
type Instance interface {
	// Submit never blocks. Nothing waits behind a command: an Interrupt reaches the provider while
	// an Open or a Prompt of its session is unanswered. After Close it does nothing: the host may not
	// know yet that the process is gone.
	Submit(Command)
	// Close says the process is gone, or the host is done with it. The instance still emits what the
	// process's Output has left. Once Close returns, it emits nothing more.
	Close()
}

type Stream interface {
	// Emit may block, on this instance's own queue only: a flood slows the agent it comes from.
	Emit(Event)
}

// Command is something for a session to do. It has exactly one outcome, an event with its ID, unless
// the instance closes first.
type Command struct {
	ID      model.EffectID
	Session model.ParticipantID // maiD's own name for the session, also before the agent has one
	Do      Do
}

// Do is one of the types below, down to Rename.
type Do interface{ do() }

// Open's outcome is SessionOpened or Failed.
type Open struct {
	How      How
	Session  string // the one to resume, fork or import
	Through  string // OpenFork: the last turn to copy
	Settings []model.Setting
	// Asks are the messages that were on their way in when the last session ended:
	// SessionOpened.Has answers for each.
	Asks []model.DeliveryID
}

type How uint8

const (
	OpenNew    How = iota
	OpenResume     // a session the provider no longer has is no failure: a new one opens instead
	OpenFork
	OpenImport
)

// Prompt's outcome is InputAccepted once the agent has read the message, or InputRejected.
type Prompt struct {
	Delivery model.DeliveryID // for the agent to keep with the message, where it can (SessionOpened.Has)
	Join     string           // the running turn the message is for; "" starts one
	Missed   []Turn           // the chat's turns that this session lacks, oldest first
	Message  Message
}

type Message struct {
	Text  string
	Files []File
}

type File struct {
	Name string
	Type string // its media type
	Data []byte
}

// Turn is one a session is told of, since another ran it.
type Turn struct {
	Agent  string // the provider whose agent ran it
	Asked  []Message
	Answer string
}

// Interrupt ends the running turn, whose TurnEnded comes before or after the outcome, Done. One the
// provider can't take yet is held until it can, so Failed means the turn has ended.
type Interrupt struct{ Turn string }

// Release ends the session: after Done it says nothing more by itself, but an Interrupt, a Respond or a
// StopTask sent before maiD heard of that still has its outcome. Failed means it stays open, since it
// had work after all; that work ends with it if Why is WhyPerson and it is a background task, and
// whatever it is if Why is WhyCut. That never fails, also if the session isn't open yet, and voids
// what the session was sent before it. maiD may send another after it, which has its outcome too.
type Release struct{ Why model.Why }

// StopTask ends one background task, whose ItemUpsert comes before or after the outcome.
type StopTask struct{ Item string }

// Respond answers an open request, with an Answer that its Ask Takes. The zero Answer is maiD's own: a Stop.
type Respond struct {
	Request string
	Answer  Answer
}

// Configure's outcome says what the session has for these settings now, changed or not.
type Configure struct{ Settings []model.Setting }

type Rename struct{ Title string }

func (Open) do()      {}
func (Prompt) do()    {}
func (Interrupt) do() {}
func (Release) do()   {}
func (StopTask) do()  {}
func (Respond) do()   {}
func (Configure) do() {}
func (Rename) do()    {}

type Event struct {
	Session model.ParticipantID
	Command model.EffectID // the one it is the outcome of; 0 is none
	Says    Says
}

// Says is one of the types below. What an adapter doesn't know is an ItemUpsert of kind ItemExt,
// never dropped.
type Says interface{ says() }

type SessionOpened struct {
	Session  string
	New      bool // it starts empty, also if one the provider lost was to be resumed
	Has      []model.Has
	Settings []model.Setting
}

// InputAccepted comes before anything else of a turn the message starts, and is all that says it
// started.
type InputAccepted struct {
	Delivery model.DeliveryID
	Turn     string // the one that took the message, whatever Prompt.Join was
}

type InputRejected struct {
	Stale bool // turns ran in the session outside maiD, so it has to be opened again first
}

// Done and Failed are the outcomes of every command without one of its own. Settings is Configure's.
type (
	Done   struct{ Settings []model.Setting }
	Failed struct {
		Settings []model.Setting
		Why      string // an Open's: what the person is told, in the provider's words if it has some
	}
)

// TurnStarted is a turn the agent began by itself.
type TurnStarted struct{ Turn string }

// TurnEnded comes after its requests are closed. Failed says that the turn didn't finish: its provider
// reported an error, refused, or ran out of tokens for the answer. The next message would likely meet
// the same.
type TurnEnded struct {
	Turn   string
	Failed bool
}

// ItemUpsert makes an item, or replaces its status and fields. It may end after its turn. One that ended changes
// no more, but for ItemHidden: its agent took it back, so that it isn't part of the chat for other agents either.
type ItemUpsert struct {
	Item, Turn string // a notice may have no Turn
	Kind       model.ItemKind
	Status     model.ItemStatus
	Fields     string // the item's own, which the core doesn't read
	Notice     Notice // in place of Fields, of an ItemNotice, which can't fail
}

// ItemAppend adds to an item's text. A notice has none.
type ItemAppend struct{ Item, Text string }

// RequestOpened has no Turn if something in the background asks, such as a subagent. That one stays open once the turn
// that began it has ended, and a Stop doesn't answer it.
type RequestOpened struct {
	Request, Turn string
	Kind          model.ReqKind
	Ask           Ask
}

// RequestClosed: the agent withdrew the request, or its turn is about to end.
type RequestClosed struct{ Request string }

// ConfigChanged has only the settings the agent itself changed.
type ConfigChanged struct{ Settings []model.Setting }

// Title is the session's name: a new one, or, right after SessionOpened, the one it has.
type Title struct{ Text string }

func (SessionOpened) says() {}
func (InputAccepted) says() {}
func (InputRejected) says() {}
func (Done) says()          {}
func (Failed) says()        {}
func (TurnStarted) says()   {}
func (TurnEnded) says()     {}
func (ItemUpsert) says()    {}
func (ItemAppend) says()    {}
func (RequestOpened) says() {}
func (RequestClosed) says() {}
func (ConfigChanged) says() {}
func (Title) says()         {}
