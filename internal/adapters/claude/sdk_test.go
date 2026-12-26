package claude

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/model"
)

// recordIn is the variable with the folder in which a recorder notes how it is started and all that it is sent. It
// stands in for Claude Code, and passes all on to the real one.
const recordIn = "MAID_TEST_RECORD"

func record(folder string) int {
	env, _ := json.Marshal(os.Environ())
	args, _ := json.Marshal(os.Args[1:])
	here, _ := os.Getwd()
	sent, err := os.Create(filepath.Join(folder, "sent"))
	if err != nil {
		panic(err)
	}
	fmt.Println(`{"type":"control_request","request_id":"made-up","request":{"subtype":"made_up"}}`) // nobody knows it
	for name, x := range map[string][]byte{"env": env, "args": args, "folder": []byte(here)} {
		if err := os.WriteFile(filepath.Join(folder, name), x, 0o600); err != nil {
			panic(err)
		}
	}
	cmd := exec.Command(installed, os.Args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		panic(err)
	}
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	go func() {
		_, _ = io.Copy(io.MultiWriter(sent, stdin), os.Stdin)
		_ = stdin.Close()
	}()
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode()
}

// recorded is what a recorder noted.
type recorded struct {
	args   []string
	env    map[string]string
	folder string
	sent   []any
}

// readRecorded leaves out the lines that skip has it.
func readRecorded(t *testing.T, folder string, skip func(line string) bool) (r recorded) {
	t.Helper()
	read := func(name string) []byte {
		text, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	var args, env []string
	if json.Unmarshal(read("args"), &args) != nil || json.Unmarshal(read("env"), &env) != nil {
		t.Fatal("the recording can't be read")
	}
	for _, a := range args { // --name value is --name=value
		if n := len(r.args); n > 0 && !strings.HasPrefix(a, "--") {
			r.args[n-1] += "=" + a
		} else {
			r.args = append(r.args, a)
		}
	}
	slices.Sort(r.args)
	r.env, r.folder = map[string]string{}, string(read("folder"))
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		r.env[name] = value
	}
	// Names that are made up each time are called by their order.
	names := map[string]string{}
	var named func(x any) any
	named = func(x any) any {
		switch x := x.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(x)) {
				v := x[key]
				if id, ok := v.(string); ok && (key == "request_id" || key == "uuid" || key == "toolUseID") {
					if names[id] == "" {
						names[id] = fmt.Sprint("name ", len(names))
					}
					x[key] = names[id]
				} else {
					x[key] = named(v)
				}
			}
		case []any:
			for i := range x {
				x[i] = named(x[i])
			}
		}
		return x
	}
	for line := range strings.Lines(string(read("sent"))) {
		if skip(line) {
			continue
		}
		var x any
		if err := json.Unmarshal([]byte(line), &x); err != nil {
			t.Fatal(err)
		}
		r.sent = append(r.sent, named(x))
	}
	return r
}

// step is one of a script that both clients run.
type step struct {
	Message   *userMessage      `json:"message,omitempty"`
	Wait      string            `json:"wait,omitempty"` // "text" or "result"
	Answer    *permissionResult `json:"answer,omitempty"`
	Interrupt *struct {
		Answer *permissionResult `json:"answer,omitempty"`
	} `json:"interrupt,omitempty"`
	Late *permissionResult `json:"late,omitempty"` // an answer to what an interrupt has taken back

	do     adapter.Prompt // Message
	answer adapter.Answer // Answer
}

const takenBack = "touch made-up7"

// newScript is a chat at random, and what the model says in it.
func newScript(r *rand.Rand) (steps []step, replies map[string][]reply) {
	replies = map[string][]reply{}
	message := func(what string, join bool) step {
		text := fmt.Sprintf("%s %d <b>&amp; \u2028\U0001F600 日本 \"\\\t\x01\n%d", what, len(steps), r.Uint64())
		s := step{do: adapter.Prompt{Delivery: model.DeliveryID(len(steps) + 1), Message: adapter.Message{Text: text}}}
		send := userMessage{Type: "user", Message: userContent{Role: "user"}}
		if r.IntN(3) == 0 {
			image := []byte("\x89PNG\r\n\x1a\n" + fmt.Sprint(r.Uint64()))
			s.do.Message.Files = []adapter.File{{Name: "a.png", Type: "image/png", Data: image}}
			send.Message.Content = append(send.Message.Content, map[string]any{"type": "image", "source": map[string]any{
				"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(image),
			}})
		}
		send.Message.Content = append(send.Message.Content, map[string]any{"type": "text", "text": text})
		send.UUID = newUUID()
		if join {
			s.do.Join, send.Priority = "the turn", "next"
		}
		s.Message = &send
		return s
	}
	for _, kind := range r.Perm(8) {
		m := message("say", false)
		text := m.do.Message.Text
		steps = append(steps, m)
		uses := func(b block) { replies[text] = []reply{{blocks: []block{b}}} }
		allows := permissionResult{Behavior: "allow", Decision: "user_temporary"}
		switch kind {
		case 1:
			uses(bash("echo 1 > made-up"))
			steps = append(steps, step{Answer: &allows, answer: allowed})
		case 4:
			uses(bash("echo 4 > made-up"))
			comment := "not <now> " + fmt.Sprint(r.Uint64())
			steps = append(steps, step{Answer: &permissionResult{Behavior: "deny", Message: toldTurn + comment, Decision: "user_reject"},
				answer: adapter.Answer{Choice: no, Text: comment}})
		case 5:
			uses(bash("made-up install it"))
			steps = append(steps, step{Answer: &permissionResult{Behavior: "allow", Updates: json.RawMessage(`"suggested"`), Decision: "user_permanent"},
				answer: adapter.Answer{Choice: always}})
		case 6:
			const questions = `"questions":[{"question":"Which <one>?","header":"One","multiSelect":false,"options":[{"label":"Red","description":"r"},{"label":"Blue","description":"b"}]},` +
				`{"question":"And?","header":"Two","multiSelect":true,"options":[{"label":"Cat","description":"c"},{"label":"Dog","description":"d"}]}]`
			uses(block{Type: "tool_use", Name: "AskUserQuestion", Input: json.RawMessage(`{` + questions + `}`)})
			allows.Input = json.RawMessage(`{` + questions + `,"answers":{"Which <one>?":"Blue"},"annotations":{"And?":{"unanswered":"skipped"}}}`)
			steps = append(steps, step{Answer: &allows, answer: adapter.Answer{Choice: send, Answers: []adapter.Given{{Picks: []int{1}}, {}}}})
		case 7:
			uses(bash(takenBack))
			steps = append(steps, step{Late: &allows, answer: allowed})
			continue
		case 2:
			replies[text] = []reply{{hangs: true, blocks: []block{says("so far")}}}
			steps = append(steps, step{Wait: "text"}, message("steer", true), step{Interrupt: &struct {
				Answer *permissionResult `json:"answer,omitempty"`
			}{}})
		case 3:
			replies[text] = []reply{{blocks: []block{bash("echo 2 > made-up")}}}
			steps = append(steps, step{Interrupt: &struct {
				Answer *permissionResult `json:"answer,omitempty"`
			}{&permissionResult{Behavior: "deny", Message: "The user stopped the turn.", Interrupt: true, Decision: "user_reject"}}})
		}
		steps = append(steps, step{Wait: "result"})
	}
	return steps, replies
}

// There is no Agent SDK for Go. This starts Claude Code as the official one does, and sends it the same.
func TestSDK(t *testing.T) {
	version, _ := adaptertest.Published(t, "claude-sdk.mjs")
	if now, _ := adaptertest.Published(t, "claude.d.ts"); version != "// "+now {
		t.Fatalf("the SDK is for Claude Code %s, not %s", version, now)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	sdk, err := filepath.Abs("../../../build/published/claude-sdk.mjs")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := filepath.Abs("testdata/sdk.mjs")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	seed := rand.Uint64()
	steps, replies := newScript(rand.New(rand.NewPCG(seed, 0)))
	k := newTalk(t, scripted(replies))
	k.program = self
	// As in a shell of Claude Code's own.
	k.env = []string{"CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=made-up", "NODE_OPTIONS=", "DEBUG=", "KEPT=日本 = x"}
	session := ""
	for _, resume := range []bool{false, true} {
		notes := t.TempDir()
		k.env = append(k.env, recordIn+"="+notes)
		forgets := func() { // what it is allowed for good
			if err := os.RemoveAll(filepath.Join(k.folder, ".claude")); err != nil {
				t.Fatal(err)
			}
		}
		forgets()
		opened := k.opens(session)
		session = opened.Session
		k.runs(steps)
		k.do(adapter.Release{Why: model.WhyPerson})
		heard[adapter.Done](k)
		k.instance.Close()
		ours := readRecorded(t, notes, func(string) bool { return false })

		forgets()
		theirs := t.TempDir()
		id := newUUID()
		if resume {
			id = session
		}
		script, _ := json.Marshal(map[string]any{"resume": resume, "session": id, "steps": steps})
		limit, stop := context.WithTimeout(t.Context(), 15*time.Second)
		defer stop()
		cmd := exec.CommandContext(limit, node, runs, sdk, self, string(script))
		cmd.Dir, cmd.WaitDelay = k.folder, time.Second
		cmd.Env = append(k.environment(nil), recordIn+"="+theirs)
		// What they leave to their caller.
		for _, name := range []string{"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS", "CLAUDE_CODE_STARTUP_FAILURE_RESULTS"} {
			value, _ := lookup(Driver{}.Describe("").Env, name)
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		if _, err := cmd.StdinPipe(); err != nil {
			t.Fatal(err)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("seed %d: the SDK fails: %v\n%s", seed, err, out)
		}
		// It also answers a request that was taken back, which nobody waits for. Here that is Failed.
		compare(t, seed, resume, ours, readRecorded(t, theirs, func(line string) bool {
			return strings.Contains(line, `"behavior":"allow"`) && strings.Contains(line, takenBack)
		}))
	}
}

func compare(t *testing.T, seed uint64, resume bool, ours, theirs recorded) {
	if len(ours.args) != len(theirs.args) || !slices.EqualFunc(ours.args, theirs.args, func(a, b string) bool {
		return a == b || !resume && strings.HasPrefix(a, "--session-id=") && strings.HasPrefix(b, "--session-id=")
	}) {
		t.Errorf("it is started with\n%q, and by the SDK with\n%q", ours.args, theirs.args)
	}
	// What differs, and why.
	why := map[string]string{
		recordIn:                              "the test's",
		"CLAUDE_AGENT_SDK_VERSION":            "this isn't that SDK",
		"CLAUDE_CODE_SDK_READS_SESSION_STATE": "the SDK's own business with Claude Code",
		"CLAUDE_CODE_EAGER_FLUSH":             "a message that was read isn't lost",
		"CLAUDECODE":                          "maiD may be started by a Claude Code, whose session this isn't",
		"CLAUDE_CODE_SESSION_ID":              "the same",
	}
	if resume {
		why["MCP_CONNECTION_NONBLOCKING"] = "the servers are there again"
	}
	names := maps.Clone(ours.env)
	maps.Copy(names, theirs.env)
	for name := range names {
		a, one := ours.env[name]
		b, other := theirs.env[name]
		if differs := a != b || one != other; differs != (why[name] != "") {
			t.Errorf("%s is %q (%v), and %q (%v) from the SDK", name, a, one, b, other)
		}
	}
	if ours.folder != theirs.folder {
		t.Errorf("it is started in %q, and by the SDK in %q", ours.folder, theirs.folder)
	}
	// The SDK's process is killed by whoever wants the agent not to go on as it is left (TestLeft).
	if last := len(ours.sent) - 1; last == len(theirs.sent) && strings.Contains(fmt.Sprint(ours.sent[last]), "subtype:end_session") {
		ours.sent = ours.sent[:last]
	} else {
		t.Errorf("last it is sent %v", ours.sent[last])
	}
	for i := range max(len(ours.sent), len(theirs.sent)) {
		var a, b any
		if i < len(ours.sent) {
			a = ours.sent[i]
		}
		if i < len(theirs.sent) {
			b = theirs.sent[i]
		}
		if !reflect.DeepEqual(a, b) {
			x, _ := json.Marshal(a)
			y, _ := json.Marshal(b)
			t.Errorf("seed %d, resumed %v: line %d is\n%s, and from the SDK\n%s", seed, resume, i, x, y)
			return
		}
	}
}

// runs has a script's steps.
func (k *talk) runs(steps []step) {
	turn, request := "", ""
	asks := func() {
		x, _ := heard[adapter.RequestOpened](k)
		request = x.Request
	}
	for _, s := range steps {
		switch {
		case s.Message != nil:
			do := s.do
			if do.Join != "" {
				do.Join = turn
			}
			k.do(do)
			if do.Join == "" {
				x, _ := heard[adapter.InputAccepted](k)
				turn = x.Turn
			}
		case s.Wait == "text":
			heard[adapter.ItemAppend](k)
		case s.Wait == "result":
			heard[adapter.TurnEnded](k)
		case s.Answer != nil:
			asks()
			k.do(adapter.Respond{Request: request, Answer: s.answer})
		case s.Late != nil:
			asks()
			k.do(adapter.Interrupt{Turn: turn})
			heard[adapter.TurnEnded](k)
			k.do(adapter.Respond{Request: request, Answer: s.answer})
		case s.Interrupt != nil:
			if s.Interrupt.Answer != nil {
				asks()
			}
			k.do(adapter.Interrupt{Turn: turn})
			if s.Interrupt.Answer != nil {
				k.do(adapter.Respond{Request: request})
			}
		}
	}
}
