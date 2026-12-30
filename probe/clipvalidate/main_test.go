package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeCall struct {
	name string
	args []string
}

type fakeRunner struct {
	calls []fakeCall
	fn    func(name string, args []string) ([]byte, []byte, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args []string) ([]byte, []byte, error) {
	f.calls = append(f.calls, fakeCall{name: name, args: append([]string(nil), args...)})
	if f.fn == nil {
		return nil, nil, fmt.Errorf("fake runner: unexpected command %q", name)
	}
	return f.fn(name, args)
}

func isFFprobe(name string) bool {
	return strings.Contains(strings.ToLower(filepath.Base(name)), "ffprobe")
}

// scripted describes canned tool output for the fake runner.
type scripted struct {
	probeOut     string
	probeStderr  string
	probeErr     error
	ffmpegErr    string
	ffmpegRunErr error
}

func (s scripted) fn(name string, _ []string) ([]byte, []byte, error) {
	if isFFprobe(name) {
		return []byte(s.probeOut), []byte(s.probeStderr), s.probeErr
	}
	return nil, []byte(s.ffmpegErr), s.ffmpegRunErr
}

func probeJSON(codec string, width, height int, duration, frames string) string {
	return fmt.Sprintf(`{"streams":[{"codec_name":%q,"width":%d,"height":%d,"avg_frame_rate":"25/1","nb_read_frames":%q}],"format":{"duration":%q,"size":"100"}}`,
		codec, width, height, frames, duration)
}

func goodScripted() scripted {
	return scripted{probeOut: probeJSON("hevc", 2880, 1620, "62.880000", "959")}
}

func writeTemp(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type cliOutcome struct {
	code   int
	stdout string
	stderr string
	result Result
	raw    map[string]json.RawMessage
}

// runCLI invokes run() and checks the stdout contract: either empty or
// exactly one JSON value.
func runCLI(t *testing.T, r commandRunner, args ...string) cliOutcome {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(args, &out, &errb, r)
	oc := cliOutcome{code: code, stdout: out.String(), stderr: errb.String()}
	if oc.stdout != "" {
		dec := json.NewDecoder(strings.NewReader(oc.stdout))
		if err := dec.Decode(&oc.result); err != nil {
			t.Fatalf("stdout is not valid JSON: %v\nstdout: %q", err, oc.stdout)
		}
		var extra any
		if err := dec.Decode(&extra); err != io.EOF {
			t.Fatalf("stdout must contain exactly one JSON value; got extra data (err=%v) in %q", err, oc.stdout)
		}
		if err := json.Unmarshal([]byte(oc.stdout), &oc.raw); err != nil {
			t.Fatalf("stdout is not a JSON object: %v\nstdout: %q", err, oc.stdout)
		}
	}
	return oc
}

func hasReason(res Result, sub string) bool {
	for _, r := range res.Reasons {
		if strings.Contains(r, sub) {
			return true
		}
	}
	return false
}

func TestRunValidExactJSON(t *testing.T) {
	dir := t.TempDir()
	data := validSyntheticMP4()
	path := writeTemp(t, dir, "clip.mp4", data)
	sum := sha256.Sum256(data)
	wantHash := hex.EncodeToString(sum[:])

	dtsLines := make([]string, 25)
	for i := range dtsLines {
		dtsLines[i] = fmt.Sprintf("[null @ 000002] Application provided invalid, non monotonically increasing dts to muxer in stream 0: %d >= %d", 543-i, 543-i)
	}
	s := goodScripted()
	s.ffmpegErr = strings.Join(dtsLines, "\n") + "\n"
	fake := &fakeRunner{fn: s.fn}

	o := runCLI(t, fake, "-file", path)

	want := fmt.Sprintf("{\"valid\":true,\"sha256\":%q,\"size\":%d,\"duration_sec\":62.88,\"frames\":959,\"video\":{\"codec\":\"hevc\",\"width\":2880,\"height\":1620},\"decode_errors\":0,\"dts_warnings\":25,\"box_ok\":true,\"reasons\":[]}\n", wantHash, len(data))
	if o.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q stdout=%s", o.code, o.stderr, o.stdout)
	}
	if o.stdout != want {
		t.Fatalf("stdout mismatch\n got: %s\nwant: %s", o.stdout, want)
	}
	if o.stderr != "" {
		t.Fatalf("stderr must stay quiet on a clean run, got %q", o.stderr)
	}
	if !o.result.Valid || o.result.DecodeErrors != 0 || o.result.DTSWarnings != 25 || !o.result.BoxOK || len(o.result.Reasons) != 0 {
		t.Fatalf("unexpected result: %+v", o.result)
	}
	// Exact key set on the top-level object and the video object.
	wantKeys := []string{"valid", "sha256", "size", "duration_sec", "frames", "video", "decode_errors", "dts_warnings", "box_ok", "reasons"}
	if len(o.raw) != len(wantKeys) {
		t.Fatalf("top-level keys = %v, want %v", keysOf(o.raw), wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := o.raw[k]; !ok {
			t.Fatalf("missing top-level key %q in %v", k, keysOf(o.raw))
		}
	}
	var video map[string]json.RawMessage
	if err := json.Unmarshal(o.raw["video"], &video); err != nil {
		t.Fatalf("video is not an object: %v", err)
	}
	for _, k := range []string{"codec", "width", "height"} {
		if _, ok := video[k]; !ok {
			t.Fatalf("missing video key %q in %v", k, keysOf(video))
		}
	}
	if len(video) != 3 {
		t.Fatalf("video keys = %v, want [codec width height]", keysOf(video))
	}
	if len(fake.calls) != 2 {
		t.Fatalf("expected ffprobe + ffmpeg calls, got %d", len(fake.calls))
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestRunUsageErrors(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{"no arguments", nil, "-file is required"},
		{"empty file flag", []string{"-file", ""}, "-file is required"},
		{"blank file flag", []string{"-file", "   "}, "-file is required"},
		{"file flag without value", []string{"-file"}, "flag needs an argument"},
		{"unknown flag", []string{"-file", "x.mp4", "-bogus"}, "flag provided but not defined"},
		{"positional argument", []string{"-file", "x.mp4", "extra"}, "unexpected positional argument"},
		{"negative min-duration", []string{"-file", "x.mp4", "-min-duration", "-1"}, "finite number >= 0"},
		{"NaN min-duration", []string{"-file", "x.mp4", "-min-duration", "NaN"}, "finite number >= 0"},
		{"Inf min-duration", []string{"-file", "x.mp4", "-min-duration", "Inf"}, "finite number >= 0"},
		{"negative Inf min-duration", []string{"-file", "x.mp4", "-min-duration", "-Inf"}, "finite number >= 0"},
		{"non-numeric min-duration", []string{"-file", "x.mp4", "-min-duration", "abc"}, "invalid value"},
		{"negative mdat-tail-slack", []string{"-file", "x.mp4", "-mdat-tail-slack", "-1"}, "-mdat-tail-slack must be >= 0"},
		{"non-integer mdat-tail-slack", []string{"-file", "x.mp4", "-mdat-tail-slack", "abc"}, "invalid value"},
		{"help", []string{"-h"}, "usage: clip-validate"},
		{"long help", []string{"-help"}, "usage: clip-validate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeRunner{}
			o := runCLI(t, fake, tc.args...)
			if o.code != 1 {
				t.Fatalf("exit code = %d, want 1", o.code)
			}
			if o.stdout != "" {
				t.Fatalf("stdout must be empty on usage errors, got %q", o.stdout)
			}
			if !strings.Contains(o.stderr, tc.wantSub) {
				t.Fatalf("stderr = %q, want substring %q", o.stderr, tc.wantSub)
			}
			if len(fake.calls) != 0 {
				t.Fatalf("runner must not be called on usage errors, got %v", fake.calls)
			}
		})
	}
}

func TestRunVerdicts(t *testing.T) {
	dir := t.TempDir()
	data := validSyntheticMP4()
	path := writeTemp(t, dir, "clip.mp4", data)
	sum := sha256.Sum256(data)
	wantHash := hex.EncodeToString(sum[:])
	hevc := VideoInfo{Codec: "hevc", Width: 2880, Height: 1620}
	zeroVideo := VideoInfo{}

	threeDTS := "[null @ 2] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 1 >= 1\n" +
		"[null @ 2] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 2 >= 2\n" +
		"[null @ 2] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 3 >= 3\n"

	cases := []struct {
		name         string
		mutate       func(s *scripted, args *[]string)
		wantCode     int
		wantValid    bool
		wantDuration float64
		wantFrames   int64
		wantVideo    VideoInfo
		wantDecode   int
		wantDTS      int
		wantReasons  []string
	}{
		{
			name:         "baseline valid clip",
			mutate:       func(s *scripted, args *[]string) {},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
		},
		{
			name: "dts warnings alone are tolerated",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegErr = threeDTS
			},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDTS:      3,
		},
		{
			name: "decode error lines invalidate even when ffmpeg exits 0",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegErr = "[hevc @ 1] Invalid NAL unit size (521235848 > 977).\n" +
					"[hevc @ 1] Error splitting the input into NAL units.\n" +
					"file.mp4: Invalid data found when processing input\n" + threeDTS
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDecode:   3,
			wantDTS:      3,
			wantReasons:  []string{"ffmpeg reported 3 decode error line(s)"},
		},
		{
			name: "unrecognised stderr lines invalidate under strict policy",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegErr = "[opus @ 1] Error decoding a SILK frame.\n" +
					"[opus @ 1] Error decoding an Opus frame.\n" + threeDTS
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDecode:   2,
			wantDTS:      3,
			wantReasons: []string{
				"ffmpeg reported 2 decode error line(s)",
				"ffmpeg reported 2 unrecognised stderr line(s) treated as decode errors",
			},
		},
		{
			name: "mixed known and unrecognised stderr lines count together",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegErr = "[hevc @ 1] Invalid NAL unit size (521235848 > 977).\n" +
					"[opus @ 2] Error decoding a SILK frame.\n" + threeDTS
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDecode:   2,
			wantDTS:      3,
			wantReasons: []string{
				"ffmpeg reported 2 decode error line(s)",
				"ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors",
			},
		},
		{
			name: "known timestamp warning containing a decode marker stays a warning only",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegErr = "[null @ 2] Application provided invalid, non monotonically increasing dts to muxer in stream 0: invalid nal 1 >= 1\n"
			},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDecode:   0,
			wantDTS:      1,
		},
		{
			name: "duration below default min-duration",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "0.500000", "10")
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0.5,
			wantFrames:   10,
			wantVideo:    hevc,
			wantReasons:  []string{"duration 0.5 s is below min-duration 1 s"},
		},
		{
			name: "duration equal to default min-duration is accepted",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "1.000000", "25")
			},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 1,
			wantFrames:   25,
			wantVideo:    hevc,
		},
		{
			name: "explicit min-duration equal to duration is accepted",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "0.500000", "10")
				*args = append(*args, "-min-duration", "0.5")
			},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 0.5,
			wantFrames:   10,
			wantVideo:    hevc,
		},
		{
			name: "explicit min-duration slightly above duration rejects",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "0.500000", "10")
				*args = append(*args, "-min-duration", "0.500001")
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0.5,
			wantFrames:   10,
			wantVideo:    hevc,
			wantReasons:  []string{"duration 0.5 s is below min-duration 0.500001 s"},
		},
		{
			name: "min-duration 0 accepts any positive duration",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "0.001000", "1")
				*args = append(*args, "-min-duration", "0")
			},
			wantCode:     0,
			wantValid:    true,
			wantDuration: 0.001,
			wantFrames:   1,
			wantVideo:    hevc,
		},
		{
			name: "duration N/A is invalid",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "N/A", "10")
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0,
			wantFrames:   10,
			wantVideo:    hevc,
			wantReasons:  []string{"duration is zero or unavailable"},
		},
		{
			name: "duration zero is invalid",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = probeJSON("hevc", 2880, 1620, "0.000000", "0")
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0,
			wantFrames:   0,
			wantVideo:    hevc,
			wantReasons:  []string{"duration is zero or unavailable"},
		},
		{
			name: "ffprobe non-zero exit is invalid",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = ""
				s.probeStderr = "probe boom: Invalid data found when processing input\nsecond line\n"
				s.probeErr = &exitError{code: 1}
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0,
			wantFrames:   0,
			wantVideo:    zeroVideo,
			wantReasons: []string{
				"ffprobe exited with code 1: probe boom: Invalid data found when processing input",
				"duration is zero or unavailable",
			},
		},
		{
			name: "ffprobe malformed JSON is invalid",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = "this is not json"
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 0,
			wantFrames:   0,
			wantVideo:    zeroVideo,
			wantReasons:  []string{"ffprobe output could not be parsed: invalid JSON", "duration is zero or unavailable"},
		},
		{
			name: "no video stream is invalid even when duration parses",
			mutate: func(s *scripted, args *[]string) {
				s.probeOut = `{"streams":[],"format":{"duration":"5.000000","size":"100"}}`
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 5,
			wantFrames:   0,
			wantVideo:    zeroVideo,
			wantReasons:  []string{"ffprobe found no video stream"},
		},
		{
			name: "ffmpeg non-zero exit without recognised lines is invalid",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegRunErr = &exitError{code: 1}
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantReasons:  []string{"ffmpeg exited with code 1"},
		},
		{
			name: "ffmpeg non-zero exit with error lines counts both",
			mutate: func(s *scripted, args *[]string) {
				s.ffmpegRunErr = &exitError{code: 1}
				s.ffmpegErr = "file.mp4: Invalid data found when processing input\n"
			},
			wantCode:     2,
			wantValid:    false,
			wantDuration: 62.88,
			wantFrames:   959,
			wantVideo:    hevc,
			wantDecode:   1,
			wantReasons:  []string{"ffmpeg exited with code 1", "ffmpeg reported 1 decode error line(s)"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := goodScripted()
			args := []string{"-file", path}
			tc.mutate(&s, &args)
			fake := &fakeRunner{fn: s.fn}
			o := runCLI(t, fake, args...)

			if o.code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d; stdout=%s stderr=%q", o.code, tc.wantCode, o.stdout, o.stderr)
			}
			if o.stderr != "" {
				t.Fatalf("stderr must be quiet for non-internal runs, got %q", o.stderr)
			}
			r := o.result
			if r.Valid != tc.wantValid {
				t.Fatalf("valid = %v, want %v (reasons %v)", r.Valid, tc.wantValid, r.Reasons)
			}
			if r.SHA256 != wantHash || r.Size != int64(len(data)) {
				t.Fatalf("hash/size = %s/%d, want %s/%d", r.SHA256, r.Size, wantHash, len(data))
			}
			if r.DurationSec != tc.wantDuration || r.Frames != tc.wantFrames || r.Video != tc.wantVideo {
				t.Fatalf("duration/frames/video = %v/%d/%+v, want %v/%d/%+v", r.DurationSec, r.Frames, r.Video, tc.wantDuration, tc.wantFrames, tc.wantVideo)
			}
			if r.DecodeErrors != tc.wantDecode || r.DTSWarnings != tc.wantDTS {
				t.Fatalf("decode_errors/dts_warnings = %d/%d, want %d/%d", r.DecodeErrors, r.DTSWarnings, tc.wantDecode, tc.wantDTS)
			}
			if !r.BoxOK {
				t.Fatalf("box_ok = false for a structurally valid clip: %v", r.Reasons)
			}
			if tc.wantValid {
				if len(r.Reasons) != 0 {
					t.Fatalf("valid result must have no reasons, got %v", r.Reasons)
				}
				if !strings.Contains(o.stdout, `"reasons":[]`) {
					t.Fatalf("valid result must serialise reasons as [], got %s", o.stdout)
				}
			} else {
				if len(r.Reasons) == 0 {
					t.Fatalf("invalid result must explain itself")
				}
				for _, sub := range tc.wantReasons {
					if !hasReason(r, sub) {
						t.Errorf("reasons %v missing substring %q", r.Reasons, sub)
					}
				}
			}
			if len(fake.calls) != 2 {
				t.Fatalf("expected ffprobe + ffmpeg to run for an existing non-empty file, got %d calls", len(fake.calls))
			}
		})
	}
}

func TestRunBoxProblemsInvalidate(t *testing.T) {
	good := validSyntheticMP4()
	mdatStart := len(good) - (8 + len("mdat-payload-0123456789abcdef"))

	cases := []struct {
		name        string
		data        []byte
		wantBoxOK   bool
		wantReasons []string
	}{
		{
			name:        "truncated trailing header",
			data:        append(append([]byte{}, good...), 0xde, 0xad, 0xbe),
			wantBoxOK:   false,
			wantReasons: []string{"box: truncated box header at offset"},
		},
		{
			name: "truncated mdat payload",
			data: func() []byte {
				d := append([]byte{}, good...)
				return d[:mdatStart+12]
			}(),
			wantBoxOK:   false,
			wantReasons: []string{`box: box "mdat" at offset`, "exceeding remaining file size"},
		},
		{
			name: "flipped mdat size byte",
			data: func() []byte {
				d := append([]byte{}, good...)
				d[mdatStart] = 0xff
				return d
			}(),
			wantBoxOK:   false,
			wantReasons: []string{"box: box \"mdat\" at offset", "exceeding remaining file size"},
		},
		{
			name: "moov renamed to xoov",
			data: func() []byte {
				d := append([]byte{}, good...)
				d[24+4] = 'x'
				return d
			}(),
			wantBoxOK:   false,
			wantReasons: []string{"box: required moov box not found"},
		},
		{
			name:        "only ftyp and moov",
			data:        joinBoxes(makeBox("ftyp", []byte("isom\x00\x00\x02\x00")), makeBox("moov", []byte("moov-payload"))),
			wantBoxOK:   false,
			wantReasons: []string{"box: neither moof nor mdat box found"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeTemp(t, dir, "bad.mp4", tc.data)
			s := goodScripted()
			fake := &fakeRunner{fn: s.fn}
			o := runCLI(t, fake, "-file", path)
			if o.code != 2 || o.result.Valid {
				t.Fatalf("exit=%d valid=%v, want exit 2 / invalid; reasons=%v", o.code, o.result.Valid, o.result.Reasons)
			}
			if o.result.BoxOK != tc.wantBoxOK {
				t.Fatalf("box_ok = %v, want %v", o.result.BoxOK, tc.wantBoxOK)
			}
			if o.result.DecodeErrors != 0 || o.result.DTSWarnings != 0 {
				t.Fatalf("decode/dts = %d/%d, want 0/0", o.result.DecodeErrors, o.result.DTSWarnings)
			}
			for _, sub := range tc.wantReasons {
				if !hasReason(o.result, sub) {
					t.Errorf("reasons %v missing %q", o.result.Reasons, sub)
				}
			}
			// ffprobe/ffmpeg still run so the caller gets full statistics.
			if len(fake.calls) != 2 {
				t.Fatalf("expected 2 tool calls, got %d", len(fake.calls))
			}
		})
	}
}

func TestRunFileProblems(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "does-not-exist.mp4")
	empty := writeTemp(t, dir, "empty.mp4", nil)

	cases := []struct {
		name     string
		path     string
		wantHash string
		wantReas string
	}{
		{"missing file", missing, "", "file not found: " + missing},
		{"directory", dir, "", "not a regular file: " + dir},
		{"empty file", empty, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "file is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeRunner{}
			o := runCLI(t, fake, "-file", tc.path)
			if o.code != 2 {
				t.Fatalf("exit code = %d, want 2; stderr=%q", o.code, o.stderr)
			}
			r := o.result
			if r.Valid || r.BoxOK || r.DecodeErrors != 0 || r.DTSWarnings != 0 || r.DurationSec != 0 || r.Frames != 0 || r.Video != (VideoInfo{}) {
				t.Fatalf("unexpected result: %+v", r)
			}
			if r.Size != 0 {
				t.Fatalf("size = %d, want 0", r.Size)
			}
			if r.SHA256 != tc.wantHash {
				t.Fatalf("sha256 = %q, want %q", r.SHA256, tc.wantHash)
			}
			if len(r.Reasons) != 1 || r.Reasons[0] != tc.wantReas {
				t.Fatalf("reasons = %v, want [%q]", r.Reasons, tc.wantReas)
			}
			if len(fake.calls) != 0 {
				t.Fatalf("ffprobe/ffmpeg must not be invoked for %s, got %v", tc.name, fake.calls)
			}
			if o.stderr != "" {
				t.Fatalf("stderr should be empty, got %q", o.stderr)
			}
		})
	}
}

func TestRunInternalErrors(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "clip.mp4", validSyntheticMP4())

	t.Run("ffprobe cannot start", func(t *testing.T) {
		s := goodScripted()
		s.probeOut = ""
		s.probeErr = errors.New("exec: fake: executable file not found")
		fake := &fakeRunner{fn: s.fn}
		o := runCLI(t, fake, "-file", path)
		if o.code != 1 {
			t.Fatalf("exit code = %d, want 1", o.code)
		}
		if o.result.Valid {
			t.Fatalf("valid must be false on internal error")
		}
		if !hasReason(o.result, "internal error: ffprobe: cannot run") {
			t.Fatalf("reasons = %v, want internal ffprobe reason", o.result.Reasons)
		}
		if !strings.Contains(o.stderr, "internal error") {
			t.Fatalf("stderr = %q, want internal error diagnostics", o.stderr)
		}
		if len(fake.calls) != 1 {
			t.Fatalf("ffmpeg should not run after ffprobe start failure, got %d calls", len(fake.calls))
		}
	})

	t.Run("ffmpeg cannot start", func(t *testing.T) {
		s := goodScripted()
		s.ffmpegRunErr = errors.New("exec: fake: executable file not found")
		fake := &fakeRunner{fn: s.fn}
		o := runCLI(t, fake, "-file", path)
		if o.code != 1 {
			t.Fatalf("exit code = %d, want 1", o.code)
		}
		r := o.result
		if r.Valid {
			t.Fatalf("valid must be false on internal error")
		}
		if !hasReason(r, "internal error: ffmpeg: cannot run") {
			t.Fatalf("reasons = %v, want internal ffmpeg reason", r.Reasons)
		}
		if !strings.Contains(o.stderr, "internal error") {
			t.Fatalf("stderr = %q, want internal error diagnostics", o.stderr)
		}
		// Statistics gathered before the failure are still reported.
		if !r.BoxOK || r.DurationSec != 62.88 || r.Frames != 959 || r.Video != (VideoInfo{Codec: "hevc", Width: 2880, Height: 1620}) {
			t.Fatalf("partial statistics lost: %+v", r)
		}
		if len(fake.calls) != 2 {
			t.Fatalf("expected 2 calls, got %d", len(fake.calls))
		}
	})
}

func TestRunToolArguments(t *testing.T) {
	dir := t.TempDir()
	path := writeTemp(t, dir, "clip.mp4", validSyntheticMP4())
	s := goodScripted()
	fake := &fakeRunner{fn: s.fn}
	ffmpegPath := `C:\fake tools\ffmpeg.exe`
	ffprobePath := `C:\fake tools\ffprobe.exe`

	o := runCLI(t, fake, "-file", path, "-ffmpeg", ffmpegPath, "-ffprobe", ffprobePath)
	if o.code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%s stderr=%q", o.code, o.stdout, o.stderr)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("expected 2 calls, got %d", len(fake.calls))
	}
	probe, ffmpeg := fake.calls[0], fake.calls[1]
	if probe.name != ffprobePath {
		t.Fatalf("ffprobe executable = %q, want %q", probe.name, ffprobePath)
	}
	wantProbeArgs := []string{
		"-v", "error",
		"-count_frames",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,avg_frame_rate,nb_read_frames",
		"-show_entries", "format=duration,size",
		"-of", "json",
		path,
	}
	if strings.Join(probe.args, "\x00") != strings.Join(wantProbeArgs, "\x00") {
		t.Fatalf("ffprobe args = %q\nwant %q", probe.args, wantProbeArgs)
	}
	if ffmpeg.name != ffmpegPath {
		t.Fatalf("ffmpeg executable = %q, want %q", ffmpeg.name, ffmpegPath)
	}
	wantFFmpegArgs := []string{"-hide_banner", "-v", "error", "-i", path, "-f", "null", "-"}
	if strings.Join(ffmpeg.args, "\x00") != strings.Join(wantFFmpegArgs, "\x00") {
		t.Fatalf("ffmpeg args = %q\nwant %q", ffmpeg.args, wantFFmpegArgs)
	}
	for _, c := range fake.calls {
		for _, a := range c.args {
			if a == "-fps_mode" || a == "-vsync" {
				t.Fatalf("args must not use version-specific options: %v", c.args)
			}
		}
	}
}

func TestDefaultToolPathResolution(t *testing.T) {
	// In this repository go test runs with cwd = probe/clipvalidate; the
	// resolver must walk up to the repo root and find the bundled tools.
	ff := defaultToolPath(defaultFFmpegRel)
	fp := defaultToolPath(defaultFFprobeRel)
	if !fileExists(ff) || !fileExists(fp) {
		t.Skipf("bundled ffmpeg/ffprobe not present at %q / %q", ff, fp)
	}
	if filepath.Base(ff) != "ffmpeg.exe" || filepath.Base(fp) != "ffprobe.exe" {
		t.Fatalf("unexpected tool basenames: %q %q", ff, fp)
	}
	if !filepath.IsAbs(ff) && !strings.HasPrefix(ff, ".tools") {
		t.Fatalf("unexpected ffmpeg resolution: %q", ff)
	}
}

func TestRunDefaultTools(t *testing.T) {
	if !fileExists(defaultToolPath(defaultFFprobeRel)) || !fileExists(defaultToolPath(defaultFFmpegRel)) {
		t.Skip("bundled ffmpeg/ffprobe not present")
	}
	dir := t.TempDir()
	path := writeTemp(t, dir, "clip.mp4", validSyntheticMP4())
	// With no -ffmpeg/-ffprobe, defaults are resolved from the repo layout, so
	// the calls reach real binaries; a synthetic MP4 fails validation cleanly
	// (exit 2) instead of failing with an internal error (exit 1).
	o := runCLI(t, execRunner{}, "-file", path)
	if o.code != 2 {
		t.Fatalf("exit code = %d, want 2 (synthetic MP4 is invalid); stdout=%s stderr=%q", o.code, o.stdout, o.stderr)
	}
	if o.result.Valid {
		t.Fatalf("synthetic MP4 must not be valid")
	}
	if !o.result.BoxOK {
		t.Fatalf("synthetic MP4 has valid boxes, got reasons %v", o.result.Reasons)
	}
	if hasReason(o.result, "internal error") {
		t.Fatalf("default tools failed to run: %v (stderr %q)", o.result.Reasons, o.stderr)
	}
	if len(o.result.Reasons) == 0 {
		t.Fatalf("invalid result must carry reasons")
	}
}

// TestRunMdatTailSlack exercises the end-to-end CLI behaviour of the single
// documented box relaxation, using the same shape as the real CS2 clips: a
// structurally valid fMP4 whose final mdat declares 4 bytes more than the
// file holds.
func TestRunMdatTailSlack(t *testing.T) {
	dir := t.TempDir()
	full := validSyntheticMP4()
	fullPath := writeTemp(t, dir, "complete.mp4", full)
	shortTail := append([]byte{}, full[:len(full)-4]...)
	shortPath := writeTemp(t, dir, "short-tail.mp4", shortTail)

	cases := []struct {
		name       string
		path       string
		extra      []string
		wantCode   int
		wantValid  bool
		wantBoxOK  bool
		wantReason string
	}{
		{"complete file is accepted by the strict default", fullPath, nil, 0, true, true, ""},
		{"default (strict) rejects a 4-byte truncated legacy-shaped clip", shortPath, nil, 2, false, false, "exceeding remaining file size"},
		{"explicit written-exemption slack 4 tolerates", shortPath, []string{"-mdat-tail-slack", "4"}, 0, true, true, ""},
		{"slack 3 rejects", shortPath, []string{"-mdat-tail-slack", "3"}, 2, false, false, `box: box "mdat" at offset`},
		{"explicit slack 0 rejects", shortPath, []string{"-mdat-tail-slack", "0"}, 2, false, false, "exceeding remaining file size"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := goodScripted()
			fake := &fakeRunner{fn: s.fn}
			args := append([]string{"-file", tc.path}, tc.extra...)
			o := runCLI(t, fake, args...)
			if o.code != tc.wantCode || o.result.Valid != tc.wantValid || o.result.BoxOK != tc.wantBoxOK {
				t.Fatalf("exit=%d valid=%v box_ok=%v, want exit=%d valid=%v box_ok=%v; reasons=%v",
					o.code, o.result.Valid, o.result.BoxOK, tc.wantCode, tc.wantValid, tc.wantBoxOK, o.result.Reasons)
			}
			if tc.wantValid {
				if len(o.result.Reasons) != 0 {
					t.Fatalf("valid result must have empty reasons, got %v", o.result.Reasons)
				}
				if o.result.DecodeErrors != 0 || o.result.DurationSec != 62.88 || o.result.Frames != 959 {
					t.Fatalf("other checks must still pass: %+v", o.result)
				}
			} else if !hasReason(o.result, tc.wantReason) {
				t.Fatalf("reasons %v missing %q", o.result.Reasons, tc.wantReason)
			}
			if len(fake.calls) != 2 {
				t.Fatalf("ffprobe and ffmpeg must still run, got %d calls", len(fake.calls))
			}
		})
	}

	t.Run("slack never applies to a non-mdat final box", func(t *testing.T) {
		// ftyp + mdat + moov where the final moov is 4 bytes short.
		d := joinBoxes(
			makeBox("ftyp", []byte("isom\x00\x00\x02\x00")),
			makeBox("mdat", []byte("mdat-payload")),
			makeBox("moov", []byte("moov-payload-0123456789")),
		)
		d = d[:len(d)-4]
		p := writeTemp(t, dir, "moov-short.mp4", d)
		s := goodScripted()
		fake := &fakeRunner{fn: s.fn}
		o := runCLI(t, fake, "-file", p, "-mdat-tail-slack", "4")
		if o.code != 2 || o.result.Valid || o.result.BoxOK {
			t.Fatalf("exit=%d valid=%v box_ok=%v, want invalid with box_ok=false; reasons=%v", o.code, o.result.Valid, o.result.BoxOK, o.result.Reasons)
		}
		if !hasReason(o.result, `box: box "moov" at offset`) {
			t.Fatalf("reasons = %v, want moov boundary problem", o.result.Reasons)
		}
	})
}

func TestDefaultMdatTailSlackIsStrict(t *testing.T) {
	if defaultMdatTailSlack != 0 {
		t.Fatalf("defaultMdatTailSlack = %d, want 0 (strict ISO BMFF evidence default)", defaultMdatTailSlack)
	}
}

func TestHelpDocumentsStrictRules(t *testing.T) {
	fake := &fakeRunner{}
	o := runCLI(t, fake, "-h")
	if o.code != 1 || o.stdout != "" {
		t.Fatalf("exit=%d stdout=%q, want exit 1 with empty stdout", o.code, o.stdout)
	}
	for _, want := range []string{
		"usage: clip-validate",
		"-mdat-tail-slack",
		"default 0 = strict ISO BMFF",
		"formal evidence runs must not pass it",
		"known timestamp warnings",
		"non monotonically increasing dts",
		"Application provided invalid",
		"any other non-empty stderr line -> decode_errors",
		"unrecognised stderr is treated as an error",
	} {
		if !strings.Contains(o.stderr, want) {
			t.Errorf("help stderr missing %q\nstderr:\n%s", want, o.stderr)
		}
	}
	if len(fake.calls) != 0 {
		t.Fatalf("help must not run external tools, got %v", fake.calls)
	}
}
