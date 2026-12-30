package sd

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/AlexxIT/go2rtc/pkg/xiaomi/recordings"
)

func testBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

// testMP4 is a structurally complete fragmented MP4: ftyp + moov + moof + mdat.
func testMP4() []byte {
	var b []byte
	b = append(b, testBox("ftyp", []byte("isom\x00\x00\x02\x00isomiso2"))...)
	b = append(b, testBox("moov", bytes.Repeat([]byte{0x11}, 24))...)
	b = append(b, testBox("moof", bytes.Repeat([]byte{0x22}, 16))...)
	b = append(b, testBox("mdat", bytes.Repeat([]byte{0x33}, 100))...)
	return b
}

func TestMP4Complete(t *testing.T) {
	file := testMP4()
	if !mp4Complete(file) {
		t.Fatalf("complete synthetic MP4 rejected")
	}
	if mp4Complete(file[:len(file)-4]) {
		t.Fatalf("mdat four bytes short accepted")
	}
	if mp4Complete(append(append([]byte(nil), file...), 0, 0, 0, 0)) {
		t.Fatalf("trailing four bytes accepted")
	}
	if mp4Complete(append([]byte{0, 0, 0, 0}, file...)) {
		t.Fatalf("leading four-byte prefix accepted")
	}
	if mp4Complete(bytes.Repeat([]byte{0xAB}, 4096)) {
		t.Fatalf("garbage accepted")
	}
}

func TestFileBodyKeepsTheFourBytesPastTheDeclaredEnd(t *testing.T) {
	file := testMP4()
	// The camera's wire payload: four-byte zero word followed by the file; the
	// declared length is the file length, not prefix+length.
	payload := append([]byte{0, 0, 0, 0}, file...)
	body, consumed := fileBody(payload, len(file))
	if !bytes.Equal(body, file) {
		t.Fatalf("body len=%d, want complete file len=%d", len(body), len(file))
	}
	if consumed != len(payload) {
		t.Fatalf("consumed=%d, want %d", consumed, len(payload))
	}
}

func TestFileBodyWaitsUntilBoxesClose(t *testing.T) {
	file := testMP4()
	payload := append([]byte{0, 0, 0, 0}, file[:len(file)-4]...)
	if body, _ := fileBody(payload, len(file)); body != nil {
		t.Fatalf("emitted a file whose last mdat is four bytes short (len=%d)", len(body))
	}
}

func TestFileBodyAcceptsDeclaredLengthIncludingPrefix(t *testing.T) {
	file := testMP4()
	payload := append([]byte{0, 0, 0, 0}, file...)
	body, consumed := fileBody(payload, len(payload))
	if !bytes.Equal(body, file) || consumed != len(payload) {
		t.Fatalf("prefix-counted length: len=%d consumed=%d", len(body), consumed)
	}
}

func TestMP4PrefixTrimsFramingButNotTheFile(t *testing.T) {
	file := testMP4()
	framed := append([]byte{1, 2, 3, 4, 0, 0, 0, 0}, file...)
	if got := mp4Prefix(framed); !bytes.Equal(got, file) {
		t.Fatalf("mp4Prefix len=%d, want %d", len(got), len(file))
	}
	trailing := append(append([]byte(nil), file...), 9, 9, 9, 9)
	if got := mp4Prefix(trailing); got != nil {
		t.Fatalf("candidate with trailing bytes accepted")
	}
}

func encodeFrame(plain []byte) []byte {
	out := make([]byte, 4+len(plain))
	binary.BigEndian.PutUint32(out, uint32(len(plain)))
	copy(out[4:], plain)
	return out
}

// TestDrainKeepsTheCompleteFile replays a file reply split over three RDT
// frames. The last frame carries the four bytes the camera sends after the
// declared length; the assembler must hand back the whole MP4, not want-4.
func TestDrainKeepsTheCompleteFile(t *testing.T) {
	file := testMP4()
	plain := make([]byte, 8+4+len(file))
	binary.LittleEndian.PutUint32(plain[0:], recordings.FileCommand)
	binary.LittleEndian.PutUint32(plain[4:], uint32(len(file)))
	copy(plain[8:], []byte{0, 0, 0, 0})
	copy(plain[12:], file)

	r := &rdtStream{}
	// Frame boundaries chosen so the first two frames stop short of want and
	// the third carries the prefix, the file and the four trailing bytes.
	cuts := [][2]int{{0, 70}, {70, 130}, {130, len(plain)}}
	identity := func(b []byte) ([]byte, error) { return b, nil }
	for i, c := range cuts {
		r.push(encodeFrame(plain[c[0]:c[1]]))
		msgs, _ := r.drain(identity)
		if i < len(cuts)-1 {
			if len(msgs) != 0 {
				t.Fatalf("frame %d produced a message before the file was complete", i)
			}
			continue
		}
		if len(msgs) != 1 {
			t.Fatalf("got %d messages, want 1", len(msgs))
		}
		if msgs[0].Cmd != recordings.FileCommand {
			t.Fatalf("cmd=%d", msgs[0].Cmd)
		}
		if !bytes.Equal(msgs[0].Payload, file) {
			t.Fatalf("payload len=%d, want complete file len=%d", len(msgs[0].Payload), len(file))
		}
		if !mp4Complete(recordings.MP4FromRDT(msgs[0].Payload)) {
			t.Fatalf("assembled payload is not a complete MP4")
		}
	}
}
