package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFFProbeRealShape(t *testing.T) {
	// Captured from the 2023 ffprobe build against clip_1798425709_ch0.mp4.
	out := `{
    "programs": [

    ],
    "streams": [
        {
            "codec_name": "hevc",
            "width": 2880,
            "height": 1620,
            "avg_frame_rate": "28770000/1885517",
            "nb_read_frames": "959"
        }
    ],
    "format": {
        "duration": "62.880000",
        "size": "3747021"
    }
}`
	info, err := parseFFProbe([]byte(out))
	if err != nil {
		t.Fatalf("parseFFProbe: %v", err)
	}
	want := probeInfo{HasVideo: true, Codec: "hevc", Width: 2880, Height: 1620, DurationSec: 62.88, Frames: 959}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
}

func TestParseFFProbeFlexibleValues(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		want    probeInfo
		wantErr bool
	}{
		{
			name: "N/A frames and duration become zero",
			out:  `{"streams":[{"codec_name":"hevc","width":2880,"height":1620,"avg_frame_rate":"0/0","nb_read_frames":"N/A"}],"format":{"duration":"N/A","size":"123"}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc", Width: 2880, Height: 1620, DurationSec: 0, Frames: 0},
		},
		{
			name: "missing numeric fields become zero",
			out:  `{"streams":[{"codec_name":"h264"}],"format":{}}`,
			want: probeInfo{HasVideo: true, Codec: "h264"},
		},
		{
			name: "unquoted numbers are accepted",
			out:  `{"streams":[{"codec_name":"hevc","width":1920,"height":1080,"nb_read_frames":120}],"format":{"duration":12.5,"size":500}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc", Width: 1920, Height: 1080, DurationSec: 12.5, Frames: 120},
		},
		{
			name: "null and empty values become zero",
			out:  `{"streams":[{"codec_name":"hevc","width":null,"height":"","nb_read_frames":null}],"format":{"duration":"","size":null}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc"},
		},
		{
			name: "uppercase N/A and whitespace are tolerated",
			out:  `{"streams":[{"codec_name":"hevc","nb_read_frames":" n/a "}],"format":{"duration":"N/A "}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc"},
		},
		{
			name: "NaN duration becomes zero",
			out:  `{"streams":[{"codec_name":"hevc"}],"format":{"duration":"NaN"}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc"},
		},
		{
			name: "negative frames clamp to zero",
			out:  `{"streams":[{"codec_name":"hevc","nb_read_frames":"-5"}],"format":{"duration":"2.0"}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc", DurationSec: 2, Frames: 0},
		},
		{
			name: "empty streams means no video",
			out:  `{"streams":[],"format":{"duration":"5.0","size":"10"}}`,
			want: probeInfo{HasVideo: false, DurationSec: 5},
		},
		{
			name: "missing streams key means no video",
			out:  `{"format":{"duration":"5.0"}}`,
			want: probeInfo{HasVideo: false, DurationSec: 5},
		},
		{
			name: "only first stream is used",
			out:  `{"streams":[{"codec_name":"hevc","width":1,"height":2,"nb_read_frames":"7"},{"codec_name":"h264","width":3,"height":4,"nb_read_frames":"9"}],"format":{"duration":"1.5"}}`,
			want: probeInfo{HasVideo: true, Codec: "hevc", Width: 1, Height: 2, DurationSec: 1.5, Frames: 7},
		},
		{
			name:    "empty output is an error",
			out:     ``,
			wantErr: true,
		},
		{
			name:    "garbage is an error",
			out:     `not json at all`,
			wantErr: true,
		},
		{
			name:    "non-numeric frame count is an error",
			out:     `{"streams":[{"codec_name":"hevc","nb_read_frames":"lots"}]}`,
			wantErr: true,
		},
		{
			name:    "wrong JSON type is an error",
			out:     `{"streams":"nope"}`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseFFProbe([]byte(tc.out))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestClassifyFFmpegStderr(t *testing.T) {
	cases := []struct {
		name       string
		stderr     string
		wantDecode int
		wantDTS    int
		wantUnk    int
	}{
		{"empty", "", 0, 0, 0},
		{"whitespace only", " \r\n\t\n", 0, 0, 0},
		{"invalid NAL lower", "[hevc @ 0001] Invalid NAL unit size (521235848 > 977).", 1, 0, 0},
		{"invalid NAL upper", "[HEVC] INVALID NAL UNIT SIZE", 1, 0, 0},
		{"error splitting", "[hevc @ 0001] Error splitting the input into NAL units.", 1, 0, 0},
		{"could not find ref", "[hevc @ 0001] Could not find ref with POC 12", 1, 0, 0},
		{"error parsing", "[hevc @ 0001] Error parsing NAL unit #2.", 1, 0, 0},
		{"invalid data found", "file.mp4: Invalid data found when processing input", 1, 0, 0},
		{"corrupt", "moov atom not found... corrupt frame data", 1, 0, 0},
		{"header missing", "mp3: Header missing", 1, 0, 0},
		{
			name:       "known timestamp warning is only a dts warning",
			stderr:     "[null @ 0001] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 543 >= 543",
			wantDecode: 0, wantDTS: 1, wantUnk: 0,
		},
		{"non monotonically increasing dts phrase alone is a dts warning", "NON MONOTONICALLY INCREASING DTS", 0, 1, 0},
		{"application provided invalid phrase alone is a dts warning", "[null @ 1] Application provided invalid argument", 0, 1, 0},
		{
			name:       "non-monotonous hyphenated wording is now an unrecognised strict error",
			stderr:     "Non-monotonous DTS in output stream 0:0; previous: 1, current: 0",
			wantDecode: 1, wantDTS: 0, wantUnk: 1,
		},
		{"multiple markers on one line count once", "Invalid NAL ... error splitting ... corrupt ... header missing", 1, 0, 0},
		{
			name:       "known timestamp warning wins over a decode marker on the same line",
			stderr:     "Invalid NAL and non monotonically increasing dts",
			wantDecode: 0, wantDTS: 1, wantUnk: 0,
		},
		{"CRLF line endings", "Invalid NAL unit size\r\nError splitting the input\r\n", 2, 0, 0},
		{
			name:       "unmatched non-empty lines are strict errors",
			stderr:     "Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'x.mp4':\n  Duration: 00:01:02.88\nOutput #0, null\n",
			wantDecode: 3, wantDTS: 0, wantUnk: 3,
		},
		{
			name:       "opus decode error lines outside the keyword list are counted",
			stderr:     "[opus @ 00000292e582eb00] Error decoding a SILK frame.\n[opus @ 00000292e582eb00] Error decoding an Opus frame.\n",
			wantDecode: 2, wantDTS: 0, wantUnk: 2,
		},
		{
			name:       "hevc cu_qp_delta out-of-range line is an unrecognised strict error",
			stderr:     "[hevc @ 000001a77c298080] The cu_qp_delta -80 is outside the valid range [-26, 25].",
			wantDecode: 1, wantDTS: 0, wantUnk: 1,
		},
		{
			name:       "partial-file line is unrecognised while invalid-data line is a known marker",
			stderr:     "[mov,mp4,m4a,3gp,3g2,mj2 @ 0001] stream 1, offset 0xf430b: partial file\nx.mp4: Invalid data found when processing input\n",
			wantDecode: 2, wantDTS: 0, wantUnk: 1,
		},
		{
			name: "realistic mixed stderr without trailing newline",
			stderr: strings.Join([]string{
				"[hevc @ 000001] Invalid NAL unit size (521235848 > 977).",
				"[hevc @ 000001] Error splitting the input into NAL units.",
				"[null @ 000002] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 543 >= 543",
				"file.mp4: Invalid data found when processing input",
				"[hevc @ 000001] Could not find ref with POC 7",
				"[hevc @ 000001] Error parsing NAL unit #1.",
				"[hevc @ 000001] corrupt bitstream",
				"[aac @ 000003] Header missing",
			}, "\n"),
			wantDecode: 7,
			wantDTS:    1,
			wantUnk:    0,
		},
		{
			name: "mixed known, unrecognised and timestamp-warning lines",
			stderr: strings.Join([]string{
				"[hevc @ 000001] Invalid NAL unit size (521235848 > 977).",
				"[opus @ 000002] Error decoding a SILK frame.",
				"[null @ 000003] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 543 >= 543",
				"[opus @ 000002] Error decoding an Opus frame.",
			}, "\n"),
			wantDecode: 3,
			wantDTS:    1,
			wantUnk:    2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotDecode, gotDTS, gotUnk := classifyFFmpegStderr(tc.stderr)
			if gotDecode != tc.wantDecode || gotDTS != tc.wantDTS || gotUnk != tc.wantUnk {
				t.Fatalf("decode=%d dts=%d unknown=%d, want decode=%d dts=%d unknown=%d",
					gotDecode, gotDTS, gotUnk, tc.wantDecode, tc.wantDTS, tc.wantUnk)
			}
		})
	}
}

func TestFileSHA256(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", []byte{}, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", []byte("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{"multibyte", []byte("米家哨兵 Vault 12345"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".bin")
			if err := os.WriteFile(p, tc.data, 0o644); err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if want == "" {
				sum := sha256.Sum256(tc.data)
				want = hex.EncodeToString(sum[:])
			}
			got, n, err := fileSHA256(p)
			if err != nil {
				t.Fatalf("fileSHA256: %v", err)
			}
			if got != want {
				t.Fatalf("hash = %s, want %s", got, want)
			}
			if n != int64(len(tc.data)) {
				t.Fatalf("n = %d, want %d", n, len(tc.data))
			}
		})
	}
	// The lower-hex digest must never contain upper-case letters.
	got, _, err := fileSHA256(filepath.Join(dir, "abc.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(got) != got || len(got) != 64 {
		t.Fatalf("digest %q is not 64-char lower hex", got)
	}
}
