package effects

import (
	"slices"
	"strings"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Memory is a Host that forgets everything when the daemon ends. Only the goroutine that steps the
// kernel uses it.
type Memory struct {
	sessions map[model.ParticipantID]string
	names    [kinds][]name // by number; 0 is none
	numbers  [kinds]map[name]int
	messages map[model.DeliveryID]adapter.Message
	asked    map[model.TurnID][]model.DeliveryID
	answers  map[model.TurnID][]model.ItemID
	texts    map[model.ItemID]*strings.Builder // the messages agents wrote, also those that they took back
}

// name is what p's agent calls something in one of its sessions.
type name struct {
	p             model.ParticipantID
	session, name string
}

func NewMemory() *Memory {
	m := &Memory{
		sessions: map[model.ParticipantID]string{},
		messages: map[model.DeliveryID]adapter.Message{},
		asked:    map[model.TurnID][]model.DeliveryID{},
		answers:  map[model.TurnID][]model.ItemID{},
		texts:    map[model.ItemID]*strings.Builder{},
	}
	for k := range kinds {
		m.names[k], m.numbers[k] = make([]name, 1), map[name]int{}
	}
	return m
}

func (m *Memory) Session(p model.ParticipantID) string { return m.sessions[p] }

func (m *Memory) Number(k Kind, p model.ParticipantID, called string) int {
	if n, ok := m.numbers[k][name{p, m.sessions[p], called}]; ok {
		return n
	}
	return m.New(k, p, called)
}

func (m *Memory) New(k Kind, p model.ParticipantID, called string) int {
	n, x := len(m.names[k]), name{p, m.sessions[p], called}
	m.names[k], m.numbers[k][x] = append(m.names[k], x), n
	return n
}

func (m *Memory) Name(k Kind, number int) (session, called string) {
	x := m.names[k][number]
	return x.session, x.name
}

// Keep keeps the content of message d. It never changes, so only the first counts.
func (m *Memory) Keep(d model.DeliveryID, msg adapter.Message) {
	if _, ok := m.messages[d]; !ok {
		m.messages[d] = msg
	}
}

func (m *Memory) Message(d model.DeliveryID) adapter.Message { return m.messages[d] }

func (m *Memory) Turn(t model.TurnID) adapter.Turn {
	var out adapter.Turn
	for _, d := range m.asked[t] {
		out.Asked = append(out.Asked, m.messages[d])
	}
	var texts []string
	for _, i := range m.answers[t] {
		texts = append(texts, m.texts[i].String())
	}
	out.Answer = strings.Join(texts, "\n\n")
	return out
}

func (m *Memory) Took(in model.Input) {
	switch in.Ev {
	case model.EvOpened:
		m.sessions[in.Part] = in.Text
	case model.EvAccepted:
		m.asked[in.Turn] = append(m.asked[in.Turn], in.Delivery)
	case model.EvItem:
		if in.ItemKind == model.ItemMessage && m.texts[in.Item] == nil {
			m.texts[in.Item] = &strings.Builder{}
			m.answers[in.Turn] = append(m.answers[in.Turn], in.Item)
		}
		if in.Status == model.ItemHidden {
			m.answers[in.Turn] = slices.DeleteFunc(m.answers[in.Turn], func(i model.ItemID) bool { return i == in.Item })
		}
	case model.EvAppend:
		if text := m.texts[in.Item]; text != nil {
			text.WriteString(in.Text)
		}
	}
}
