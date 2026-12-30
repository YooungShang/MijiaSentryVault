package sd

import (
	"encoding/binary"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/xiaomi/miss"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/recordings"
)

// rdtMessage is one whole reply from the file-transfer channel.
type rdtMessage struct {
	Cmd     uint32
	Payload []byte
	// Err means the channel can no longer be reassembled (a sequence gap that
	// did not heal, or tap messages that were overwritten). The session
	// surfaces it instead of waiting out the file timeout and handing back a
	// scraped candidate that may be truncated.
	Err error
}

// rdtStream rebuilds whole messages out of channel 1's byte stream.
//
// Nothing about a single transport message says where a reply begins or ends. A
// reply arrives as a run of chunks, each encrypted and length-prefixed on its
// own, and only the first carries the command and the total length; the rest are
// payload and nothing else. A recording index runs to a couple of hundred of
// them. So the channel has to be treated as a stream of bytes that happens to
// arrive in pieces, not as a sequence of messages.
type rdtStream struct {
	buf []byte

	cmd     uint32
	want    int
	payload []byte

	// collecting is set when command 1 declared a zero or tiny length. That is
	// an acknowledgement, not an empty file: the MP4 then arrives as more
	// decrypted chunks without a new header. Treating want==0 as complete
	// emitted the ack and then parsed the file as a header, which reset the
	// stream and left FetchRecording with only empties.
	collecting bool
	idleTicks  int

	onPlain func([]byte)
}

func (r *rdtStream) reset() {
	r.buf, r.cmd, r.want, r.payload = nil, 0, 0, nil
	r.collecting, r.idleTicks = false, 0
}

func (r *rdtStream) push(data []byte) {
	r.buf = append(r.buf, data...)
}

// maxRDTMessage is a corrupt-length guard, not a typical size. A recording
// index is ~170 kB; a minute of footage is a ~7 MB MP4, and that file
// can arrive as one CS2 frame. 1 MiB used to reset the stream on the first
// chunk and leave FetchRecording with only the empty trailer, which it then
// read as "not found".
const maxRDTMessage = 16 << 20

// fileIdleTicks is how many quiet pump intervals close a zero-length file
// transfer. The CW500 seeks between fMP4 fragments; a 500ms gap used to look
// like the end of the file and FetchRecording returned a truncated last mdat.
// 150 * 20ms = 3s is longer than those seeks and still short for the player.
const fileIdleTicks = 150

func plausibleFile(payload []byte) bool {
	return recordings.LooksLikeMP4(payload) || len(payload) > 4096
}

func (r *rdtStream) emitCollected() rdtMessage {
	body := append([]byte(nil), r.payload...)
	r.cmd, r.want, r.payload = 0, 0, nil
	r.collecting, r.idleTicks = false, 0
	return rdtMessage{Cmd: recordings.FileCommand, Payload: body}
}

// flushIfIdle finishes a zero-length file transfer once the camera has gone
// quiet. A four-byte ack is not a file: the CW500 sends that immediately, then
// takes well over 500ms to start reading the MP4 off the card. Emitting the ack
// left FetchRecording with "largest 4 bytes" and parsed the real file as a
// header.
func (r *rdtStream) flushIfIdle() ([]rdtMessage, []string) {
	if !r.collecting {
		return nil, nil
	}
	r.idleTicks++
	if r.idleTicks < fileIdleTicks || !plausibleFile(r.payload) {
		return nil, nil
	}
	return r.takeCollected()
}

func (r *rdtStream) takeCollected() ([]rdtMessage, []string) {
	if !plausibleFile(r.payload) {
		r.cmd, r.want, r.payload = 0, 0, nil
		r.collecting, r.idleTicks = false, 0
		return nil, nil
	}
	msg := r.emitCollected()
	line := fmt.Sprintf("rdt message, cmd %d, %d bytes (collected)%s",
		msg.Cmd, len(msg.Payload), describeRDT(msg.Payload))
	return []rdtMessage{msg}, []string{line}
}

// drain takes whole messages off the buffer, leaving anything incomplete for the
// next call. It returns the messages and a running commentary for the probes,
// which are the only reader that wants to see the pieces.
func (r *rdtStream) drain(decode func([]byte) ([]byte, error)) ([]rdtMessage, []string) {
	var (
		msgs  []rdtMessage
		lines []string
	)

	for len(r.buf) >= 4 {
		size := int(binary.BigEndian.Uint32(r.buf))

		// A length that could never be right means the stream is not what this
		// thinks it is, and keeping the bytes would only misread every message
		// after them.
		if size <= 0 || size > maxRDTMessage {
			// 093ac1: a stray 1024-byte channel-1 message can be interleaved
			// in the middle of the file stream. After it, normal RDT framing
			// resumes. Resynchronise on a plausible double length instead of
			// discarding the whole transfer.
			if off := resyncRDT(r.buf); off > 0 {
				r.buf = r.buf[off:]
				lines = append(lines, fmt.Sprintf("rdt: resync skipped %d bytes", off))
				continue
			}
			r.reset()
			return msgs, append(lines, fmt.Sprintf("rdt: giving up on a stream claiming %d bytes", size))
		}
		if len(r.buf) < size+4 {
			return msgs, lines
		}

		plain, err := decode(r.buf[4 : 4+size])
		r.buf = r.buf[4+size:]
		if err != nil {
			lines = append(lines, fmt.Sprintf("rdt: %v", err))
			continue
		}
		if r.onPlain != nil {
			r.onPlain(plain)
		}

		if r.collecting {
			// Every decrypted chunk is file data. A continuation that happens
			// to look like a command header is how a 7 MB MP4 became
			// "0 replies" — the four-byte ack was dropped and the file was
			// parsed as a new message with a nonsense length.
			r.payload = append(r.payload, plain...)
			r.idleTicks = 0
			continue
		}

		if r.want == 0 {
			if len(plain) < 8 {
				lines = append(lines, fmt.Sprintf("rdt: a %d byte chunk cannot be a header", len(plain)))
				continue
			}
			r.cmd = binary.LittleEndian.Uint32(plain)
			r.want = int(binary.LittleEndian.Uint32(plain[4:]))
			if r.want < 0 || r.want > maxRDTMessage {
				r.reset()
				return msgs, append(lines, fmt.Sprintf("rdt: giving up on a payload claiming %d bytes", r.want))
			}
			r.payload = append(r.payload[:0], plain[8:]...)
		} else {
			r.payload = append(r.payload, plain...)
		}

		if r.cmd == recordings.FileCommand && r.want == 0 {
			r.collecting = true
			r.idleTicks = 0
			continue
		}
		if r.cmd == recordings.FileCommand && r.want <= 16 && !plausibleFile(r.payload) {
			r.collecting = true
			r.want = 0
			r.idleTicks = 0
			continue
		}

		if len(r.payload) < r.want {
			continue
		}

		var (
			body     []byte
			consumed int
		)
		if r.cmd == recordings.FileCommand {
			// The declared length is the MP4's length, but the camera sends a
			// four-byte zero word ahead of the file and the last bytes of the
			// file after the declared end. Taking payload[:want] kept the zero
			// word and dropped the final four bytes, which is why every
			// accepted clip's last mdat was four bytes short. fileBody takes
			// the file from its first box and requires the boxes to close.
			body, consumed = fileBody(r.payload, r.want)
			if body == nil {
				// The declared length is in, but the MP4 is not closed at a box
				// boundary yet; the camera still owes the bytes it sends past
				// the declared end. Wait for them rather than emit a file that
				// is four bytes short.
				continue
			}
		} else {
			body = append([]byte(nil), r.payload[:r.want]...)
			consumed = r.want
		}

		msgs = append(msgs, rdtMessage{Cmd: r.cmd, Payload: body})
		lines = append(lines, fmt.Sprintf("rdt message, cmd %d, %d bytes%s",
			r.cmd, len(body), describeRDT(body)))

		extra := r.payload[consumed:]
		cmd := r.cmd
		r.cmd, r.want, r.payload = 0, 0, nil

		// Bytes past the consumed end are not spare. Either the length was read
		// from the wrong place or the chunk carries more than one message. For
		// a file reply they would be the rest of the MP4: keep them rather than
		// logging them away.
		if len(extra) > 0 {
			lines = append(lines, fmt.Sprintf("rdt: %d bytes past the declared end%s",
				len(extra), describeRDT(extra)))
			if cmd == recordings.FileCommand {
				r.cmd = recordings.FileCommand
				r.collecting = true
				r.payload = append(r.payload[:0], extra...)
				r.idleTicks = 0
			}
		}
	}

	return msgs, lines
}

// resyncRDT looks for two consecutive plausible RDT lengths and returns the
// offset of the first. Used only after a corrupt length, to skip an interleaved
// non-RDT message without losing the rest of a file transfer.
func resyncRDT(b []byte) int {
	limit := len(b) - 8
	if limit > 8192 {
		limit = 8192
	}
	plausible := func(n int) bool { return n >= 8 && n <= maxRDTMessage }
	for i := 1; i <= limit; i++ {
		if b[i] != 0 || b[i+1] != 0 {
			continue
		}
		n1 := int(binary.BigEndian.Uint32(b[i : i+4]))
		if !plausible(n1) {
			continue
		}
		next := i + 4 + n1
		if next+4 > len(b) {
			continue
		}
		n2 := int(binary.BigEndian.Uint32(b[next : next+4]))
		if plausible(n2) {
			return i
		}
	}
	return -1
}

// rdtPollInterval is how often the pump looks for new traffic. The tap holds
// thousands of messages, so this only has to be short enough that a transfer
// finishes promptly, not short enough to keep up with the camera.
const rdtPollInterval = 20 * time.Millisecond

const (
	// maxPendingChunks bounds the reorder window. A 5 MB fetch needs about
	// 5,200 chunks; normal reordering spans a hundred or so.
	maxPendingChunks = 8192
	// channelGapTimeout is how long a missing sequence number may stay missing
	// before the transfer is declared unrecoverable. Observed retransmits
	// arrive about 120 messages (well under a second) after the original.
	channelGapTimeout = 3 * time.Second
)

// seqChunk is one channel-1 transport message, keyed by its transport seq.
type seqChunk struct {
	Seq  uint16
	Data []byte
}

// ch1Reorder puts channel-1 transport messages back into transport sequence
// order before they reach the RDT byte stream.
//
// Channel 1 travels as numbered UDP messages through the relay, and arrival
// order is not sequence order. A clean 5,176,511-byte fetch and a failed one
// carried exactly the same unique bytes (unique-seq total 5,206,859 both), but
// the failed one delivered seq 2616 again 121 messages late, seq 2819 four
// times and seq 2887/3576/4151 twice. Pushing those into the assembler in
// arrival order breaks RDT framing for every frame after the first late chunk,
// which is how the old code ended up handing back a scraped MP4 with garbage
// from offset 1302. The channel-1 seq counter starts at zero for each transfer.
type ch1Reorder struct {
	next    uint16
	pending map[uint16][]byte
	since   time.Time // when the oldest buffered message arrived
}

func newCh1Reorder() *ch1Reorder {
	return &ch1Reorder{pending: map[uint16][]byte{}}
}

func (q *ch1Reorder) reset() {
	q.next = 0
	q.pending = map[uint16][]byte{}
	q.since = time.Time{}
}

// push records one arriving message and returns the messages now deliverable
// in sequence order. Retransmits of slots already handed over are dropped, and
// so is a second copy of a buffered slot.
func (q *ch1Reorder) push(now time.Time, seq uint16, data []byte) (ready []seqChunk, note string) {
	delta := int16(seq - q.next)
	switch {
	case delta < 0:
		return nil, fmt.Sprintf("rdt: skip late/duplicate seq=%d (next=%d)", seq, q.next)
	case delta == 0:
		ready = append(ready, seqChunk{Seq: seq, Data: data})
		q.next++
		for {
			buffered, ok := q.pending[q.next]
			if !ok {
				break
			}
			delete(q.pending, q.next)
			ready = append(ready, seqChunk{Seq: q.next, Data: buffered})
			q.next++
		}
		if len(q.pending) == 0 {
			q.since = time.Time{}
		}
		return ready, ""
	default:
		if _, ok := q.pending[seq]; ok {
			return nil, fmt.Sprintf("rdt: skip duplicate buffered seq=%d", seq)
		}
		q.pending[seq] = data
		if len(q.pending) == 1 {
			q.since = now
		}
		return nil, fmt.Sprintf("rdt: buffered early seq=%d (waiting for %d)", seq, q.next)
	}
}

// overdue reports a sequence gap that has not healed within timeout.
func (q *ch1Reorder) overdue(now time.Time, timeout time.Duration) (missing uint16, buffered int, ok bool) {
	if len(q.pending) == 0 || q.since.IsZero() || now.Sub(q.since) < timeout {
		return 0, 0, false
	}
	return q.next, len(q.pending), true
}

// rdtPump moves the file-transfer channel from the transport's tap into whole
// messages, for as long as the connection lives.
//
// This runs unprompted because the tap is a ring buffer: a reply nobody collects
// is eventually overwritten, and losing one chunk of a two hundred chunk
// transfer costs the whole transfer. Draining only when asked was what made a
// recording index look like silence.
//
// One pump per physical connection, never one per logical session: two pumps on
// one tap would each take half the chunks and neither would be able to rebuild
// anything.
func rdtPump(client *miss.Client, stop <-chan struct{}, deliver func([]rdtMessage, []string), onPlain, onTap func([]byte), reset *atomic.Bool) {
	assembler := &rdtStream{onPlain: onPlain}
	reorder := newCh1Reorder()

	ticker := time.NewTicker(rdtPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}

		var (
			lines []string
			abort error
		)

		if reset != nil && reset.CompareAndSwap(true, false) {
			assembler.reset()
			reorder.reset()
			lines = append(lines, "rdt: assembler reset")
		}

		// A gap in the byte stream cannot be reassembled across, and the bytes
		// give no sign of it, so the partial message goes with the gap.
		if lost := client.TapLost(); lost[1] > 0 {
			lines = append(lines, fmt.Sprintf(
				"rdt: lost %d messages, abandoning the partial one", lost[1]))
			assembler.reset()
			reorder.reset()
		}

		// handOver is only ever called with messages in sequence order.
		handOver := func(seq uint16, data []byte) {
			head := data
			if len(head) > 8 {
				head = head[:8]
			}
			lines = append(lines, fmt.Sprintf("rdt tap seq=%d %d bytes head %x", seq, len(data), head))
			if onTap != nil {
				onTap(data)
			}
			assembler.push(data)
		}

		for _, m := range client.Tap() {
			if m.Channel != 1 {
				// Channel 2 is live media. Dumping it as hex fills the command
				// buffer and the next replies read comes back empty.
				continue
			}
			ready, note := reorder.push(time.Now(), m.Seq, m.Data)
			if note != "" {
				lines = append(lines, note)
			}
			for _, c := range ready {
				handOver(c.Seq, c.Data)
			}
			if len(reorder.pending) > maxPendingChunks {
				abort = fmt.Errorf("sd: channel 1 reorder window overflowed (%d messages waiting for seq %d)", len(reorder.pending), reorder.next)
				break
			}
		}

		if abort == nil {
			if missing, buffered, ok := reorder.overdue(time.Now(), channelGapTimeout); ok {
				abort = fmt.Errorf("sd: channel 1 sequence gap: seq %d never arrived (%d later messages buffered for %s)", missing, buffered, channelGapTimeout)
			}
		}
		if abort != nil {
			assembler.reset()
			reorder.reset()
			lines = append(lines, "rdt: "+abort.Error())
		}

		msgs, more := assembler.drain(client.DecodeRDT)
		lines = append(lines, more...)
		idle, idleLines := assembler.flushIfIdle()
		msgs = append(msgs, idle...)
		lines = append(lines, idleLines...)
		if abort != nil {
			msgs = append(msgs, rdtMessage{Err: abort})
		}

		if len(msgs) > 0 || len(lines) > 0 {
			deliver(msgs, lines)
		}
	}
}

// describeRDT renders a payload both ways, because the index replies are text
// and the file ones are binary and which is which is not known in advance.
func describeRDT(body []byte) string {
	shown := body
	suffix := ""
	if len(body) > 64 {
		shown = body[:64]
		suffix = fmt.Sprintf(" ... %d more", len(body)-64)
	}
	return fmt.Sprintf("\n  text: %s\n  hex:  %x%s",
		strings.ToValidUTF8(strings.Map(printable, string(shown)), "."), shown, suffix)
}

// printable keeps text readable when a payload turns out to be binary.
func printable(r rune) rune {
	if r == '\n' || r == '\t' || (r >= 0x20 && r < 0x7f) {
		return r
	}
	return '.'
}
