// Package journal is the repro journal. The kernel is
// deterministic, so its inputs are a complete record of what it did. A run of the daemon is a
// segment, with two parts:
//
//   - The state the run started from: the recovered state.
//   - Every input the kernel stepped, in order.
//
// Replaying a segment reproduces every state and every effect exactly, on any machine. That
// includes assertions written after the bug was reported: the replay finds the first step
// that breaks them, and Minimize shrinks the inputs to a small case that still does.
//
// Inputs carry IDs, kinds and offsets, never content: no prompt text and no tool output. The
// real daemon's inputs refer to content by its row and hash in the store. So the journal can
// be on by default and stay local without holding anything a person typed. Exporting it for a
// bug report is an explicit act, and the person sees the file.
package journal

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// Segment is one daemon run.
type Segment struct {
	Snapshot k.State
	Inputs   []model.Input
}

// Check is an assertion over one step: the state after it, the input and what it produced.
// It may keep memory across steps (a closure), as an assertion about a sequence does.
type Check func(s *k.State, in model.Input, b model.Batch) error

// Violation says where a replay first broke a check.
type Violation struct {
	Segment, Step int
	Err           error
}

func (v *Violation) Error() string {
	return fmt.Sprintf("segment %d, step %d: %v", v.Segment, v.Step, v.Err)
}

// Replay steps every segment from its snapshot and returns the first violation, or nil. A
// kernel panic is a violation too: it is the kernel's own fail-stop assertion.
func Replay(segs []Segment, check Check) (v *Violation) {
	for si, seg := range segs {
		s := seg.Snapshot.Clone()
		for i, in := range seg.Inputs {
			err := step(&s, in, check)
			if err != nil {
				return &Violation{si, i, err}
			}
		}
	}
	return nil
}

func step(s *k.State, in model.Input, check Check) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("kernel panic: %v", r)
		}
	}()
	b := s.Step(in)
	return check(s, in, b)
}

// Fingerprints replays the segments and hashes the canonical state after every step. Two
// replays must agree, or the kernel isn't deterministic: it read a clock, a random number or
// a map's iteration order. The daemon writes a fingerprint at each segment's end, so a replay
// on another machine can show it reached the same state.
// A kernel panic ends the list, so replays that both stop at the same failed assertion agree.
func Fingerprints(segs []Segment) []uint64 {
	var out []uint64
	for _, seg := range segs {
		s := seg.Snapshot.Clone()
		for _, in := range seg.Inputs {
			if step(&s, in, func(*k.State, model.Input, model.Batch) error { return nil }) != nil {
				return out
			}
			var e model.Enc
			s.Encode(&e)
			h := fnv.New64a()
			h.Write(e.B)
			out = append(out, h.Sum64())
		}
	}
	return out
}

// Minimize shrinks the last segment's inputs to a subsequence that still breaks the check the
// same way, by delta debugging (Zeller and Hildebrandt, "Simplifying and Isolating
// Failure-Inducing Input", IEEE TSE 2002). Earlier segments only build the state the last one
// starts from, so they are kept. The result is 1-minimal: removing any one input makes the
// failure go away. A subsequence that fails otherwise doesn't count: dropping an input can
// leave one that names a row no longer made, which no daemon would step.
func Minimize(segs []Segment, newCheck func() Check) []Segment {
	last := len(segs) - 1
	want := Replay(segs, newCheck())
	fails := func(in []model.Input) bool {
		try := append(append([]Segment(nil), segs[:last]...), Segment{segs[last].Snapshot, in})
		v := Replay(try, newCheck())
		return v != nil && want != nil && v.Err.Error() == want.Err.Error()
	}
	in := append([]model.Input(nil), segs[last].Inputs...)
	for n := 2; len(in) >= 2; {
		chunk := (len(in) + n - 1) / n
		reduced := false
		for start := 0; start < len(in); start += chunk {
			// Try the complement of one chunk.
			rest := append(append([]model.Input(nil), in[:start]...), in[min(start+chunk, len(in)):]...)
			if fails(rest) {
				in, n, reduced = rest, max(n-1, 2), true
				break
			}
		}
		if !reduced {
			if n >= len(in) {
				break
			}
			n = min(n*2, len(in))
		}
	}
	return append(append([]Segment(nil), segs[:last]...), Segment{segs[last].Snapshot, in})
}

// The file format: a magic line, then per segment the snapshot as one JSON line, the input
// count and the inputs as varints, in the order kernel.Enc.Input writes them. A real daemon
// takes the snapshot from its store: the rows the run recovered, referenced, not copied.
const magic = "maid-journal 1\n"

// Encode writes the segments redacted.
func Encode(segs []Segment) []byte {
	var b bytes.Buffer
	b.WriteString(magic)
	for _, seg := range Redact(segs) {
		snap, _ := json.Marshal(seg.Snapshot)
		b.Write(snap)
		b.WriteByte('\n')
		var e model.Enc
		e.I(len(seg.Inputs))
		for _, in := range seg.Inputs {
			e.Input(in)
		}
		b.Write(binary.AppendUvarint(nil, uint64(len(e.B))))
		b.Write(e.B)
	}
	return b.Bytes()
}

func Decode(data []byte) ([]Segment, error) {
	if !bytes.HasPrefix(data, []byte(magic)) {
		return nil, errors.New("not a journal")
	}
	data = data[len(magic):]
	var segs []Segment
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			return nil, errors.New("truncated snapshot")
		}
		var seg Segment
		if err := json.Unmarshal(data[:nl], &seg.Snapshot); err != nil {
			return nil, err
		}
		data = data[nl+1:]
		size, n := binary.Uvarint(data)
		if n <= 0 || uint64(len(data)-n) < size {
			return nil, errors.New("truncated inputs")
		}
		d := decoder{b: data[n : n+int(size)]}
		data = data[n+int(size):]
		count := d.i()
		for range count {
			seg.Inputs = append(seg.Inputs, d.input())
		}
		if d.err != nil {
			return nil, d.err
		}
		segs = append(segs, seg)
	}
	return segs, nil
}

type decoder struct {
	b   []byte
	err error
}

func (d *decoder) i() int { return int(d.i64()) }

func (d *decoder) i64() int64 {
	v, n := binary.Varint(d.b)
	if n <= 0 {
		d.err = errors.New("bad varint")
		return 0
	}
	d.b = d.b[n:]
	return v
}

func (d *decoder) u() uint8 {
	if len(d.b) == 0 {
		d.err = errors.New("short input")
		return 0
	}
	v := d.b[0]
	d.b = d.b[1:]
	return v
}

func (d *decoder) s() string {
	n := d.i()
	if n < 0 || n > len(d.b) {
		d.err = errors.New("short input")
		return ""
	}
	v := string(d.b[:n])
	d.b = d.b[n:]
	return v
}

// input reads the fields in kernel.Enc.Input's order.
func (d *decoder) input() model.Input {
	var in model.Input
	in.Kind = model.IKind(d.u())
	in.At = d.i64()
	in.Client = d.i()
	in.Seq = d.i()
	in.Cmd = model.CKind(d.u())
	in.Thread = model.ThreadID(d.i())
	in.Part = model.ParticipantID(d.i())
	in.Delivery = model.DeliveryID(d.i())
	in.Slot = d.i()
	in.Gen = model.Gen(d.i())
	in.Ev = model.EvKind(d.u())
	in.Effect = model.EffectID(d.i())
	in.Turn = model.TurnID(d.i())
	in.Probe = model.Probe(d.u())
	in.Finished = d.u() != 0
	in.Stale = d.u() != 0
	in.Key = d.i()
	in.Open = d.u() != 0
	in.Steer = d.u() != 0
	in.Tree = d.u() != 0
	in.Force = d.u() != 0
	in.Archive = d.u() != 0
	in.Pin = d.u() != 0
	in.Fields = model.Fields(d.u())
	in.Text = d.s()
	in.TextLen = d.i()
	in.Path = d.s()
	in.Index = d.i()
	in.Instance = model.InstanceID(d.i())
	in.Project = model.ProjectID(d.i())
	in.Scope = model.Scope(d.u())
	in.Provider = d.s()
	in.Caps = model.Caps{Steer: d.u() != 0, Resumable: d.u() != 0, NoHistory: d.u() != 0, StopTask: d.u() != 0, Fork: d.u() != 0}
	for range d.i() {
		in.Settings = append(in.Settings, model.Setting{ID: d.s(), Value: d.s()})
	}
	in.Item = model.ItemID(d.i())
	in.ItemKind = model.ItemKind(d.u())
	in.Status = model.ItemStatus(d.u())
	in.Request = model.RequestID(d.i())
	in.ReqKind = model.ReqKind(d.u())
	return in
}

// Redact replaces the segments' content with stand-ins that keep what the kernel reads of it:
// whether a text is empty, which texts are equal, and how long an appended text is. So a
// redacted journal replays to the same decisions, and holds nothing a person typed or an agent
// wrote.
func Redact(segs []Segment) []Segment {
	out := make([]Segment, len(segs))
	for i, seg := range segs {
		s := seg.Snapshot.Clone()
		for t := range s.Threads {
			standIn(&s.Threads[t].Title)
			standIn(&s.Threads[t].Origin.Key)
		}
		for p := range s.Parts {
			s.Parts[p].Settings = redactSettings(s.Parts[p].Settings)
			s.Parts[p].Pending = redactSettings(s.Parts[p].Pending)
		}
		for i := range s.Inflight {
			s.Inflight[i].Settings = redactSettings(s.Inflight[i].Settings)
			standIn(&s.Inflight[i].Origin.Key)
			standIn(&s.Inflight[i].Text)
		}
		for j := range s.Items {
			it := &s.Items[j]
			standIn(&it.Fields)
			it.Segs = nil
		}
		for r := range s.Requests {
			standIn(&s.Requests[r].Answer)
		}
		for j := range s.Projects {
			standIn(&s.Projects[j].Name)
			standIn(&s.Projects[j].Path)
		}
		for j := range s.Instances {
			standIn(&s.Instances[j].Settings)
		}
		ins := append([]model.Input(nil), seg.Inputs...) // nil when empty, as Decode makes it
		for j := range ins {
			if in := &ins[j]; in.Kind == model.IEvent && in.Ev == model.EvAppend {
				if len(in.Text) > 0 {
					in.TextLen = len(in.Text)
					in.Text = ""
				}
			} else {
				standIn(&in.Text)
				standIn(&in.Path)
				in.Settings = redactSettings(in.Settings)
			}
		}
		out[i] = Segment{s, ins}
	}
	return out
}

// redactSettings stands in for the values in a copy: the snapshot shares its slices.
func redactSettings(ss []model.Setting) []model.Setting {
	out := slices.Clone(ss)
	for i := range out {
		standIn(&out[i].Value)
	}
	return out
}

func standIn(s *string) {
	if *s != "" {
		h := fnv.New64a()
		h.Write([]byte(*s))
		*s = fmt.Sprintf("#%016x", h.Sum64())
	}
}

// Report is the bug report file a freeze writes: the run's journal up to and including the
// input whose step failed, the check it failed and the threads it froze. Replaying the journal
// with the kernel's self-checks fails at its last input.
type Report struct {
	Check   string
	Frozen  []model.ThreadID
	Journal []Segment
}

const reportMagic = "maid-bug 1\n"

// Encode writes the report with its journal redacted. The check's message names rows by ID and
// state only, so it holds no content either.
func (r Report) Encode() []byte {
	head, _ := json.Marshal(struct {
		Check  string
		Frozen []model.ThreadID
	}{r.Check, r.Frozen})
	b := append([]byte(reportMagic), head...)
	b = append(b, '\n')
	return append(b, Encode(r.Journal)...)
}

func DecodeReport(data []byte) (Report, error) {
	var r Report
	if !bytes.HasPrefix(data, []byte(reportMagic)) {
		return r, errors.New("not a bug report")
	}
	data = data[len(reportMagic):]
	nl := bytes.IndexByte(data, '\n')
	if nl < 0 {
		return r, errors.New("truncated bug report")
	}
	if err := json.Unmarshal(data[:nl], &r); err != nil {
		return r, err
	}
	var err error
	r.Journal, err = Decode(data[nl+1:])
	return r, err
}
