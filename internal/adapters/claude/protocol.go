package claude

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
	"uuid"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// The types are the TypeScript SDK's (sdk.d.ts), with the fields that are used here.

// What is sent.
type (
	userMessage struct {
		Type     string      `json:"type"`
		UUID     string      `json:"uuid"`
		Parent   *string     `json:"parent_tool_use_id"` // it has to be there
		Message  userContent `json:"message"`
		Priority string      `json:"priority,omitempty"`
	}
	userContent struct {
		Role    string `json:"role"`
		Content []any  `json:"content"`
	}
	textBlock struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	fileBlock struct {
		Type   string     `json:"type"`
		Title  string     `json:"title,omitempty"`
		Source fileSource `json:"source"`
	}
	fileSource struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	}

	controlRequest struct {
		Type    string `json:"type"`
		ID      string `json:"request_id"`
		Request any    `json:"request"`
	}
	initialize struct {
		Subtype string `json:"subtype"`
		// PerTaskStop says that a person can stop background tasks one by one. Else an interrupt ends those that are agents.
		PerTaskStop bool                     `json:"perTaskStopAffordance"`
		Hooks       map[string][]hookMatcher `json:"hooks"`
	}
	hookMatcher struct {
		Callbacks []string `json:"hookCallbackIds"`
	}
	endSession struct {
		Subtype string `json:"subtype"`
	}
	stopTask struct {
		Subtype string `json:"subtype"`
		Task    string `json:"task_id"`
	}
	interrupt struct {
		Subtype      string `json:"subtype"`
		CancelQueued bool   `json:"cancel_queued"` // also what it hasn't read
	}

	controlResponse struct {
		Type     string `json:"type"`
		Response any    `json:"response"`
	}
	success struct {
		Subtype  string `json:"subtype"`
		ID       string `json:"request_id"`
		Response any    `json:"response"`
	}
	failure struct {
		Subtype string `json:"subtype"`
		ID      string `json:"request_id"`
		Error   string `json:"error"`
		Code    string `json:"error_code"`
	}
	permissionResult struct {
		Behavior  string          `json:"behavior"`
		Input     json.RawMessage `json:"updatedInput,omitempty"`
		Updates   json.RawMessage `json:"updatedPermissions,omitempty"`
		Message   string          `json:"message,omitempty"`
		Interrupt bool            `json:"interrupt,omitempty"`
		ToolUse   string          `json:"toolUseID"`
		Decision  string          `json:"decisionClassification,omitempty"` // whose it was, for Claude Code's own record
	}
	elicitResult struct {
		Action string `json:"action"`
	}
)

func answers(request string, with any) controlResponse {
	return controlResponse{"control_response", success{"success", request, with}}
}

// What comes back.
type (
	// frame is what all messages have. Its name is as in features.txt.
	frame struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		UUID    string `json:"uuid"`
		Parent  string `json:"parent_tool_use_id"` // the call of the subagent that says it
		// UserMessages are the messages that the turn has read so far.
		UserMessages []string `json:"user_message_uuids"`
		Retracted    []string `json:"retracted_message_uuids"` // messages that Claude Code takes back
		Supersedes   []string `json:"supersedes"`              // the same, of an assistant message that replaces them
		ID           string   `json:"request_id"`              // of a control_request and a control_cancel_request
	}
	response struct {
		ID      string `json:"request_id"`
		Subtype string `json:"subtype"`
		Error   string `json:"error"`
	}
	// lifecycle is what becomes of a message. The types don't have it, but all clients use it (claude-agent-sdk-python,
	// _note_finished_prompt).
	lifecycle struct {
		Message string `json:"command_uuid"`
		State   string `json:"state"`
	}
	// asked is a control_request. The fields are can_use_tool's.
	asked struct {
		Subtype string `json:"subtype"`
		Tool    string `json:"tool_name"`
		Display string `json:"display_name"`
		Server  struct {
			Name string `json:"name"`
		} `json:"mcp_server"`
		ToolUse   string          `json:"tool_use_id"`
		Agent     string          `json:"agent_id"` // the subagent that asks
		Input     json.RawMessage `json:"input"`
		Title     string          `json:"title"`
		Reason    string          `json:"decision_reason"`
		Suggests  json.RawMessage `json:"permission_suggestions"`
		Unsafe    json.RawMessage `json:"classifier_approvable"`      // there if it, or a part of it, is of a kind that is always asked for
		AskRule   json.RawMessage `json:"matched_ask_rule"`           // one of the person's own has it ask
		NoRule    bool            `json:"suppress_always_allow_rule"` // what it suggests would allow more than this
		Unchecked bool            `json:"auto_mode_unchecked"`        // it takes nothing that it suggests
		DefaultNo bool            `json:"default_to_no"`
	}
	// stopInput is what a hook gets as the agent ends its reply.
	stopInput struct {
		Crons []json.RawMessage `json:"session_crons"` // all that is to start a turn later: /loop, CronCreate and ScheduleWakeup
	}
	initialized struct {
		Mode         string   `json:"permissionMode"`
		Capabilities []string `json:"capabilities"`
	}
	said struct {
		Message struct {
			ID      string  `json:"id"`
			Content content `json:"content"`
		} `json:"message"`
		Replay   bool         `json:"isReplay"`
		APIError bool         `json:"is_api_error_message"` // Claude Code itself wrote it. The types don't have it
		Results  []toolResult `json:"tool_result_meta"`
		Feedback struct {
			Event string `json:"event"`
			At    int    `json:"text_at"` // where the hook's own words begin
		} `json:"hook_feedback"`
	}
	// toolResult is what Claude Code says of a tool's result. The types don't have it.
	toolResult struct {
		ID        string `json:"id"`
		RefusedBy string `json:"refused_by"` // "rule", "hook" or "auto_mode". A person's No has none
		Decision  struct {
			Type string `json:"reason_type"`
			Hook struct {
				Lead string `json:"lead"` // what comes before the hook's own words
			} `json:"hook_framing"`
		} `json:"permission_decision"`
	}
	denied struct {
		ToolUse string `json:"tool_use_id"`
		Type    string `json:"decision_reason_type"`
		Reason  string `json:"decision_reason"`
	}
	apiRetry struct {
		Attempt  int    `json:"attempt"`
		Max      int    `json:"max_retries"`
		Status   int    `json:"error_status"` // null if the API didn't answer
		Error    string `json:"error"`
		Category string `json:"error_category"` // the same, of a subagent
		Limit    struct {
			ResetsAt int64 `json:"resets_at"`
		} `json:"usage_limit"`
	}
	toolProgress struct {
		Retry *apiRetry `json:"subagent_retry"`
	}
	informational struct {
		Level   string `json:"level"`
		Content string `json:"content"`
		// What a hook made of a message, and why, but for one of the person's own commands. The types have neither.
		Hook struct {
			Kind string `json:"kind"`
		} `json:"prompt_hook_notice"`
		Outcome struct {
			Reason string `json:"reason"`
		} `json:"prompt_submit_outcome"`
	}
	modelFallback struct {
		Content string `json:"content"`
		Scope   string `json:"scope"`
	}
	hookResponse struct {
		Name    string `json:"hook_name"` // such as PreToolUse:Bash
		Event   string `json:"hook_event"`
		Outcome string `json:"outcome"`
		Code    int    `json:"exit_code"`
		Stdout  string `json:"stdout"`
		Stderr  string `json:"stderr"`
	}
	// hookSays is a hook's stdout, if that is JSON.
	hookSays struct {
		Message  string `json:"systemMessage"`
		Continue *bool  `json:"continue"`
		Reason   string `json:"stopReason"`
		Decision string `json:"decision"`
		Why      string `json:"reason"` // of that
	}
	// wakeup is the input of ScheduleWakeup.
	wakeup struct {
		Stop bool `json:"stop"` // it only ends the one there is
	}
	block struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
		ToolUse  string          `json:"tool_use_id"`
		Content  content         `json:"content"`
		IsError  bool            `json:"is_error"`

		raw json.RawMessage
	}
	streamEvent struct {
		Event struct {
			Type    string `json:"type"`
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
			Block block `json:"content_block"`
			Delta struct {
				Text     json.RawMessage `json:"text"`
				Thinking json.RawMessage `json:"thinking"`
			} `json:"delta"`
		} `json:"event"`
	}
	result struct {
		IsError        bool     `json:"is_error"`
		Terminal       string   `json:"terminal_reason"`
		Denials        []denial `json:"permission_denials"`
		StartupFailure string   `json:"startup_failure_reason"`
		Errors         []string `json:"errors"`
	}
	denial struct {
		Unchecked bool `json:"auto_mode_unchecked"`
	}
	sessionState struct {
		State string `json:"state"`
	}
	status struct {
		Status string `json:"status"`
		Mode   string `json:"permissionMode"` // only once it has changed
	}
	task struct {
		ID string `json:"task_id"`
	}
	backgroundTasks struct {
		Tasks []task `json:"tasks"`
	}
)

func (f frame) name() string {
	if f.Subtype == "" {
		return f.Type
	}
	return f.Type + "/" + f.Subtype
}

func (b *block) UnmarshalJSON(raw []byte) error {
	type fields block
	b.raw = slices.Clone(raw)
	return json.Unmarshal(raw, (*fields)(b))
}

// content is a list of blocks, or a text.
type content []block

func (c *content) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '"' {
		return json.Unmarshal(b, (*[]block)(c))
	}
	*c = content{{Type: "text"}}
	return json.Unmarshal(b, &(*c)[0].Text)
}

func (c content) text() string {
	var texts []string
	for _, b := range c {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// contentOf is what Claude Code is sent for do, unless it has a file of a kind that Claude can't read.
func contentOf(do adapter.Prompt) (blocks []any, ok bool) {
	if len(do.Missed) > 0 {
		blocks = append(blocks, textBlock{"text", handoff(do.Missed)})
	}
	if blocks, ok = appendMessage(blocks, do.Message); !ok {
		return nil, false
	}
	return blocks, true
}

func appendMessage(blocks []any, m adapter.Message) ([]any, bool) {
	for _, f := range m.Files {
		source := fileSource{"base64", f.Type, base64.StdEncoding.EncodeToString(f.Data)}
		switch {
		case slices.Contains([]string{"image/jpeg", "image/png", "image/gif", "image/webp"}, f.Type):
			blocks = append(blocks, fileBlock{Type: "image", Source: source})
		case f.Type == "application/pdf":
			blocks = append(blocks, fileBlock{"document", f.Name, source})
		case utf8.Valid(f.Data):
			blocks = append(blocks, fileBlock{"document", f.Name, fileSource{"text", "text/plain", string(f.Data)}})
		default:
			return nil, false
		}
	}
	if m.Text != "" {
		blocks = append(blocks, textBlock{"text", m.Text})
	}
	return blocks, true
}

// handoff tells of turns that another session had.
func handoff(missed []adapter.Turn) string {
	var b strings.Builder
	b.WriteString("This chat went on elsewhere before the message below. It was said there:\n")
	for _, t := range missed {
		for _, m := range t.Asked {
			b.WriteString("\nThe user: " + m.Text + "\n")
			for _, f := range m.Files {
				b.WriteString("(with the file " + f.Name + ")\n")
			}
		}
		if t.Answer != "" {
			b.WriteString("\n" + t.Agent + ": " + t.Answer + "\n")
		}
	}
	return b.String()
}

func newUUID() string { return uuid.NewV4().String() }

// uuidOf makes up what Claude Code calls a message each time it is sent: it never runs one whose uuid it had before.
// The first half says which message it is, which is how it is found in the transcript.
func uuidOf(d model.DeliveryID) string {
	u := uuid.NewV4()
	binary.BigEndian.PutUint64(u[:8], uint64(d)>>12<<16|8<<12|uint64(d)&0xfff) // version 8, for a format of one's own
	return u.String()
}

// deliveryOf undoes uuidOf.
func deliveryOf(id string) (d model.DeliveryID, ok bool) {
	u, err := uuid.Parse(id)
	first := binary.BigEndian.Uint64(u[:8])
	return model.DeliveryID(first>>16<<12 | first&0xfff), err == nil && first>>12&0xf == 8
}
