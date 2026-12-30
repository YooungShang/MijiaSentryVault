package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeBox builds a normal 32-bit-size box: [size32][type][payload].
func makeBox(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[0:4], uint32(8+len(payload)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

// makeBox64 builds a box using size==1 and a 64-bit largesize field:
// [1][type][size64][payload].
func makeBox64(typ string, payload []byte) []byte {
	b := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(b[0:4], 1)
	copy(b[4:8], typ)
	binary.BigEndian.PutUint64(b[8:16], uint64(16+len(payload)))
	copy(b[16:], payload)
	return b
}

// makeBoxToEOF builds a box with size==0 ("extends to end of file").
func makeBoxToEOF(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[0:4], 0)
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

func joinBoxes(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// validSyntheticMP4 returns ftyp + moov + mdat with an 8-byte ftyp payload
// (a miniature but structurally valid MP4 layout).
func validSyntheticMP4() []byte {
	return joinBoxes(
		makeBox("ftyp", []byte("isom\x00\x00\x02\x00isomiso2")),
		makeBox("moov", []byte("moov-payload-0000000000000000")),
		makeBox("mdat", []byte("mdat-payload-0123456789abcdef")),
	)
}

func TestParseTopLevelBoxes(t *testing.T) {
	ftyp := makeBox("ftyp", []byte("isom\x00\x00\x02\x00"))
	moov := makeBox("moov", []byte("moov-payload"))
	mdat := makeBox("mdat", []byte("mdat-payload"))
	free := makeBox("free", nil)

	cases := []struct {
		name      string
		data      []byte
		wantOK    bool
		wantTypes []string
		wantSub   []string // substrings expected in at least one problem
	}{
		{
			name:      "ftyp moov mdat is valid",
			data:      joinBoxes(ftyp, moov, mdat),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "fragmented ftyp moov moof mdat is valid",
			data:      joinBoxes(ftyp, moov, makeBox("moof", []byte("mfhd")), mdat),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "moof", "mdat"},
		},
		{
			name:      "moof alone satisfies moof-or-mdat",
			data:      joinBoxes(ftyp, moov, makeBox("moof", []byte("mfhd"))),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "moof"},
		},
		{
			name:      "empty free boxes between boxes are fine",
			data:      joinBoxes(free, ftyp, free, moov, free, mdat, free),
			wantOK:    true,
			wantTypes: []string{"free", "ftyp", "free", "moov", "free", "mdat", "free"},
		},
		{
			name:      "missing mdat and moof",
			data:      joinBoxes(ftyp, moov),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{"neither moof nor mdat"},
		},
		{
			name:      "missing ftyp",
			data:      joinBoxes(moov, mdat),
			wantOK:    false,
			wantTypes: []string{"moov", "mdat"},
			wantSub:   []string{"required ftyp box not found"},
		},
		{
			name:      "missing moov",
			data:      joinBoxes(ftyp, mdat),
			wantOK:    false,
			wantTypes: []string{"ftyp", "mdat"},
			wantSub:   []string{"required moov box not found"},
		},
		{
			name:      "empty file has no boxes",
			data:      nil,
			wantOK:    false,
			wantTypes: nil,
			wantSub:   []string{"required ftyp box not found", "required moov box not found", "neither moof nor mdat"},
		},
		{
			name:      "trailing 5 garbage bytes after valid boxes",
			data:      joinBoxes(ftyp, moov, mdat, []byte{0xde, 0xad, 0xbe, 0xef, 0x01}),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov", "mdat"},
			wantSub:   []string{"truncated box header at offset"},
		},
		{
			name:      "trailing size==0 box runs to EOF and is valid",
			data:      joinBoxes(ftyp, moov, mdat, []byte{0, 0, 0, 0, 'f', 'r', 'e', 'e'}),
			wantOK:    true, // size==0 box "free" runs to EOF: structurally valid
			wantTypes: []string{"ftyp", "moov", "mdat", "free"},
		},
		{
			name:      "size 4 is illegal",
			data:      joinBoxes([]byte{0, 0, 0, 4, 'f', 'r', 'e', 'e'}, ftyp, moov, mdat),
			wantOK:    false,
			wantTypes: nil,
			wantSub:   []string{"illegal box size 4"},
		},
		{
			name:      "size 7 is illegal",
			data:      joinBoxes([]byte{0, 0, 0, 7, 'f', 'r', 'e', 'e', 0}, ftyp, moov, mdat),
			wantOK:    false,
			wantTypes: nil,
			wantSub:   []string{"illegal box size 7"},
		},
		{
			name:      "32-bit size runs past EOF",
			data:      joinBoxes(ftyp, moov, makeBox("mdat", []byte("0123456789"))[:12]),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{`box "mdat" at offset`, "exceeding remaining file size"},
		},
		{
			name:      "64-bit size box is supported",
			data:      joinBoxes(ftyp, makeBox64("moov", []byte("moov-payload")), makeBox64("mdat", []byte("mdat-payload"))),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "64-bit size box at start is supported",
			data:      joinBoxes(makeBox64("ftyp", []byte("isom")), moov, mdat),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "64-bit size runs past EOF",
			data:      joinBoxes(ftyp, moov, makeBox64("mdat", []byte("short"))[:20]),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{`box "mdat" at offset`, "exceeding remaining file size"},
		},
		{
			name:      "64-bit size below 16 is illegal",
			data:      joinBoxes(ftyp, moov, []byte{0, 0, 0, 1, 'm', 'd', 'a', 't', 0, 0, 0, 0, 0, 0, 0, 4}),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{"illegal 64-bit box size 4"},
		},
		{
			name:      "size==1 with fewer than 16 bytes left",
			data:      joinBoxes(ftyp, moov, []byte{0, 0, 0, 1, 'm', 'd', 'a', 't', 0, 0, 0, 0}),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{"truncated 64-bit box size"},
		},
		{
			name:      "size==1 with exactly 16 bytes is a valid empty box",
			data:      joinBoxes(ftyp, moov, makeBox64("mdat", nil)),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "size==0 extends last box to end of file",
			data:      joinBoxes(ftyp, moov, makeBoxToEOF("mdat", []byte("anything at all"))),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "size==0 on first box swallows the rest",
			data:      append(makeBoxToEOF("ftyp", []byte("isom")), joinBoxes(moov, mdat)...),
			wantOK:    false,
			wantTypes: []string{"ftyp"},
			wantSub:   []string{"required moov box not found", "neither moof nor mdat"},
		},
		{
			name: "flipped byte in mdat size field breaks the boundary",
			data: func() []byte {
				d := validSyntheticMP4()
				// mdat is the last box; its 4-byte size sits at len(d)-8-len(mdatPayload).
				mdatStart := len(d) - (8 + len("mdat-payload-0123456789abcdef"))
				d[mdatStart] = 0xff // size 0xff...... => far past EOF
				return d
			}(),
			wantOK:    false,
			wantTypes: []string{"ftyp", "moov"},
			wantSub:   []string{`box "mdat" at offset`, "exceeding remaining file size"},
		},
		{
			name: "flipped type byte turns moov into an unknown box",
			data: func() []byte {
				d := validSyntheticMP4()
				// moov begins right after the 24-byte ftyp box; type is at +4.
				d[24+4] = 'x'
				return d
			}(),
			wantOK:    false,
			wantTypes: []string{"ftyp", "xoov", "mdat"},
			wantSub:   []string{"required moov box not found"},
		},
		{
			name: "flipped payload byte inside mdat keeps the structure valid",
			data: func() []byte {
				d := validSyntheticMP4()
				d[len(d)-1] ^= 0xff
				return d
			}(),
			wantOK:    true,
			wantTypes: []string{"ftyp", "moov", "mdat"},
		},
		{
			name:      "truncated in the middle of moov header",
			data:      joinBoxes(ftyp, moov[:5]),
			wantOK:    false,
			wantTypes: []string{"ftyp"},
			wantSub:   []string{"truncated box header"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			types, problems := parseTopLevelBoxes(bytes.NewReader(tc.data), int64(len(tc.data)), 0)
			if gotOK := len(problems) == 0; gotOK != tc.wantOK {
				t.Fatalf("box_ok = %v, want %v (problems: %v)", gotOK, tc.wantOK, problems)
			}
			if len(types) != len(tc.wantTypes) {
				t.Fatalf("types = %v, want %v", types, tc.wantTypes)
			}
			for i := range types {
				if types[i] != tc.wantTypes[i] {
					t.Fatalf("types = %v, want %v", types, tc.wantTypes)
				}
			}
			for _, sub := range tc.wantSub {
				found := false
				for _, p := range problems {
					if strings.Contains(p, sub) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("no problem contains %q; problems = %v", sub, problems)
				}
			}
		})
	}
}

// TestParseTopLevelBoxesFromFile exercises the os.File path used by validate.
func TestParseTopLevelBoxesFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ok.mp4")
	data := validSyntheticMP4()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	types, problems := parseTopLevelBoxes(f, int64(len(data)), 0)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if want := []string{"ftyp", "moov", "mdat"}; len(types) != 3 || types[0] != want[0] || types[1] != want[1] || types[2] != want[2] {
		t.Fatalf("types = %v, want %v", types, want)
	}
}

// TestParseTopLevelBoxesDoesNotOverrun checks that a box claiming a huge size
// never causes reads beyond the file: the walk reports the boundary problem
// and stops immediately after it.
func TestParseTopLevelBoxesDoesNotOverrun(t *testing.T) {
	d := joinBoxes(makeBox("ftyp", []byte("isom")), makeBox("moov", []byte("m")), makeBox("mdat", []byte("x")))
	// Make the mdat size 0x7fffffff.
	mdatStart := len(d) - 9
	binary.BigEndian.PutUint32(d[mdatStart:mdatStart+4], 0x7fffffff)
	types, problems := parseTopLevelBoxes(bytes.NewReader(d), int64(len(d)), 0)
	if len(types) != 2 {
		t.Fatalf("types = %v, want [ftyp moov]", types)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "exceeding remaining file size") {
		t.Fatalf("problems = %v", problems)
	}
}

// TestParseTopLevelBoxesMdatTailSlack covers the single documented
// relaxation: the final top-level mdat may declare up to slack bytes more
// than the file holds. Nothing else is tolerated.
func TestParseTopLevelBoxesMdatTailSlack(t *testing.T) {
	ftyp := makeBox("ftyp", []byte("isom\x00\x00\x02\x00"))
	moov := makeBox("moov", []byte("moov-payload"))
	mdatFull := makeBox("mdat", []byte("mdat-payload-0123456789abcdef"))

	// shortMdat declares its full size but the file stops `cut` bytes early.
	shortMdat := func(cut int, typ string) []byte {
		d := joinBoxes(ftyp, moov, makeBox(typ, []byte("mdat-payload-0123456789abcdef")))
		return d[:len(d)-cut]
	}

	cases := []struct {
		name     string
		data     []byte
		slack    int64
		wantOK   bool
		wantSubs []string
	}{
		{"strict rejects a 4-byte short tail", shortMdat(4, "mdat"), 0, false, []string{`box "mdat" at offset`, "exceeding remaining file size 33"}},
		{"slack 4 accepts a 4-byte short mdat tail", shortMdat(4, "mdat"), 4, true, nil},
		{"slack 3 rejects a 4-byte short mdat tail", shortMdat(4, "mdat"), 3, false, []string{"exceeding remaining file size"}},
		{"slack 4 rejects a 5-byte short mdat tail", shortMdat(5, "mdat"), 4, false, []string{"exceeding remaining file size 32"}},
		{"slack 4 accepts a 1-byte short mdat tail", shortMdat(1, "mdat"), 4, true, nil},
		{"slack never applies to a final moov", shortMdat(4, "moov"), 4, false, []string{`box "moov" at offset`, "exceeding remaining file size 33"}},
		{"slack never applies to a final free box", shortMdat(4, "free"), 4, false, []string{`box "free" at offset`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			types, problems := parseTopLevelBoxes(bytes.NewReader(tc.data), int64(len(tc.data)), tc.slack)
			if gotOK := len(problems) == 0; gotOK != tc.wantOK {
				t.Fatalf("box_ok = %v, want %v (problems: %v)", gotOK, tc.wantOK, problems)
			}
			// types lists only boxes with an accepted boundary: the final box
			// is listed when its boundary is fine or tolerated, not when rejected.
			wantTypeCount := 2
			if tc.wantOK {
				wantTypeCount = 3
			}
			if len(types) != wantTypeCount || types[0] != "ftyp" || types[1] != "moov" {
				t.Fatalf("types = %v, want %d entries starting with ftyp, moov", types, wantTypeCount)
			}
			for _, sub := range tc.wantSubs {
				found := false
				for _, p := range problems {
					if strings.Contains(p, sub) {
						found = true
					}
				}
				if !found {
					t.Errorf("no problem contains %q; problems = %v", sub, problems)
				}
			}
		})
	}

	t.Run("tolerated boundary still requires the other boxes", func(t *testing.T) {
		d := append(makeBox("ftyp", []byte("isom\x00\x00\x02\x00")), makeBox("mdat", []byte("mdat-payload-0123456789abcdef"))...)
		d = d[:len(d)-4] // final mdat declares 4 bytes more than present
		_, problems := parseTopLevelBoxes(bytes.NewReader(d), int64(len(d)), 4)
		if len(problems) != 1 || !strings.Contains(problems[0], "required moov box not found") {
			t.Fatalf("problems = %v, want only missing moov", problems)
		}
	})

	t.Run("64-bit mdat with tolerated short tail", func(t *testing.T) {
		full := joinBoxes(ftyp, moov, makeBox64("mdat", []byte("mdat-payload-0123456789abcdef")))
		cut4 := full[:len(full)-4]
		if _, problems := parseTopLevelBoxes(bytes.NewReader(cut4), int64(len(cut4)), 4); len(problems) != 0 {
			t.Fatalf("slack 4 should accept 64-bit mdat short by 4, got %v", problems)
		}
		if _, problems := parseTopLevelBoxes(bytes.NewReader(cut4), int64(len(cut4)), 3); len(problems) != 1 || !strings.Contains(problems[0], "exceeding remaining file size 41") {
			t.Fatalf("slack 3 should reject 64-bit mdat short by 4, got %v", problems)
		}
	})

	t.Run("full mdat without shortfall is unaffected by slack", func(t *testing.T) {
		d := joinBoxes(ftyp, moov, mdatFull)
		for _, slack := range []int64{0, 4, 1 << 20} {
			if _, problems := parseTopLevelBoxes(bytes.NewReader(d), int64(len(d)), slack); len(problems) != 0 {
				t.Fatalf("slack %d: unexpected problems %v", slack, problems)
			}
		}
	})
}
