package sd

import (
	"bytes"
	"encoding/binary"
)

// mp4Offset returns the offset of the first ISO-BMFF box (its size word) in an
// RDT file payload, mirroring recordings.MP4FromRDT: the camera prefixes a
// four-byte zero word ahead of the ftyp box, so the box size sits just before
// "ftyp". A payload that starts directly with the box yields 0.
func mp4Offset(payload []byte) int {
	i := bytes.Index(payload, []byte("ftyp"))
	switch {
	case i >= 4:
		return i - 4
	case i >= 0:
		return i
	default:
		return -1
	}
}

// mp4Complete reports whether b is exactly one ISO-BMFF file built from
// top-level boxes, carrying ftyp, moov and at least one moof or mdat.
//
// This is the boundary rule clip-validate applies with -mdat-tail-slack 0: a
// box may not claim more bytes than remain and there may be no trailing short
// fragment. It is deliberately strict so that a file reply missing its last
// bytes is never handed back as if it were whole.
func mp4Complete(b []byte) bool {
	if len(b) < 8 {
		return false
	}
	var seenFTYP, seenMOOV, seenMedia bool
	off := 0
	for off < len(b) {
		remain := len(b) - off
		if remain < 8 {
			return false
		}
		size32 := binary.BigEndian.Uint32(b[off : off+4])
		switch string(b[off+4 : off+8]) {
		case "ftyp":
			seenFTYP = true
		case "moov":
			seenMOOV = true
		case "moof", "mdat":
			seenMedia = true
		}
		if size32 == 0 {
			// The box extends to the end of the file and ends the walk.
			break
		}
		var size uint64
		if size32 == 1 {
			if remain < 16 {
				return false
			}
			size = binary.BigEndian.Uint64(b[off+8 : off+16])
			if size < 16 {
				return false
			}
		} else {
			if size32 < 8 {
				return false
			}
			size = uint64(size32)
		}
		if size > uint64(remain) {
			return false
		}
		off += int(size)
	}
	return seenFTYP && seenMOOV && seenMedia
}

// fileBody extracts the complete original MP4 from a command-1 RDT payload.
//
// The camera declares the MP4's length in want (5,176,511 for clip start
// 1798423200), but frames the payload as a four-byte zero word followed by the
// file. The
// zero word is transport overhead, not file data: the old payload[:want]
// extraction kept it and lost the last want-(offset) bytes of the MP4, which
// the camera sends after the declared end. The file therefore is want bytes
// starting at the first box.
//
// A firmware that instead counts the zero word in want still works: when the
// payload holds only want bytes and those contain a complete MP4 after the
// prefix, that complete file is used. Either way the result must close exactly
// on a top-level box boundary.
func fileBody(payload []byte, want int) (body []byte, consumed int) {
	base := mp4Offset(payload)
	if base < 0 || want <= 0 {
		return nil, 0
	}
	if base+want <= len(payload) && mp4Complete(payload[base:base+want]) {
		return append([]byte(nil), payload[base:base+want]...), base + want
	}
	if want <= len(payload) && want > base && mp4Complete(payload[base:want]) {
		return append([]byte(nil), payload[base:want]...), want
	}
	return nil, 0
}

// mp4Prefix returns the complete MP4 at the front of payload, if any, trimming
// nothing else. It is used on scrape candidates, which may carry framing bytes
// ahead of the file; bytes after the closing box are not part of the file and
// cause the candidate to be rejected.
func mp4Prefix(payload []byte) []byte {
	base := mp4Offset(payload)
	if base < 0 {
		return nil
	}
	if mp4Complete(payload[base:]) {
		return payload[base:]
	}
	return nil
}
