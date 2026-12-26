package claude

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
	"github.com/Aqothy/maiD/internal/core/model"
	"github.com/Aqothy/maiD/internal/core/supervisor"
	"github.com/Aqothy/maiD/internal/sandbox"
)

// These tests run the installed Claude Code, which runs what the fake model says.
func init() { sandbox.Enter(true) }

var seeds = flag.Int("chats", 0, "how many random chats")

var (
	installed string // the program, or "" if there is none
	api       *models
)

func TestMain(m *testing.M) {
	supervisor.Reexec()
	installed, _ = exec.LookPath("claude")
	if notes := os.Getenv(recordIn); notes != "" {
		os.Exit(record(notes))
	}
	flag.Parse()
	// What the person has set, and their sessions and credentials, are out of its reach.
	for _, v := range os.Environ() {
		if name, _, _ := strings.Cut(v, "="); strings.HasPrefix(name, "CLAUDE") || strings.HasPrefix(name, "ANTHROPIC") {
			_ = os.Unsetenv(name)
		}
	}
	for name, value := range map[string]string{
		"HOME": sandbox.Folder(), "SHELL": "/bin/sh", "ANTHROPIC_API_KEY": "made-up",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "DISABLE_AUTOUPDATER": "1",
		"CLAUDE_CODE_TMPDIR": sandbox.Folder(), // its tools fail without the one in /tmp
	} {
		_ = os.Setenv(name, value)
	}
	api = newModels()
	code := m.Run()
	if worker := flag.Lookup("test.fuzzworker").Value.String(); code == 0 && worker != "true" { // else it has what shows why, or others need it
		_ = os.RemoveAll(sandbox.Folder())
	}
	os.Exit(code)
}

// needsClaude skips t if Claude Code isn't installed. What it reads has Claude Code's version: Go runs the test again
// once that is another, though it doesn't see the program itself change.
func needsClaude(t *testing.T) {
	t.Helper()
	version, _ := adaptertest.Published(t, "claude.d.ts")
	if installed == "" {
		t.Skip("Claude Code isn't installed")
	}
	if testing.Short() {
		return // an update since isn't this change's fault
	}
	if out, err := exec.Command(installed, "--version").Output(); err != nil || !strings.HasPrefix(string(out), version+" ") {
		t.Fatalf("this is for Claude Code %s, but %s is installed: run make published (%v)", version, out, err)
	}
}

// tested is the adapter with an environment of the test's.
type tested struct {
	Driver
	env []string
}

func (d tested) Describe(settings string) adapter.Descriptor {
	how := d.Driver.Describe(settings)
	how.Env = append(how.Env, d.env...)
	return how
}

// real is Claude Code with a model that answers with reply, and a configuration of its own.
func real(t *testing.T, seed uint64, reply func(apiRequest) reply) adaptertest.Agent {
	home, err := os.MkdirTemp(sandbox.Folder(), "home")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Claude Code's files are in %s", home)
		}
	})
	_, address := api.add(t, reply)
	var folders []string
	for _, name := range []string{"project", "a folder", "プロジェクト é"} {
		folder := filepath.Join(home, name)
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		folders = append(folders, folder)
	}
	config := filepath.Join(home, "config")
	return adaptertest.Agent{
		Driver: tested{env: []string{"ANTHROPIC_BASE_URL=" + address, "CLAUDE_CONFIG_DIR=" + config}},
		Caps:   model.Caps{Steer: true, Resumable: true},
		Real:   &adaptertest.Real{Folders: append(folders, filepath.Join(home, "gone")), Dies: seed%2 == 0},
		Run: func(d adapter.Driver) adaptertest.Supervisor {
			s, err := supervisor.New(filepath.Join(home, "supervisor"), map[string]adapter.Driver{"": d})
			if err != nil {
				t.Fatal(err)
			}
			return s
		},
		Sessions: func() map[string]adaptertest.Session { return sessions(t, config) },
	}
}

func TestReal(all *testing.T) {
	needsClaude(all)
	all.Parallel()
	count, lacks := adaptertest.Outcomes(all, "Open SessionOpened", "Prompt InputAccepted", "Prompt InputRejected",
		"Interrupt Done", "Release Done", "Respond Done", "Configure Failed")
	runs := 24
	if testing.Short() {
		runs = 4
	}
	if *seeds != 0 {
		runs = *seeds
	}
	for more := 10; more > 0 && !all.Failed(); more-- {
		all.Run("chats", func(group *testing.T) {
			for range runs {
				seed := rand.Uint64()
				group.Run(fmt.Sprint(seed), func(t *testing.T) {
					t.Parallel()
					if all.Failed() {
						return // one is enough to look into
					}
					count(adaptertest.Test(t, seed, real(t, seed, anything(seed))))
				})
			}
		})
		if !lacks() {
			break
		}
	}
}

// sessions reads what Claude Code has of its sessions. It isn't told by it which of them it never got to tell all of.
func sessions(t *testing.T, config string) map[string]adaptertest.Session {
	files, err := filepath.Glob(filepath.Join(config, "projects", "*", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]adaptertest.Session{}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		s := session(t, text)
		name := strings.TrimSuffix(file, ".jsonl")
		subagents, _ := filepath.Glob(filepath.Join(name, "subagents", "*.jsonl"))
		for _, file := range append(subagents, file) {
			if text, err = os.ReadFile(file); err != nil {
				t.Fatal(err)
			}
			s.Requests = append(s.Requests, answered(text)...)
		}
		all[filepath.Base(name)] = s
	}
	return all
}

// answered are the requests of a transcript that a person answered.
func answered(transcript []byte) (all []adaptertest.Request) {
	calls := map[string]block{}
	for line := range bytes.Lines(transcript) {
		var e entry
		if json.Unmarshal(line, &e) != nil || e.Type != "user" && e.Type != "assistant" {
			continue
		}
		for _, b := range e.Message.Content {
			if b.Type == "tool_use" && (b.Name == "Bash" || b.Name == "AskUserQuestion") {
				calls[b.ID] = b
			}
			asks, ours := calls[b.ToolUse]
			if b.Type != "tool_result" || !ours {
				continue
			}
			text := b.Content.text()
			comment, commented := strings.CutPrefix(text, toldTurn)
			if !commented {
				comment, commented = strings.CutPrefix(text, toldSubagent)
			}
			switch {
			case commented:
				text = comment
			case text == refusedToAgent:
				text = "No"
			case b.IsError && !strings.Contains(text, "Exit code"):
				continue // Claude Code's own, as the turn was stopped
			case e.Decision.Source == "config":
				continue // it was allowed for good before
			case asks.Name == "Bash" && e.Decision.Source == "user_permanent":
				text = "Yes, for good"
			case asks.Name == "Bash":
				text = "Yes"
			default:
				var result struct {
					Answers     map[string]string
					Annotations map[string]struct{ Notes string }
				}
				if err := json.Unmarshal(e.Result, &result); err != nil {
					panic(err)
				}
				var said []string
				for _, q := range (request{asked: asked{Input: asks.Input}}).questions() {
					said = append(said, strings.Split(result.Answers[q.Text], ", ")...)
					said = append(said, result.Annotations[q.Text].Notes)
				}
				if text = strings.Join(slices.DeleteFunc(said, func(s string) bool { return s == "" }), "|"); text == "" {
					text = "nothing"
				}
			}
			all = append(all, adaptertest.Request{Answer: text})
		}
	}
	return all
}

// entry is a line of a transcript.
type entry struct {
	Type       string
	UUID       string
	PromptID   string
	Merged     []string                `json:"mergedSendUuids"`
	APIError   bool                    `json:"isApiErrorMessage"`
	Unread     bool                    `json:"queueTranscriptOnly"`
	Result     json.RawMessage         `json:"toolUseResult"`
	Decision   struct{ Source string } `json:"permissionDecision"`
	Origin     struct{ Kind string }
	Attachment struct {
		Type        string
		Prompt      content
		Source      string `json:"source_uuid"`
		CommandMode string
	}
	Message struct {
		ID         string
		Model      string
		Content    content
		StopReason string `json:"stop_reason"`
	}
}

func session(t *testing.T, transcript []byte) (s adaptertest.Session) {
	blocks := map[string]int{} // of each of the API's messages
	prompt, stopped := "", false
	turn := func() *adaptertest.Turn { return &s.Turns[len(s.Turns)-1] }
	begins := func(id, name string) {
		prompt = id
		if len(s.Turns) > 0 && !stopped && turn().Name == "" && len(turn().Items) == 0 && !turn().Failed {
			turn().Name = name // one reply is to all that came before it
			return
		}
		s.Turns, stopped = append(s.Turns, adaptertest.Turn{Name: name}), false
	}
	read := func(said content, uuids ...string) {
		said = slices.DeleteFunc(said, func(b block) bool { return strings.HasPrefix(b.Text, handoff(nil)) })
		for i, uuid := range uuids {
			d, ok := deliveryOf(uuid)
			if !ok || len(said) != len(uuids) {
				t.Fatalf("messages %v have the texts %v", uuids, said)
			}
			text := strings.TrimSuffix(said[i].Text, "\n") // between those that were merged
			if text == "(no content)" {
				text = ""
			}
			turn().Read = append(turn().Read, adapter.Prompt{Delivery: d, Message: adapter.Message{Text: text}})
		}
	}
	for line := range bytes.Lines(transcript) {
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			continue // it was killed as it wrote that
		}
		switch {
		case e.Type == "user":
			if _, ours := deliveryOf(e.UUID); ours {
				if e.PromptID != prompt || len(s.Turns) == 0 {
					begins(e.PromptID, append(e.Merged, e.UUID)[0])
				}
				read(e.Message.Content, append(e.Merged, e.UUID)...)
			} else if e.Origin.Kind == "task-notification" && e.PromptID != prompt && !e.Unread { // it has a turn of its own
				begins(e.PromptID, "")
			} else if strings.HasPrefix(e.Message.Content.text(), "[Request interrupted by user") {
				turn().Failed, stopped = false, true
			}
			for _, b := range e.Message.Content {
				if b.Type == "tool_result" {
					i := slices.IndexFunc(turn().Items, func(it adaptertest.Item) bool { return it.Item == b.ToolUse })
					it := &turn().Items[i]
					it.Text, it.Status = b.Content.text(), model.ItemDone
					if b.IsError {
						it.Status = model.ItemFailed
					}
				}
			}
		case e.Attachment.Type == "queued_command" && e.Attachment.CommandMode == "prompt":
			read(e.Attachment.Prompt, e.Attachment.Source)
		case e.Type == "assistant" && e.Message.Model == "<synthetic>" && !e.APIError:
			// It goes on after a turn that it died in, whose message the API is to have an answer to.
			stopped = true
		case e.Type == "assistant" && e.APIError: // which isn't the agent's words
			turn().Failed = true
		case e.Type == "assistant":
			for _, b := range e.Message.Content {
				it := adaptertest.Item{ItemUpsert: adapter.ItemUpsert{
					Item: fmt.Sprintf("%s/%d", e.Message.ID, blocks[e.Message.ID]), Turn: turn().Name, Status: model.ItemDone,
				}, Text: strings.TrimSuffix(b.Text+b.Thinking, "\ufffd")} // half an emoji, which it was stopped amid
				blocks[e.Message.ID]++
				switch b.Type {
				case "thinking":
					it.Kind = model.ItemReasoning
				case "tool_use":
					it.Item, it.Kind, it.Status = b.ID, model.ItemTool, model.ItemFailed
					it.Fields = callFields{Name: b.Name, Input: b.Input}.json()
				}
				if it.Text != "" || it.Kind == model.ItemTool {
					turn().Items = append(turn().Items, it)
				}
			}
			turn().Failed = e.Message.StopReason == "refusal" || e.Message.StopReason == "max_tokens"
		}
	}
	return s
}
