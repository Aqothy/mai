package claude

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// shown is what a person gets to see of events, one line each. A made-up name isn't in it.
func shown(events []adapter.Event) (all []string) {
	for _, ev := range events {
		switch x := ev.Says.(type) {
		case adapter.ItemUpsert:
			how := []string{"runs", "is done", "failed", "is hidden"}[x.Status]
			if x.Kind == model.ItemNotice {
				in := "no turn"
				if x.Turn != "" {
					in = "its turn"
				}
				all = append(all, fmt.Sprintf("%s in %s %s: %s", x.Notice.Level, in, how, x.Notice.Text))
			} else {
				all = append(all, strings.TrimSpace(fmt.Sprintf("%s %s %s", x.Item, how, x.Fields)))
			}
		case adapter.ItemAppend:
			all = append(all, x.Item+" says "+x.Text)
		case adapter.TurnEnded:
			all = append(all, fmt.Sprintf("it ends, failed %v", x.Failed))
		case adapter.Failed:
			all = append(all, "it fails: "+x.Why)
		default:
			all = append(all, strings.TrimPrefix(fmt.Sprintf("%T", x), "adapter."))
		}
	}
	return all
}

func (k *typed) shows(what string, want ...string) {
	k.t.Helper()
	if got := shown(k.says()); !slices.Equal(got, want) {
		k.t.Errorf("%s: it shows\n%s\nnot\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func retry(n int, more string) string {
	return fmt.Sprintf(`{"type":"system","subtype":"api_retry","uuid":"retry%d","attempt":%[1]d,"max_retries":10%s}`, n, more)
}

// One line counts up while Claude Code tries again, and goes once the reply does.
func TestRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.writes(retry(9, `,"error":"overloaded"`))
		k.shows("in no turn")
		k.begins()
		k.writes(retry(1, `,"error":"overloaded","error_status":529`))
		first := k.says()
		k.writes(retry(2, `,"error":"rate_limit"`))
		second := k.says()
		if got, want := shown(append(first, second...)), []string{
			"note in its turn runs: Trying again, attempt 1 of 10 (overloaded)", "note in its turn runs: Trying again, attempt 2 of 10 (rate limit)",
		}; !slices.Equal(got, want) || first[0].Says.(adapter.ItemUpsert).Item != second[0].Says.(adapter.ItemUpsert).Item {
			t.Errorf("it shows %+v, then %+v", first, second)
		}
		k.writes(retry(3, `,"error":"unknown","error_status":null`), starts)
		k.shows("the reply goes on", "note in its turn runs: Trying again, attempt 3 of 10 (connection lost)",
			"note in its turn is hidden: Trying again, attempt 3 of 10 (connection lost)")
		k.writes(retry(1, `,"error":"unknown","error_status":418`), `{"type":"result","subtype":"success"}`)
		k.shows("the turn ends", "note in its turn runs: Trying again, attempt 1 of 10 (error 418)",
			"note in its turn is hidden: Trying again, attempt 1 of 10 (error 418)", "it ends, failed false")

		k.begins()
		resets := time.Date(2026, 12, 27, 3, 4, 0, 0, time.Local)
		k.writes(retry(4, fmt.Sprintf(`,"error":"rate_limit","usage_limit":{"resets_at":%d}`, resets.Unix())),
			`{"type":"system","subtype":"status","status":"compacting","uuid":"c"}`, starts)
		limit := "Usage limit reached. It goes on once that resets, on Dec 27 at 3:04 AM " + resets.Format("MST")
		k.shows("a limit", "note in its turn runs: "+limit, "note in its turn is hidden: "+limit)
	})
}

// A subagent's retry shows on its call.
func TestSubagentRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		progress := func(parent, more string) string {
			return fmt.Sprintf(`{"type":"tool_progress","tool_use_id":"x","parent_tool_use_id":%q%s}`, parent, more)
		}
		const again = `,"subagent_retry":{"attempt":2,"max_retries":7,"error_category":"overloaded"}`
		k.writes(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Task","input":{"a":1}}]}}`)
		k.says()
		k.writes(progress("t1", ""), progress("t1", again), progress("t2", again))
		const with = `t1 runs {"name":"Task","input":{"a":1},"retry":"Trying again, attempt 2 of 7 (overloaded)"}`
		k.shows("it tries again", with)
		k.writes(progress("t1", ""), progress("t1", ""))
		k.shows("it goes on", `t1 runs {"name":"Task","input":{"a":1}}`)
		k.writes(progress("t1", again), `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"found"}]}}`, progress("t1", again))
		k.shows("it ends", with, "t1 says found", `t1 is done {"name":"Task","input":{"a":1}}`)
		k.writes(`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"t3","name":"Task"}]}}`, progress("t3", again), `{"type":"result","subtype":"success"}`)
		k.shows("the turn ends", `t3 runs {"name":"Task"}`, `t3 runs {"name":"Task","retry":"Trying again, attempt 2 of 7 (overloaded)"}`,
			`t3 failed {"name":"Task"}`, "it ends, failed false")
	})
}

// A call that Claude Code denies says why in a few words, not in those that are for the model.
func TestDenied(t *testing.T) {
	const denied = `{"type":"system","subtype":"permission_denied","tool_use_id":"t1","message":"for the model"`
	hook := func(text string) string {
		return fmt.Sprintf(`{"content":"PreToolUse:Bash hook error: %s","meta":{"id":"t1","refused_by":"hook","permission_decision":{"reason_type":"hook","hook_framing":{"lead":"PreToolUse:Bash hook error: "}}}}`, text)
	}
	for name, x := range map[string]struct {
		before string
		result string // its text, and what is said of it
		want   string
	}{
		"a rule":         {denied + `,"decision_reason_type":"subcommandResults"}`, `{"meta":{"refused_by":"rule","permission_decision":{"reason_type":"subcommandResults"}}}`, "a permission rule doesn't allow it"},
		"a tool's rule":  {``, `{"meta":{"refused_by":"rule","permission_decision":{"reason_type":"rule"}}}`, "a permission rule doesn't allow it"},
		"the mode":       {denied + `,"decision_reason_type":"mode"}`, `{"meta":{"refused_by":"rule","permission_decision":{"reason_type":"mode"}}}`, "the permission mode doesn't allow it"},
		"auto mode":      {denied + `,"decision_reason_type":"classifier","decision_reason":"\u001b[1mIt deletes the disk"}`, `{"meta":{"refused_by":"auto_mode"}}`, "It deletes the disk"},
		"only the frame": {denied + `,"decision_reason_type":"asyncAgent"}`, `{}`, "Claude Code doesn't allow it"},
		"a hook":         {``, hook(`\u001b[31mnot here`), "not here"},
		"a silent hook":  {``, hook(``), "a hook doesn't allow it"},
		"a hook's exit 2": {`{"type":"system","subtype":"hook_response","hook_event":"PreToolUse","exit_code":2,"outcome":"error","stderr":"no ]: echo\n"}`,
			hook(`[test \"[a]: b\"; exit 2]: no ]: echo\n`), "no ]: echo"},
		"a silent hook's exit 2": {`{"type":"system","subtype":"hook_response","hook_event":"PreToolUse","exit_code":2,"outcome":"error"}`,
			hook(`[exit 2]: No stderr output`), "a hook doesn't allow it"},
		"a hook's long text": {`{"type":"system","subtype":"hook_response","hook_event":"PreToolUse","exit_code":2,"outcome":"error","stderr":"` + strings.Repeat("日", 3000) + `"}`,
			hook(`[yes 日]: ` + strings.Repeat("日", 2000) + ` and more`), strings.Repeat("日", 500) + "…"},
		"a text that fits":   {denied + `,"decision_reason":"` + strings.Repeat("x", 500) + `"}`, `{}`, strings.Repeat("x", 500)},
		"a long text":        {denied + `,"decision_reason":"` + strings.Repeat("x", 501) + `"}`, `{}`, strings.Repeat("x", 500) + "…"},
		"another subagent's": {strings.Replace(denied, "t1", "t2", 1) + `,"decision_reason":"wrong"}`, `{}`, ""},
		"a person's No":      {``, `{"meta":{"call_ended":"refused","permission_decision":{"decision":"reject","source":"user_reject"}}}`, ""},
	} {
		synctest.Test(t, func(t *testing.T) {
			k := newTyped(t)
			k.begins()
			k.writes(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`)
			k.says()
			if x.before != "" {
				k.writes(x.before)
			}
			r := read[struct {
				Content string
				Meta    map[string]any
			}]([]byte(x.result))
			if r.Content == "" {
				r.Content = "for the model"
			}
			if r.Meta != nil {
				r.Meta["id"] = "t1"
			}
			line, _ := json.Marshal(map[string]any{"type": "user", "tool_result_meta": []any{map[string]any{"id": "t0", "refused_by": "rule"}, r.Meta},
				"message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "is_error": true, "content": r.Content}}}})
			k.writes(string(line))
			if x.want == "" {
				k.shows(name, "t1 says for the model", `t1 failed {"name":"Bash","input":{}}`)
			} else {
				k.shows(name, fmt.Sprintf(`t1 failed {"name":"Bash","input":{},"denied":%q}`, x.want))
			}
		})
	}
}

// What Claude Code took back is hidden, each once, whoever says so.
func TestTakenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		k.writes(starts, begun("text"), delta(`"one"`),
			`{"type":"assistant","uuid":"u1","message":{"id":"m1","content":[{"type":"text","text":"one"}]}}`,
			`{"type":"assistant","uuid":"u2","message":{"id":"m1","content":[{"type":"text","text":"two"},{"type":"tool_use","id":"t1","name":"A"},{"type":"tool_use","id":"t2","name":"B"}]}}`,
			`{"type":"assistant","uuid":"u3","message":{"id":"m1","content":[{"type":"thinking","thinking":""},{"type":"text","text":"three"}]}}`,
			`{"type":"user","uuid":"u4","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"r"}]}}`)
		k.says()
		k.writes(`{"type":"system","subtype":"model_refusal_fallback","uuid":"f","scope":"session","content":"Switched to Opus 4.8.","retracted_message_uuids":["u1","u2","u4","unknown"]}`)
		k.shows("a refusal", "m1/0 is hidden", "m1/1 is hidden", `t1 is hidden {"name":"A"}`, `t2 is hidden {"name":"B"}`, "warning in its turn is done: Switched to Opus 4.8.")
		k.writes(`{"type":"assistant","uuid":"u5","supersedes":["u1","u2"],"message":{"id":"m2","content":[{"type":"text","text":"new"}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"late"}]}}`)
		k.shows("the next reply", "m2/0 runs", "m2/0 says new", "m2/0 is done")
		// One whose call couldn't be read, or that Claude Code gives anew.
		k.writes(`{"type":"user","isSynthetic":true,"retracted_message_uuids":["u3"],"message":{"content":"again"}}`)
		k.shows("one that can't be read", "m1/5 is hidden")
		k.writes(`{"type":"assistant","uuid":"u6","message":{"id":"m3","content":[{"type":"text","text":"x"},{"type":"tool_use","id":"t3","name":"C"}]}}`)
		k.says()
		k.writes(`{"type":"assistant","uuid":"u7","supersedes":["u6"],"message":{"id":"m4","content":[{"type":"tool_use","id":"t3","name":"C","input":{"b":2}}]}}`,
			`{"type":"result","subtype":"success"}`, `{"type":"user","retracted_message_uuids":["u5","u7"],"message":{"content":"late"}}`)
		k.shows("the same call", "m3/0 is hidden", `t3 runs {"name":"C","input":{"b":2}}`, `t3 failed {"name":"C","input":{"b":2}}`, "it ends, failed false")
	})
}

// What Claude Code tells its person is a line of its own.
func TestNotices(t *testing.T) {
	for name, x := range map[string]struct{ line, want string }{
		"a hook": {`"informational","level":"notice","content":"Stop says: a"`, "note in its turn is done: Stop says: a"},
		"a hook of several lines": {`"informational","level":"notice","content":"PreToolUse:Bash says: a: b\nPreToolUse:Bash says: c"`,
			"note in its turn is done: PreToolUse:Bash says: a: b\nc"},
		"a suggestion":          {`"informational","level":"suggestion","content":"try this"`, "note in its turn is done: try this"},
		"a warning":             {`"informational","level":"warning","content":"\u001b[33mcareful\u001b[0m\n"`, "warning in its turn is done: careful"},
		"only its transcript's": {`"informational","level":"info","content":"detail"`, ""},
		"without a text":        {`"informational","level":"warning","content":""`, ""},
		"a hook without one":    {`"informational","level":"notice","content":"Stop says:  \n"`, ""},
		"a hook refuses": {`"informational","level":"warning","content":"long","prompt_hook_notice":{"kind":"blocked"},"prompt_submit_outcome":{"kind":"blocked_by_hook","reason":"not on Fridays"}`,
			"warning in its turn is done: A hook refused the message: not on Fridays"},
		"a hook stops": {`"informational","level":"warning","content":"long","prompt_hook_notice":{"kind":"stopped"},"prompt_submit_outcome":{"kind":"stopped_by_hook","reason":"enough"}`,
			"warning in its turn is done: A hook stopped the reply: enough"},
		"without a reason":           {`"informational","level":"warning","content":"long","prompt_hook_notice":{"kind":"stopped"},"prompt_submit_outcome":{"kind":"stopped_by_hook"}`, "warning in its turn is done: A hook stopped the reply"},
		"another model":              {`"model_fallback","content":"Switched to B because A broke"`, "warning in its turn is done: Switched to B because A broke"},
		"another model after a No":   {`"model_refusal_fallback","content":"Switched to C","scope":"session"`, "warning in its turn is done: Switched to C"},
		"another for a subagent":     {`"model_refusal_fallback","content":"Switched to C","scope":"local"`, ""},
		"none, which the reply says": {`"model_refusal_no_fallback","content":"It refused"`, ""},
		"a hook breaks": {`"hook_response","hook_name":"Stop","hook_event":"Stop","outcome":"error","exit_code":1,"stderr":" no such file\n","stdout":"{\"decision\":\"block\",\"reason\":\"unread\"}"`,
			"warning in its turn is done: A hook failed: Stop: no such file"},
		"a hook breaks silently": {`"hook_response","hook_name":"Stop","outcome":"error","exit_code":3`, "warning in its turn is done: A hook failed: Stop: exit code 3"},
		"a hook blocks":          {`"hook_response","hook_name":"Stop","hook_event":"Stop","outcome":"error","exit_code":2,"stderr":"go on"`, ""},
		"a tool's hook objects": {`"hook_response","hook_name":"PostToolUse:Bash","hook_event":"PostToolUse","outcome":"error","exit_code":2,"stderr":"\n undo it\n"`,
			"warning in its turn is done: PostToolUse:Bash objects: undo it"},
		"it objects as JSON": {`"hook_response","hook_name":"PostToolUse:Bash","hook_event":"PostToolUse","outcome":"success","stdout":"{\"decision\":\"block\",\"reason\":\"undo that\"}"`,
			"warning in its turn is done: PostToolUse:Bash objects: undo that"},
		"it objects silently": {`"hook_response","hook_name":"SubagentStop","hook_event":"SubagentStop","outcome":"error","exit_code":2`, "warning in its turn is done: SubagentStop objects"},
		"a compaction's too":  {`"hook_response","hook_name":"PreCompact","hook_event":"PreCompact","outcome":"error","exit_code":2,"stderr":"in its reply"`, ""},
		"a request's hook": {`"hook_response","hook_name":"PermissionRequest:Bash","hook_event":"PermissionRequest","outcome":"error","exit_code":2,"stderr":"it is asked"`,
			"warning in its turn is done: PermissionRequest:Bash objects: it is asked"},
		"a call's hook objects": {`"hook_response","hook_name":"PreToolUse:Bash","hook_event":"PreToolUse","outcome":"success","stdout":"{\"decision\":\"block\",\"reason\":\"on the call\"}"`, ""},
		"a subagent's start":    {`"hook_response","hook_name":"SubagentStart:Explore","hook_event":"SubagentStart","outcome":"success","stdout":"{\"systemMessage\":\"off it goes\"}"`, "note in its turn is done: SubagentStart:Explore says: off it goes"},
		"a subagent's end":      {`"hook_response","hook_name":"SubagentStop","hook_event":"SubagentStop","outcome":"success","stdout":"{\"systemMessage\":\"it is back\"}"`, "note in its turn is done: SubagentStop says: it is back"},
		"a session's start":     {`"hook_response","hook_name":"SessionStart:startup","hook_event":"SessionStart","outcome":"success","stdout":"{\"systemMessage\":\" \"}"`, ""},
		"a hook is stopped":     {`"hook_response","hook_name":"Stop","hook_event":"Stop","outcome":"cancelled","exit_code":1`, ""},
		"a hook succeeds":       {`"hook_response","hook_name":"Stop","hook_event":"Stop","outcome":"success","exit_code":0,"stdout":"{\"systemMessage\":\"twice\"}"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := newTyped(t)
				k.begins()
				k.writes(`{"type":"system","uuid":"n1","subtype":`+x.line+`}`, `{"type":"system","uuid":"n2","subtype":"informational","level":"warning","content":"a subagent's","parent_tool_use_id":"t"}`)
				if x.want == "" {
					k.shows("it")
				} else {
					k.shows("it", x.want)
				}
			})
		})
	}
}

// A hook that fails at each call of a tool says so once in a turn.
func TestBroken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		fails := func(why string) string {
			return fmt.Sprintf(`{"type":"system","subtype":"hook_response","hook_name":"PreToolUse:Bash","outcome":"error","exit_code":1,"stderr":%q}`, why)
		}
		k.writes(fails("a"), fails("a"), fails("b"), fails("a"), `{"type":"result","subtype":"success"}`)
		k.shows("the first turn", "warning in its turn is done: A hook failed: PreToolUse:Bash: a", "warning in its turn is done: A hook failed: PreToolUse:Bash: b", "it ends, failed false")
		k.begins()
		k.writes(fails("a"))
		k.shows("the next", "warning in its turn is done: A hook failed: PreToolUse:Bash: a")
	})
}

// A hook ends the reply, or has Claude go on. Why, only the hook itself says.
func TestHookEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		says := func(event, stdout string) string {
			return fmt.Sprintf(`{"type":"system","subtype":"hook_response","hook_event":%q,"outcome":"success","stdout":%q}`, event, stdout)
		}
		result := func(how string) string {
			return fmt.Sprintf(`{"type":"result","subtype":"success","terminal_reason":%q}`, how)
		}
		k.begins()
		k.writes(says("PostToolUse", `{"continue":false,"stopReason":"enough"}`+"\n"), says("Stop", `{"continue":true,"stopReason":"wrong"}`), says("Stop", `not JSON`),
			says("SubagentStop", `{"continue":false,"stopReason":"its own"}`), result("hook_stopped"))
		k.shows("a tool's hook", "warning in its turn is done: A hook stopped the reply: enough", "it ends, failed false")
		k.begins()
		k.writes(result("stop_hook_prevented"))
		k.shows("without a reason", "warning in its turn is done: A hook stopped the reply", "it ends, failed false")
		k.begins()
		k.writes(says("Stop", `{"continue":false,"stopReason":"one"}`), says("Stop", `{"continue":false}`), says("Stop", `{"continue":false,"stopReason":"two"}`), result("stop_hook_prevented"))
		k.shows("several", "warning in its turn is done: A hook stopped the reply: one\ntwo", "it ends, failed false")
		k.begins()
		k.writes(says("Stop", `{"continue":false,"stopReason":"unused"}`), result("completed"))
		k.shows("it didn't", "it ends, failed false")

		k.begins()
		feedback := func(text string, at int) string {
			return fmt.Sprintf(`{"type":"user","isSynthetic":true,"hook_feedback":{"event":"Stop","text_at":%d},"message":{"content":%q}}`, at, text)
		}
		k.writes(feedback("Stop hook feedback:\n日 tests fail\n", 20),
			`{"type":"system","subtype":"hook_response","hook_event":"Stop","outcome":"error","exit_code":2,"stderr":"lint fails\n"}`,
			feedback("Stop hook feedback:\n[make lint]: lint fails\n", 20), feedback("short", 99), feedback("before", -1),
			feedback("[make 'x]: y']: No stderr output", 0), // no hook said that
			`{"type":"system","subtype":"hook_response","hook_event":"Stop","outcome":"error","exit_code":2}`, feedback("[exit 2]: No stderr output", 0))
		k.shows("it goes on", "note in its turn is done: A hook had Claude go on: 日 tests fail", "note in its turn is done: A hook had Claude go on: lint fails",
			"note in its turn is done: A hook had Claude go on: short", "note in its turn is done: A hook had Claude go on: before",
			"note in its turn is done: A hook had Claude go on: [make 'x]: y']: No stderr output", "note in its turn is done: A hook had Claude go on")
	})
}

// Why a reply failed is a line of its own, once, and not something that Claude said.
func TestWhyReplyFailed(t *testing.T) {
	api := func(text string) string {
		quoted, _ := json.Marshal(text)
		return fmt.Sprintf(`{"type":"assistant","uuid":"e","is_api_error_message":true,"message":{"id":"m9","content":[{"type":"text","text":%s}]}}`, quoted)
	}
	const half = `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"half"}}}`
	for name, x := range map[string]struct {
		lines []string
		want  []string
	}{
		"the API": {[]string{retry(1, `,"error":"overloaded"`), api("API Error: 529 \x1b[1mOverloaded\n"), `{"type":"result","subtype":"success","is_error":true,"terminal_reason":"api_error","result":"API Error: 529 Overloaded"}`},
			[]string{"note in its turn runs: Trying again, attempt 1 of 10 (overloaded)", "note in its turn is hidden: Trying again, attempt 1 of 10 (overloaded)",
				"error in its turn is done: API Error: 529 Overloaded", "it ends, failed true"}},
		"amid the reply, which goes on": {[]string{starts, begun("text"), half, api("API Error: Connection lost"), starts, begun("text"), half, `{"type":"result","subtype":"success"}`},
			[]string{"m1/0 runs", "m1/0 says half", "m1/0 failed", "error in its turn is done: API Error: Connection lost", "m1/0 runs", "m1/0 says half", "m1/0 failed", "it ends, failed false"}},
		"only the result": {[]string{`{"type":"result","subtype":"error_max_turns","terminal_reason":"max_turns","errors":["[ede_diagnostic] x=1","Reached maximum number of turns (1)","Reached maximum number of turns (1)","\u001b[2mAnd more"]}`},
			[]string{"error in its turn is done: Reached maximum number of turns (1)", "error in its turn is done: And more", "it ends, failed true"}},
		"both": {[]string{api("API Error: 500"), api("API Error: 501"), `{"type":"result","subtype":"error_during_execution","errors":["API Error: 500"]}`},
			[]string{"error in its turn is done: API Error: 500", "error in its turn is done: API Error: 501", "it ends, failed true"}},
		"without a word": {[]string{retry(2, `,"error":"overloaded"`), `{"type":"result","subtype":"error_during_execution","terminal_reason":"malformed_tool_use_exhausted","errors":["[ede_diagnostic] y"]}`},
			[]string{"note in its turn runs: Trying again, attempt 2 of 10 (overloaded)", "note in its turn is hidden: Trying again, attempt 2 of 10 (overloaded)",
				"error in its turn is done: Claude Code ended the reply: malformed tool use exhausted", "it ends, failed true"}},
		"without even that": {[]string{`{"type":"result","subtype":"error_during_execution"}`}, []string{"it ends, failed true"}},
		"though it did all": {[]string{`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"completed"}`}, []string{"it ends, failed true"}},
		"after a hook that did too": {[]string{`{"type":"system","subtype":"hook_response","hook_name":"Stop","outcome":"error","exit_code":3}`, `{"type":"result","subtype":"error_x","terminal_reason":"model_error"}`},
			[]string{"warning in its turn is done: A hook failed: Stop: exit code 3", "error in its turn is done: Claude Code ended the reply: model error", "it ends, failed true"}},
		"a Stop": {[]string{`{"type":"result","subtype":"error_during_execution","terminal_reason":"aborted_streaming","errors":["aborted"]}`}, []string{"it ends, failed false"}},
		"what auto mode couldn't check": {[]string{`{"type":"result","subtype":"success","is_error":true,"terminal_reason":"completed","errors":["[auto_mode_unchecked] z"],"permission_denials":[{"auto_mode_unchecked":true}]}`},
			[]string{"it ends, failed false"}},
		"a subagent's": {[]string{strings.Replace(api("API Error: 500"), `"uuid"`, `"parent_tool_use_id":"t1","uuid"`, 1), `{"type":"result","subtype":"success"}`}, []string{"it ends, failed false"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := newTyped(t)
				for range 2 { // the next turn tells it again
					k.begins()
					k.writes(x.lines...)
					k.shows(name, x.want...)
				}
			})
		})
	}
}

const wrongProxy = "It has to be complete, such as http://proxy.example.com:8080, and special characters in its password percent-encoded."

// Why Claude Code can't start answers the Open, whichever way it says so.
func TestWhyNoStart(t *testing.T) {
	fails := func(reason, errors string) string {
		return fmt.Sprintf(`{"type":"result","subtype":"error_during_execution","is_error":true,"startup_failure_reason":%q,"errors":[%s]}`, reason, errors)
	}
	for name, x := range map[string]struct{ line, want string }{
		"in its result": {fails("cwd_unavailable", `"[ede_diagnostic] a","\u001b[31mThe folder is gone: a/b.\nMake it."`), "it fails: The folder is gone: a/b.\nMake it."},
		"a proxy, which can have a password": {fails("proxy_invalid", `"Invalid proxy URL in HTTPS_PROXY: http://me:secret@[ cannot be parsed as a URL.\nSet it."`),
			"it fails: Invalid proxy URL in HTTPS_PROXY. " + wrongProxy},
		"without a word":  {fails("shell_tool_missing", ""), "it fails: shell tool missing"},
		"as it is opened": {`{"type":"control_response","response":{"subtype":"error","request_id":%q,"error":"no such setting"}}`, "it fails: no such setting"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := attached(t)
				k.do(adapter.Open{})
				k.gets()
				id := k.gets()["request_id"]
				if strings.Contains(x.line, "%q") {
					x.line = fmt.Sprintf(x.line, id)
				}
				k.writes(x.line, x.line, fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, id))
				k.shows(name, x.want)
			})
		})
	}
}

// What comes before the message that it is about is shown after it, and what comes before the session once that is open.
func TestEarly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := attached(t)
		k.do(adapter.Open{})
		k.gets()
		hook := func(more string) string {
			return `{"type":"system","subtype":"hook_response","hook_event":"SessionStart","hook_name":"SessionStart:` + more + `}`
		}
		k.writes(hook(`startup","outcome":"success","stdout":"{\"systemMessage\":\"hi\\nthere\"}"`), hook(`startup","outcome":"error","exit_code":2,"stderr":"broke"`))
		k.shows("before it is open")
		k.writes(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, k.gets()["request_id"]))
		k.shows("once it is", "SessionOpened", "note in no turn is done: SessionStart:startup says: hi\nthere", "warning in no turn is done: A hook failed: SessionStart:startup: broke")

		says := func(what string) string {
			return fmt.Sprintf(`{"type":"system","subtype":"informational","level":"notice","content":%q}`, what)
		}
		k.writes(says("nobody asked"))
		k.shows("in no turn", "note in no turn is done: nobody asked")
		about := func(line string) string { return fmt.Sprintf(line, k.waits()) }
		k.sends(1, "", "one")
		k.gets()
		k.writes(about(`{"type":"command_lifecycle","state":"started","command_uuid":%q}`), says("before one"))
		k.shows("before a message")
		k.writes(about(`{"type":"system","subtype":"status","status":"requesting","uuid":"r","user_message_uuids":[%q]}`))
		k.shows("after it", "InputAccepted", "note in its turn is done: before one")
		k.writes(says("in one"),
			hook(`compact","outcome":"success","stdout":"{\"systemMessage\":\"twice\"}"`), `{"type":"result","subtype":"success"}`)
		k.shows("in its turn", "note in its turn is done: in one", "it ends, failed false")
		k.sends(2, "", "two")
		k.gets()
		k.writes(about(`{"type":"command_lifecycle","state":"started","command_uuid":%q}`), says("before two"), about(`{"type":"command_lifecycle","state":"completed","command_uuid":%q}`))
		k.shows("after one that isn't read", "InputRejected", "note in no turn is done: before two")
	})
}

// waits is the name of the message that waits.
func (k *typed) waits() string {
	c := k.instance.(*chat)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waiting[0].uuid
}

// configures gives Claude Code settings of the person's, with hooks that are commands. Each has what it is about as its
// input.
func (k *talk) configures(permissions map[string]any, hooks map[string]string) {
	on := map[string]any{}
	for event, command := range hooks {
		on[event] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command}}}}
	}
	all, _ := json.Marshal(map[string]any{"hooks": on, "permissions": permissions})
	if err := os.WriteFile(filepath.Join(k.config, "settings.json"), all, 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// inTurn sends a message, and gives what is shown until its turn ends. The names in it are the model's, without which
// model that is.
func (k *talk) inTurn(d model.DeliveryID, text string) []string {
	k.t.Helper()
	k.sends(d, "", text)
	_, all := heard[adapter.TurnEnded](k)
	lines := shown(all)
	for i := range lines {
		lines[i] = ofModel.ReplaceAllString(lines[i], "m")
	}
	return lines
}

var ofModel = regexp.MustCompile(`(toolu_)?msg_\d+_`)

// finds says which of want is missing from got, in order.
func finds(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	rest := got
	for _, w := range want {
		i := slices.Index(rest, w)
		if i < 0 {
			t.Errorf("%s: %q is missing, or not in its place, in\n%s", what, w, strings.Join(got, "\n"))
			return
		}
		rest = rest[i+1:]
	}
}

// The real Claude Code gets over an API that is overloaded, or that breaks.
func TestTriesAgain(t *testing.T) {
	k := newTalk(t, func(asked apiRequest) reply {
		if asked.n < 2 {
			return reply{status: 529}
		}
		return echo(asked)
	})
	k.opens("")
	got := k.inTurn(1, "go")
	if want := []string{
		"InputAccepted", "note in its turn runs: Trying again, attempt 1 of 10 (overloaded)", "note in its turn runs: Trying again, attempt 2 of 10 (overloaded)",
		"note in its turn is hidden: Trying again, attempt 2 of 10 (overloaded)", "m2/0 runs", "m2/0 says you said go", "m2/0 is done", "it ends, failed false",
	}; !slices.Equal(got, want) {
		t.Errorf("it shows\n%s", strings.Join(got, "\n"))
	}
}

// A subagent does too, and says so on its call.
func TestSubagentTriesAgain(t *testing.T) {
	again := false
	k := newTalk(t, func(asked apiRequest) reply {
		text, results := asked.last()
		switch {
		case text == "inner" && !again:
			again = true
			return reply{status: 529}
		case text == "go" && results == 0:
			return reply{blocks: []block{uses("Task", map[string]any{"description": "made up", "prompt": "inner", "subagent_type": "general-purpose", "run_in_background": false})}}
		}
		return echo(asked)
	})
	k.opens("")
	got := k.inTurn(1, "go")
	at := slices.IndexFunc(got, func(line string) bool {
		return strings.HasPrefix(line, "m0_0 runs ") && strings.HasSuffix(line, `"retry":"Trying again, attempt 1 of 10 (overloaded)"}`)
	})
	if at < 0 || slices.ContainsFunc(got[at+1:], func(line string) bool { return strings.Contains(line, `"retry"`) }) {
		t.Errorf("it shows\n%s", strings.Join(got, "\n"))
	}
}

// The real Claude Code can't start with a wrong proxy, whose password nobody gets to see.
func TestWrongProxy(t *testing.T) {
	k := newTalk(t, echo)
	k.env = []string{"HTTPS_PROXY=http://me:secret@[half"}
	k.starts()
	k.do(adapter.Open{})
	_, all := heard[adapter.Failed](k)
	if got, want := shown(all), []string{"it fails: Invalid proxy URL in HTTPS_PROXY. " + wrongProxy}; !slices.Equal(got, want) {
		t.Errorf("it shows %q, want %q", got, want)
	}
}

// The real Claude Code denies calls by itself.
func TestDenies(t *testing.T) {
	calls := scripted(map[string][]reply{
		"rule":  {{blocks: []block{bash("touch rule")}}},
		"file":  {{blocks: []block{uses("Read", map[string]string{"file_path": "/etc/hosts"})}}},
		"hook":  {{blocks: []block{bash("touch hooked")}}},
		"hook2": {{blocks: []block{bash("touch hooked twice")}}},
		"long":  {{blocks: []block{bash("touch long")}}},
		"mode":  {{blocks: []block{bash("touch mode")}}},
	})
	k := newTalk(t, calls)
	k.configures(map[string]any{"deny": []string{"Bash(touch rule)", "Read(//etc/**)"}, "defaultMode": "dontAsk"}, map[string]string{
		"PreToolUse": `in=$(cat); case "$in" in *twice*) echo "[not] this]: one" >&2; exit 2;; *"touch long"*) printf %200000s | tr " " x >&2; exit 2;; *hooked*) echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"no hooks"}}';; esac`,
	})
	k.opens("")
	for i, x := range []struct{ message, why string }{
		{"rule", "a permission rule doesn't allow it"}, {"file", "a permission rule doesn't allow it"}, {"hook", "no hooks"},
		{"hook2", "[not] this]: one"}, {"long", strings.Repeat("x", 500) + "…"}, {"mode", "the permission mode doesn't allow it"},
	} {
		got := k.inTurn(model.DeliveryID(i+1), x.message)
		is := func(line string) bool { return strings.Contains(line, " failed {") }
		if at := slices.IndexFunc(got, is); at < 0 || !strings.HasSuffix(got[at], fmt.Sprintf(`"denied":%q}`, x.why)) {
			t.Errorf("%s: it shows\n%s", x.message, strings.Join(got, "\n"))
		}
		if slices.ContainsFunc(got, func(line string) bool {
			return strings.Contains(line, "IMPORTANT") || strings.Contains(line, "denied.")
		}) {
			t.Errorf("%s: it shows what is for the model: %q", x.message, got)
		}
	}
}

// The real Claude Code goes on with another model after an error.
func TestAnotherModel(t *testing.T) {
	k := newTalk(t, func(asked apiRequest) reply {
		if asked.Model == firstModel {
			return reply{status: http.StatusBadRequest}
		}
		return echo(asked)
	})
	k.opens("")
	finds(t, "an error", k.inTurn(1, "go"), "InputAccepted",
		"warning in its turn is done: Switched to Opus 5.5 because Opus 5.6 returned an error that could not be retried (400 made up)", "it ends, failed false")
}

const firstModel = "claude-opus-5-6" // that Claude Code has

// The real Claude Code takes back what a model said, to have it say it again, or another one.
func TestSaysAgain(t *testing.T) {
	k := newTalk(t, func(asked apiRequest) reply {
		switch text, _ := asked.last(); {
		case asked.n == 0:
			return reply{stop: "tool_use", blocks: []block{says("half a call")}}
		case (text == "refused" || strings.HasPrefix(text, "Your response above")) && asked.Model == firstModel: // twice
			return reply{stop: "refusal", why: "cyber", blocks: []block{says("I can"), bash("sleep 9")}}
		}
		return echo(asked)
	})
	k.opens("")
	finds(t, "a call that can't be read", k.inTurn(1, "go"), "InputAccepted", "m0/0 says half a call", "m0/0 is done", "m0/0 is hidden", "m1/0 is done", "it ends, failed false")
	got := k.inTurn(2, "refused")
	text := strings.Join(got, "\n")
	if !strings.Contains(text, "\nwarning in its turn is done: Opus 5.6's safeguards flagged this message.") || strings.Count(text, "Switched to Opus 4.8.") != 1 {
		t.Errorf("a refusal shows\n%s", text)
	}
	finds(t, "a refusal", got, "InputAccepted", "m3/0 is done", "m3/0 is hidden", "m4/0 is done", "it ends, failed false")
	if !strings.Contains(text, `m3_1 is hidden {"name":"Bash"`) {
		t.Errorf("the call that was refused stays:\n%s", text)
	}
}

// The real Claude Code runs a person's hooks.
func TestHooks(t *testing.T) {
	k := newTalk(t, scripted(map[string][]reply{
		"tool":     {{blocks: []block{bash("echo hi")}}},
		"undo":     {{blocks: []block{bash("echo undone")}}},
		"delegate": {{blocks: []block{uses("Task", map[string]any{"description": "made up", "prompt": "inner", "subagent_type": "general-purpose", "run_in_background": false})}}},
	}))
	k.configures(map[string]any{"allow": []string{"Bash"}}, map[string]string{
		"SessionStart":  `echo '{"systemMessage":"welcome"}'`,
		"SubagentStart": `echo '{"systemMessage":"off it goes"}'`,
		"SubagentStop":  `test -e ../back || { touch ../back; echo "not yet" >&2; exit 2; }; echo '{"systemMessage":"it is back"}'`,
		"UserPromptExpansion": `case "$(cat)" in *now*) printf '\n  not that one\n' >&2; exit 2;; *halt*) echo '{"continue":false,"stopReason":"no more"}';;
			*) echo '{"decision":"block","reason":"later"}';; esac`,
		"PostToolUse": `case "$(cat)" in *undone*) echo "undo it" >&2; exit 2;; esac`,
		"UserPromptSubmit": `in=$(cat); case "$in" in
			*block*) echo "not on Fridays" >&2; exit 2;;
			*mute*) exit 2;;
			*stop*) echo '{"continue":false,"stopReason":"enough of it"}';;
			*greet*) echo '{"systemMessage":"good day"}';;
			esac`,
		"PreToolUse": `case "$(cat)" in *"echo hi"*) echo '{"continue":false,"stopReason":"no tools"}';; esac`,
		"Stop": `in=$(cat); case "$in" in
			*break*) /no/such/program;;
			*bye*) echo '{"systemMessage":"see you"}';;
			*finish*) echo '{"continue":false,"stopReason":"that is all"}';;
			*more*) test -e ../went || { touch ../went; echo "tests fail" >&2; exit 2; };;
			*again*) test -e ../again || { touch ../again; exit 2; };;
			*blank*) test -e ../blank || { touch ../blank; printf '\n  lint fails\n' >&2; exit 2; };;
			esac`,
	})
	if err := os.Mkdir(filepath.Join(k.config, "commands"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.config, "commands", "mine.md"), []byte("do it $ARGUMENTS"), 0o600); err != nil {
		t.Fatal(err)
	}
	k.opens("")
	ends := "it ends, failed false"
	for i, x := range []struct {
		message string
		want    []string
	}{
		{"greet", []string{"note in no turn is done: SessionStart:startup says: welcome", "InputAccepted", "note in its turn is done: UserPromptSubmit says: good day", ends}},
		{"block", []string{"InputAccepted", "warning in its turn is done: A hook refused the message: not on Fridays", ends}},
		{"stop", []string{"InputAccepted", "warning in its turn is done: A hook stopped the reply: enough of it", ends}},
		{"tool", []string{"InputAccepted", "warning in its turn is done: A hook stopped the reply: no tools", ends}},
		{"break", []string{"warning in its turn is done: A hook failed: Stop: /bin/sh: line 1: /no/such/program: No such file or directory", ends}},
		{"bye", []string{"note in its turn is done: Stop says: see you", ends}},
		{"finish", []string{"warning in its turn is done: A hook stopped the reply: that is all", ends}},
		{"more", []string{"note in its turn is done: A hook had Claude go on: tests fail", ends}},
		{"again", []string{"note in its turn is done: A hook had Claude go on", ends}},
		{"blank", []string{"note in its turn is done: A hook had Claude go on: lint fails", ends}},
		{"/mine now", []string{"InputAccepted", "warning in its turn is done: A hook refused the message: not that one", ends}},
		{"/mine later", []string{"InputAccepted", "warning in its turn is done: A hook refused the message: later", ends}},
		{"/mine halt", []string{"InputAccepted", "warning in its turn is done: A hook stopped the reply: no more", ends}},
		{"mute", []string{"InputAccepted", "warning in its turn is done: A hook refused the message", ends}},
		{"undo", []string{"warning in its turn is done: PostToolUse:Bash objects: undo it", ends}},
		{"delegate", []string{"note in its turn is done: SubagentStart:general-purpose says: off it goes", "warning in its turn is done: SubagentStop objects: not yet",
			"note in its turn is done: SubagentStop says: it is back", ends}},
	} {
		got := k.inTurn(model.DeliveryID(i+1), x.message)
		finds(t, x.message, got, x.want...)
		notices := slices.DeleteFunc(slices.Clone(got), func(line string) bool { return !strings.Contains(line, " turn is done: ") })
		want := slices.DeleteFunc(slices.Clone(x.want), func(line string) bool { return !strings.Contains(line, " turn is done: ") })
		if !slices.Equal(notices, want) {
			t.Errorf("%s: it tells %q", x.message, notices)
		}
	}
}
