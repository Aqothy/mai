package check

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"sync"

	k "github.com/Aqothy/maiD/internal/core/kernel"
	"github.com/Aqothy/maiD/internal/core/model"
)

// encs are encoders used again: a search encodes gigabytes.
var encs = sync.Pool{New: func() any { return new(model.Enc) }}

func encoder(noRevs bool) *model.Enc {
	e := encs.Get().(*model.Enc)
	e.B, e.NoRevs = e.B[:0], noRevs
	return e
}

// hash is the fingerprint of what enc encodes, but for its revisions.
func hash(enc func(*model.Enc)) uint64 {
	e := encoder(true)
	defer encs.Put(e)
	enc(e)
	return maphash.Bytes(seed, e.B)
}

func same[T any](a, b T, enc func(*model.Enc, T)) bool {
	x, y := encoder(false), encoder(false)
	defer encs.Put(x)
	defer encs.Put(y)
	enc(x, a)
	enc(y, b)
	return bytes.Equal(x.B, y.B)
}

func encodeState(e *model.Enc, s *k.State) { s.Encode(e) }

func sameStep(a *k.State, ab model.Batch, b *k.State, bb model.Batch) bool {
	return same(ab, bb, (*model.Enc).Batch) && same(a, b, encodeState)
}

// checkChanges checks that b's Changes name exactly the rows that differ between before and
// after, in collection and key order, with the revisions that follow before's.
func checkChanges(before, after *k.State, in model.Input, b model.Batch) error {
	d := rowDiff{rev: before.Rev}
	diffRows(&d, model.RowThread, before.Threads, after.Threads, (*model.Enc).Thread,
		func(th model.Thread) bool { return th.Exists }, func(th model.Thread) bool { return th.Deleted })
	diffRows(&d, model.RowPart, before.Parts, after.Parts, (*model.Enc).Part, nil, nil)
	diffRows(&d, model.RowDelivery, before.Deliveries, after.Deliveries, (*model.Enc).Delivery,
		func(d model.Delivery) bool { return d.State != model.DNone }, nil)
	diffRows(&d, model.RowTurn, before.Turns, after.Turns, (*model.Enc).Turn, nil, nil)
	diffRows(&d, model.RowProc, before.Procs, after.Procs, (*model.Enc).Proc, nil, nil)
	diffRows(&d, model.RowClient, before.Clients, after.Clients, (*model.Enc).Client,
		func(c model.Client) bool { return c.LastSeq != 0 || len(c.Results) > 0 }, nil)
	diffRows(&d, model.RowSpawn, before.Spawns, after.Spawns, (*model.Enc).Spawn, nil, nil)
	diffItems(&d, before, after, in)
	diffRows(&d, model.RowRequest, before.Requests, after.Requests, (*model.Enc).Request,
		func(r model.Request) bool { return r.Exists }, nil)
	diffRows(&d, model.RowInstance, before.Instances, after.Instances, (*model.Enc).Instance,
		func(in model.Instance) bool { return in.Exists }, func(in model.Instance) bool { return !in.Exists })
	diffRows(&d, model.RowProject, before.Projects, after.Projects, (*model.Enc).Project,
		func(p model.Project) bool { return p.Exists }, func(p model.Project) bool { return !p.Exists })
	for _, c := range b.Changes {
		if it := after.Items[model.ItemID(c.Key)]; c.Row == model.RowItem && it != nil && (it.Rev < c.Rev || c.Item != nil && it.MetaRev != c.Rev) {
			return fmt.Errorf("item %d has revisions %d and %d, but changed at %d", c.Key, it.Rev, it.MetaRev, c.Rev)
		}
	}
	for _, r := range b.Replies {
		rs := after.Clients[r.Client].Results
		if !r.Replay && r.Result != model.ROutOfOrder && (r.Rev != b.Rev || rs[len(rs)-1] != model.ClientResult{Seq: r.Seq, Result: r.Result, Rev: r.Rev}) {
			return fmt.Errorf("command %d is answered at revision %d, recorded as %+v, not at %d", r.Seq, r.Rev, rs[len(rs)-1], b.Rev)
		}
	}
	if !slices.EqualFunc(d.want, b.Changes, sameChange) || b.Rev != d.rev || after.Rev != b.Rev {
		return fmt.Errorf("changes %v (rev %d), but the rows that changed are %v", b.Changes, b.Rev, d.want)
	}
	return nil
}

type rowDiff struct {
	rev  model.Rev
	want []model.Change
}

func (d *rowDiff) add(c model.Change) {
	d.rev++
	c.Rev = d.rev
	d.want = append(d.want, c)
}

// diffRows expects a put, or a delete if gone, for each row whose value differs, and for each
// new one that is present.
func diffRows[T any](d *rowDiff, row model.Row, before, after []T, enc func(*model.Enc, T), present, gone func(T) bool) {
	for i, r := range after {
		if i < len(before) {
			if same(before[i], r, enc) {
				continue
			}
		} else if present != nil && !present(r) {
			continue
		}
		c := model.Change{Row: row, Key: i}
		if gone != nil && gone(r) {
			c.Op = model.OpDelete
		}
		d.add(c)
	}
}

// sameChange compares two changes, and the items they carry by value but for their revisions.
func sameChange(a, b model.Change) bool {
	x, y := a.Item, b.Item
	a.Item, b.Item = nil, nil
	return a == b && (x == nil) == (y == nil) &&
		(x == nil || hash(func(e *model.Enc) { e.Item(*x) }) == hash(func(e *model.Enc) { e.Item(*y) }))
}

// diffItems expects a put for each item that is new or whose fields changed, and an append
// from its old length for each whose text grew. One that ended after its turn, or with its
// session or a freeze, left memory with a put; one that ended before, without.
func diffItems(d *rowDiff, before, after *k.State, in model.Input) {
	ids := slices.AppendSeq(slices.Collect(maps.Keys(before.Items)), maps.Keys(after.Items))
	upsert := false
	if in.Kind == model.IEvent && in.Ev == model.EvItem {
		pr, th := before.Procs[in.Slot], after.Threads[after.Parts[in.Part].Thread]
		upsert = in.Gen == pr.Gen && pr.State >= model.PUp && (in.ItemKind == model.ItemTask || th.Hold != model.HoldFrozen)
		if upsert {
			ids = append(ids, in.Item)
		}
	}
	slices.Sort(ids)
	for _, i := range slices.Compact(ids) {
		var pre, it model.Item
		if was := before.Items[i]; was != nil {
			pre = *was
		}
		it = pre
		switch now := after.Items[i]; {
		case now != nil:
			it = *now
		case upsert && in.Item == i:
			if !it.Exists {
				it = model.Item{Exists: true, Thread: after.Parts[in.Part].Thread, Part: in.Part, Turn: in.Turn, Kind: in.ItemKind}
			}
			it.Status, it.Fields = in.Status, in.Text
		case pre.Status == model.ItemRunning && (after.Parts[pre.Part].Session != model.SLive || after.Threads[pre.Thread].Hold == model.HoldFrozen):
			it.Status = model.ItemFailed
		}
		was, segs := pre.Len, len(pre.Segs)
		pre.Segs, pre.Len, pre.Rev, pre.MetaRev = it.Segs, it.Len, it.Rev, it.MetaRev
		if !same(pre, it, (*model.Enc).Item) {
			row := it
			row.Segs = nil
			d.add(model.Change{Row: model.RowItem, Key: int(i), Item: &row})
		}
		if it.Len > was {
			d.add(model.Change{Row: model.RowItem, Key: int(i), Op: model.OpAppend, Offset: was, Text: strings.Join(it.Segs[min(segs, len(it.Segs)):], "")})
		}
	}
}
