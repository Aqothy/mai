// Package effects is the way between the kernel and the adapters: an effect becomes a command
// (Command), and what a session says becomes an input (Event). Between them they fill in what the
// kernel leaves out (Host). Loop steps the kernel and has everything pass through them.
package effects

import (
	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Host has what the kernel leaves out: the names agents use, where the kernel has numbers, and what
// messages and turns say.
type Host interface {
	// Session is what p's agent calls its last session that the kernel knows of, or "".
	Session(p model.ParticipantID) string
	// Number is what the kernel calls the turn or item that p's session calls name. A name it hasn't
	// used gets a number nothing has had.
	Number(k Kind, p model.ParticipantID, name string) int
	// New is Number for something new, whatever else had its name.
	New(k Kind, p model.ParticipantID, name string) int
	// Name undoes Number, and says in which session.
	Name(k Kind, number int) (session, name string)

	Message(d model.DeliveryID) adapter.Message
	// Turn is all but its Agent.
	Turn(t model.TurnID) adapter.Turn

	// Took keeps what in says, which Event made, once the kernel has taken it (State.Contained returned
	// no error) and before the step's effects become commands. Not sooner: a session whose opening the
	// kernel never took would be resumed without its New ever being heard, and its agent never given the
	// turns it lacks.
	Took(in model.Input)
}

type Kind uint8

const (
	Turn Kind = iota
	Item
	Request
	kinds
)

// Command is what e, which is for a session, asks of its adapter. s is the state e was committed
// with, or a later one.
func Command(h Host, s *kernel.State, e model.Effect) adapter.Command {
	var do adapter.Do
	switch e.Kind {
	case model.EOpen:
		open := adapter.Open{Settings: e.Settings, Asks: e.Asks}
		switch e.Origin.Kind {
		case model.OriginFork:
			open.How = adapter.OpenFork
			open.Session, open.Through = h.Name(Turn, int(e.Origin.At))
		case model.OriginImport:
			open.How, open.Session = adapter.OpenImport, e.Origin.Key
		default:
			if open.Session = h.Session(e.Part); open.Session != "" {
				open.How = adapter.OpenResume
			}
		}
		do = open
	case model.EPrompt:
		prompt := adapter.Prompt{Delivery: e.Delivery, Message: h.Message(e.Delivery)}
		if e.Steer {
			_, prompt.Join = h.Name(Turn, int(e.Turn))
		}
		for _, t := range s.Handoff(e) {
			missed := h.Turn(t.ID)
			missed.Agent = s.Instances[s.Parts[t.Part].Instance].Provider
			prompt.Missed = append(prompt.Missed, missed)
		}
		do = prompt
	case model.EInterrupt:
		_, turn := h.Name(Turn, int(e.Turn))
		do = adapter.Interrupt{Turn: turn}
	case model.ERelease:
		do = adapter.Release{Why: e.Why}
	case model.EStopTask:
		_, item := h.Name(Item, int(e.Item))
		do = adapter.StopTask{Item: item}
	case model.ERespond:
		_, request := h.Name(Request, int(e.Request))
		do = adapter.Respond{Request: request, Answer: AnswerOf(s.Requests[e.Request].Answer)}
	case model.EConfigure:
		do = adapter.Configure{Settings: e.Settings}
	case model.ETitle:
		do = adapter.Rename{Title: e.Text}
	}
	return adapter.Command{ID: e.ID, Session: e.Part, Do: do}
}

// Event is what the kernel is to take for ev, said by slot's process of generation gen. It isn't ok
// if the kernel would take nothing from it: that process is an older one, or the session was cut.
func Event(h Host, s *kernel.State, slot int, gen model.Gen, ev adapter.Event) (in model.Input, ok bool) {
	in = model.Input{Kind: model.IEvent, Slot: slot, Gen: gen, Part: ev.Session, Effect: ev.Command}
	if _, failed := ev.Says.(adapter.Failed); failed {
		in.Ev = model.EvFailed // the only kind the kernel may take or not
	}
	if !s.Takes(in) {
		return in, false // before it takes a name from what lives: a dead process's request 7 isn't the open one
	}
	turn := func(name string) model.TurnID {
		if name == "" {
			return 0
		}
		return model.TurnID(h.Number(Turn, ev.Session, name))
	}
	item := func(name string) model.ItemID { return model.ItemID(h.Number(Item, ev.Session, name)) }
	switch x := ev.Says.(type) {
	case adapter.SessionOpened:
		in.Ev, in.Text, in.New, in.Has, in.Settings = model.EvOpened, x.Session, x.New, x.Has, x.Settings
	case adapter.InputAccepted:
		in.Ev, in.Delivery, in.Turn = model.EvAccepted, x.Delivery, turn(x.Turn)
	case adapter.InputRejected:
		in.Ev, in.Stale = model.EvRejected, x.Stale
	case adapter.Done:
		in.Ev, in.Settings = model.EvDone, x.Settings
	case adapter.Failed:
		in.Settings, in.Text = x.Settings, x.Why
	case adapter.TurnStarted:
		in.Ev, in.Turn = model.EvTurnStarted, turn(x.Turn)
	case adapter.TurnEnded:
		in.Ev, in.Turn, in.Failed = model.EvTurnEnded, turn(x.Turn), x.Failed
	case adapter.ItemUpsert:
		in.Ev, in.Item, in.Turn = model.EvItem, item(x.Item), turn(x.Turn)
		in.ItemKind, in.Status, in.Text = x.Kind, x.Status, Fields(x)
	case adapter.ItemAppend:
		in.Ev, in.Item, in.Text = model.EvAppend, item(x.Item), x.Text
	case adapter.RequestOpened:
		// Its agent may have used the name before: Codex counts its requests from 0 in each process.
		in.Ev, in.Request = model.EvRequest, model.RequestID(h.New(Request, ev.Session, x.Request))
		in.Turn, in.ReqKind, in.Text = turn(x.Turn), x.Kind, AskText(x.Ask)
	case adapter.RequestClosed:
		in.Ev, in.Request = model.EvRequestClosed, model.RequestID(h.Number(Request, ev.Session, x.Request))
	case adapter.ConfigChanged:
		in.Ev, in.Settings = model.EvConfig, x.Settings
	case adapter.Title:
		in.Ev, in.Text = model.EvTitle, x.Text
	}
	return in, true
}
