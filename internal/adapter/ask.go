package adapter

import (
	"fmt"
	"slices"
	"strings"
)

// Ask is what a request asks its person, and what they can answer. A request's row has it as JSON, for clients to
// show; the core doesn't read it.
type Ask struct {
	Title     string     `json:"title,omitempty"`     // it in a line. Without one, the Fields say it
	Text      string     `json:"text,omitempty"`      // Markdown, such as a plan to approve
	Reason    string     `json:"reason,omitempty"`    // why the agent may not go on by itself
	Fields    string     `json:"fields,omitempty"`    // of the tool call that waits, as its item has them. It may have no item: a subagent's
	Questions []Question `json:"questions,omitempty"` // a person can leave out any
	Choices   []Choice   `json:"choices"`             // the buttons, in order. The first isn't always a yes
}

type Question struct {
	Header  string   `json:"header,omitempty"` // a word or two
	Text    string   `json:"text"`
	Options []Option `json:"options,omitempty"`
	Many    bool     `json:"many,omitempty"` // several options can be picked
	Own     bool     `json:"own,omitempty"`  // a text of the person's own answers it too, with a picked option or without
}

type Option struct {
	Label   string `json:"label"`
	About   string `json:"about,omitempty"`
	Preview string `json:"preview,omitempty"` // what picking it would give, such as a drawing or some code
}

type Choice struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Lasts   bool   `json:"lasts,omitempty"`   // it answers later requests too, which then aren't made
	Answers bool   `json:"answers,omitempty"` // the answers to the Questions go with it
	Comment bool   `json:"comment,omitempty"` // a text can go with it
	Stops   bool   `json:"stops,omitempty"`   // without a text it is a Stop, for the turn that asks
}

// Answer is a person's to an Ask. A request's row has it as JSON.
type Answer struct {
	Choice  string  `json:"choice"` // its ID
	Text    string  `json:"text,omitempty"`
	Answers []Given `json:"answers,omitempty"` // one for each of the Questions
}

// Given is the answer to a question. The zero Given leaves it out.
type Given struct {
	Picks []int  `json:"picks,omitempty"` // of the Options, in order, counted from 0
	Text  string `json:"text,omitempty"`
}

// Takes returns x as an answer to a, or what is wrong with it. It is a Stop too if stops.
func (a Ask) Takes(x Answer) (_ Answer, stops bool, err error) {
	i := slices.IndexFunc(a.Choices, func(c Choice) bool { return c.ID == x.Choice })
	if i < 0 {
		return x, false, fmt.Errorf("there is no choice %q", x.Choice)
	}
	c := a.Choices[i]
	x.Text = written(x.Text)
	if x.Text != "" && !c.Comment {
		return x, false, fmt.Errorf("%q takes no text", c.Label)
	}
	asked := a.Questions
	if !c.Answers {
		asked = nil
	}
	if len(x.Answers) != len(asked) {
		return x, false, fmt.Errorf("%q takes %d answers, not %d", c.Label, len(asked), len(x.Answers))
	}
	x.Answers = slices.Clone(x.Answers)
	for i, q := range asked {
		g := &x.Answers[i]
		g.Text = written(g.Text)
		if g.Text != "" && !q.Own {
			return x, false, fmt.Errorf("%q takes no text", q.Text)
		}
		if len(g.Picks) > 1 && !q.Many {
			return x, false, fmt.Errorf("%q takes one option", q.Text)
		}
		last := -1
		for _, p := range g.Picks {
			if p <= last || p >= len(q.Options) {
				return x, false, fmt.Errorf("%q can't have the options %v", q.Text, g.Picks)
			}
			last = p
		}
	}
	return x, c.Stops && x.Text == "", nil
}

// written is text as it is, unless there is nothing to read in it.
func written(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return text
}
