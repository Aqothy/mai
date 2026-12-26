package claude

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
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

// The button that lasts says what it would allow, as Claude Code's own does. Without a text for all of it there is none.
func TestLasting(t *testing.T) {
	bash := func(rules ...string) string { // one update for all
		var all []string
		for _, r := range rules {
			all = append(all, fmt.Sprintf(`{"toolName":"Bash","ruleContent":%q}`, r))
		}
		return `{"type":"addRules","behavior":"allow","destination":"localSettings","rules":[` + strings.Join(all, ",") + `]}`
	}
	may := func(tool, content, destination string) string {
		return fmt.Sprintf(`{"type":"addRules","behavior":"allow","destination":%q,"rules":[{"toolName":%q,"ruleContent":%q}]}`, destination, tool, content)
	}
	folders := func(paths ...string) string {
		all, _ := json.Marshal(paths)
		return fmt.Sprintf(`{"type":"addDirectories","destination":"session","directories":%s}`, all)
	}
	const edits = `{"type":"setMode","mode":"acceptEdits","destination":"session"}`
	const accepts = " and accepts edits" // the mode it is in
	const all = `{"type":"addRules","behavior":"allow","destination":"localSettings","rules":[{"toolName":%q}]}`
	list := func(updates ...string) string {
		return `,"permission_suggestions":[` + strings.Join(updates, ",") + `]`
	}

	for _, x := range []struct{ name, tool, more, want string }{
		// What Claude Code 2.1.358 was seen to suggest.
		{"a command", "Bash", list(bash("npm install *")), "Yes, and don't ask again for npm install * commands"},
		{"two commands", "Bash", list(bash("npm install *", "npm test *")), "Yes, and don't ask again for npm install * and npm test * commands"},
		{"three commands", "Bash", list(bash("a 1 *", "b 2 *", "c 3 *")), "Yes, and don't ask again for a 1 *, b 2 *, and c 3 * commands"},
		{"a command that writes outside", "Bash", list(bash("echo 1 > ../x"), folders("/work/other")) + accepts, "Yes, and allow access to other/ and echo 1 > ../x commands"},
		{"a command that writes, and may not yet", "Bash", list(bash("echo 1 *"), folders("/work")), ""},
		{"a command that writes to a file of git's", "Bash", list(folders("/work/.git")) + `,"decision_reason_type":"safetyCheck","classifier_approvable":true` + accepts, ""},
		{"commands of which one is not safe", "Bash", list(bash("npm test *")) + `,"decision_reason_type":"subcommandResults","classifier_approvable":false`, ""},
		{"a command that reads outside", "Bash", list(bash("cd /etc && ls"), may("Read", "//private/etc/**", "session")), "Yes, and allow access to etc/ and cd /etc && ls commands"},
		{"a command that removes", "Bash", list(bash("rm a"), folders("/work"), edits), ""},
		{"nothing for a command", "Bash", list(), ""},
		{"nothing at all", "Bash", "", ""},
		{"a file of the project", "Write", list(edits), "Yes, allow all edits during this session"},
		{"a file elsewhere", "Write", list(edits, folders("/work/b/c")), "Yes, allow all edits in c/ during this session"},
		{"a file of git's", "Write", list(edits) + `,"decision_reason_type":"safetyCheck","classifier_approvable":true`, ""},
		{"a skill's file", "Edit", list(may("Edit", "/.claude/skills/x/**", "session")) + `,"decision_reason_type":"safetyCheck","classifier_approvable":true`, "Yes, and allow Claude to edit its own settings for this session"},
		{"a file to read", "Read", list(may("Read", "//etc/**", "session"), may("Read", "//private/etc/**", "session")), "Yes, allow reading from etc/ during this session"},
		{"a page", "WebFetch", list(may("WebFetch", "domain:example.com", "localSettings")), "Yes, and don't ask again for example.com"},
		{"a search", "WebSearch", list(fmt.Sprintf(all, "WebSearch")), "Yes, and don't ask again for WebSearch commands"},
		{"a skill", "Skill", list(may("Skill", "made-up", "localSettings")), "Yes, and don't ask again for made-up"},
		{"a server's tool", "mcp__a__form", list(fmt.Sprintf(all, "mcp__a__form")) + `,"display_name":"Form","mcp_server":{"name":"a","source":"user"}`, "Yes, and don't ask again for a - Form commands"},

		{"an old rule", "Bash", list(bash("npm:*", "npm")), "Yes, and don't ask again for npm commands"},
		{"longer commands than a button can say", "Bash", list(bash(strings.Repeat("é", 100), strings.Repeat("b", 96))), ""},
		{"commands not quite as long", "Bash", list(bash(strings.Repeat("é", 100), strings.Repeat("b", 95))), "Yes, and don't ask again for " + strings.Repeat("é", 100) + " and " + strings.Repeat("b", 95) + " commands"},
		{"only a folder to read", "Bash", list(may("Read", "~/notes/**", "session")), "Yes, allow reading from notes/ from this project"},
		{"only a folder", "Bash", list(folders("/a/b")) + accepts, "Yes, and always allow access to b/ from this project"},
		{"folders of one name", "Bash", list(folders("/a/one/src", "/a/two/src/"), may("Read", "//tmp/**", "session")) + accepts, "Yes, and always allow access to one/src/, two/src/, and tmp/ from this project"},
		{"folders and a command", "Bash", list(bash("ls"), folders("/", "/a/b")) + accepts, "Yes, and allow / and b/ access and ls commands"},
		{"any command", "Bash", list(bash("")), ""},
		{"another tool", "Bash", list(may("Edit", "/x/**", "session")), ""},
		{"what isn't allowed", "Bash", list(strings.Replace(bash("a"), "allow", "deny", 1)), ""},
		{"a folder and commands", "Bash", list(bash("ls", "pwd"), folders("/a/b")) + accepts, "Yes, and allow b/ access and ls and pwd commands"},
		{"a folder twice", "Bash", list(folders("/a/b", "/a/b/")) + accepts, "Yes, and always allow access to b/ from this project"},
		{"another shell", "PowerShell", list(may("PowerShell", "dir", "localSettings")), "Yes, and don't ask again for dir commands"},
		{"a notebook", "NotebookEdit", list(edits), "Yes, allow all edits during this session"},
		{"a mode for all", "Write", list(`{"type":"setMode","mode":"bypassPermissions","destination":"session"}`), ""},
		{"a folder for good", "Bash", list(strings.Replace(folders("/a"), "session", "userSettings", 1)) + accepts, ""},
		{"a folder and one in it of its name", "Bash", list(folders("/b", "/a/b/b")) + accepts, "Yes, and always allow access to /b/ and b/b/ from this project"},
		{"edits for good", "Write", list(strings.Replace(edits, "session", "userSettings", 1)), ""},
		{"edits of a folder", "Edit", list(may("Edit", "//work/x/**", "session")), "Yes, allow all edits in x/ during this session"},
		{"edits of a folder and of settings", "Edit", list(may("Edit", "//work/x/**", "session"), may("Edit", "~/.claude/**", "session")), ""},
		{"edits of settings and all others", "Edit", list(may("Edit", "~/.claude/**", "session"), edits), ""},
		{"edits, and some for good", "Edit", list(may("Edit", "//work/x/**", "localSettings"), edits), ""},
		{"any edit", "Edit", list(may("Edit", "", "session")), ""},
		{"more than an edit", "Edit", list(may("Bash", "x", "session")), ""},
		{"nothing to edit", "Edit", list(), ""},
		{"reading an odd folder", "Read", list(may("Read", `//a/\[x\] \\y/**`, "session")), `Yes, allow reading from [x] \y/ during this session`},
		{"reading for good", "Read", list(may("Read", "//etc/**", "localSettings")), ""},
		{"reading anything", "Read", list(may("Read", "", "session")), ""},
		{"nothing to read", "Read", list(), ""},
		{"reading two of nearly one name", "Read", list(may("Read", "//etc/**", "session"), may("Read", "etc/**", "session")), "Yes, allow reading from /etc/ and etc/ during this session"},
		{"reading and a folder", "Read", list(may("Read", "//etc/**", "session"), folders("/a")), ""},
		{"more than reading", "Read", list(may("Edit", "//etc/**", "session")), ""},
		{"reading and edits", "Read", list(may("Read", "//etc/**", "session"), edits), ""},
		{"another tool's rule", "WebSearch", list(fmt.Sprintf(all, "WebFetch")), ""},
		{"two rules", "Skill", list(may("Skill", "a", "localSettings"), may("Skill", "b", "localSettings")), ""},
		{"a search and edits", "WebSearch", list(fmt.Sprintf(all, "WebSearch"), edits), ""},
		{"a search in a folder", "WebSearch", list(fmt.Sprintf(all, "WebSearch"), folders("/a")), ""},

		{"the person's own rule", "Bash", list(bash("ls")) + `,"matched_ask_rule":{"source":"userSettings","tool_name":"Bash"}`, ""},
		{"more than was asked", "Bash", list(bash("ls")) + `,"suppress_always_allow_rule":true`, ""},
		{"no check by auto mode", "Bash", list(bash("ls")) + `,"auto_mode_unchecked":true`, ""},
	} {
		more, writes := strings.CutSuffix(x.more, accepts)
		q := request{writes: writes, asked: read[asked]([]byte(fmt.Sprintf(`{"tool_name":%q%s}`, x.tool, more)))}
		if got := q.lasting(); got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
}

// A person sees what a call is and why it needs them, and Claude Code gets what they chose, with its own suggestion as it
// came.
func TestPermission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		const call = `"tool_name":"Bash","input":{"command":"a > <b>","n":1.0}`
		const suggests = `[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"a \u001b[7m*"}],"behavior":"allow","destination":"localSettings","new":[1]}]`
		const more = `,"title":"\u001b[1mRun\u001b[0m it?","decision_reason":" It \u001b[31mwrites\u001b[39m\u0007\u001b[2 q.\n\u001b]8;;http://x\u0007Look\u001b]8;;\u0007\t\u001b]8;;http://y\u001b\\here\u001b]8;;\u001b\\ ","permission_suggestions":` + suggests
		yes, lasts := adapter.Choice{ID: "yes", Label: "Yes"}, adapter.Choice{ID: "always", Label: "Yes, and don't ask again for a * commands", Lasts: true}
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
			{more, turn, want, []adapter.Choice{yes, lasts, no}, adapter.Answer{Choice: "yes"},
				`{"behavior":"allow","updatedInput":{"command":"a > <b>","n":1},"decisionClassification":"user_temporary"}`},
			{more + `,"default_to_no":true`, turn, want, []adapter.Choice{no, yes, lasts}, adapter.Answer{Choice: "always"},
				`{"behavior":"allow","updatedInput":{"command":"a > <b>","n":1},"updatedPermissions":` + suggests + `,"decisionClassification":"user_permanent"}`},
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

// A folder to write in is only offered while Claude Code writes to files without asking. It would ask again otherwise.
func TestFolder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		for i, x := range []struct {
			line   string
			offers int
		}{
			{`{"type":"system","subtype":"init","permissionMode":"acceptEdits"}`, 3},
			{`{"type":"system","subtype":"status","status":null}`, 3},
			{`{"type":"system","subtype":"status","status":null,"permissionMode":"plan"}`, 2},
			{`{"type":"system","subtype":"status","status":null,"permissionMode":"acceptEdits"}`, 3},
			{`{"type":"system","subtype":"init","permissionMode":"default"}`, 2},
		} {
			id := fmt.Sprint("ask", i)
			k.writes(x.line, asksFor(id, `"tool_name":"Bash","input":{"command":"a > ../b"},"permission_suggestions":[{"type":"addDirectories","directories":["/c"],"destination":"session"}]`))
			if got := k.opened().Ask.Choices; len(got) != x.offers {
				t.Errorf("after %s it offers %v", x.line, got)
			}
			k.told(id, adapter.Answer{Choice: "yes"})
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
