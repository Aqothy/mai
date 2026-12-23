// Package journal is the repro journal. The kernel is
// deterministic, so its inputs are a complete record of what it did. A segment has two parts:
//
//   - A state: what a run of the daemon recovered, or what a freeze left (State.Contained).
//   - Every input the kernel stepped from it, in order. An input that froze a thread is the last:
//     a replay fails there, and can't go on as the daemon did.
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
	"encoding/gob"
	"fmt"
	"hash/fnv"
	"slices"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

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

// Minimize shrinks a segment's inputs to a subsequence that still breaks the check the same way,
// by delta debugging (Zeller and Hildebrandt, "Simplifying and Isolating Failure-Inducing
// Input", IEEE TSE 2002). The result is 1-minimal: removing any one input makes the failure go
// away. A subsequence that fails otherwise doesn't count: dropping an input can leave one that
// names a row no longer made, which no daemon would step.
func Minimize(seg Segment, newCheck func() Check) Segment {
	want := Replay([]Segment{seg}, newCheck())
	fails := func(in []model.Input) bool {
		v := Replay([]Segment{{seg.Snapshot, in}}, newCheck())
		return v != nil && want != nil && v.Err.Error() == want.Err.Error()
	}
	in := seg.Inputs
	for n := 2; len(in) >= 2; {
		chunk := (len(in) + n - 1) / n
		reduced := false
		for start := 0; start < len(in); start += chunk {
			// Try the complement of one chunk.
			rest := slices.Concat(in[:start], in[min(start+chunk, len(in)):])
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
	return Segment{seg.Snapshot, in}
}

// Encode writes the segments redacted.
func Encode(segs []Segment) []byte { return encode(Redact(segs)) }

func Decode(data []byte) (segs []Segment, err error) {
	err = gob.NewDecoder(bytes.NewReader(data)).Decode(&segs)
	return segs, err
}

func encode(v any) []byte {
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(v); err != nil {
		panic(err) // a type gob can't write
	}
	return b.Bytes()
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
			standIn(&s.Parts[p].SessionTitle)
			s.Parts[p].Settings = redactSettings(s.Parts[p].Settings)
			s.Parts[p].Pending = redactSettings(s.Parts[p].Pending)
		}
		s.Inflight = slices.Clone(s.Inflight)
		for i := range s.Inflight {
			s.Inflight[i].Settings = redactSettings(s.Inflight[i].Settings)
			standIn(&s.Inflight[i].Origin.Key)
			standIn(&s.Inflight[i].Text)
		}
		for _, it := range s.Items {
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
		ins := append([]model.Input(nil), seg.Inputs...)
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

// Report is the bug report file a freeze writes: the segment it ended, the check that failed and
// the threads it froze. Replaying the segment with the kernel's self-checks fails at its last
// input.
type Report struct {
	Check   string
	Frozen  []model.ThreadID
	Journal Segment
}

// Encode writes the report with its journal redacted. The check's message names rows by ID and
// state only, so it holds no content either.
func (r Report) Encode() []byte {
	r.Journal = Redact([]Segment{r.Journal})[0]
	return encode(r)
}

func DecodeReport(data []byte) (r Report, err error) {
	err = gob.NewDecoder(bytes.NewReader(data)).Decode(&r)
	return r, err
}
