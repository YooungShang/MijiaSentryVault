package sd

import (
	"testing"
	"time"
)

func seqsOf(chunks []seqChunk) []uint16 {
	out := make([]uint16, 0, len(chunks))
	for _, c := range chunks {
		out = append(out, c.Seq)
	}
	return out
}

func TestCh1ReorderInOrderPassesThrough(t *testing.T) {
	q := newCh1Reorder()
	now := time.Unix(1000, 0)
	for s := uint16(0); s < 3; s++ {
		ready, note := q.push(now, s, []byte{byte(s)})
		if note != "" {
			t.Fatalf("unexpected note %q for in-order seq %d", note, s)
		}
		if len(ready) != 1 || ready[0].Seq != s {
			t.Fatalf("seq %d: ready=%v", s, seqsOf(ready))
		}
	}
}

func TestCh1ReorderDropsLateDuplicate(t *testing.T) {
	q := newCh1Reorder()
	now := time.Unix(1000, 0)
	for s := uint16(0); s < 122; s++ {
		if ready, _ := q.push(now, s, []byte{byte(s)}); len(ready) != 1 {
			t.Fatalf("seq %d not delivered", s)
		}
	}
	// The relay re-sends seq 0 between seq 120 and seq 121; it must be dropped
	// and must not move the expected sequence.
	if ready, note := q.push(now, 0, []byte{1, 1, 1}); len(ready) != 0 || note == "" {
		t.Fatalf("late duplicate seq 0 was accepted: ready=%v note=%q", seqsOf(ready), note)
	}
	if q.next != 122 {
		t.Fatalf("next=%d, want 122", q.next)
	}
	if ready, note := q.push(now, 122, []byte{1}); len(ready) != 1 || ready[0].Seq != 122 || note != "" {
		t.Fatalf("seq 122 not delivered after duplicate: ready=%v note=%q", seqsOf(ready), note)
	}
}

func TestCh1ReorderBuffersEarlyAndFlushesInOrder(t *testing.T) {
	q := newCh1Reorder()
	now := time.Unix(1000, 0)
	// seq 2 arrives before 1: hold it, then deliver 1 and 2 together.
	if ready, note := q.push(now, 2, []byte("two")); len(ready) != 0 || note == "" {
		t.Fatalf("early seq 2 was not buffered: ready=%v note=%q", seqsOf(ready), note)
	}
	if ready, _ := q.push(now, 1, []byte("one")); len(ready) != 0 {
		t.Fatalf("seq 1 delivered while 0 still missing: %v", seqsOf(ready))
	}
	ready, _ := q.push(now, 0, []byte("zero"))
	got := seqsOf(ready)
	if len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("flush order=%v, want [0 1 2]", got)
	}
	if string(ready[1].Data) != "one" || string(ready[2].Data) != "two" {
		t.Fatalf("chunk data out of order")
	}
	if q.next != 3 || len(q.pending) != 0 {
		t.Fatalf("state after flush: next=%d pending=%d", q.next, len(q.pending))
	}
}

func TestCh1ReorderSkipsDuplicateBuffered(t *testing.T) {
	q := newCh1Reorder()
	now := time.Unix(1000, 0)
	q.push(now, 2, []byte("a"))
	if _, note := q.push(now, 2, []byte("b")); note == "" {
		t.Fatalf("second copy of buffered seq 2 was not reported")
	}
	if len(q.pending) != 1 || string(q.pending[2]) != "a" {
		t.Fatalf("buffered copy was overwritten")
	}
}

func TestCh1ReorderWrapAround(t *testing.T) {
	q := newCh1Reorder()
	q.next = 65535
	now := time.Unix(1000, 0)
	// seq 0 arrives early while next is 65535: it is one ahead after the wrap.
	ready, _ := q.push(now, 0, []byte("zero"))
	if len(ready) != 0 || len(q.pending) != 1 {
		t.Fatalf("seq 0 should be buffered across the wrap: ready=%v pending=%d", seqsOf(ready), len(q.pending))
	}
	ready, _ = q.push(now, 65535, []byte("last"))
	got := seqsOf(ready)
	if len(got) != 2 || got[0] != 65535 || got[1] != 0 {
		t.Fatalf("wrap flush order=%v", got)
	}
	if q.next != 1 {
		t.Fatalf("next=%d after wrap, want 1", q.next)
	}
}

func TestCh1ReorderOverdue(t *testing.T) {
	q := newCh1Reorder()
	now := time.Unix(1000, 0)
	q.push(now, 1, []byte("one"))
	if _, _, ok := q.overdue(now.Add(channelGapTimeout-time.Millisecond), channelGapTimeout); ok {
		t.Fatalf("gap reported before timeout")
	}
	missing, buffered, ok := q.overdue(now.Add(channelGapTimeout), channelGapTimeout)
	if !ok || missing != 0 || buffered != 1 {
		t.Fatalf("gap not reported: missing=%d buffered=%d ok=%v", missing, buffered, ok)
	}
	// Once the gap fills the timer clears.
	q.push(now.Add(channelGapTimeout), 0, []byte("zero"))
	if _, _, ok := q.overdue(now.Add(2*channelGapTimeout), channelGapTimeout); ok {
		t.Fatalf("overdue after gap healed")
	}
}
