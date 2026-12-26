package claude

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// hooks is what the person's hooks did in a turn.
type hooks struct {
	failed  map[string]bool // what was told of those that did
	stops   []string        // why some end the reply
	refuses []string        // what those said that refused something, with exit code 2
}

// tells shows a line that isn't the agent's.
func (c *chat) tells(level adapter.Level, text string) {
	if text = plain(text); text == "" {
		return
	}
	c.early = append(c.early, adapter.ItemUpsert{
		Item: newUUID(), Kind: model.ItemNotice, Status: model.ItemDone, Notice: adapter.Notice{Level: level, Text: text},
	})
	// What a hook says of a message comes before that is accepted.
	if c.open && (c.turn != "" || !slices.ContainsFunc(c.waiting, func(m message) bool { return m.started })) {
		c.tellsEarly()
	}
}

// tellsEarly shows the notices that waited until now.
func (c *chat) tellsEarly() {
	for _, it := range c.early {
		it.Turn = c.turn
		c.says(0, it)
	}
	c.early = nil
}

// retries shows that Claude Code tries again, in one line for all attempts.
func (c *chat) retries(x apiRetry) {
	if c.turn == "" {
		return
	}
	if c.retry.Item == "" {
		c.retry = adapter.ItemUpsert{Item: newUUID(), Turn: c.turn, Kind: model.ItemNotice}
	}
	c.retry.Notice = adapter.Notice{Level: adapter.Note, Text: x.text()}
	c.says(0, c.retry)
}

// goesOn hides that line.
func (c *chat) goesOn() {
	if c.retry.Item != "" {
		c.retry.Status = model.ItemHidden
		c.says(0, c.retry)
		c.retry = adapter.ItemUpsert{}
	}
}

// progresses shows on a call that its subagent tries again, until that goes on.
func (c *chat) progresses(id string, x toolProgress) {
	retry := ""
	if x.Retry != nil {
		retry = x.Retry.text()
	}
	if tool := c.tools[id]; tool != nil && tool.has.Retry != retry {
		tool.has.Retry = retry
		c.calls(tool)
	}
}

func (x apiRetry) text() string {
	if x.Limit.ResetsAt != 0 {
		return "Usage limit reached. It goes on once that resets, on " + time.Unix(x.Limit.ResetsAt, 0).Format("Jan 2 at 3:04 PM MST")
	}
	why := strings.ReplaceAll(cmp.Or(x.Error, x.Category), "_", " ")
	switch {
	case why != "unknown":
	case x.Status == 0:
		why = "connection lost"
	default:
		why = fmt.Sprint("error ", x.Status)
	}
	return fmt.Sprintf("Trying again, attempt %d of %d (%s)", x.Attempt, x.Max, why)
}

// informs shows what Claude Code tells its person.
func (c *chat) informs(x informational) {
	text, level := x.Content, adapter.Note
	// A hook's lines each say whose they are.
	if hook, said, ok := strings.Cut(text, " says: "); ok {
		if strings.TrimSpace(said) == "" {
			return
		}
		text = strings.ReplaceAll(text, "\n"+hook+" says: ", "\n")
	}
	// Claude Code's own text can have the hook's command in it, and the message.
	switch x.Hook.Kind {
	case "blocked":
		text = strings.TrimSuffix("A hook refused the message: "+cmp.Or(x.Outcome.Reason, last(c.refuses)), ": ")
	case "stopped":
		text = strings.TrimSuffix("A hook stopped the reply: "+cmp.Or(x.Outcome.Reason, last(c.stops)), ": ")
	}
	switch x.Level {
	case "info": // Claude Code has it in its transcript, and not in its chat
		return
	case "warning":
		level = adapter.Warning
	}
	c.tells(level, text)
}

// last is what a hook said last, or nothing.
func last(said []string) string {
	if len(said) == 0 {
		return ""
	}
	return strings.TrimSpace(said[len(said)-1])
}

// objections are the events where Claude Code itself tells what became of a hook's objection: on the message, the call or
// the reply. A session starts all the same.
var objections = []string{"UserPromptSubmit", "UserPromptExpansion", "PreToolUse", "Stop", "PreCompact"}

// hooked is told of a hook that ran. What those say to the person comes as informational too, but for a session's start and
// a subagent's. Those on a subagent's own calls look like any other here, and stay out of the chat as the calls do.
func (c *chat) hooked(x hookResponse) {
	why := x.Stderr
	var says hookSays
	if x.Outcome != "error" {
		says = read[hookSays]([]byte(x.Stdout))
	}
	objects := x.Outcome == "error" && x.Code == 2 && x.Event != "SessionStart"
	if says.Decision == "block" {
		objects, why = true, says.Why
	}
	switch {
	case objects && slices.Contains(objections, x.Event):
		c.refuses = append(c.refuses, why)
	case objects:
		c.tells(adapter.Warning, strings.TrimSuffix(x.Name+" objects: "+strings.TrimSpace(why), ": "))
	case x.Outcome == "error":
		if why = fmt.Sprintf("A hook failed: %s: %s", x.Name, cmp.Or(strings.TrimSpace(why), fmt.Sprint("exit code ", x.Code))); !c.failed[why] {
			c.failed[why] = true
			c.tells(adapter.Warning, why)
		}
	}
	if says.Continue != nil && !*says.Continue && x.Event != "SubagentStop" && says.Reason != "" {
		c.stops = append(c.stops, says.Reason)
	}
	alone := x.Event == "SessionStart" && x.Name != "SessionStart:compact" || x.Event == "SubagentStart" || x.Event == "SubagentStop"
	if alone && strings.TrimSpace(says.Message) != "" {
		c.tells(adapter.Note, x.Name+" says: "+says.Message)
	}
}

// ofHook is what a hook said. Claude Code puts the command of one that refused before it, in brackets, and shortens a long
// one.
func (c *chat) ofHook(text string) string {
	text = strings.TrimSpace(text)
	for _, said := range c.refuses {
		begins := strings.TrimRightFunc(said, unicode.IsSpace)
		if begins = cmp.Or(begins[:min(len(begins), 100)], "No stderr output"); strings.Contains(text, "]: "+begins) {
			return strings.TrimSpace(said)
		}
	}
	return text
}

// short is as much of a reason as fits on a call.
func short(text string) string {
	if all := []rune(plain(text)); len(all) > 500 {
		return string(all[:500]) + "…"
	}
	return plain(text)
}

// why says in a few words why Claude Code denied a call by itself, or nothing if it didn't. The call's result has it in
// more, which are for the model.
func (c *chat) why(id, result string, about []toolResult) string {
	x, is := c.denied[id]
	if i := slices.IndexFunc(about, func(r toolResult) bool { return r.ID == id && r.RefusedBy != "" }); i >= 0 {
		r := about[i]
		if r.RefusedBy == "hook" {
			return cmp.Or(short(c.ofHook(strings.TrimPrefix(result, r.Decision.Hook.Lead))), "a hook doesn't allow it")
		}
		is, x.Type = true, r.Decision.Type
	}
	switch {
	case !is:
		return ""
	case x.Reason != "":
		return short(x.Reason)
	case x.Type == "mode":
		return "the permission mode doesn't allow it"
	case x.Type == "rule" || x.Type == "subcommandResults":
		return "a permission rule doesn't allow it"
	}
	return "Claude Code doesn't allow it"
}
