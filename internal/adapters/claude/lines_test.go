package claude

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// typed is a Claude Code whose lines the test writes itself, for what the real one says only at times.
type typed struct {
	*talk
	out  *io.PipeWriter
	sent *bufio.Reader // what it gets
}

// attached has yet to open its session. It is for a bubble.
func attached(t *testing.T) *typed {
	in, stdin := io.Pipe()
	stdout, out := io.Pipe()
	k := &typed{&talk{t: t, events: make(chan adapter.Event, 10_000)}, out, bufio.NewReader(in)}
	k.instance, _, _ = Driver{}.Attach(adapter.Process{Input: stdin, Output: stdout, Go: func(do func()) { go do() }}, stream(func(ev adapter.Event) { k.events <- ev }))
	t.Cleanup(func() {
		out.Close()
		in.Close()
		k.instance.Close()
	})
	return k
}

func newTyped(t *testing.T) *typed {
	k := attached(t)
	k.do(adapter.Open{})
	k.gets() // how it is to start
	k.writes(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{}}}`, k.gets()["request_id"]))
	heard[adapter.SessionOpened](k.talk)
	return k
}

func (k *typed) writes(lines ...string) {
	for _, line := range lines {
		if _, err := io.WriteString(k.out, line+"\n"); err != nil {
			k.t.Fatal(err)
		}
	}
	synctest.Wait()
}

func (k *typed) gets() (x map[string]any) {
	k.t.Helper()
	line, err := k.sent.ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &x) != nil {
		k.t.Fatalf("it gets %q: %v", line, err)
	}
	return x
}

// says is what the adapter has said since.
func (k *typed) says() (all []adapter.Event) {
	synctest.Wait()
	for len(k.events) > 0 {
		all = append(all, <-k.events)
	}
	return all
}

// begins runs a turn, and gives its name.
func (k *typed) begins() string {
	k.t.Helper()
	k.sends(1, "", "go")
	uuid := k.gets()["uuid"].(string)
	k.writes(fmt.Sprintf(`{"type":"system","subtype":"status","status":"requesting","uuid":"r","user_message_uuids":[%q]}`, uuid))
	if x, _ := heard[adapter.InputAccepted](k.talk); x.Turn != uuid {
		k.t.Errorf("the turn is %s", x.Turn)
	}
	return uuid
}

const starts = `{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1"}}}`

func begun(kind string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":%q}}}`, kind)
}

func delta(json string) string {
	return `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":` + json + `}}}`
}

// JavaScript's strings are cut anywhere, also inside a character.
func TestHalves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		k.writes(starts, begun("text"))
		for _, x := range []struct{ piece, want string }{
			{`"a\ud83d"`, "a"}, {`"\ude00b"`, "😀b"}, {`"\uD83D"`, ""}, {`"\uDE01"`, "😁"},
			{`"\\ud83d"`, `\ud83d`}, {`"\\\ud83d"`, `\`}, {`"\ude02"`, "😂"}, {`"\ud83d"`, ""}, {`"x"`, "\ufffdx"}, {`"é\n"`, "é\n"}, {`"\ud83d"`, ""},
		} {
			k.writes(delta(x.piece))
			if got := texts(k.withStart(), model.ItemMessage); got != x.want {
				t.Errorf("%s gives %q, want %q", x.piece, got, x.want)
			}
		}
	})
}

// withStart is says, after the item's start.
func (k *typed) withStart() []adapter.Event {
	return append([]adapter.Event{{Says: adapter.ItemUpsert{Item: "m1/0"}}}, k.says()...)
}

func TestLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		long := strings.Repeat("0123456789abcdef", 1<<18) // 4 MB
		for _, piece := range []string{starts + "\nnot JSON\n\n[1]\n" + begun("text")[:20], begun("text")[20:] + "\n" + delta(`"` + long)[:3<<20]} {
			if _, err := io.WriteString(k.out, piece); err != nil {
				t.Fatal(err)
			}
		}
		rest := delta(`"` + long + `"`)
		k.writes(rest[3<<20:])
		if got := texts(k.says(), model.ItemMessage); got != long {
			t.Errorf("a long line gives %d bytes", len(got))
		}
		k.writes(`{"type":"made_up","subtype":"new","uuid":"u1","a":1}`, `{"type":"keep_alive"}`, `{"type":"command_lifecycle"}`,
			`{"type":"system","subtype":"per_turn_effort_changed"}`)
		if got, want := fmt.Sprint(k.says()), fmt.Sprint([]adapter.Event{{Session: 7, Says: adapter.ItemUpsert{
			Item: "u1", Turn: turn, Kind: model.ItemExt, Status: model.ItemDone, Fields: `{"type":"made_up","subtype":"new","uuid":"u1","a":1}`,
		}}}); got != want {
			t.Errorf("a new message gives %s", got)
		}
		// The end of its output is no end of the line.
		if _, err := io.WriteString(k.out, delta(`"last"`)); err != nil {
			t.Fatal(err)
		}
		k.out.Close()
		if got := texts(k.withStart(), model.ItemMessage); got != "last" {
			t.Errorf("a line without an end gives %q", got)
		}
	})
}

// All that Claude Code says that nobody knows is shown, each once.
func TestUnknown(t *testing.T) {
	for name, x := range map[string]struct {
		lines []string
		want  []string
	}{
		"no names":      {[]string{`{"type":"new","a":1}`, `{"type":"newer","a":2}`}, []string{`{"type":"new","a":1}`, `{"type":"newer","a":2}`}},
		"of a subagent": {[]string{`{"type":"new","uuid":"u","parent_tool_use_id":"t"}`}, []string{`{"type":"new","uuid":"u","parent_tool_use_id":"t"}`}},
		"a block": {[]string{
			starts, begun("new_block"), `{"type":"assistant","message":{"id":"m1","content":[{"type":"new_block","x":1}]}}`,
		}, []string{`{"type":"new_block","x":1}`}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := newTyped(t)
				k.writes(x.lines[len(x.lines)-1]) // there is no turn yet to show it in
				if name != "a block" && len(k.says()) > 0 {
					t.Error("it is shown in no turn")
				}
				k = newTyped(t)
				k.begins()
				k.writes(x.lines...)
				items := map[string]bool{}
				var got []string
				for _, ev := range k.says() {
					it := ev.Says.(adapter.ItemUpsert)
					items[it.Item] = true
					got = append(got, it.Fields)
					if it.Kind != model.ItemExt || it.Status != model.ItemDone {
						t.Errorf("it shows %+v", it)
					}
				}
				if !slices.Equal(got, x.want) || len(items) != len(x.want) || items[""] {
					t.Errorf("it shows %q as %v", got, items)
				}
			})
		})
	}
}

// What becomes of the messages that wait, by what Claude Code says of each.
func TestWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		var uuids []string
		for d := range model.DeliveryID(4) {
			k.sends(d+1, "", fmt.Sprint("message ", d+1))
			uuids = append(uuids, k.gets()["uuid"].(string))
		}
		state := func(i int, is string) string {
			return fmt.Sprintf(`{"type":"command_lifecycle","command_uuid":%q,"state":%q}`, uuids[i], is)
		}
		outcomes := func() (got []string) {
			for _, ev := range k.says() {
				got = append(got, fmt.Sprintf("%d %+v", ev.Command, ev.Says))
			}
			return got
		}
		echo := fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q,"message":{"content":"message 2"}}`, uuids[1])
		for _, x := range []struct {
			line string
			want []string
		}{
			{state(0, "queued"), nil},
			{state(1, "started"), nil},
			{echo, nil}, // it isn't in the transcript before the turn runs
			{`{"type":"system","subtype":"status","status":"compacting","uuid":"r"}`, []string{fmt.Sprintf("3 {Delivery:2 Turn:%s}", uuids[1])}},
			{state(1, "completed"), nil},
			{state(2, "cancelled"), []string{"4 {Stale:false}"}},
			{state(3, "completed"), []string{"5 {Stale:false}"}},
			{strings.Replace(echo, uuids[1], uuids[0], 1), []string{fmt.Sprintf("2 {Delivery:1 Turn:%s}", uuids[1])}},
		} {
			k.writes(x.line)
			if got := outcomes(); !slices.Equal(got, x.want) {
				t.Errorf("%s gives %q, not %q", x.line, got, x.want)
			}
		}
	})
}

// These commands go on in another session, which would be lost.
func TestClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		for text, refused := range map[string]bool{"/clear": true, "  /reset now": true, "/NEW\nmore": true, "/newer": false, "say /clear": false, " ": false} {
			k.sends(1, "", text)
			if got := k.says(); (len(got) == 1 && got[0].Says == adapter.InputRejected{}) != refused {
				t.Errorf("%q gives %+v", text, got)
			}
			if !refused {
				k.gets()
			}
		}
	})
}

// A process is cut before it was to open a session: Claude Code never starts.
func TestCutFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := attached(t)
		id := k.do(adapter.Release{Why: model.WhyCut})
		if got := k.says(); len(got) != 1 || got[0].Command != id {
			t.Errorf("it says %+v", got)
		}
		if line, err := k.sent.ReadString('\n'); err != io.EOF {
			t.Errorf("it is sent %q", line)
		}
	})
}

// The session is idle once the turn has a result, and that can come late. Any other idle ends the turn.
func TestIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		first := k.begins()
		const idle = `{"type":"system","subtype":"session_state_changed","state":"idle"}`
		k.writes(`{"type":"result","subtype":"success"}`)
		if x, _ := heard[adapter.TurnEnded](k.talk); x.Turn != first || x.Failed {
			t.Errorf("a result gives %+v", x)
		}
		second := k.begins()
		k.writes(idle)
		if got := k.says(); len(got) > 0 {
			t.Errorf("the first turn's idle gives %+v", got)
		}
		k.writes(starts, begun("text"), delta(`"half"`), idle)
		x, all := heard[adapter.TurnEnded](k.talk)
		if x.Turn != second || x.Failed {
			t.Errorf("an idle without a result gives %+v", x)
		}
		if last, ok := all[len(all)-2].Says.(adapter.ItemUpsert); !ok || last.Status != model.ItemFailed {
			t.Errorf("before that comes %+v", all)
		}
		k.writes(idle, `{"type":"result","subtype":"success"}`)
		if got := k.says(); len(got) > 0 {
			t.Errorf("with no turn they give %+v", got)
		}
	})
}

// Not all replies are streamed. Each block has a name of its own in the session, also after another process had it.
func TestWhole(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.begins()
		whole := func(id, text, parent string) string {
			return fmt.Sprintf(`{"type":"assistant","parent_tool_use_id":%s,"message":{"id":%q,"content":[{"type":"text","text":%q}]}}`, parent, id, text)
		}
		k.writes(starts, begun("text"), delta(`"cut"`), whole("a1", "one", "null"), whole("a1", "two", "null"), whole("a2", "sub", `"t"`), whole("b1", "three", "null"))
		var got []string
		for _, ev := range k.says() {
			switch x := ev.Says.(type) {
			case adapter.ItemUpsert:
				got = append(got, fmt.Sprint(x.Item, " is ", x.Status))
			case adapter.ItemAppend:
				got = append(got, x.Text)
			}
		}
		want := []string{"m1/0 is 0", "cut", "m1/0 is 2", "a1/0 is 0", "one", "a1/0 is 1", "a1/1 is 0", "two", "a1/1 is 1", "b1/0 is 0", "three", "b1/0 is 1"}
		if !slices.Equal(got, want) {
			t.Errorf("it says %q", got)
		}
	})
}

// A thought that only the API can read is a block too, but not shown. A server's tool has its result in the same message.
func TestBlocks(t *testing.T) {
	for _, streamed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			k := newTyped(t)
			turn := k.begins()
			if streamed {
				k.writes(starts)
			}
			for _, b := range []string{
				`{"type":"redacted_thinking","data":"x"}`,
				`{"type":"server_tool_use","id":"s1","name":"web_search","input":{"q":1}}`,
				`{"type":"web_search_tool_result","tool_use_id":"s1","content":[{"type":"text","text":"found"}]}`,
				`{"type":"text","text":"hi"}`,
			} {
				if kind := read[block]([]byte(b)).Type; streamed && kind != "text" {
					k.writes(fmt.Sprintf(`{"type":"stream_event","event":{"type":"content_block_start","content_block":%s}}`, b))
				} else if streamed {
					k.writes(begun(kind), delta(`""`), delta(`"hi"`))
				}
				k.writes(fmt.Sprintf(`{"type":"assistant","message":{"id":"m1","content":[%s]}}`, b))
			}
			var got []adapter.Says
			for _, ev := range k.says() {
				if len(got) == 0 || got[len(got)-1] != ev.Says { // the call is there twice, with what it has by then
					got = append(got, ev.Says)
				}
			}
			tool := adapter.ItemUpsert{Item: "s1", Turn: turn, Kind: model.ItemTool, Fields: `{"name":"web_search","input":{"q":1}}`}
			text := adapter.ItemUpsert{Item: "m1/3", Turn: turn}
			is := func(it adapter.ItemUpsert, how model.ItemStatus) adapter.ItemUpsert { it.Status = how; return it }
			if want := []adapter.Says{
				tool, adapter.ItemAppend{Item: "s1", Text: "found"}, is(tool, model.ItemDone),
				text, adapter.ItemAppend{Item: "m1/3", Text: "hi"}, is(text, model.ItemDone),
			}; !slices.Equal(got, want) {
				t.Errorf("streamed %v, it says\n%+v, not\n%+v", streamed, got, want)
			}
		})
	}
}

// The connection to the API broke amid a block, and Claude Code tries again.
func TestAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		k.writes(starts, begun("text"), delta(`"half"`), strings.Replace(starts, "m1", "m2", 1), begun("text"), delta(`"whole"`))
		var got []adapter.Says
		for _, ev := range k.says() {
			got = append(got, ev.Says)
		}
		first, second := adapter.ItemUpsert{Item: "m1/0", Turn: turn}, adapter.ItemUpsert{Item: "m2/0", Turn: turn}
		cut := first
		cut.Status = model.ItemFailed
		if want := []adapter.Says{first, adapter.ItemAppend{Item: "m1/0", Text: "half"}, cut, second, adapter.ItemAppend{Item: "m2/0", Text: "whole"}}; !slices.Equal(got, want) {
			t.Errorf("it says\n%+v, not\n%+v", got, want)
		}
	})
}

// The names of a message's blocks are those that its transcript gives. A tool that has no result by the end failed.
func TestTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		tool := `{"type":"tool_use","id":"t1","name":"Bash","input":%s}`
		stream := `{"type":"stream_event","event":{"type":"content_block_start","content_block":` + tool + `}}`
		whole := `{"type":"assistant","message":{"id":"m1","content":[` + tool + `]}}`
		k.writes(starts, fmt.Sprintf(stream, "{}"), fmt.Sprintf(whole, `{"command":"x"}`), begun("text"), delta(`"after"`), `{"type":"result","subtype":"success"}`)
		var got []adapter.Says
		for _, ev := range k.says() {
			got = append(got, ev.Says)
		}
		text := adapter.ItemUpsert{Item: "m1/1", Turn: turn}
		is := func(it adapter.ItemUpsert, how model.ItemStatus) adapter.ItemUpsert { it.Status = how; return it }
		called := adapter.ItemUpsert{Item: "t1", Turn: turn, Kind: model.ItemTool, Fields: `{"name":"Bash","input":{}}`}
		full := called
		full.Fields = `{"name":"Bash","input":{"command":"x"}}`
		want := []adapter.Says{called, full, text, adapter.ItemAppend{Item: "m1/1", Text: "after"}, is(text, model.ItemFailed), is(full, model.ItemFailed), adapter.TurnEnded{Turn: turn}}
		if !slices.Equal(got, want) {
			t.Errorf("it says\n%+v, not\n%+v", got, want)
		}
	})
}

// That the request to the API names the messages isn't documented. Without it they are accepted as they are echoed.
func TestEcho(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.sends(5, "", "go")
		k.writes(`{"type":"system","subtype":"status","status":"requesting","uuid":"r1"}`,
			fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q,"message":{"content":"go"}}`, k.gets()["uuid"]))
		if x, _ := heard[adapter.InputAccepted](k.talk); x != (adapter.InputAccepted{Delivery: 5, Turn: "r1"}) {
			t.Errorf("it accepts %+v", x)
		}
	})
}

// In auto mode a turn that did all that it could is an error, only since something couldn't be checked.
func TestFailed(t *testing.T) {
	for line, want := range map[string]bool{
		`{"is_error":true,"terminal_reason":"completed"}`:                                                        true,
		`{"is_error":true,"terminal_reason":"completed","permission_denials":[{}]}`:                              true,
		`{"is_error":true,"terminal_reason":"completed","permission_denials":[{},{"auto_mode_unchecked":true}]}`: false,
		`{"is_error":true,"terminal_reason":"api_error","permission_denials":[{"auto_mode_unchecked":true}]}`:    true,
		`{"is_error":true,"terminal_reason":"aborted_tools"}`:                                                    false,
		`{}`: false,
	} {
		if got := read[result]([]byte(line)).failed("success"); got != want {
			t.Errorf("%s failed: %v", line, got)
		}
	}
}

// Claude Code also begins turns by itself.
func TestOwnTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.writes(`{"type":"system","subtype":"status","status":"requesting","uuid":"r1"}`, starts, begun("text"), delta(`"hi"`))
		if got := k.says(); got[0].Says != (adapter.TurnStarted{Turn: "r1"}) || texts(got, model.ItemMessage) != "hi" {
			t.Errorf("it says %+v", got)
		}
		k.writes(`{"type":"result","subtype":"error_during_execution"}`)
		if x, _ := heard[adapter.TurnEnded](k.talk); x != (adapter.TurnEnded{Turn: "r1", Failed: true}) {
			t.Errorf("it ends as %+v", x)
		}
	})
}

// A process isn't given up while it does something, but by a person, or for good.
func TestRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		outcome := func(why model.Why) string {
			id := k.do(adapter.Release{Why: why})
			for _, ev := range k.says() {
				if ev.Command == id {
					return fmt.Sprintf("%T", ev.Says)
				}
			}
			return "nothing"
		}
		k.begins()
		if got := outcome(model.WhyPerson); got != "adapter.Failed" {
			t.Errorf("during a turn, %s", got)
		}
		k.writes(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"b"},{"task_id":"c"}]}`, `{"type":"result","subtype":"success"}`)
		if got := outcome(model.WhyIdle); got != "adapter.Failed" {
			t.Errorf("with a task in the background, %s", got)
		}
		if got := outcome(model.WhyPerson); got != "nothing" {
			t.Errorf("for a person, before those have ended, %s", got)
		}
		for i, task := range []string{"b", "c"} {
			q := k.gets()
			if is := q["request"].(map[string]any); is["subtype"] != "stop_task" || is["task_id"] != task {
				t.Errorf("then it is told to %v", is)
			}
			k.writes(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, q["request_id"]))
			if i == 0 { // and the agent goes on with what came of that one
				k.writes(`{"type":"system","subtype":"status","status":"requesting","uuid":"r"}`)
			}
		}
		var got []string
		for _, ev := range k.says() {
			got = append(got, fmt.Sprintf("%T", ev.Says))
		}
		if want := []string{"adapter.TurnStarted", "adapter.TurnEnded", "adapter.Done"}; !slices.Equal(got, want) {
			t.Errorf("then it says %v, not %v", got, want)
		}
		if is := k.gets()["request"].(map[string]any); is["subtype"] != "end_session" {
			t.Errorf("last it is told to %v", is)
		}
		if _, err := k.sent.ReadByte(); err != io.EOF {
			t.Errorf("it isn't told that this was all: %v", err)
		}
	})
}

// A turn's result answers none of our requests.
func TestResultFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.do(adapter.Interrupt{Turn: k.begins()})
		id := k.gets()["request_id"]
		k.writes(`{"type":"result","subtype":"success"}`)
		k.shows("the result", "it ends, failed false")
		k.writes(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q}}`, id))
		k.shows("the answer", "Done")
	})
}

// What Claude Code is to do later ends with its process, so that is kept until none is left. A turn that is stopped or
// fails has no hook that would say so.
func TestScheduled(t *testing.T) {
	const done, fails = `{"type":"result","subtype":"success"}`, `{"type":"result","subtype":"error_during_execution"}`
	hook := func(crons string) string {
		return `{"type":"control_request","request_id":"h1","request":{"subtype":"hook_callback","callback_id":"hook_0","input":{"hook_event_name":"Stop","session_crons":` + crons + `}}}`
	}
	calls := func(tool, input string, failed bool) []string {
		return []string{
			fmt.Sprintf(`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"t1","name":%q,"input":{%s}}]}}`, tool, input),
			fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":%v,"content":"r"}]}}`, failed),
		}
	}
	for name, x := range map[string]struct {
		turns [][]string
		kept  bool
	}{
		"a loop":                {[][]string{{hook(`[{"id":"c"}]`), done}}, true},
		"none":                  {[][]string{{hook(`[]`), done}}, false},
		"one that is over":      {[][]string{{hook(`[{"id":"c"}]`), done}, {hook(`[]`), done}}, false},
		"after a reply without": {[][]string{{hook(`[{"id":"c"}]`), done}, {fails}}, true},
		"made as it failed":     {[][]string{append(calls("CronCreate", ``, false), fails)}, true},
		"a wakeup too":          {[][]string{append(calls("ScheduleWakeup", ``, false), fails)}, true},
		"the end of one":        {[][]string{append(calls("ScheduleWakeup", `"stop":true`, false), fails)}, false},
		"not made":              {[][]string{append(calls("CronCreate", ``, true), fails)}, false},
		"another tool":          {[][]string{append(calls("CronList", ``, false), fails)}, false},
		"taken back":            {[][]string{append(calls("ScheduleWakeup", ``, false), hook(`[]`), done)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := newTyped(t)
				for _, lines := range x.turns {
					k.begins()
					k.writes(lines...)
					if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "hook_callback") }) {
						if got := fmt.Sprint(k.gets()["response"]); got != "map[request_id:h1 response:map[] subtype:success]" {
							t.Errorf("the hook answers %s", got)
						}
					}
				}
				k.says()
				for _, why := range []model.Why{model.WhyIdle, model.WhyWarm} {
					k.do(adapter.Release{Why: why})
					if _, kept := k.says()[0].Says.(adapter.Failed); kept != x.kept {
						t.Errorf("it is kept: %v", kept)
					}
					if !x.kept {
						return // it is gone
					}
				}
				k.do(adapter.Release{Why: model.WhyPerson})
				if got := k.says(); len(got) != 1 || fmt.Sprintf("%T", got[0].Says) != "adapter.Done" {
					t.Errorf("for a person it says %+v", got)
				}
			})
		})
	}
}

func TestNoStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := attached(t)
		id := k.do(adapter.Open{})
		k.gets()
		k.writes(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"error","request_id":%q,"error":"made up"}}`, k.gets()["request_id"]))
		if got := k.says(); len(got) != 1 || got[0].Command != id || fmt.Sprintf("%T", got[0].Says) != "adapter.Failed" {
			t.Errorf("it says %+v", got)
		}
	})
}

// A turn can end before a Stop of it comes, which then mustn't end the next one.
func TestLateStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		first := k.begins()
		k.writes(`{"type":"result","subtype":"success"}`, `{"type":"system","subtype":"status","status":"requesting","uuid":"r1"}`)
		k.says()
		id := k.do(adapter.Interrupt{Turn: first})
		if got := k.says(); len(got) != 1 || got[0].Command != id || fmt.Sprintf("%T", got[0].Says) != "adapter.Failed" {
			t.Errorf("it says %+v", got)
		}
	})
}

// Once a session is cut nothing before it has an outcome any more, and nothing is said of it.
func TestCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		turn := k.begins()
		k.sends(2, turn, "steer")
		steer := k.gets()["uuid"]
		k.do(adapter.Interrupt{Turn: turn})
		stop := k.gets()["request_id"]
		cut := k.do(adapter.Release{Why: model.WhyCut})
		synctest.Wait()
		k.writes(fmt.Sprintf(`{"type":"user","isReplay":true,"uuid":%q,"message":{"content":"steer"}}`, steer),
			fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%q,"response":{"cancelled":[%q]}}}`, stop, steer),
			`{"type":"result","subtype":"success"}`, `{"type":"system","subtype":"status","status":"requesting","uuid":"r"}`,
			`{"type":"control_request","request_id":"late","request":{"subtype":"can_use_tool"}}`)
		if got := k.says(); len(got) != 1 || got[0].Command != cut {
			t.Errorf("it says %+v", got)
		}
	})
}

// All of a message arrives, in its order, with what was said elsewhere before it.
func TestContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newTyped(t)
		k.do(adapter.Prompt{Delivery: 9, Message: adapter.Message{Text: "look <at> \u2028 日本", Files: []adapter.File{
			{Name: "a.png", Type: "image/png", Data: []byte("\x89png")},
			{Name: "b.pdf", Type: "application/pdf", Data: []byte("%PDF\xff")},
			{Name: "c.go", Type: "text/x-go", Data: []byte("package c")},
		}}, Missed: []adapter.Turn{{Agent: "codex", Asked: []adapter.Message{{Text: "before?", Files: []adapter.File{{Name: "old.txt"}}}}, Answer: "yes, before"}, {Agent: "silent"}}})
		got := k.gets()
		if d, ok := deliveryOf(got["uuid"].(string)); !ok || d != 9 {
			t.Errorf("it is called %v", got["uuid"])
		}
		if parent, has := got["parent_tool_use_id"]; !has || parent != nil {
			t.Error("it doesn't say that it is for no subagent")
		}
		blocks := got["message"].(map[string]any)["content"].([]any)
		if text := blocks[0].(map[string]any)["text"].(string); !strings.Contains(text, "The user: before?") || !strings.Contains(text, "codex: yes, before") || !strings.Contains(text, "old.txt") || strings.Contains(text, "silent") {
			t.Errorf("before it, it says %q", text)
		}
		encoded := base64.StdEncoding.EncodeToString
		if got, want := fmt.Sprint(blocks[1:]), "[map[source:map[data:"+encoded([]byte("\x89png"))+" media_type:image/png type:base64] type:image] "+
			"map[source:map[data:"+encoded([]byte("%PDF\xff"))+" media_type:application/pdf type:base64] title:b.pdf type:document] "+
			"map[source:map[data:package c media_type:text/plain type:text] title:c.go type:document] map[text:look <at> \u2028 日本 type:text]]"; got != want {
			t.Errorf("it is\n%s\nnot\n%s", got, want)
		}
		id := k.do(adapter.Prompt{Delivery: 10, Message: adapter.Message{Text: "and", Files: []adapter.File{{Name: "d.zip", Type: "application/zip", Data: []byte("PK\xff")}}}})
		if got := k.says(); len(got) != 1 || got[0].Command != id || got[0].Says != (adapter.InputRejected{}) {
			t.Errorf("one that it can't read gives %+v", got)
		}
	})
}

func TestNames(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range []model.DeliveryID{0, 1, 0xfff, 0x1000, 1<<40 + 12345, 1<<60 - 1} {
		for range 3 {
			name := uuidOf(d)
			if got, ok := deliveryOf(name); !ok || got != d || seen[name] {
				t.Errorf("%d is called %s, which is %d", d, name, got)
			}
			seen[name] = true
		}
	}
	for _, name := range []string{newUUID(), "", "x"} {
		if d, ok := deliveryOf(name); ok {
			t.Errorf("%q is taken for message %d", name, d)
		}
	}
}

// BenchmarkText is a piece of a reply.
func BenchmarkText(b *testing.B) {
	a := newAlone()
	a.out = stream(func(adapter.Event) {})
	a.writes(`{"type":"system","subtype":"status","status":"requesting","uuid":"r"}`)
	a.writes(starts)
	a.writes(begun("text"))
	line := []byte(delta(`"some words of a reply, "`))
	b.ReportAllocs()
	for b.Loop() {
		a.hears(line)
	}
}

// BenchmarkResult is a tool that read a file of 1 MB.
func BenchmarkResult(b *testing.B) {
	a := newAlone()
	a.out = stream(func(adapter.Event) {})
	a.writes(`{"type":"system","subtype":"status","status":"requesting","uuid":"r"}`)
	call := []byte(`{"type":"assistant","message":{"id":"m","content":[{"type":"tool_use","id":"t","name":"Read","input":{}}]}}`)
	text, _ := json.Marshal(strings.Repeat("\tif err != nil { // a \"line\"\n", 1<<15))
	line := []byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":` + string(text) + `}]}}`)
	b.SetBytes(int64(len(line)))
	b.ReportAllocs()
	for b.Loop() {
		a.hears(call)
		a.hears(line)
	}
}
