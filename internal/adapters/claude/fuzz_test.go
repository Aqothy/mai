package claude

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/model"
)

// alone is the adapter without a process: nothing is written, and it hears what the test has it hear.
type alone struct {
	*chat
	command model.EffectID
	said    adaptertest.Recording

	// What Claude Code has named so far, and what each kind of name was given to last.
	names   int
	named   map[string]string
	streams string // the type of the block that it streams
}

func newAlone() *alone {
	a := &alone{chat: newChat(adapter.Process{}), named: map[string]string{}}
	a.out = stream(func(ev adapter.Event) { a.said.Crossed = append(a.said.Crossed, adaptertest.Crossing{Event: &ev}) })
	a.do(adapter.Open{})
	a.answers()
	return a
}

func (a *alone) do(do adapter.Do) {
	a.command++
	c := adapter.Command{ID: a.command, Session: 7, Do: do}
	a.said.Crossed = append(a.said.Crossed, adaptertest.Crossing{Command: &c})
	a.takes(c)
}

// answers has Claude Code answer all that it was asked.
func (a *alone) answers() {
	for id := range a.asked {
		a.hears([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `"}}`))
	}
}

// presses has a person press a button of the request that came last, if it is still open.
func (a *alone) presses(button int, comment string) {
	q, open := a.requests[a.named["ask"]]
	if !open {
		a.do(adapter.Respond{Request: a.named["ask"], Answer: allowed})
		return
	}
	ask := q.ask()
	c := ask.Choices[button%len(ask.Choices)]
	x := adapter.Answer{Choice: c.ID}
	if c.Comment {
		x.Text = comment
	}
	if c.Answers {
		x.Answers = make([]adapter.Given, len(ask.Questions))
		x.Answers[0].Picks = []int{0}
	}
	a.do(adapter.Respond{Request: a.named["ask"], Answer: x})
}

// writes has Claude Code write a line, in which <kind> is the last name of that kind, and <new kind> a new one.
func (a *alone) writes(line string) {
	for {
		before, rest, found := strings.Cut(line, "<")
		if !found {
			break
		}
		kind, rest, _ := strings.Cut(rest, ">")
		if name, is := strings.CutPrefix(kind, "new "); is {
			a.names++
			kind, a.named[name] = name, fmt.Sprint(name, a.names)
		}
		line = before + a.named[kind] + rest
	}
	a.hears([]byte(line))
}

// moves is what can happen to a chat, one byte for each: what Claude Code writes, or what maiD does.
var moves = func() (all []func(*alone)) {
	line := func(line string) { all = append(all, func(a *alone) { a.writes(line) }) }
	begins := func(block string) {
		all = append(all, func(a *alone) {
			a.writes(`{"type":"stream_event","uuid":"<new turn>","event":{"type":"content_block_start","content_block":` + block + `}}`)
			a.streams = read[struct{ Type string }]([]byte(block)).Type
		})
	}
	delta := func(kind, field, piece string) {
		all = append(all, func(a *alone) {
			if a.streams == kind {
				a.writes(`{"type":"stream_event","uuid":"<new turn>","event":{"type":"content_block_delta","delta":{"` + field + `":"` + piece + `"}}}`)
			}
		})
	}
	whole := func(kind, blocks string) {
		all = append(all, func(a *alone) {
			blocks := blocks
			switch a.streams {
			case "":
			case kind:
				blocks = strings.ReplaceAll(blocks, "<new tool>", "<tool>")
			default:
				return
			}
			a.writes(`{"type":"assistant","uuid":"<new said>","message":{"id":"<message>","content":[` + blocks + `]}}`)
			if a.streams = ""; strings.Contains(blocks, "tool>") {
				a.named["called"] = a.named["tool"]
			}
		})
	}
	ends := func(line string) {
		all = append(all, func(a *alone) {
			a.writes(line)
			a.streams = ""
		})
	}
	const (
		tool    = `{"type":"tool_use","id":"<new tool>","name":"Bash","input":{"command":"x"}}`
		server  = `{"type":"server_tool_use","id":"<new tool>","name":"web_search","input":{}}`
		found   = `{"type":"web_search_tool_result","tool_use_id":"<called>","content":[{"type":"text","text":"found"}]}`
		text    = `{"type":"text","text":"so far"}`
		thought = `{"type":"thinking","thinking":"hm"}`
	)
	for _, more := range []string{
		`"system","subtype":"status","status":"requesting","uuid":"<new turn>"`,
		`"system","subtype":"status","status":"compacting","uuid":"<new turn>"`,
		`"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b"}]`,
		`"stream_event","uuid":"<new turn>","event":{"type":"content_block_stop"}`,
		`"user","message":{"content":[{"type":"tool_result","tool_use_id":"<called>","content":"done"}]}`,
		`"user","message":{"content":"[Request interrupted by user]"}`,
		`"control_request","request_id":"<new ask>","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"<tool>","input":{"command":"x"}}`,
		`"control_request","request_id":"<new ask>","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"a?","options":[{"label":"b"}]},{"question":"c?","multiSelect":true,"options":[]}]}}`,
		`"control_request","request_id":"<new ask>","request":{"subtype":"can_use_tool","tool_name":"ExitPlanMode","input":{"plan":"p"}}`,
		`"control_request","request_id":"<new ask>","request":{"subtype":"can_use_tool","tool_name":"Bash","permission_suggestions":[{"type":"addRules","behavior":"allow","rules":[{"toolName":"Bash","ruleContent":"x *"}]}]}`,
		`"control_request","request_id":"<new ask>","request":{"subtype":"can_use_tool","tool_name":"Write","agent_id":"s"}`,
		`"control_request","request_id":"<new other>","request":{"subtype":"elicitation"}`,
		`"control_request","request_id":"<new other>","request":{"subtype":"made_up"}`,
		`"control_request","request_id":"<new other>","request":{"subtype":"hook_callback","callback_id":"hook_0","input":{"hook_event_name":"Stop","session_crons":[{"id":"c"}]}}`,
		`"control_cancel_request","request_id":"<ask>"`,
		`"made_up","uuid":"<new turn>"`,
		`"user","message":{"content":[{"type":"tool_result","tool_use_id":"<called>","is_error":true,"content":"no"}]},"tool_result_meta":[{"id":"<called>","refused_by":"rule"}]`,
		`"user","uuid":"<new turn>","hook_feedback":{"event":"Stop","text_at":3},"message":{"content":"go on"}`,
		`"user","uuid":"<new turn>","hook_feedback":{"event":"Stop","text_at":-1},"message":{"content":"go on"}`,
		`"system","subtype":"permission_denied","tool_use_id":"<called>","decision_reason":"no"`,
		`"system","subtype":"api_retry","uuid":"<new turn>","attempt":1,"max_retries":2`,
		`"tool_progress","parent_tool_use_id":"<called>","subagent_retry":{"attempt":1,"max_retries":2}`,
		`"tool_progress","parent_tool_use_id":"<called>"`,
		`"system","subtype":"informational","uuid":"<new turn>","level":"warning","content":"careful"`,
		`"system","subtype":"hook_response","uuid":"<new turn>","hook_name":"Stop","hook_event":"Stop","outcome":"error","exit_code":1`,
		`"system","subtype":"hook_response","uuid":"<new turn>","hook_name":"SessionStart:startup","hook_event":"SessionStart","outcome":"success","stdout":"{\"systemMessage\":\"hi\"}"`,
		`"system","subtype":"model_refusal_fallback","uuid":"<new turn>","content":"another","retracted_message_uuids":["<said>"]`,
		`"assistant","uuid":"<new turn>","supersedes":["<said>"],"message":{"id":"<message>","content":[]}`,
	} {
		line(`{"type":` + more + `}`)
	}
	for _, line := range []string{
		`{"type":"stream_event","uuid":"<new turn>","event":{"type":"message_start","message":{"id":"<new message>"}}}`,
		`{"type":"system","subtype":"session_state_changed","state":"idle"}`,
		`{"type":"result","subtype":"success"}`,
		`{"type":"result","subtype":"error_during_execution"}`,
		`{"type":"result","subtype":"success","terminal_reason":"hook_stopped"}`,
	} {
		ends(line)
	}
	delta("text", "text", `so\ud83d`)
	delta("text", "text", `\ude00 far`)
	delta("thinking", "thinking", "hm")
	delta("tool_use", "partial_json", "{")
	for _, block := range []string{`{"type":"text"}`, `{"type":"thinking"}`, `{"type":"redacted_thinking"}`, `{"type":"new"}`, tool, server, found} {
		begins(block)
	}
	whole("text", text)
	whole("thinking", thought)
	whole("new", `{"type":"new","x":1}`)
	whole("tool_use", tool)
	whole("server_tool_use", server)
	whole("web_search_tool_result", found)
	whole("all", text+`,`+tool+`,`+text)
	// What Claude Code says of the oldest message that waits.
	for _, line := range []string{
		`{"type":"system","subtype":"status","status":"requesting","uuid":"r","user_message_uuids":[%q]}`,
		`{"type":"user","isReplay":true,"uuid":%q}`,
		`{"type":"command_lifecycle","state":"started","command_uuid":%q}`,
		`{"type":"command_lifecycle","state":"completed","command_uuid":%q}`,
	} {
		all = append(all, func(a *alone) {
			if len(a.waiting) > 0 {
				a.writes(fmt.Sprintf(line, a.waiting[0].uuid))
			}
		})
	}
	prompt := func(a *alone, join string) {
		a.do(adapter.Prompt{Delivery: 1, Join: join, Message: adapter.Message{Text: "go"}})
	}
	return append(all,
		func(a *alone) { // a reply that isn't streamed
			a.names++
			a.named["message"], a.streams = fmt.Sprint("message", a.names), ""
		},
		(*alone).answers,
		func(a *alone) { prompt(a, "") },
		func(a *alone) { prompt(a, a.turn) },
		func(a *alone) {
			if a.last != "" {
				a.do(adapter.Interrupt{Turn: a.last})
			}
		},
		func(a *alone) { a.do(adapter.Respond{Request: a.named["ask"]}) },
		func(a *alone) { a.presses(0, "") },
		func(a *alone) { a.presses(1, "") },
		func(a *alone) { a.presses(2, "") },
		func(a *alone) { a.presses(2, "a comment") },
	)
}()

// Whatever Claude Code writes, nothing panics, and as long as it keeps to its protocol, the adapter does to its contract.
// Each line of the input is one that it writes, or, of one byte, a move.
func FuzzLines(f *testing.F) {
	for i := range 1000 {
		r := rand.New(rand.NewPCG(uint64(i), 0))
		var walk []byte
		for range 1 + r.IntN(40) {
			walk = append(walk, byte('0'+r.IntN(len(moves))), '\n')
		}
		f.Add(walk)
	}
	for _, line := range []string{
		`[1]`, `{"type":1}`, `{"type":"assistant","message":{"id":"m1","content":"text"}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"text":7}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"text":"\ud83d\\ud83d\"é"}}}`,
		`{"type":"control_request","request_id":"q","request":{"subtype":"can_use_tool","tool_name":"Read","input":[],"decision_reason":"\u001b[","permission_suggestions":[{"type":"addRules","behavior":"allow","destination":"session","rules":[{"toolName":"Read","ruleContent":"/"},{"toolName":"Read","ruleContent":"//private/"}]}]}}`,
		`{"type":"control_request","request_id":"q","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"options":[1]}]}}}`,
	} {
		f.Add([]byte("0\n" + line))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		a, keeps := newAlone(), true
		for line := range strings.Lines(string(input)) {
			if line = strings.TrimSuffix(line, "\n"); len(line) == 1 {
				moves[int(line[0]-'0')%len(moves)](a)
			} else {
				keeps = false
				a.hears([]byte(line))
			}
		}
		if !keeps {
			return
		}
		if err := a.said.Contract(); err != nil {
			t.Error(err)
		}
		open := map[string]string{} // the turns of the items that aren't over
		for _, c := range a.said.Crossed {
			if c.Event == nil {
				continue
			}
			switch x := c.Event.Says.(type) {
			case adapter.ItemUpsert:
				open[x.Item] = x.Turn
				if x.Status != model.ItemRunning {
					delete(open, x.Item)
				}
			case adapter.TurnEnded:
				for item, turn := range open {
					if turn == x.Turn {
						t.Errorf("turn %s ends, and its item %s doesn't", turn, item)
					}
				}
			}
		}
	})
}

// JavaScript's strings are cut anywhere, also inside a character: cuts has the length of each piece.
func FuzzPieces(f *testing.F) {
	f.Add("so 😀\\ud83d \\\\😁\"é\n", []byte{4, 1, 1, 9, 2})
	f.Fuzz(func(t *testing.T, text string, cuts []byte) {
		text = strings.ToValidUTF8(text, "?")
		var writes written
		var got strings.Builder
		rest := utf16.Encode([]rune(text))
		for i := 0; len(rest) > 0; i++ {
			n := len(rest)
			if i < len(cuts) {
				n = min(n, int(cuts[i]))
			}
			got.WriteString(writes.whole(javaScript(rest[:n])))
			rest = rest[n:]
		}
		if got.String() != text {
			t.Errorf("%q comes as %q", text, got.String())
		}
	})
}

// javaScript is s as JSON.stringify writes it, which escapes half a character and nothing else beyond ASCII.
func javaScript(s []uint16) json.RawMessage {
	out := []byte{'"'}
	for i := 0; i < len(s); i++ {
		r := rune(s[i])
		if utf16.IsSurrogate(r) && i+1 < len(s) && utf16.DecodeRune(r, rune(s[i+1])) != '\uFFFD' {
			out = append(out, string(utf16.Decode(s[i:i+2]))...)
			i++
			continue
		}
		if utf16.IsSurrogate(r) {
			out = fmt.Appendf(out, `\u%04x`, r)
			continue
		}
		quoted, _ := json.Marshal(string(r))
		out = append(out, quoted[1:len(quoted)-1]...)
	}
	return append(out, '"')
}
