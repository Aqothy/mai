package check

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/effects"
	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Every effect and event goes through the daemon's own router, between the kernel's numbers and the
// names the world's agents use: they call turn 12 "turn-12". So the names are computed, and only the
// sessions maiD knows are kept (partP.Kept): a walk copies its world at every move. The table that
// keeps real names has a test of its own (effects.Memory).

type host struct {
	pk    *person
	s     *k.State
	named bool // it was asked for a number
}

var kindNames = [...]string{effects.Turn: "turn", effects.Item: "item", effects.Request: "request"}

// nameOf is what the world's agents call number n, and "" for none.
func nameOf[T ~int](kind effects.Kind, n T) string {
	if n == 0 {
		return ""
	}
	return kindNames[kind] + "-" + strconv.Itoa(int(n))
}

// numberOf undoes nameOf: 0 for "", and -1 for the name of something else.
func numberOf[T ~int](kind effects.Kind, name string) T {
	if name == "" {
		return 0
	}
	if digits, ok := strings.CutPrefix(name, kindNames[kind]+"-"); ok {
		if n, err := strconv.Atoi(digits); err == nil {
			return T(n)
		}
	}
	return -1
}

// sessionName is what p's agent calls the session it opened as its nth.
func sessionName(p model.ParticipantID, n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(int(p)) + "/" + strconv.Itoa(n)
}

func messageText(d model.DeliveryID) string { return "message-" + strconv.Itoa(int(d)) }

// askText is what request r asks, and answerText what a person answers, as rows have them.
func askText(r model.RequestID) string {
	return `{"text":"ask-` + strconv.Itoa(int(r)) + `","choices":null}`
}

func answerText(choice string) string { return `{"choice":"` + choice + `"}` }

func (h *host) Session(p model.ParticipantID) string { return h.pk.Parts[p].Kept }

func (h *host) Number(kind effects.Kind, _ model.ParticipantID, name string) int {
	h.named = true
	return numberOf[int](kind, name)
}

func (h *host) New(kind effects.Kind, p model.ParticipantID, name string) int {
	return h.Number(kind, p, name)
}

func (h *host) Name(kind effects.Kind, n int) (session, name string) {
	if kind == effects.Turn {
		session = h.Session(findTurn(h.s, model.TurnID(n)).Part)
	}
	return session, nameOf(kind, n)
}

func (h *host) Message(d model.DeliveryID) adapter.Message {
	return adapter.Message{Text: messageText(d)}
}

func (h *host) Turn(t model.TurnID) adapter.Turn {
	return adapter.Turn{Answer: nameOf(effects.Turn, t)}
}

func (h *host) Took(in model.Input) {
	if in.Ev == model.EvOpened {
		h.pk.Parts[in.Part].Kept = in.Text
	}
}

// heard is an effect as its agent has it.
type heard struct {
	model.Effect
	Session string         // EOpen: the one it names
	Said    string         // EPrompt, ERespond: the message, or the answer
	Missed  []model.TurnID // EPrompt: the turns it hands over
}

// itemText is what the row of an item of kind has for its fields.
func itemText(kind model.ItemKind) string {
	if kind == model.ItemNotice {
		return `{"level":"note","text":"trying again"}`
	}
	return "a tool"
}

// hears returns what the agent hears of e, which has left the kernel: for a session's, what its command
// says, which has to be all that e does.
func (n *Node) hears(c *Config, e model.Effect) (heard, error) {
	if e.Part == model.NoPart {
		return heard{Effect: e}, nil
	}
	// The state as committed with it; under ActBeforeCommit, the disk doesn't have it.
	h := &host{pk: n.PD, s: &n.D.State}
	if c.ActBeforeCommit {
		h = &host{pk: n.PK, s: &n.K.State}
	}
	cmd := effects.Command(h, h.s, e)
	x := heard{Effect: model.Effect{ID: cmd.ID, Slot: e.Slot, Gen: e.Gen, Part: cmd.Session, Thread: h.s.Parts[cmd.Session].Thread}}
	switch do := cmd.Do.(type) {
	case adapter.Open:
		x.Kind, x.Session, x.Settings, x.Asks = model.EOpen, do.Session, do.Settings, do.Asks
		switch do.How {
		case adapter.OpenNew:
			x.Session = ""
		case adapter.OpenResume:
			x.Session = cmp.Or(do.Session, "none at all")
		case adapter.OpenFork:
			of, _, _ := strings.Cut(do.Session, "/")
			from, _ := strconv.Atoi(of)
			x.Origin = model.Origin{Kind: model.OriginFork, From: model.ParticipantID(from), At: numberOf[model.TurnID](effects.Turn, do.Through)}
		case adapter.OpenImport:
			x.Origin = model.Origin{Kind: model.OriginImport, From: model.NoPart, Key: do.Session}
		}
	case adapter.Prompt:
		x.Kind, x.Delivery, x.Said = model.EPrompt, do.Delivery, do.Message.Text
		x.Turn, x.Steer = numberOf[model.TurnID](effects.Turn, do.Join), do.Join != ""
		for _, t := range do.Missed {
			x.Missed = append(x.Missed, numberOf[model.TurnID](effects.Turn, t.Answer))
		}
	case adapter.Interrupt:
		x.Kind, x.Turn = model.EInterrupt, numberOf[model.TurnID](effects.Turn, do.Turn)
	case adapter.Release:
		x.Kind, x.Why = model.ERelease, do.Why
	case adapter.StopTask:
		x.Kind, x.Item = model.EStopTask, numberOf[model.ItemID](effects.Item, do.Item)
	case adapter.Respond:
		x.Kind, x.Request, x.Said = model.ERespond, numberOf[model.RequestID](effects.Request, do.Request), effects.AnswerText(do.Answer)
	case adapter.Configure:
		x.Kind, x.Settings = model.EConfigure, do.Settings
	case adapter.Rename:
		x.Kind, x.Text = model.ETitle, do.Title
	}
	said := ""
	switch e.Kind {
	case model.EPrompt:
		said = messageText(e.Delivery)
		e.Lo, e.Hi, e.Own = 0, 0, 0 // Missed, which the world judges by what its agents know
	case model.ERespond:
		said = h.s.Requests[e.Request].Answer
	}
	if x.Said != said || !same(x.Effect, e, (*model.Enc).Effect) {
		return x, fmt.Errorf("the router makes %v, saying %q, of %v", effectName(x.Effect), x.Said, effectName(e))
	}
	if known := sessionName(e.Part, h.pk.Parts[e.Part].Key); e.Kind == model.EOpen && e.Origin.Kind == model.OriginNew && x.Session != known {
		return x, fmt.Errorf("p%d's agent is asked for session %q, not %q", e.Part, x.Session, known)
	}
	return x, nil
}

// says is what in is in its agent's words.
func says(in model.Input) adapter.Event {
	turn, item, request := nameOf(effects.Turn, in.Turn), nameOf(effects.Item, in.Item), nameOf(effects.Request, in.Request)
	ev := adapter.Event{Session: in.Part, Command: in.Effect}
	switch in.Ev {
	case model.EvOpened:
		ev.Says = adapter.SessionOpened{Session: in.Text, New: in.New, Has: in.Has, Settings: in.Settings}
	case model.EvAccepted:
		ev.Says = adapter.InputAccepted{Delivery: in.Delivery, Turn: turn}
	case model.EvRejected:
		ev.Says = adapter.InputRejected{Stale: in.Stale}
	case model.EvTurnStarted:
		ev.Says = adapter.TurnStarted{Turn: turn}
	case model.EvTurnEnded:
		ev.Says = adapter.TurnEnded{Turn: turn, Failed: in.Failed}
	case model.EvDone:
		ev.Says = adapter.Done{Settings: in.Settings}
	case model.EvFailed:
		ev.Says = adapter.Failed{Settings: in.Settings, Why: in.Text}
	case model.EvItem:
		x := adapter.ItemUpsert{Item: item, Turn: turn, Kind: in.ItemKind, Status: in.Status, Fields: in.Text}
		if in.ItemKind == model.ItemNotice {
			x.Fields, x.Notice = "", effects.NoticeOf(in.Text)
		}
		ev.Says = x
	case model.EvAppend:
		ev.Says = adapter.ItemAppend{Item: item, Text: in.Text}
	case model.EvRequest:
		ev.Says = adapter.RequestOpened{Request: request, Turn: turn, Kind: in.ReqKind, Ask: effects.AskOf(in.Text)}
	case model.EvRequestClosed:
		ev.Says = adapter.RequestClosed{Request: request}
	case model.EvConfig:
		ev.Says = adapter.ConfigChanged{Settings: in.Settings}
	case model.EvTitle:
		ev.Says = adapter.Title{Text: in.Text}
	}
	return ev
}
