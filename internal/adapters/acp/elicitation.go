// Elicitation for the ACP adapter: elicitation/create asks the user for
// structured input (a form), a yes or no (a form with no fields), or consent
// to open a URL. Requests are surfaced as provider-neutral user-input or
// permission requests and answered through Respond, sharing the permission
// request lifecycle.
package acp

import (
	"context"
	"encoding/json"

	acp "github.com/Aqothy/go-acp"
	"github.com/Aqothy/go-acp/schema"
	"github.com/Aqothy/maiD/internal/adapters/elicitation"
	"github.com/Aqothy/maiD/internal/provider"
)

// createElicitation answers elicitation/create. Params arrive raw so the form's
// questions keep the order the agent wrote them in.
func (h *Instance) createElicitation(ctx context.Context, params json.RawMessage) (schema.CreateElicitationResponse, error) {
	var req schema.CreateElicitationRequest
	var raw struct {
		RequestedSchema json.RawMessage `json:"requestedSchema"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return schema.CreateElicitationResponse{}, acp.InvalidParamsError(err)
	}
	_ = json.Unmarshal(params, &raw)
	var mode, link string
	var sessionID *schema.SessionId
	switch kind := req.Variant.(type) {
	case *schema.ElicitationFormMode:
		mode, sessionID = "form", kind.SessionID
	case *schema.ElicitationUrlMode:
		mode, link, sessionID = "url", kind.URL, kind.SessionID
	case *schema.Unknown:
		mode = kind.Tag
	}
	asked, form, err := elicitation.Parse(req.Message, mode, link, raw.RequestedSchema)
	if err != nil {
		return schema.CreateElicitationResponse{}, acp.InvalidParamsError(err)
	}
	if sessionID == nil {
		return h.askDuringSignIn(ctx, asked, form), nil
	}
	if form.Confirms() {
		asked.Details = append(json.RawMessage(nil), params...)
	}
	response, answered := h.ask(ctx, string(*sessionID), "", asked, form, true)
	if !answered {
		return elicitationResponse(elicitation.ActionCancel, nil), nil
	}
	return elicitationResponse(response.elicited, response.content), nil
}

// askDuringSignIn shows a request-scoped elicitation (one with no session,
// e.g. while authenticate runs) through the sign-in in progress. With no
// sign-in to ask on, nobody can answer it, so it is cancelled.
func (h *Instance) askDuringSignIn(ctx context.Context, asked provider.Request, form *elicitation.Form) schema.CreateElicitationResponse {
	h.mu.Lock()
	ask := h.signInAsk
	h.mu.Unlock()
	cancelled := elicitationResponse(elicitation.ActionCancel, nil)
	if ask == nil {
		return cancelled
	}
	answer, err := ask(ctx, asked)
	if err != nil {
		return cancelled
	}
	elicited, content, err := elicitation.Answer(form, answer.Action, answer.Answers)
	if err != nil {
		return cancelled
	}
	return elicitationResponse(elicited, content)
}

func elicitationResponse(action elicitation.Action, content map[string]any) schema.CreateElicitationResponse {
	switch action {
	case elicitation.ActionAccept:
		accepted := &schema.ElicitationAcceptAction{}
		if len(content) > 0 {
			accepted.Content = make(map[string]schema.ElicitationContentValue, len(content))
			for key, value := range content {
				accepted.Content[key] = value
			}
		}
		return schema.CreateElicitationResponse{Variant: accepted}
	case elicitation.ActionDecline:
		return schema.CreateElicitationResponse{Variant: &schema.CreateElicitationResponseDecline{}}
	default:
		return schema.CreateElicitationResponse{Variant: &schema.CreateElicitationResponseCancel{}}
	}
}
