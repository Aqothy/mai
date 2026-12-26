package claude

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// request is what Claude Code waits for an answer to.
type request struct {
	turn string // "" if a subagent asks, which can outlast it
	asked
}

// asks is for a request of Claude Code. It waits for an answer to each, for good.
func (c *chat) asks(id string, q asked) {
	switch {
	case q.Subtype == "elicitation":
		c.send(answers(id, elicitResult{"decline"})) // as the SDKs do for a client that has no forms
		return
	case q.Subtype != "can_use_tool" || !c.open:
		c.send(controlResponse{"control_response", failure{"error", id, "Unsupported control request subtype: " + q.Subtype, "unsupported_request"}})
		return
	}
	r := request{c.turn, q}
	if q.Agent != "" {
		r.turn = "" // it goes on in the background, whatever becomes of the turn
	}
	c.requests[id] = r
	c.says(0, adapter.RequestOpened{Request: id, Turn: r.turn, Kind: model.ReqPermission, Ask: r.ask()})
}

// The IDs of the buttons.
const (
	yes = "yes"
	no  = "no"
)

// ask is what a person is shown. The texts of buttons are claude-agent-acp's (src/permissions/options).
func (q request) ask() adapter.Ask {
	allow := adapter.Choice{ID: yes, Label: "Yes"}
	deny := adapter.Choice{ID: no, Label: "No", Comment: true, Stops: q.turn != ""}
	a := adapter.Ask{Title: plain(q.Title), Reason: plain(q.Reason), Fields: toolFields(block{Name: q.Tool, Input: q.Input})}
	a.Choices = []adapter.Choice{allow, deny}
	if q.DefaultNo { // a careless key press may not allow it
		a.Choices = []adapter.Choice{deny, allow}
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

// answer is what Claude Code is told once its person has answered x.
func (q request) answer(x adapter.Answer) permissionResult {
	allow := permissionResult{Behavior: "allow", Input: q.Input, ToolUse: q.ToolUse, Decision: "user_temporary"}
	deny := permissionResult{Behavior: "deny", ToolUse: q.ToolUse, Decision: "user_reject"}
	switch {
	case x.Choice == yes:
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
