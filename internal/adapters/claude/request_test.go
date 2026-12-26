package claude

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// asksFor is Claude Code's request id with these fields.
func asksFor(id, fields string) string {
	return fmt.Sprintf(`{"type":"control_request","request_id":%q,"request":{"subtype":"can_use_tool","tool_use_id":"tool-%[2]s",%s}}`, id, id, fields)
}

// opened is the request that has just opened.
func (k *typed) opened() adapter.RequestOpened {
	k.t.Helper()
	x, _ := heard[adapter.RequestOpened](k.talk)
	return x
}

// told is what Claude Code gets as a person answers request id.
func (k *typed) told(id string, x adapter.Answer) map[string]any {
	k.t.Helper()
	k.do(adapter.Respond{Request: id, Answer: x})
	got := k.gets()["response"].(map[string]any)
	if got["request_id"] != id || got["subtype"] != "success" {
		k.t.Errorf("%s is answered with %v", id, got)
	}
	heard[adapter.Done](k.talk)
	return got["response"].(map[string]any)
}

func object(t *testing.T, text string) (x map[string]any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &x); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return x
}

// A person sees what a call is and why it needs them, and Claude Code gets what they chose.
func TestPermission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		const call = `"tool_name":"Bash","input":{"command":"a > <b>","n":1.0}`
		const more = `,"title":"\u001b[1mRun\u001b[0m it?","decision_reason":" It \u001b[31mwrites\u001b[39m\u0007\u001b[2 q.\n\u001b]8;;http://x\u0007Look\u001b]8;;\u0007\t\u001b]8;;http://y\u001b\\here\u001b]8;;\u001b\\ "`
		yes := adapter.Choice{ID: "yes", Label: "Yes"}
		no := adapter.Choice{ID: "no", Label: "No", Comment: true, Stops: true}
		subagents := no
		subagents.Stops = false
		want := adapter.Ask{Title: "Run it?", Reason: "It writes.\nLook\there", Fields: `{"name":"Bash","input":{"command":"a \u003e \u003cb\u003e","n":1.0}}`}
		plain := adapter.Ask{Fields: want.Fields}
		for i, x := range []struct {
			more    string
			turn    string
			ask     adapter.Ask
			choices []adapter.Choice
			answer  adapter.Answer
			told    string
		}{
			{more, turn, want, []adapter.Choice{yes, no}, adapter.Answer{Choice: "yes"},
				`{"behavior":"allow","updatedInput":{"command":"a > <b>","n":1},"decisionClassification":"user_temporary"}`},
			{more + `,"default_to_no":true`, turn, want, []adapter.Choice{no, yes}, adapter.Answer{Choice: "yes"},
				`{"behavior":"allow","updatedInput":{"command":"a > <b>","n":1},"decisionClassification":"user_temporary"}`},
			{"", turn, plain, []adapter.Choice{yes, no}, adapter.Answer{Choice: "no", Text: "use <c>"},
				`{"behavior":"deny","message":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). To tell you how to proceed, the user said:\nuse <c>","decisionClassification":"user_reject"}`},
			{"", turn, plain, []adapter.Choice{yes, no}, adapter.Answer{},
				`{"behavior":"deny","message":"The user stopped the turn.","interrupt":true,"decisionClassification":"user_reject"}`},
			{`,"agent_id":"s"`, "", plain, []adapter.Choice{yes, subagents}, adapter.Answer{Choice: "no"},
				`{"behavior":"deny","message":"Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). The user declined it. Carry on with the rest of your task, and say in your report that the user declined this.","decisionClassification":"user_reject"}`},
			{`,"agent_id":"s"`, "", plain, []adapter.Choice{yes, subagents}, adapter.Answer{Choice: "no", Text: "use d"},
				`{"behavior":"deny","message":"Permission for this tool use was denied. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). The user said:\nuse d","decisionClassification":"user_reject"}`},
		} {
			id := fmt.Sprint("ask", i)
			k.writes(asksFor(id, call+x.more))
			x.ask.Choices = x.choices
			if got := k.opened(); !reflect.DeepEqual(got, adapter.RequestOpened{Request: id, Turn: x.turn, Kind: model.ReqPermission, Ask: x.ask}) {
				t.Errorf("%d: it opens %+v", i, got)
			}
			told := object(t, x.told)
			told["toolUseID"] = "tool-" + id
			if got := k.told(id, x.answer); !reflect.DeepEqual(got, told) {
				t.Errorf("%d: it is told %v", i, got)
			}
		}
	})
}

// Each question is answered by what was picked or written, and Claude is told which were left out.
func TestQuestions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		const questions = `[{"question":"Which <one>?","header":"One","multiSelect":false,"options":[{"label":"Red","description":"is red","preview":"RED"},{"label":"Blue, \"dark\"","description":"is blue"}]},` +
			`{"question":"Which ones?","header":"Many","multiSelect":true,"options":[{"label":"Cat","description":"meows"},{"label":"Dog, big","description":"barks"},{"label":"5\" <fish>","description":"swims"}]}]`
		want := adapter.Ask{
			Questions: []adapter.Question{
				{Header: "One", Text: "Which <one>?", Own: true, Options: []adapter.Option{{Label: "Red", About: "is red", Preview: "RED"}, {Label: `Blue, "dark"`, About: "is blue"}}},
				{Header: "Many", Text: "Which ones?", Own: true, Many: true, Options: []adapter.Option{{Label: "Cat", About: "meows"}, {Label: "Dog, big", About: "barks"}, {Label: `5" <fish>`, About: "swims"}}},
			},
			Choices: []adapter.Choice{{ID: "send", Label: "Send", Answers: true}, {ID: "skip", Label: "Skip"}},
		}
		n := 0
		tells := func(x adapter.Answer, answers, notes string) {
			t.Helper()
			n++
			id := fmt.Sprint("ask", n)
			k.writes(asksFor(id, `"tool_name":"AskUserQuestion","input":{"questions":`+questions+`,"metadata":{"source":"m"}}`))
			if got := k.opened(); !reflect.DeepEqual(got, adapter.RequestOpened{Request: id, Turn: turn, Kind: model.ReqQuestion, Ask: want}) {
				t.Errorf("it opens %+v", got)
			}
			told := object(t, `{"behavior":"allow","decisionClassification":"user_temporary","updatedInput":{"questions":`+questions+`,"metadata":{"source":"m"},"answers":`+answers+notes+`}}`)
			told["toolUseID"] = "tool-" + id
			if got := k.told(id, x); !reflect.DeepEqual(got, told) {
				t.Errorf("%+v is told as %v", x, got)
			}
		}
		given := func(x ...adapter.Given) adapter.Answer { return adapter.Answer{Choice: "send", Answers: x} }

		tells(given(adapter.Given{Picks: []int{1}}, adapter.Given{Picks: []int{0, 1, 2}}), `{"Which <one>?":"Blue, \"dark\"","Which ones?":"Cat, \"Dog, big\", \"5\\\" <fish>\""}`, "")
		tells(given(adapter.Given{Picks: []int{0}, Text: "but light"}, adapter.Given{Picks: []int{0}, Text: "a \"cow\", or\ntwo"}),
			`{"Which <one>?":"Red","Which ones?":"Cat"}`, `,"annotations":{"Which <one>?":{"notes":"but light"},"Which ones?":{"notes":"a \"cow\", or\ntwo"}}`)
		tells(given(adapter.Given{Text: `Green, "pale"`}, adapter.Given{Text: `a "bat", or two`}), `{"Which <one>?":"Green, \"pale\"","Which ones?":"a \"bat\", or two"}`, "")
		// An older Claude Code refuses an answer with marks.
		tells(given(adapter.Given{Picks: []int{0}}, adapter.Given{}), `{"Which <one>?":"Red"}`, "")
		tells(adapter.Answer{Choice: "skip"}, `{}`, "")
		k.writes(`{"type":"system","subtype":"init","capabilities":["other","ask_user_question_unanswered_v1"]}`)
		tells(given(adapter.Given{Picks: []int{0}, Text: "x"}, adapter.Given{}), `{"Which <one>?":"Red"}`, `,"annotations":{"Which <one>?":{"notes":"x"},"Which ones?":{"unanswered":"skipped"}}`)
		tells(adapter.Answer{Choice: "skip"}, `{}`, `,"annotations":{"Which <one>?":{"unanswered":"skipped"},"Which ones?":{"unanswered":"skipped"}}`)
		tells(given(adapter.Given{}, adapter.Given{}), `{}`, `,"annotations":{"Which <one>?":{"unanswered":"skipped"},"Which ones?":{"unanswered":"skipped"}}`)
	})
}

func TestPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		k.writes(asksFor("p", `"tool_name":"ExitPlanMode","input":{"plan":"# Plan\n\n1. <do> it","planFilePath":"/p.md"}`))
		if got := k.opened(); !reflect.DeepEqual(got, adapter.RequestOpened{Request: "p", Turn: turn, Ask: adapter.Ask{
			Title: "Ready to code?", Text: "# Plan\n\n1. <do> it",
			Choices: []adapter.Choice{{ID: "yes", Label: "Yes"}, {ID: "no", Label: "No, keep planning", Comment: true, Stops: true}},
		}}) {
			t.Errorf("it opens %+v", got)
		}
		if got, want := k.told("p", adapter.Answer{Choice: "yes"}), object(t, `{"behavior":"allow","toolUseID":"tool-p","updatedInput":{"plan":"# Plan\n\n1. <do> it","planFilePath":"/p.md"},"decisionClassification":"user_temporary"}`); !reflect.DeepEqual(got, want) {
			t.Errorf("it is told %v", got)
		}
	})
}

// Claude Code waits for an answer to each of its requests, also to those that this can't do anything about.
func TestRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		const tool = `"tool_name":"Bash","input":{"command":"a"}`

		// A steer waits for the turn's own request, but not for a subagent's, which can stay open for long.
		for from, want := range map[string]any{`"agent_id":"a",`: "next", "": "later"} {
			k.writes(asksFor("ask", from+tool))
			k.opened()
			k.sends(3, turn, "steer")
			if got := k.gets()["priority"]; got != want {
				t.Errorf("a steer is sent as %v, not %v", got, want)
			}
			k.told("ask", adapter.Answer{Choice: "yes"})
		}
		k.says()

		for kind, want := range map[string]string{
			"elicitation": "map[request_id:x response:map[action:decline] subtype:success]",
			"made_up":     "map[error:Unsupported control request subtype: made_up error_code:unsupported_request request_id:x subtype:error]",
		} {
			k.writes(fmt.Sprintf(`{"type":"control_request","request_id":"x","request":{"subtype":%q}}`, kind))
			if got := fmt.Sprint(k.gets()["response"]); got != want {
				t.Errorf("%s is answered as %s", kind, got)
			}
		}

		// One that it takes back can't be answered any more, nor one of a turn that has ended.
		k.writes(asksFor("q", tool), `{"type":"control_cancel_request","request_id":"q"}`,
			asksFor("p", tool), `{"type":"result","subtype":"success"}`, `{"type":"control_cancel_request","request_id":"p"}`)
		k.do(adapter.Respond{Request: "q", Answer: adapter.Answer{Choice: "yes"}})
		k.do(adapter.Respond{Request: "p", Answer: adapter.Answer{Choice: "yes"}})
		var got []string
		for _, ev := range k.says() {
			if x, ok := ev.Says.(adapter.RequestOpened); ok {
				ev.Says = adapter.RequestOpened{Request: x.Request, Turn: x.Turn}
			}
			got = append(got, fmt.Sprintf("%T%[1]v", ev.Says))
		}
		var want []string
		for _, x := range []adapter.Says{
			adapter.RequestOpened{Request: "q", Turn: turn}, adapter.RequestClosed{Request: "q"},
			adapter.RequestOpened{Request: "p", Turn: turn}, adapter.RequestClosed{Request: "p"}, adapter.TurnEnded{Turn: turn},
			adapter.Failed{}, adapter.Failed{},
		} {
			want = append(want, fmt.Sprintf("%T%[1]v", x))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("it says %q", got)
		}
	})
}
