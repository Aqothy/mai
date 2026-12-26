package claude

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// models serves Claude's API to the Claude Codes of all tests. Each chat has a model of its own, at an address of its
// own.
type models struct {
	address string
	mu      sync.Mutex
	chats   map[string]*fakeModel
}

// fakeModel answers as its test says.
type fakeModel struct {
	reply func(asked apiRequest) reply

	mu    sync.Mutex
	asked []apiRequest
}

// apiRequest is one that Claude Code sends to the API.
type apiRequest struct {
	n        int    // which one of the model
	client   string // the program that asks
	Model    string
	Messages []struct {
		Role    string
		Content content
	}
	Tools []struct{ Name string }
}

// last is the newest message of the person, and how many results of tools came after it.
func (r apiRequest) last() (text string, results int) {
	for _, m := range r.Messages {
		for _, b := range m.Content {
			switch {
			case m.Role != "user":
			case b.Type == "tool_result":
				results++
			case b.Type == "text" && !strings.HasPrefix(b.Text, "<system-reminder>"):
				text, results = b.Text, 0
			}
		}
	}
	return text, results
}

// says are all texts that people sent.
func (r apiRequest) says() (texts []string) {
	for _, m := range r.Messages {
		if m.Role == "user" {
			for _, b := range m.Content {
				if b.Type == "text" {
					texts = append(texts, b.Text)
				}
			}
		}
	}
	return texts
}

// reply is what the model says to a request: its blocks one after the other, or an error.
type reply struct {
	status int // of an error
	blocks []block
	stop   string        // "" is end_turn, or tool_use after one
	why    string        // the category of a refusal, for which there is another model
	pause  time.Duration // between two pieces
	hangs  bool          // before the end
	breaks bool          // the connection, before the end
}

func newModels() *models {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m := &models{address: "http://" + l.Addr().String(), chats: map[string]*fakeModel{}}
	go func() { panic(http.Serve(l, m)) }()
	return m
}

// add makes a model that ends with t, and returns its address.
func (m *models) add(t *testing.T, reply func(apiRequest) reply) (*fakeModel, string) {
	f := &fakeModel{reply: reply}
	m.mu.Lock()
	defer m.mu.Unlock()
	name := fmt.Sprint(len(m.chats))
	m.chats[name] = f
	return f, m.address + "/" + name
}

func (m *models) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	m.mu.Lock()
	f := m.chats[name]
	m.mu.Unlock()
	if f == nil || r.Method != http.MethodPost || path != "v1/messages" {
		http.Error(w, `{}`, http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // it was killed
	}
	var asked apiRequest
	if err := json.Unmarshal(body, &asked); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	asked.client = r.UserAgent()
	f.mu.Lock()
	asked.n = len(f.asked)
	f.asked = append(f.asked, asked)
	f.mu.Unlock()
	f.reply(asked).write(w, r, fmt.Sprintf("msg_%s_%d", name, asked.n), asked.Model)
}

func (p reply) write(w http.ResponseWriter, r *http.Request, id, model string) {
	if p.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(p.status)
		fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"made up"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind, fields string) {
		fmt.Fprintf(w, "event: %s\ndata: {\"type\":%[1]q%s}\n\n", kind, fields)
		w.(http.Flusher).Flush()
	}
	event("message_start", fmt.Sprintf(`,"message":{"id":%q,"type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}`, id, model))
	stop := "end_turn"
	for i, b := range p.blocks {
		field, start := "text", fmt.Sprintf(`{"type":%q,%[1]q:""}`, b.Type)
		text := b.Text
		switch b.Type {
		case "thinking":
			field, text, start = "thinking", b.Thinking, `{"type":"thinking","thinking":"","signature":""}`
		case "tool_use":
			field, text, stop = "partial_json", string(b.Input), "tool_use"
			start = fmt.Sprintf(`{"type":"tool_use","id":"toolu_%s_%d","name":%q,"input":{}}`, id, i, b.Name)
		}
		event("content_block_start", fmt.Sprintf(`,"index":%d,"content_block":%s`, i, start))
		for _, piece := range pieces(text) {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(p.pause):
			}
			event("content_block_delta", fmt.Sprintf(`,"index":%d,"delta":{"type":%q,%q:%s}`, i, map[string]string{"text": "text_delta", "thinking": "thinking_delta", "partial_json": "input_json_delta"}[field], field, piece))
		}
		if last := i == len(p.blocks)-1; last && p.hangs {
			<-r.Context().Done()
			return
		} else if last && p.breaks {
			panic(http.ErrAbortHandler)
		}
		if b.Type == "thinking" {
			event("content_block_delta", fmt.Sprintf(`,"index":%d,"delta":{"type":"signature_delta","signature":"c2lnbmVk"}`, i))
		}
		event("content_block_stop", fmt.Sprintf(`,"index":%d`, i))
	}
	if p.stop != "" {
		stop = p.stop
	}
	details := "null"
	if p.why != "" {
		details = fmt.Sprintf(`{"type":"refusal","category":%q,"explanation":"made up"}`, p.why)
	}
	event("message_delta", fmt.Sprintf(`,"delta":{"stop_reason":%q,"stop_sequence":null,"stop_details":%s},"usage":{"output_tokens":5}`, stop, details))
	event("message_stop", "")
}

// pieces cuts text into strings of JSON, also inside a character, as JavaScript can.
func pieces(text string) (cut []string) {
	all, _ := json.Marshal(text)
	in := strings.ReplaceAll(string(all[1:len(all)-1]), "😀", `\ud83d|\ude00`)
	for part := range strings.SplitSeq(in, "|") {
		cut = append(cut, `"`+part+`"`)
	}
	return cut
}

func says(text string) block { return block{Type: "text", Text: text} }

func uses(tool string, input any) block {
	in, _ := json.Marshal(input)
	return block{Type: "tool_use", Name: tool, Input: in}
}

func bash(command string) block {
	return uses("Bash", map[string]string{"command": command, "description": "made up"})
}

// anything is a model that does all there is, for a seed. A turn of it ends at some time, or hangs. A subagent always ends,
// as nobody stops it, and a session isn't left while one runs.
func anything(seed uint64) func(apiRequest) reply {
	return func(asked apiRequest) reply {
		text, results := asked.last()
		h := fnv.New64()
		_, _ = io.WriteString(h, text)
		r := rand.New(rand.NewPCG(seed+uint64(asked.n), h.Sum64()))
		p := reply{pause: time.Duration(r.IntN(3)) * time.Millisecond}
		words := func() block { return says(fmt.Sprintf("reply %d|to %q 日本|😀|", asked.n, text)) }
		if r.IntN(3) == 0 {
			p.blocks = append(p.blocks, block{Type: "thinking", Thinking: fmt.Sprintf("thought %d|about %q", asked.n, text)})
		}
		if r.IntN(2) == 0 {
			p.blocks = append(p.blocks, words())
		}
		switch n := r.IntN(22); {
		case n < 5 && results < 3:
			for range 1 + r.IntN(2) {
				p.blocks = append(p.blocks, bash(fmt.Sprintf("echo %d; sleep 0.0%d; exit %d", r.Uint32(), r.IntN(5), r.IntN(2))))
			}
			if r.IntN(3) == 0 {
				p.blocks = append(p.blocks, words())
			}
		case n < 8 && results < 3:
			p.blocks = append(p.blocks, bash(fmt.Sprintf("echo %d > made-up", asked.n)))
		case n < 9 && results < 3 && !strings.HasPrefix(text, "subagent"): // which has no such tool
			type fields map[string]any
			var questions []fields
			for i := range 1 + r.IntN(3) {
				options := []fields{{"label": fmt.Sprint("Up", asked.n), "description": "u"}, {"label": fmt.Sprint("Down", asked.n), "description": "d"}}
				questions = append(questions, fields{"question": fmt.Sprintf("Which %d <of> %d?", i, asked.n), "header": "Which", "multiSelect": r.IntN(2) == 0, "options": options})
			}
			p.blocks = append(p.blocks, uses("AskUserQuestion", fields{"questions": questions}))
		case n < 12 && results < 3:
			p.blocks = append(p.blocks, uses("Task", map[string]any{
				"description": "made up", "prompt": fmt.Sprintf("subagent %d", asked.n), "subagent_type": "general-purpose",
				"run_in_background": r.IntN(3) > 0,
			}))
		case n < 13:
			p.status = http.StatusBadRequest
		case n < 14:
			p.stop, p.why, p.blocks = "refusal", []string{"", "cyber"}[r.IntN(2)], append(p.blocks, words())
		case n < 16 && !strings.HasPrefix(text, "subagent"):
			p.hangs, p.blocks = true, append(p.blocks, words())
		case n < 17: // a call that can't be read
			p.stop, p.blocks = "tool_use", append(p.blocks, words())
		default:
			p.blocks = append(p.blocks, words())
		}
		return p
	}
}
