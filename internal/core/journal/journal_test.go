package journal

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// TestRedacted checks that a journal file holds no content, and that its replay makes the same
// decisions as the run it records: the same effects, and texts that match where the run's did.
func TestRedacted(t *testing.T) {
	s := k.New(1, 1, 1, false)
	s.IdleAfter = 1 << 40
	ins := []model.Input{
		{Kind: model.ICommand, Seq: 1, Cmd: model.CConfig, Part: 0, Settings: []model.Setting{{ID: "model", Value: "secret-model"}}},
		{Kind: model.ICommand, Seq: 2, Cmd: model.CSend, Part: 0, Delivery: 1},
		{Kind: model.IProcStarted, Slot: 0, Gen: 1},
		{Kind: model.IEvent, Ev: model.EvOpened, Slot: 0, Gen: 1, Part: 0, Effect: 2,
			Settings: []model.Setting{{ID: "model", Value: "secret-model"}}},
		{Kind: model.IEvent, Ev: model.EvItem, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: "secret-fields"},
		{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: "secret answer"},
		{Kind: model.ICommand, Seq: 3, Cmd: model.CUpdate, Thread: 0, Fields: model.FieldTitle, Text: "secret-title"},
	}
	segs := []Segment{{Snapshot: s.Clone(), Inputs: ins}}
	mid := s.Clone() // snapshots with effects, and what they carry, in flight
	for _, in := range ins {
		mid.Step(in)
		if bytes.Contains(Encode([]Segment{{Snapshot: mid}}), []byte("secret")) {
			t.Fatalf("after %+v, the journal file holds what an effect carries", in)
		}
	}
	file := Encode(segs)
	if bytes.Contains(file, []byte("secret")) {
		t.Fatalf("the journal file holds content: %q", file)
	}
	got, err := Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	var effects [2][]model.EKind
	for i, seg := range [][]model.Input{ins, got[0].Inputs} {
		r := s.Clone()
		for _, in := range seg {
			for _, e := range r.Step(in).Effects {
				effects[i] = append(effects[i], e.Kind)
			}
		}
		if pt := r.Parts[0]; len(pt.Pending) != 0 || len(pt.Settings) != 1 || r.Items[1].Len != len("secret answer") {
			t.Fatalf("replay %d: participant %+v, item length %d", i, pt, r.Items[1].Len)
		}
	}
	if !slices.Equal(effects[0], effects[1]) {
		t.Fatalf("effects %v, replayed %v", effects[0], effects[1])
	}
	// Large appends redact to a varint length rather than writing N placeholder bytes.
	huge := strings.Repeat("secret", 10_000)
	bigSeg := []Segment{{Snapshot: s.Clone(), Inputs: []model.Input{
		{Kind: model.IEvent, Ev: model.EvItem, Slot: 0, Gen: 1, Part: 0, Item: 1},
		{Kind: model.IEvent, Ev: model.EvAppend, Slot: 0, Gen: 1, Part: 0, Item: 1, Text: huge},
	}}}
	if encoded := Encode(bigSeg); len(encoded) > 4096 {
		t.Fatalf("redacted journal with 60 KiB append took %d bytes; want compact length encoding", len(encoded))
	}
}
