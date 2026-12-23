package kernel

import (
	"maps"
	"slices"

	"github.com/Aqothy/maiD/internal/core/model"
)

// Encode writes the state canonically: equal states encode to equal bytes.
func (s *State) Encode(e *model.Enc) {
	encodeAll(e, s.Instances, e.Instance)
	encodeAll(e, s.Projects, e.Project)
	encodeAll(e, s.Threads, e.Thread)
	encodeAll(e, s.Parts, e.Part)
	encodeAll(e, s.Deliveries, e.Delivery)
	encodeAll(e, s.Turns, e.Turn)
	e.I(len(s.Items))
	for _, i := range slices.Sorted(maps.Keys(s.Items)) {
		e.I(int(i))
		e.Item(*s.Items[i])
	}
	encodeAll(e, s.Requests, e.Request)
	e.I(len(s.Asking))
	for _, r := range s.Asking {
		e.I(int(r))
	}
	encodeAll(e, s.Procs, e.Proc)
	encodeAll(e, s.Inflight, e.Effect)
	encodeAll(e, s.Clients, e.Client)
	encodeAll(e, s.Spawns, e.Spawn)
	e.I(int(s.NextEffect))
	e.I64(s.IdleAfter)
	e.I(s.WarmMax)
	e.I64(s.ContinueWithin)
	e.I(s.MaxDepth)
	e.I(s.MaxRunning)
	e.I(s.HopLimit)
	e.I64(s.Now)
	e.Rev(s.Rev)
}

func encodeAll[T any](e *model.Enc, rows []T, row func(T)) {
	e.I(len(rows))
	for _, r := range rows {
		row(r)
	}
}
