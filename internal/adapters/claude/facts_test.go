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
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// echo is a model that repeats the message.
func echo(asked apiRequest) reply {
	text, _ := asked.last()
	return reply{blocks: []block{says("you said " + text)}}
}

// scripted is a model that has a reply for each message, and one more for each result of a tool after it.
func scripted(replies map[string][]reply) func(apiRequest) reply {
	return func(asked apiRequest) reply {
		text, results := asked.last()
		if all := replies[text]; results < len(all) {
			return all[results]
		}
		return echo(asked)
	}
}

var allowed = adapter.Answer{Choice: yes}

func TestChat(t *testing.T) {
	k := newTalk(t, scripted(map[string][]reply{
		"use it": {{blocks: []block{{Type: "thinking", Thinking: "hm|, 😀."}, says("I will"), bash("echo made > up")}}, {blocks: []block{says("it is|\n\"done\" 😀")}}},
	}))
	opened := k.opens("")
	if !opened.New || opened.Session == "" {
		t.Errorf("it opens %+v", opened)
	}
	k.sends(1, "", "use it")
	accepted, before := heard[adapter.InputAccepted](k)
	if accepted.Delivery != 1 || len(before) != 1 {
		t.Errorf("first it says %+v", before)
	}
	asked, _ := heard[adapter.RequestOpened](k)
	if asked.Turn != accepted.Turn || asked.Kind != model.ReqPermission {
		t.Errorf("it asks %+v", asked)
	}
	k.do(adapter.Respond{Request: asked.Request, Answer: allowed})
	ended, rest := heard[adapter.TurnEnded](k)
	if ended != (adapter.TurnEnded{Turn: accepted.Turn}) {
		t.Errorf("it ends with %+v", ended)
	}
	if got := texts(rest, model.ItemMessage); got != "it is\n\"done\" 😀" {
		t.Errorf("it says %q", got)
	}
	k.sends(2, "", "and this?")
	if next, _ := heard[adapter.InputAccepted](k); next.Delivery != 2 || next.Turn == accepted.Turn {
		t.Errorf("then it accepts %+v", next)
	}
	if _, rest := heard[adapter.TurnEnded](k); texts(rest, model.ItemMessage) != "you said and this?" {
		t.Errorf("then it says %+v", rest)
	}
	if k.do(adapter.Release{}); true {
		heard[adapter.Done](k)
	}

	// Another process goes on with it.
	k.stop()
	again := k.opens(opened.Session, 1, 2, 3)
	if again.New || again.Session != opened.Session || !slices.Equal(again.Has, []model.Has{model.HasIt, model.HasIt, model.HasNot}) {
		t.Errorf("it opens again as %+v", again)
	}
	k.sends(3, "", "still there?")
	heard[adapter.TurnEnded](k)
	all := k.model.requests()
	if last := all[len(all)-1]; !strings.Contains(strings.Join(last.says(), "|"), "and this?") {
		t.Errorf("the model is only told %q", last.says())
	} else if !strings.Contains(last.client, "mai") { // which the plan's limits go by
		t.Errorf("the client is called %q", last.client)
	}
}

// A message that Claude Code was killed over the moment it took it is in its session, so that it isn't sent again: this
// needs CLAUDE_CODE_EAGER_FLUSH.
func TestFlush(t *testing.T) {
	k := newTalk(t, echo)
	killed := make(chan struct{})
	k.now = func(ev adapter.Event) {
		if _, ok := ev.Says.(adapter.InputAccepted); ok {
			go func() {
				k.stop()
				close(killed)
			}()
		}
	}
	opened := k.opens("")
	k.sends(1, "", "first")
	<-killed
	k.now = nil
	if again := k.opens(opened.Session, 1); again.New || again.Has[0] != model.HasIt {
		t.Errorf("then it opens as %+v", again)
	}
}

// Steers that Claude Code hasn't read by the end of the turn run together, as one message of the next turn.
func TestMerged(t *testing.T) {
	k := newTalk(t, func(asked apiRequest) reply {
		if text, _ := asked.last(); text == "first" {
			return reply{pause: 300 * time.Millisecond, blocks: []block{says("a|b|c")}}
		}
		return echo(asked)
	})
	opened := k.opens("")
	k.sends(1, "", "first")
	first, _ := heard[adapter.InputAccepted](k)
	k.sends(2, first.Turn, "second")
	k.sends(3, first.Turn, "third")
	heard[adapter.TurnEnded](k)
	second, _ := heard[adapter.InputAccepted](k)
	third, _ := heard[adapter.InputAccepted](k)
	if second.Delivery != 2 || third.Delivery != 3 || second.Turn == first.Turn || third.Turn != second.Turn {
		t.Errorf("they run as %+v and %+v", second, third)
	}
	heard[adapter.TurnEnded](k)
	k.stop()
	if again := k.opens(opened.Session, 1, 2, 3); slices.Contains(again.Has, model.HasNot) {
		t.Errorf("then it has %v", again.Has)
	}
}

// A steer is read with the result of the next tool, or, while a person is asked, once the turn is over: sooner it would
// take the question away.
func TestSteer(t *testing.T) {
	replies := scripted(map[string][]reply{"first": {{blocks: []block{bash("touch made-up; sleep 0.3")}}}})
	k := newTalk(t, replies)
	opened := k.opens("")
	k.sends(1, "", "first")
	asked, _ := heard[adapter.RequestOpened](k)
	k.sends(2, asked.Turn, "while it asks")
	k.do(adapter.Respond{Request: asked.Request, Answer: allowed})
	heard[adapter.Done](k)
	k.sends(3, asked.Turn, "while it runs")
	steer, _ := heard[adapter.InputAccepted](k)
	if steer.Delivery != 3 || steer.Turn != asked.Turn {
		t.Errorf("while the tool runs it accepts %+v", steer)
	}
	heard[adapter.TurnEnded](k)
	if later, _ := heard[adapter.InputAccepted](k); later.Delivery != 2 || later.Turn == asked.Turn {
		t.Errorf("after the turn it accepts %+v", later)
	}
	heard[adapter.TurnEnded](k)
	k.stop()
	if again := k.opens(opened.Session, 1, 2, 3); slices.Contains(again.Has, model.HasNot) {
		t.Errorf("then it has %v", again.Has)
	}
}

// Stop ends the turn, whatever it does, and what Claude Code hasn't read by then never runs. The next message does.
func TestStop(t *testing.T) {
	t.Parallel()
	for name, x := range map[string]struct {
		reply reply
		when  func(k *talk) string // and which turn
	}{
		"text": {reply{hangs: true, blocks: []block{says("so|far")}}, func(k *talk) string {
			heard[adapter.ItemAppend](k)
			item, _ := heard[adapter.ItemAppend](k)
			return item.Item
		}},
		"no text yet": {reply{hangs: true, blocks: []block{says("")}}, func(k *talk) string { return "" }},
		"request": {reply{blocks: []block{bash("touch made-up")}}, func(k *talk) string {
			heard[adapter.RequestOpened](k)
			return ""
		}},
		"tool": {reply{blocks: []block{bash("touch made-up; sleep 20")}}, func(k *talk) string {
			asked, _ := heard[adapter.RequestOpened](k)
			k.do(adapter.Respond{Request: asked.Request, Answer: allowed})
			heard[adapter.Done](k)
			return ""
		}},
	} {
		t.Run(name, func(t *testing.T) {
			k := newTalk(t, scripted(map[string][]reply{"first": {x.reply, x.reply}}))
			k.opens("")
			k.sends(1, "", "first")
			first, _ := heard[adapter.InputAccepted](k)
			x.when(k)
			k.sends(2, first.Turn, "unread")
			stop := k.do(adapter.Interrupt{Turn: first.Turn})
			k.sends(3, first.Turn, "too late")
			_, all := heard[adapter.TurnEnded](k)
			outcomes := map[model.EffectID]adapter.Says{}
			for len(outcomes) < 3 { // of the steers and the Stop
				for _, ev := range all {
					if ev.Command != 0 && ev.Command >= stop-1 {
						outcomes[ev.Command] = ev.Says
					}
				}
				if len(outcomes) < 3 {
					all = []adapter.Event{<-k.events}
				}
			}
			if want := map[model.EffectID]adapter.Says{stop - 1: adapter.InputRejected{}, stop: adapter.Done{}, stop + 1: adapter.InputRejected{}}; fmt.Sprint(outcomes) != fmt.Sprint(want) {
				t.Errorf("the outcomes are %+v", outcomes)
			}
			k.sends(4, "", "next")
			if next, _ := heard[adapter.InputAccepted](k); next.Delivery != 4 {
				t.Errorf("then it accepts %+v", next)
			}
			if ended, _ := heard[adapter.TurnEnded](k); ended.Failed {
				t.Error("the next turn fails")
			}
			for _, asked := range k.model.requests() {
				if told := strings.Join(asked.says(), "|"); strings.Contains(told, "unread") || strings.Contains(told, "too late") {
					t.Errorf("the model is told %q", told)
				}
			}
		})
	}
}

// Claude Code says that it compacts before it says that it read the message.
func TestCompact(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprint("stopped ", stopped), func(t *testing.T) {
			k := newTalk(t, func(asked apiRequest) reply {
				if text, _ := asked.last(); strings.HasPrefix(text, "CRITICAL") || strings.Contains(text, "summary") {
					return reply{hangs: stopped, blocks: []block{says("<summary>made up</summary>")}}
				}
				return echo(asked)
			})
			k.opens("")
			k.sends(1, "", "first")
			heard[adapter.TurnEnded](k)
			k.sends(2, "", "/compact")
			turn, _ := heard[adapter.InputAccepted](k)
			if turn.Delivery != 2 {
				t.Errorf("it accepts %+v", turn)
			}
			if stopped {
				k.do(adapter.Interrupt{Turn: turn.Turn})
			}
			if ended, _ := heard[adapter.TurnEnded](k); ended != (adapter.TurnEnded{Turn: turn.Turn}) {
				t.Errorf("it ends as %+v", ended)
			}
			k.sends(3, "", "next")
			if next, _ := heard[adapter.InputAccepted](k); next.Delivery != 3 {
				t.Errorf("then it accepts %+v", next)
			}
			heard[adapter.TurnEnded](k)
		})
	}
}

// Whatever Claude Code does with a message itself, it is accepted, and its turn ends.
func TestCommands(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"/usage": "cost", "/nonsense": "you said /nonsense", "blocked": "", "stopped": "",
	} {
		t.Run(text, func(t *testing.T) {
			k := newTalk(t, echo)
			k.checks(map[string]string{"blocked": `exit 2`, "stopped": `echo '{"continue":false,"stopReason":"made up"}'`}[text])
			k.opens("")
			k.sends(1, "", text)
			accepted, _ := heard[adapter.InputAccepted](k)
			ended, all := heard[adapter.TurnEnded](k)
			if ended != (adapter.TurnEnded{Turn: accepted.Turn}) {
				t.Errorf("it ends as %+v", ended)
			}
			if got := texts(all, model.ItemMessage); !strings.Contains(got, want) || want == "" && got != "" {
				t.Errorf("it says %q", got)
			}
		})
	}
}

// checks has a hook of the person's look at each message, with a command that has the message as its input.
func (k *talk) checks(command string) {
	settings, _ := json.Marshal(map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{
		map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "true; " + command}}},
	}}})
	if err := os.WriteFile(filepath.Join(k.config, "settings.json"), settings, 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// A steer that the person's hook refuses never runs, and the turn goes on.
func TestRefused(t *testing.T) {
	k := newTalk(t, scripted(map[string][]reply{"first": {{blocks: []block{bash("sleep 0.2")}}}}))
	k.checks("if grep -q unwanted; then echo not that >&2; exit 2; fi")
	k.opens("")
	k.sends(1, "", "first")
	first, _ := heard[adapter.InputAccepted](k)
	k.sends(2, first.Turn, "unwanted")
	heard[adapter.InputRejected](k)
	ended, all := heard[adapter.TurnEnded](k)
	if ended != (adapter.TurnEnded{Turn: first.Turn}) {
		t.Errorf("it ends as %+v", ended)
	}
	finds(t, "the hook", shown(all), "warning in its turn is done: A hook refused the message: not that")
}

// What a person answers reaches the model, and Claude Code does it.
func TestAnswers(t *testing.T) {
	t.Parallel()
	asks := func(k *talk, want string, x adapter.Answer) adapter.Ask {
		k.t.Helper()
		asked, _ := heard[adapter.RequestOpened](k)
		var labels []string
		for _, c := range asked.Ask.Choices {
			labels = append(labels, c.Label)
		}
		if got := strings.Join(labels, " | "); got != want {
			k.t.Errorf("it offers %s", got)
		}
		k.do(adapter.Respond{Request: asked.Request, Answer: x})
		return asked.Ask
	}
	// ends is what the model is told of each tool, once the turn is over.
	ends := func(k *talk) (results []string) {
		k.t.Helper()
		if _, before := heard[adapter.TurnEnded](k); slices.ContainsFunc(before, func(ev adapter.Event) bool {
			_, asks := ev.Says.(adapter.RequestOpened)
			return asks
		}) {
			k.t.Error("it asks once more")
		}
		all := k.model.requests()
		for _, m := range all[len(all)-1].Messages {
			for _, b := range m.Content {
				if b.Type == "tool_result" {
					results = append(results, b.Content.text())
				}
			}
		}
		return results
	}
	begins := func(t *testing.T, blocks ...block) *talk {
		var replies []reply
		for _, b := range blocks {
			replies = append(replies, reply{blocks: []block{b}})
		}
		k := newTalk(t, scripted(map[string][]reply{"go": replies}))
		k.opens("")
		k.sends(1, "", "go")
		return k
	}
	write := func(name string) block {
		return uses("Write", map[string]string{"file_path": name, "content": "made up"})
	}

	t.Run("for good", func(t *testing.T) {
		k := begins(t, write("a.txt"), write("b.txt"))
		asks(k, "Yes | Yes, allow all edits during this session | No", adapter.Answer{Choice: always})
		ends(k)
		if _, err := os.Stat(filepath.Join(k.folder, "b.txt")); err != nil {
			t.Error("the second file isn't written")
		}
	})
	t.Run("just once", func(t *testing.T) {
		k := begins(t, write("a.txt"), write("b.txt"))
		for range 2 {
			asks(k, "Yes | Yes, allow all edits during this session | No", allowed)
		}
		ends(k)
	})
	t.Run("a folder of git's", func(t *testing.T) { // what it suggests doesn't have it ask any less
		k := begins(t, write(".git/a"), write(".git/b"), bash("echo 1 > .git/c"))
		for range 3 {
			asks(k, "Yes | No", allowed)
		}
		ends(k)
	})
	t.Run("a command that writes", func(t *testing.T) { // a folder for it is no use before it may write at all
		k := begins(t, bash("echo x > ../a"), write("b.txt"), bash("echo x > ../a"), bash("echo y > ../c"))
		asks(k, "Yes | No", allowed)
		asks(k, "Yes | Yes, allow all edits during this session | No", adapter.Answer{Choice: always})
		asks(k, "Yes | Yes, and allow access to "+filepath.Base(filepath.Dir(k.folder))+"/ and echo x * commands | No", adapter.Answer{Choice: always})
		ends(k)
	})
	t.Run("no, and why", func(t *testing.T) {
		k := begins(t, write("a.txt"))
		asks(k, "Yes | Yes, allow all edits during this session | No", adapter.Answer{Choice: no, Text: "call it <b>"})
		if got := ends(k); len(got) != 1 || !strings.HasSuffix(got[0], "the user said:\ncall it <b>") {
			t.Errorf("the model is told %q", got)
		}
	})
	t.Run("questions", func(t *testing.T) {
		type fields map[string]any
		k := begins(t, uses("AskUserQuestion", fields{"questions": []fields{
			{"question": "One?", "header": "O", "multiSelect": false, "options": []fields{{"label": "Red", "description": "r"}, {"label": "Blue", "description": "b"}}},
			{"question": "Two?", "header": "T", "multiSelect": true, "options": []fields{{"label": "Cat", "description": "c"}, {"label": "Dog, big", "description": "d"}}},
			{"question": "Three?", "header": "H", "multiSelect": false, "options": []fields{{"label": "Up", "description": "u"}, {"label": "Down", "description": "o"}}},
		}}))
		asked := asks(k, "Send | Skip", adapter.Answer{Choice: send, Answers: []adapter.Given{{Picks: []int{1}, Text: "a dark one"}, {Picks: []int{0, 1}, Text: "  a \"cow\",\n\tor <two>"}, {}}})
		if len(asked.Questions) != 3 || asked.Questions[2].Text != "Three?" {
			t.Errorf("it asks %+v", asked)
		}
		got := ends(k)
		for _, want := range []string{`"One?"="Blue" notes: a dark one`, "\"Two?\"=\"Cat, \"Dog, big\"\" notes:   a \"cow\",\n\tor <two>", "skipped question 3"} {
			if len(got) != 1 || !strings.Contains(got[0], want) {
				t.Errorf("the model is told %q, not %s", got, want)
			}
		}
	})
	t.Run("skip", func(t *testing.T) {
		k := begins(t, uses("AskUserQuestion", map[string]any{"questions": []any{map[string]any{
			"question": "One?", "header": "O", "multiSelect": false,
			"options": []any{map[string]string{"label": "Red", "description": "r"}, map[string]string{"label": "Blue", "description": "b"}},
		}}}))
		asks(k, "Send | Skip", adapter.Answer{Choice: skip})
		if got := ends(k); len(got) != 1 || got[0] != "The user did not answer the questions." {
			t.Errorf("the model is told %q", got)
		}
	})
	t.Run("plan", func(t *testing.T) {
		replies := []func(plan string) block{
			func(string) block { return uses("EnterPlanMode", map[string]string{}) },
			func(plan string) block {
				return uses("Write", map[string]string{"file_path": plan, "content": "# The plan"})
			},
			func(string) block { return uses("ExitPlanMode", map[string]string{}) },
			func(string) block { return uses("ExitPlanMode", map[string]string{}) },
			func(string) block { return write("a.txt") },
		}
		k := newTalk(t, func(asked apiRequest) reply {
			_, results := asked.last()
			if results >= len(replies) {
				return echo(asked)
			}
			all, _ := json.Marshal(asked.Messages)
			file := string(regexp.MustCompile(`/[^ "]*/plans/[^ "]*\.md`).Find(all))
			return reply{blocks: []block{replies[results](file)}}
		})
		k.opens("")
		k.sends(1, "", "go")
		asked := asks(k, "Yes | No, keep planning", adapter.Answer{Choice: no, Text: "make it <short>"})
		if asked.Text != "# The plan" {
			t.Errorf("it asks %+v", asked)
		}
		asks(k, "Yes | No, keep planning", allowed)
		asks(k, "Yes | Yes, allow all edits during this session | No", allowed) // as before the plan
		got := ends(k)
		if len(got) != 5 || !strings.HasSuffix(got[2], "the user said:\nmake it <short>") || !strings.Contains(got[3], "approved") {
			t.Errorf("the model is told %q", got)
		}
	})
}

// What a subagent does on its own isn't shown as the agent's, but its requests are.
func TestSubagent(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, background bool) (*talk, string) {
		k := newTalk(t, scripted(map[string][]reply{
			"first": {{blocks: []block{uses("Task", map[string]any{
				"description": "made up", "prompt": "inner", "subagent_type": "general-purpose", "run_in_background": background,
			})}}},
			"inner": {{blocks: []block{says("not shown"), bash("echo 3 > made-up")}}, {blocks: []block{says("its result")}}},
		}))
		k.opens("")
		k.sends(1, "", "first")
		turn, _ := heard[adapter.InputAccepted](k)
		return k, turn.Turn
	}
	t.Run("background", func(t *testing.T) { // it goes on after the turn, and so does what it asks
		k, turn := open(t, true)
		var asked adapter.RequestOpened
		var before []adapter.Event
		for ended := false; !ended || asked.Request == ""; {
			ev := k.hears()
			before = append(before, ev)
			switch x := ev.Says.(type) {
			case adapter.RequestOpened:
				asked = x
			case adapter.RequestClosed:
				t.Error("its request ends with the turn")
			case adapter.TurnEnded:
				ended = true
			}
		}
		if asked.Turn != "" {
			t.Errorf("it asks %+v", asked)
		}
		k.do(adapter.Respond{Request: asked.Request, Answer: allowed})
		own, _ := heard[adapter.TurnStarted](k) // Claude Code tells its agent
		ended, after := heard[adapter.TurnEnded](k)
		if own.Turn == turn || ended != (adapter.TurnEnded{Turn: own.Turn}) {
			t.Errorf("then it runs %+v, and ends %+v", own, ended)
		}
		if got := texts(append(before, after...), model.ItemMessage); got != "you said firstyou said first" {
			t.Errorf("it says %q", got)
		}
		if _, err := os.Stat(filepath.Join(k.folder, "made-up")); err != nil {
			t.Error("the subagent's tool didn't run")
		}
	})
	t.Run("declined", func(t *testing.T) { // only that call: it goes on, and so does the turn
		k, turn := open(t, false)
		asked, _ := heard[adapter.RequestOpened](k)
		k.do(adapter.Respond{Request: asked.Request, Answer: adapter.Answer{Choice: no}})
		if ended, _ := heard[adapter.TurnEnded](k); ended != (adapter.TurnEnded{Turn: turn}) {
			t.Errorf("then it ends %+v", ended)
		}
		all, _ := json.Marshal(k.model.requests())
		if !strings.Contains(string(all), "say in your report that the user declined this") || !strings.Contains(string(all), "its result") {
			t.Error("the subagent doesn't go on")
		}
	})
	t.Run("stopped", func(t *testing.T) {
		k, turn := open(t, false)
		asked, _ := heard[adapter.RequestOpened](k)
		k.do(adapter.Interrupt{Turn: turn})
		if closed, _ := heard[adapter.RequestClosed](k); closed.Request != asked.Request {
			t.Errorf("it closes %+v, not %+v", closed, asked)
		}
		heard[adapter.TurnEnded](k)
	})
}

// A person who is done with a session is so with what still runs in it.
func TestLeft(t *testing.T) {
	subagent := uses("Task", map[string]any{
		"description": "made up", "prompt": "inner", "subagent_type": "general-purpose", "run_in_background": true,
	})
	for name, task := range map[string]block{
		"subagent":      subagent,
		"slow subagent": subagent, // it ends only after its session
		"command":       uses("Bash", map[string]any{"command": "sleep 8; echo 7", "description": "made up", "run_in_background": true}),
	} {
		t.Run(name, func(t *testing.T) {
			k := newTalk(t, scripted(map[string][]reply{
				"first": {{blocks: []block{task}}},
				"inner": {{blocks: []block{bash("sleep 8")}}, {blocks: []block{says("its result")}}},
			}))
			if name == "slow subagent" {
				k.holds = func(line string) bool { return strings.Contains(line, "[Request interrupted by user") }
			}
			k.opens("")
			k.sends(1, "", "first")
			heard[adapter.TurnEnded](k)
			asked := func() int {
				k.model.mu.Lock()
				defer k.model.mu.Unlock()
				return len(k.model.asked)
			}
			for name != "command" && asked() < 3 { // the first message, the result of its tool, and the subagent
				time.Sleep(time.Millisecond)
			}
			before := asked()
			k.do(adapter.Release{Why: model.WhyPerson})
			heard[adapter.Done](k)
			left := time.Now()
			k.instance.Close() // once its output has ended
			if took := time.Since(left); took > 4*time.Second {
				t.Errorf("it ends after %v", took)
			}
			if more := asked() - before; more > 0 {
				text, _ := k.model.asked[before].last()
				t.Errorf("it asks the model %d more times: %.300s", more, text)
			}
		})
	}
}

// What went wrong for good fails the turn, and what Claude Code gets over doesn't.
func TestErrors(t *testing.T) {
	t.Parallel()
	for name, x := range map[string]struct {
		reply func(n int) reply
		why   string // it fails, if it does: how that begins
	}{
		"refused":  {func(int) reply { return reply{stop: "refusal", blocks: []block{says("I|won't")}} }, "API Error: Opus 5.6's safeguards flagged this message"},
		"bad":      {func(int) reply { return reply{status: http.StatusBadRequest} }, "API Error: 400 made up"},
		"too long": {func(int) reply { return reply{stop: "max_tokens", blocks: []block{says("on and|on")}} }, "API Error: Claude's response exceeded the 128000 output token maximum"},
		"overloaded once": {func(n int) reply {
			if n == 0 {
				return reply{status: 529}
			}
			return reply{blocks: []block{says("here|after all")}}
		}, ""},
		"broken once": {func(n int) reply {
			return reply{breaks: n == 0, blocks: []block{says(fmt.Sprint("try |", n))}}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			k := newTalk(t, func(asked apiRequest) reply { return x.reply(asked.n) })
			k.opens("")
			k.sends(1, "", "first")
			ended, all := heard[adapter.TurnEnded](k)
			if ended.Failed != (x.why != "") {
				t.Errorf("it ends as %+v", ended)
			}
			open := map[string]model.ItemStatus{}
			for _, ev := range all {
				if it, ok := ev.Says.(adapter.ItemUpsert); ok {
					open[it.Item] = it.Status
				}
			}
			for item, how := range open {
				if how == model.ItemRunning {
					t.Errorf("%s is still being written", item)
				}
			}
			var failed []string
			for _, line := range shown(all) {
				if why, is := strings.CutPrefix(line, "error in its turn is done: "); is {
					failed = append(failed, why)
				}
			}
			if len(failed) > 1 || len(failed) == 0 != (x.why == "") || !strings.HasPrefix(strings.Join(failed, ""), x.why) {
				t.Errorf("it fails as %q, want %q", failed, x.why)
			}
			if said := texts(all, model.ItemMessage); strings.Contains(said, "API Error") {
				t.Errorf("Claude is to have said %q", said)
			}
		})
	}
}

// The real Claude Code would forget a /loop with its process, so that stays, though nothing runs.
func TestLoop(t *testing.T) {
	wakeup := func(input map[string]any) []reply { return []reply{{blocks: []block{uses("ScheduleWakeup", input)}}} }
	k := newTalk(t, scripted(map[string][]reply{
		"begin": wakeup(map[string]any{"delaySeconds": 3600, "reason": "made up", "prompt": "again"}),
		"end":   wakeup(map[string]any{"stop": true}),
		"cron": {
			{blocks: []block{uses("CronCreate", map[string]any{"cron": "0 0 29 2 *", "prompt": "leap", "recurring": true})}},
			{hangs: true, blocks: []block{says("so far")}},
		},
	}))
	k.opens("")
	kept := func() {
		t.Helper()
		k.do(adapter.Release{Why: model.WhyIdle})
		heard[adapter.Failed](k)
	}
	k.inTurn(1, "begin")
	kept()
	k.inTurn(2, "end")
	k.sends(3, "", "cron")
	cron, _ := heard[adapter.InputAccepted](k)
	for {
		if x, _ := heard[adapter.ItemAppend](k); x.Text == "so far" {
			break
		}
	}
	k.do(adapter.Interrupt{Turn: cron.Turn})
	heard[adapter.TurnEnded](k)
	kept() // though that turn was stopped
	k.do(adapter.Release{Why: model.WhyPerson})
	heard[adapter.Done](k)
	k.instance.Close() // it is gone

	k.opens("")
	k.inTurn(4, "begin")
	k.inTurn(5, "end")
	k.do(adapter.Release{Why: model.WhyIdle})
	heard[adapter.Done](k)
}

// Claude Code can't resume a session that it doesn't have, or that has no message, so a new one opens.
func TestGone(t *testing.T) {
	t.Parallel()
	const session = "3f0c9a52-6d0e-4b0b-8a55-0c1d2e3f4a5b"
	for name, transcript := range map[string]string{
		"missing": "",
		"empty":   `{"type":"queue-operation","operation":"enqueue","sessionId":"` + session + `"}` + "\n" + `{"type":"user","uuid":"00000`,
	} {
		t.Run(name, func(t *testing.T) {
			k := newTalk(t, echo)
			if transcript != "" {
				folder := filepath.Join(k.config, "projects", "made-up")
				if err := os.MkdirAll(folder, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(folder, session+".jsonl"), []byte(transcript), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if opened := k.opens(session, 5); !opened.New || opened.Session == session || opened.Has[0] != model.HasNot {
				t.Errorf("it opens %+v", opened)
			}
			k.sends(5, "", "hello")
			if ended, _ := heard[adapter.TurnEnded](k); ended.Failed {
				t.Error("its turn fails")
			}
		})
	}
}

// What Claude Code tells the programs it runs of itself isn't told to another one that maiD runs.
func TestVariables(t *testing.T) {
	k := newTalk(t, scripted(map[string][]reply{"first": {{blocks: []block{bash("env > made-up")}}}}))
	k.opens("")
	k.sends(1, "", "first")
	asked, _ := heard[adapter.RequestOpened](k)
	k.do(adapter.Respond{Request: asked.Request, Answer: allowed})
	heard[adapter.TurnEnded](k)
	env, err := os.ReadFile(filepath.Join(k.folder, "made-up"))
	if err != nil {
		t.Fatal(err)
	}
	how := Driver{}.Describe("")
	told := 0
	for line := range strings.Lines(string(env)) {
		name, _, _ := strings.Cut(line, "=")
		if !strings.HasPrefix(name, "CLAUDE") || slices.Contains([]string{"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "CLAUDE_CODE_TMPDIR"}, name) {
			continue
		}
		told++
		if _, set := lookup(how.Env, name); !set && !slices.Contains(how.Without, name) {
			t.Errorf("another Claude Code would get %s", line)
		}
	}
	if told < 5 {
		t.Errorf("it only tells them %d variables", told)
	}
}

// A session goes on with its MCP servers there, also those that take some seconds to start.
func TestSlowMCP(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits for some seconds")
	}
	k := newTalk(t, echo)
	opened := k.opens("")
	k.sends(1, "", "first")
	heard[adapter.TurnEnded](k)
	k.stop()
	server := `while read -r line; do
		id=$(printf %s "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
		case $line in
		*'"initialize"'*) sleep 2.6; version=$(printf %s "$line" | sed -n 's/.*"protocolVersion":"\([^"]*\)".*/\1/p')
			echo '{"jsonrpc":"2.0","id":'$id',"result":{"protocolVersion":"'$version'","capabilities":{"tools":{}},"serverInfo":{"name":"slow","version":"1"}}}';;
		*'"tools/list"'*) echo '{"jsonrpc":"2.0","id":'$id',"result":{"tools":[{"name":"late","description":"d","inputSchema":{"type":"object"}}]}}';;
		*) [ -n "$id" ] && echo '{"jsonrpc":"2.0","id":'$id',"result":{}}';;
		esac
	done`
	file := filepath.Join(k.config, ".claude.json")
	settings := map[string]any{}
	if text, err := os.ReadFile(file); err != nil || json.Unmarshal(text, &settings) != nil {
		t.Fatalf("its settings can't be read: %v", err)
	}
	settings["mcpServers"] = map[string]any{"slow": map[string]any{"type": "stdio", "command": "sh", "args": []string{"-c", server}}}
	text, _ := json.Marshal(settings)
	if err := os.WriteFile(file, text, 0o600); err != nil {
		t.Fatal(err)
	}
	k.opens(opened.Session)
	k.sends(2, "", "second")
	heard[adapter.TurnEnded](k)
	k.stop()
	k.env = []string{"MCP_CONNECTION_NONBLOCKING=1"}
	// The person may not want to wait.
	if k.opens(opened.Session); slices.ContainsFunc(k.args, func(arg string) bool { return strings.HasPrefix(arg, "MCP_") }) {
		t.Errorf("it is started with %v", k.args)
	}
	all := k.model.requests()
	last := all[len(all)-1]
	if !strings.Contains(fmt.Sprint(last.Tools, last.Messages), "mcp__slow__late") {
		t.Errorf("the model isn't told of the server's tool")
	}
}
