package check

import (
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// The world of a recorded run is where the run is, and what the checker's own runs may never do, it may not either.
func TestFollowed(t *testing.T) {
	s := k.New(1, 0, 1, false)
	f := Follow(&s, model.Caps{})
	for _, in := range []model.Input{
		{Cmd: model.CSend, Seq: 1, Delivery: 1},
		{Kind: model.IProcStarted, Gen: 1},
		{Kind: model.IEvent, Ev: model.EvOpened, Gen: 1, Effect: 2, New: true, Text: "s"},
		{Kind: model.IEvent, Ev: model.EvAccepted, Gen: 1, Effect: 3, Delivery: 1, Turn: 1},
	} {
		if _, err := f.Step(in, false); err != nil {
			t.Fatal(err)
		}
	}
	if has, runs := f.n.Parts[0].Turn, f.State().Parts[0].Running; runs != 1 || has != runs {
		t.Errorf("turn %d runs, but its agent has %d", runs, has)
	}
	f.n.Deliveries[1].Taken = 2
	if _, err := f.Step(model.Input{Kind: model.ITick, At: 1}, false); err == nil {
		t.Error("an agent may take a message twice")
	}
}
