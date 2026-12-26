package claude

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// request is what Claude Code waits for an answer to.
type request struct {
	turn   string // "" if a subagent asks, which can outlast it
	writes bool   // it writes to files in the folders it has without asking
	asked
}

// asks is for a request of Claude Code. It waits for an answer to each, for good.
func (c *chat) asks(id string, q asked) {
	switch {
	case q.Subtype == "elicitation":
		c.send(answers(id, elicitResult{"decline"})) // as the SDKs do for a client that has no forms
		return
	case q.Subtype == "hook_callback":
		c.scheduled = len(read[stopInput](q.Input).Crons) > 0
		c.send(answers(id, struct{}{}))
		return
	case q.Subtype != "can_use_tool" || !c.open:
		c.send(controlResponse{"control_response", failure{"error", id, "Unsupported control request subtype: " + q.Subtype, "unsupported_request"}})
		return
	}
	r := request{c.turn, c.mode == "acceptEdits", q}
	if q.Agent != "" {
		r.turn = "" // it goes on in the background, whatever becomes of the turn
	}
	c.requests[id] = r
	kind := model.ReqPermission
	if q.Tool == "AskUserQuestion" {
		kind = model.ReqQuestion
	}
	c.says(0, adapter.RequestOpened{Request: id, Turn: r.turn, Kind: kind, Ask: r.ask()})
}

// The IDs of the buttons.
const (
	yes    = "yes"
	always = "always"
	no     = "no"
	send   = "send"
	skip   = "skip"
)

// ask is what a person is shown. The texts of buttons are claude-agent-acp's (src/permissions/options).
func (q request) ask() adapter.Ask {
	allow := adapter.Choice{ID: yes, Label: "Yes"}
	deny := adapter.Choice{ID: no, Label: "No", Comment: true, Stops: q.turn != ""}
	switch q.Tool {
	case "AskUserQuestion":
		a := adapter.Ask{Choices: []adapter.Choice{{ID: send, Label: "Send", Answers: true}, {ID: skip, Label: "Skip"}}}
		for _, x := range q.questions() {
			asks := adapter.Question{Header: x.Header, Text: x.Text, Many: x.Many, Own: true}
			for _, o := range x.Options {
				asks.Options = append(asks.Options, adapter.Option(o))
			}
			a.Questions = append(a.Questions, asks)
		}
		return a
	case "ExitPlanMode":
		deny.Label = "No, keep planning"
		return adapter.Ask{
			Title: "Ready to code?", Choices: []adapter.Choice{allow, deny},
			Text: read[struct {
				Plan string `json:"plan"`
			}](q.Input).Plan,
		}
	}
	a := adapter.Ask{Title: plain(q.Title), Reason: plain(q.Reason), Fields: callFields{Name: q.Tool, Input: q.Input}.json()}
	a.Choices = append(a.Choices, allow)
	if label := plain(q.lasting()); label != "" {
		a.Choices = append(a.Choices, adapter.Choice{ID: always, Label: label, Lasts: true})
	}
	if q.DefaultNo { // a careless key press may not allow it
		a.Choices = append([]adapter.Choice{deny}, a.Choices...)
	} else {
		a.Choices = append(a.Choices, deny)
	}
	return a
}

var escapes = regexp.MustCompile("\x1b(\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(\x07|\x1b\\\\))")

// plain is text without what is only for a terminal, such as its colors.
func plain(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, escapes.ReplaceAllString(text, "")))
}

// What Claude Code tells its model of a call that its person declined. They are its own texts, which it doesn't put
// around the message of a client.
const (
	rejected       = " The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file)."
	toldTurn       = "The user doesn't want to proceed with this tool use." + rejected + " To tell you how to proceed, the user said:\n"
	toldSubagent   = "Permission for this tool use was denied." + rejected + " The user said:\n"
	refusedToAgent = "Permission for this tool use was denied." + rejected + " The user declined it. Carry on with the rest of your task, and say in your report that the user declined this."
)

// answer is what Claude Code is told once its person has answered x. marks says that it knows of questions left out.
func (q request) answer(x adapter.Answer, marks bool) permissionResult {
	allow := permissionResult{Behavior: "allow", Input: q.Input, ToolUse: q.ToolUse, Decision: "user_temporary"}
	deny := permissionResult{Behavior: "deny", ToolUse: q.ToolUse, Decision: "user_reject"}
	switch {
	case x.Choice == yes:
		return allow
	case x.Choice == always:
		allow.Updates, allow.Decision = q.Suggests, "user_permanent"
		return allow
	case x.Choice == send || x.Choice == skip:
		allow.Input = q.answered(x, marks)
		return allow
	case x.Choice != no:
		deny.Message, deny.Interrupt = "The user stopped the turn.", true
	case x.Text == "":
		deny.Message = refusedToAgent
	case q.turn == "":
		deny.Message = toldSubagent + x.Text
	default:
		deny.Message = toldTurn + x.Text
	}
	return deny
}

// question is one of AskUserQuestion's (sdk-tools.d.ts, AskUserQuestionInput).
type question struct {
	Header  string `json:"header"`
	Text    string `json:"question"`
	Many    bool   `json:"multiSelect"`
	Options []struct {
		Label   string `json:"label"`
		About   string `json:"description"`
		Preview string `json:"preview"`
	} `json:"options"`
}

func (q asked) questions() []question {
	return read[struct {
		Questions []question `json:"questions"`
	}](q.Input).Questions
}

// note is what goes with the answer to a question, or in its place.
type note struct {
	Notes      string `json:"notes,omitempty"`
	Unanswered string `json:"unanswered,omitempty"`
}

// answered is AskUserQuestion's input with the answers, much as claude-agent-acp has it (applyAskElicitationResponse).
func (q asked) answered(x adapter.Answer, marks bool) json.RawMessage {
	answers, notes := map[string]string{}, map[string]note{}
	for i, asks := range q.questions() {
		var given adapter.Given
		if x.Choice == send {
			given = x.Answers[i]
		}
		var picks []string
		for _, p := range given.Picks {
			pick := asks.Options[p].Label
			if asks.Many && (strings.Contains(pick, ", ") || strings.Contains(pick, `"`)) { // Claude Code takes the list apart by the same rule
				pick = quoted(pick)
			}
			picks = append(picks, pick)
		}
		switch {
		case len(picks) > 0:
			answers[asks.Text] = strings.Join(picks, ", ")
			if given.Text != "" {
				notes[asks.Text] = note{Notes: given.Text} // not one more pick: the model would read it with JSON's escapes
			}
		case given.Text != "":
			answers[asks.Text] = given.Text
		case marks: // the only value that the model is told of (sdk-tools.d.ts, AskUserQuestionOutput)
			notes[asks.Text] = note{Unanswered: "skipped"}
		}
	}
	input := read[map[string]json.RawMessage](q.Input)
	input["answers"], _ = json.Marshal(answers)
	if len(notes) > 0 {
		input["annotations"], _ = json.Marshal(notes)
	}
	with, _ := json.Marshal(input)
	return with
}

// quoted is JSON.stringify's.
func quoted(text string) string {
	var b strings.Builder
	as := json.NewEncoder(&b)
	as.SetEscapeHTML(false)
	_ = as.Encode(text)
	return strings.TrimSuffix(b.String(), "\n")
}
