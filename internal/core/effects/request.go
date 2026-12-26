package effects

import (
	"encoding/json"

	"github.com/Aqothy/maiD/internal/adapter"
	"github.com/Aqothy/maiD/internal/core/model"
)

// What a request asks and what its person answers are JSON on its row, which the kernel doesn't read.

// AskText is x as a request's row has it.
func AskText(x adapter.Ask) string { return text(x) }

// AskOf is what a request's row says it asks.
func AskOf(row string) (ask adapter.Ask) {
	_ = json.Unmarshal([]byte(row), &ask) // our own
	return ask
}

// AnswerText is x as a request's row has it.
func AnswerText(x adapter.Answer) string {
	if x.Choice == "" {
		return model.Cancelled
	}
	return text(x)
}

// AnswerOf undoes AnswerText.
func AnswerOf(row string) (x adapter.Answer) {
	_ = json.Unmarshal([]byte(row), &x) // our own, or Cancelled, which has none
	return x
}

func text(v any) string {
	b, _ := json.Marshal(v) // these can't fail
	return string(b)
}

// Answer is the command with which a person answers request r, whose row says that it asks ask, or what is wrong
// with their answer.
func Answer(r model.RequestID, ask string, x adapter.Answer) (model.Input, error) {
	x, stops, err := AskOf(ask).Takes(x)
	return model.Input{Cmd: model.CAnswer, Request: r, Text: AnswerText(x), Stop: stops}, err
}
