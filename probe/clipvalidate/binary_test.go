package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests exercise the built probe/bin/clip-validate.exe against the six
// retained legacy clips in probe/cs2/clips (each final mdat declares 4 bytes
// more than the file holds; the strict default must reject them), the complete
// clips produced by the fixed sdprobe in probe/cs2/repair-run (the strict
// default must accept them), and deliberately damaged temp copies. They are
// read-only with respect to the clips and repair-run directories. They are
// skipped with -short or when the binary, tools, or clips are not present.

type binaryEnv struct {
	root     string
	bin      string
	ffmpeg   string
	ffprobe  string
	clipsDir string
	cs2Dir   string
}

func locateBinaryEnv(t *testing.T) binaryEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("real-binary tests skipped in -short mode")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	env := binaryEnv{
		root:     root,
		bin:      filepath.Join(root, "probe", "bin", "clip-validate.exe"),
		ffmpeg:   filepath.Join(root, defaultFFmpegRel),
		ffprobe:  filepath.Join(root, defaultFFprobeRel),
		clipsDir: filepath.Join(root, "probe", "cs2", "clips"),
		cs2Dir:   filepath.Join(root, "probe", "cs2"),
	}
	for name, p := range map[string]string{"binary": env.bin, "ffmpeg": env.ffmpeg, "ffprobe": env.ffprobe} {
		if !fileExists(p) {
			t.Skipf("real-binary test skipped: %s not found at %s", name, p)
		}
	}
	if info, err := os.Stat(env.clipsDir); err != nil || !info.IsDir() {
		t.Skipf("real-binary test skipped: clips directory not found at %s", env.clipsDir)
	}
	return env
}

// runBinary executes the built exe in workdir and returns exit code, stdout
// and stderr. A non-zero exit status is returned as code, not as a test error.
func runBinary(t *testing.T, env binaryEnv, workdir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(env.bin, args...)
	cmd.Dir = workdir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), out.String(), errb.String()
		}
		t.Fatalf("cannot execute %s: %v", env.bin, err)
	}
	return 0, out.String(), errb.String()
}

// parseBinaryResult checks the stdout contract (exactly one JSON object on a
// single line, optional trailing newline) and decodes it.
func parseBinaryResult(t *testing.T, stdout string) Result {
	t.Helper()
	if stdout == "" {
		t.Fatalf("stdout is empty")
	}
	trimmed := strings.TrimRight(stdout, "\r\n")
	if strings.ContainsAny(trimmed, "\r\n") {
		t.Fatalf("stdout must be a single JSON line, got %q", stdout)
	}
	if !strings.HasSuffix(stdout, "\n") {
		t.Fatalf("stdout should end with a newline, got %q", stdout)
	}
	var res Result
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(&res); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%q", err, stdout)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		t.Fatalf("stdout contains more than one JSON value: %q", stdout)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatalf("stdout is not a JSON object: %v", err)
	}
	wantKeys := []string{"valid", "sha256", "size", "duration_sec", "frames", "video", "decode_errors", "dts_warnings", "box_ok", "reasons"}
	if len(raw) != len(wantKeys) {
		t.Fatalf("top-level keys = %v, want exactly %v", keysOf(raw), wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := raw[k]; !ok {
			t.Fatalf("missing key %q in %v", k, keysOf(raw))
		}
	}
	return res
}

// lastTopLevelBox returns the offset, declared size and type of the last
// top-level box header reachable before the walk fails or reaches EOF.
func lastTopLevelBox(data []byte) (off int, size uint64, typ string) {
	o := 0
	last := -1
	lastSize := uint64(0)
	lastType := ""
	for o+8 <= len(data) {
		sz := uint64(binary.BigEndian.Uint32(data[o : o+4]))
		typ = string(data[o+4 : o+8])
		last = o
		if sz == 1 && o+16 <= len(data) {
			sz = binary.BigEndian.Uint64(data[o+8 : o+16])
		}
		lastSize = sz
		lastType = typ
		if sz == 0 {
			return last, uint64(len(data) - last), typ
		}
		if sz < 8 || uint64(len(data)-o) < sz {
			return last, sz, typ
		}
		o += int(sz)
	}
	if last < 0 {
		return last, 0, ""
	}
	return last, lastSize, lastType
}

func clipPath(env binaryEnv, name string) string {
	return filepath.Join(env.clipsDir, name)
}

// Complete clips produced by the fixed sdprobe. 3200 is the final-verify
// re-fetch; 5709 is accept-B1 (accept-B1..B3 are the same complete clip).
var (
	complete3200Rel = filepath.Join("probe", "cs2", "repair-run", "final-verify", "clip_1798423200_ch0.mp4")
	complete5709Rel = filepath.Join("probe", "cs2", "repair-run", "accept-B1", "clip_1798425709_ch0.mp4")
)

// legacyClipExpectations records the measured values for the six retained
// legacy clips in probe/cs2/clips (sha256/size also match the manifest). All
// six are final-mdat-truncated by 4 bytes and must be rejected by the strict
// default. 4831 additionally emits one unrecognised ffmpeg error line
// ("The cu_qp_delta -80 is outside the valid range [-26, 25]."), which the
// strict classifier counts as a decode error.
var legacyClipExpectations = []struct {
	file    string
	sha256  string
	size    int64
	dur     float64
	frames  int64
	dts     int
	decode  int
	unknown int
	reasons []string
}{
	{"clip_1798423200_ch0.mp4", "699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284", 5176507, 60.926322, 881, 0, 0, 0, []string{
		`box: box "mdat" at offset 4986016 declares size 190495, exceeding remaining file size 190491`,
	}},
	{"clip_1798423383_ch0.mp4", "eeddf56c672d3195da4631641a2941097a26d0b9cb9d962797ddd8d58009efdb", 5316174, 59.5266, 756, 0, 0, 0, []string{
		`box: box "mdat" at offset 4997962 declares size 318216, exceeding remaining file size 318212`,
	}},
	{"clip_1798424831_ch0.mp4", "32d1d8256cc1aa75aacbd739b8d98dce303bf2e2d976974cbf8c1731edc669d9", 6895042, 61.72, 799, 0, 1, 1, []string{
		`box: box "mdat" at offset 6707467 declares size 187579, exceeding remaining file size 187575`,
		"ffmpeg reported 1 decode error line(s)",
		"ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors",
	}},
	{"clip_1798425013_ch0.mp4", "57fdb42c4c54a6fb27c5c7d9168151595c1cd1a8f41f0dbf0f65609dd44718b8", 9357040, 60.934656, 1184, 0, 0, 0, []string{
		`box: box "mdat" at offset 8414282 declares size 942762, exceeding remaining file size 942758`,
	}},
	{"clip_1798425466_ch0.mp4", "d48f9990be3e3aa29cdbfdcb106d284a5e0a97f9df6266d996e59feaa9dcb3b1", 8082043, 59.749267, 983, 136, 0, 0, []string{
		`box: box "mdat" at offset 7256620 declares size 825427, exceeding remaining file size 825423`,
	}},
	{"clip_1798425709_ch0.mp4", "d2e3086edd76d8fceb950f546668bb031304d8d3ca36891541bc1d50caf019d3", 3747021, 62.88, 959, 25, 0, 0, []string{
		`box: box "mdat" at offset 3604493 declares size 142532, exceeding remaining file size 142528`,
	}},
}

// completeClipExpectations records the measured values for the complete
// clips produced by the fixed sdprobe (verified 2026-12-29).
var completeClipExpectations = []struct {
	name   string
	rel    string
	sha256 string
	size   int64
	dur    float64
	frames int64
	dts    int
}{
	{"clip_1798423200 complete (repair-run/final-verify)", complete3200Rel, "b94d13b19b60d43a0b68b71e3cc3f6bde55c6aadb30c20b2fb2a4ea4162fd3d7", 5176511, 60.926322, 881, 0},
	{"clip_1798425709 complete (repair-run/accept-B1)", complete5709Rel, "b8797ab1073676ed8623d3ddb23dedf6ef00a4f155cf2fddb58382b076c27f39", 3747025, 62.88, 959, 25},
}

func checkExactReasons(t *testing.T, res Result, want ...string) {
	t.Helper()
	got := strings.Join(res.Reasons, "\n")
	wantAll := strings.Join(want, "\n")
	if got != wantAll {
		t.Fatalf("reasons mismatch\n got: %v\nwant: %v", res.Reasons, want)
	}
}

// TestBinaryLegacyClipsRejectedByDefaultStrict runs the built exe with default
// flags over the six retained legacy clips. Every clip must be exit 2,
// valid=false, box_ok=false with the 4-byte final-mdat overrun named in
// reasons; decode statistics must otherwise stay intact.
func TestBinaryLegacyClipsRejectedByDefaultStrict(t *testing.T) {
	env := locateBinaryEnv(t)
	for _, want := range legacyClipExpectations {
		want := want
		t.Run(want.file, func(t *testing.T) {
			path := clipPath(env, want.file)
			if !fileExists(path) {
				t.Skipf("clip not present: %s", path)
			}
			code, stdout, stderr := runBinary(t, env, env.root, "-file", path)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (strict default must reject the 4-byte truncated legacy clip)\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			if stderr != "" {
				t.Fatalf("stderr must be empty for a non-internal run, got %q", stderr)
			}
			res := parseBinaryResult(t, stdout)
			if res.Valid || res.BoxOK {
				t.Fatalf("valid=%v box_ok=%v, want false/false; reasons=%v", res.Valid, res.BoxOK, res.Reasons)
			}
			if res.SHA256 != want.sha256 {
				t.Errorf("sha256 = %s, want %s", res.SHA256, want.sha256)
			}
			if res.Size != want.size {
				t.Errorf("size = %d, want %d", res.Size, want.size)
			}
			if math.Abs(res.DurationSec-want.dur) > 1e-6 {
				t.Errorf("duration_sec = %v, want %v", res.DurationSec, want.dur)
			}
			if res.Frames != want.frames {
				t.Errorf("frames = %d, want %d", res.Frames, want.frames)
			}
			if res.DTSWarnings != want.dts {
				t.Errorf("dts_warnings = %d, want %d", res.DTSWarnings, want.dts)
			}
			if res.DecodeErrors != want.decode {
				t.Errorf("decode_errors = %d, want %d", res.DecodeErrors, want.decode)
			}
			if want.unknown > 0 && !hasReason(res, "unrecognised stderr line(s) treated as decode errors") {
				t.Errorf("reasons %v missing unrecognised-line note for %d unknown line(s)", res.Reasons, want.unknown)
			}
			if res.Video != (VideoInfo{Codec: "hevc", Width: 2880, Height: 1620}) {
				t.Errorf("video = %+v, want hevc 2880x1620", res.Video)
			}
			checkExactReasons(t, res, want.reasons...)
		})
	}
}

// TestBinaryLegacyClipsExplicitSlackExemption verifies that the retained flag
// still supports a documented, written exemption for forensic review of the
// legacy clips: the 4-byte mdat overrun is then accepted. Formal evidence
// runs do not pass this flag.
func TestBinaryLegacyClipsExplicitSlackExemption(t *testing.T) {
	env := locateBinaryEnv(t)
	cases := []struct {
		file   string
		sha256 string
		size   int64
		frames int64
		dts    int
	}{
		{"clip_1798423200_ch0.mp4", "699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284", 5176507, 881, 0},
		{"clip_1798425709_ch0.mp4", "d2e3086edd76d8fceb950f546668bb031304d8d3ca36891541bc1d50caf019d3", 3747021, 959, 25},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.file+"/-mdat-tail-slack 4", func(t *testing.T) {
			path := clipPath(env, tc.file)
			if !fileExists(path) {
				t.Skipf("clip not present: %s", path)
			}
			code, stdout, stderr := runBinary(t, env, env.root, "-file", path, "-mdat-tail-slack", "4")
			if code != 0 {
				t.Fatalf("exit code = %d, want 0 with explicit written exemption\nstdout: %s\nstderr: %s", code, stdout, stderr)
			}
			if stderr != "" {
				t.Fatalf("stderr must be empty, got %q", stderr)
			}
			res := parseBinaryResult(t, stdout)
			if !res.Valid || !res.BoxOK || res.DecodeErrors != 0 {
				t.Fatalf("valid=%v box_ok=%v decode_errors=%d, want all good; reasons=%v", res.Valid, res.BoxOK, res.DecodeErrors, res.Reasons)
			}
			if res.SHA256 != tc.sha256 || res.Size != tc.size {
				t.Errorf("sha/size = %s/%d, want %s/%d", res.SHA256, res.Size, tc.sha256, tc.size)
			}
			if res.Frames != tc.frames || res.DTSWarnings != tc.dts {
				t.Errorf("frames/dts = %d/%d, want %d/%d", res.Frames, res.DTSWarnings, tc.frames, tc.dts)
			}
			if len(res.Reasons) != 0 || !strings.Contains(stdout, `"reasons":[]`) {
				t.Errorf("valid result must serialise reasons as [], got %v (stdout %s)", res.Reasons, stdout)
			}
		})
	}
}

// TestBinaryCompleteClipsStrictAccepted runs the built exe over the complete
// clips produced by the fixed sdprobe, both with default flags (strict 0) and
// with an explicit -mdat-tail-slack 0. They must be valid, exit 0, box_ok=true
// and decode_errors=0; DTS warnings on 5709 stay warnings and do not reject.
func TestBinaryCompleteClipsStrictAccepted(t *testing.T) {
	env := locateBinaryEnv(t)
	for _, want := range completeClipExpectations {
		want := want
		modes := []struct {
			name  string
			extra []string
		}{
			{"default (strict 0)", nil},
			{"explicit -mdat-tail-slack 0", []string{"-mdat-tail-slack", "0"}},
		}
		for _, mode := range modes {
			mode := mode
			t.Run(want.name+"/"+mode.name, func(t *testing.T) {
				path := filepath.Join(env.root, want.rel)
				if !fileExists(path) {
					t.Skipf("complete clip not present: %s", path)
				}
				args := append([]string{"-file", path}, mode.extra...)
				code, stdout, stderr := runBinary(t, env, env.root, args...)
				if code != 0 {
					t.Fatalf("exit code = %d, want 0\nstdout: %s\nstderr: %s", code, stdout, stderr)
				}
				if stderr != "" {
					t.Fatalf("stderr must be empty on a valid clip, got %q", stderr)
				}
				res := parseBinaryResult(t, stdout)
				if !res.Valid || !res.BoxOK || res.DecodeErrors != 0 {
					t.Fatalf("valid=%v box_ok=%v decode_errors=%d, want all good; reasons=%v", res.Valid, res.BoxOK, res.DecodeErrors, res.Reasons)
				}
				if res.SHA256 != want.sha256 {
					t.Errorf("sha256 = %s, want %s", res.SHA256, want.sha256)
				}
				if res.Size != want.size {
					t.Errorf("size = %d, want %d", res.Size, want.size)
				}
				if math.Abs(res.DurationSec-want.dur) > 1e-6 {
					t.Errorf("duration_sec = %v, want %v", res.DurationSec, want.dur)
				}
				if res.Frames != want.frames {
					t.Errorf("frames = %d, want %d", res.Frames, want.frames)
				}
				if res.DTSWarnings != want.dts {
					t.Errorf("dts_warnings = %d, want %d", res.DTSWarnings, want.dts)
				}
				if res.Video != (VideoInfo{Codec: "hevc", Width: 2880, Height: 1620}) {
					t.Errorf("video = %+v, want hevc 2880x1620", res.Video)
				}
				if len(res.Reasons) != 0 || !strings.Contains(stdout, `"reasons":[]`) {
					t.Errorf("valid result must serialise reasons as [], got %v (stdout %s)", res.Reasons, stdout)
				}
			})
		}
	}
}

// TestBinaryDefaultToolsOutsideRepo checks that the exe finds the bundled
// ffmpeg/ffprobe through its own location when started from an unrelated
// working directory with only -file on the command line.
func TestBinaryDefaultToolsOutsideRepo(t *testing.T) {
	env := locateBinaryEnv(t)
	path := filepath.Join(env.root, complete5709Rel)
	if !fileExists(path) {
		t.Skip("complete clip 5709 not present")
	}
	code, stdout, stderr := runBinary(t, env, t.TempDir(), "-file", path)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (default tools should resolve from the exe location)\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	res := parseBinaryResult(t, stdout)
	if !res.Valid || !res.BoxOK || res.DecodeErrors != 0 || res.DTSWarnings != 25 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestBinaryBadFiles(t *testing.T) {
	env := locateBinaryEnv(t)
	// Mutations are based on the complete 5709 clip from the fixed sdprobe, so
	// the unmutated baseline is valid under the strict default and each
	// subtest isolates its own defect.
	src := filepath.Join(env.root, complete5709Rel)
	if !fileExists(src) {
		t.Skip("complete clip 1798425709 (repair-run/accept-B1) not present")
	}
	full, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("test-insert-raw.mp4", func(t *testing.T) {
		bad := filepath.Join(env.cs2Dir, "test-insert-raw.mp4")
		if !fileExists(bad) {
			t.Skip("probe/cs2/test-insert-raw.mp4 not present")
		}
		code, stdout, stderr := runBinary(t, env, env.root, "-file", bad)
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s\nstderr: %s", code, stdout, stderr)
		}
		if stderr != "" {
			t.Fatalf("stderr must be empty, got %q", stderr)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/false", res.Valid, res.BoxOK)
		}
		if res.Size != 3748045 {
			t.Errorf("size = %d, want 3748045", res.Size)
		}
		if res.SHA256 != "d8be2e8dee311f9f986c537df30f58aadcd61b826c00a11e1d9b08764927e21b" {
			t.Errorf("sha256 = %s", res.SHA256)
		}
		if res.DurationSec != 6 || res.Frames != 83 {
			t.Errorf("duration=%v frames=%d, want 6/83", res.DurationSec, res.Frames)
		}
		// 111 lines match the known HEVC markers; 25 Opus decode-error lines
		// ("Error decoding a SILK/Opus frame.") are outside the keyword list and
		// are counted by the strict unrecognised-line rule: total 136.
		if res.DecodeErrors != 136 || res.DTSWarnings != 0 {
			t.Errorf("decode_errors=%d dts_warnings=%d, want 136/0", res.DecodeErrors, res.DTSWarnings)
		}
		if res.Video != (VideoInfo{Codec: "hevc", Width: 2880, Height: 1620}) {
			t.Errorf("video = %+v", res.Video)
		}
		checkExactReasons(t, res,
			`box: box "\xffLh\x88" at offset 129229 declares size 944452254, exceeding remaining file size 3618816`,
			"ffmpeg reported 136 decode error line(s)",
			"ffmpeg reported 25 unrecognised stderr line(s) treated as decode errors",
		)
	})

	t.Run("empty file", func(t *testing.T) {
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("empty.mp4", nil))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.BoxOK || res.Size != 0 || res.DecodeErrors != 0 || res.DurationSec != 0 || res.Frames != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.SHA256 != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
			t.Fatalf("sha256 = %s", res.SHA256)
		}
		checkExactReasons(t, res, "file is empty")
	})

	t.Run("truncated to 1,000,000 bytes", func(t *testing.T) {
		const n = 1000000
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("truncated.mp4", full[:n]))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/false", res.Valid, res.BoxOK)
		}
		if res.Size != n {
			t.Fatalf("size = %d, want %d", res.Size, n)
		}
		if res.DurationSec != 33 || res.Frames != 495 {
			t.Errorf("duration=%v frames=%d, want 33/495", res.DurationSec, res.Frames)
		}
		// 11 known "Invalid data found" lines + 11 unrecognised "partial file"
		// lines = 22 strict decode errors.
		if res.DecodeErrors != 22 || res.DTSWarnings != 0 {
			t.Errorf("decode_errors=%d dts_warnings=%d, want 22/0", res.DecodeErrors, res.DTSWarnings)
		}
		checkExactReasons(t, res,
			`box: box "mdat" at offset 806745 declares size 196030, exceeding remaining file size 193255`,
			"ffmpeg reported 22 decode error line(s)",
			"ffmpeg reported 11 unrecognised stderr line(s) treated as decode errors",
		)
	})

	t.Run("flipped final mdat size byte", func(t *testing.T) {
		data := append([]byte{}, full...)
		off, size, typ := lastTopLevelBox(data)
		if off < 0 || typ != "mdat" {
			t.Fatalf("unexpected final box: off=%d size=%d type=%q", off, size, typ)
		}
		if off+int(size) != len(data) {
			t.Fatalf("expected the complete clip's final mdat to fit exactly; off=%d size=%d len=%d", off, size, len(data))
		}
		data[off] = 0xff
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("mdat-size-flip.mp4", data))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/false", res.Valid, res.BoxOK)
		}
		// Decoding itself is unaffected; only the box boundary betrays the edit.
		if res.DecodeErrors != 0 || res.DTSWarnings != 25 || res.Frames != 959 {
			t.Errorf("decode stats = %d/%d/%d, want 0/25/959", res.DecodeErrors, res.DTSWarnings, res.Frames)
		}
		checkExactReasons(t, res,
			`box: box "mdat" at offset 3604493 declares size 4278332612, exceeding remaining file size 142532`,
		)
	})

	t.Run("appended 5 garbage bytes", func(t *testing.T) {
		data := append(append([]byte{}, full...), 0xde, 0xad, 0xbe, 0xef, 0x01)
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("appended.mp4", data))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/false", res.Valid, res.BoxOK)
		}
		if res.Size != int64(len(data)) {
			t.Errorf("size = %d, want %d", res.Size, len(data))
		}
		if res.DecodeErrors != 0 || res.DTSWarnings != 25 || res.Frames != 959 {
			t.Errorf("decode stats = %d/%d/%d, want 0/25/959 (ffmpeg tolerates the trailing bytes)", res.DecodeErrors, res.DTSWarnings, res.Frames)
		}
		// The complete clip's boxes end exactly at len(full); 5 unparsable
		// trailing bytes start a truncated box header there.
		checkExactReasons(t, res, fmt.Sprintf("box: truncated box header at offset %d (5 trailing byte(s))", len(full)))
	})

	t.Run("flipped last 64 payload bytes", func(t *testing.T) {
		data := append([]byte{}, full...)
		for i := len(data) - 64; i < len(data); i++ {
			data[i] ^= 0xff
		}
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("tail-flip.mp4", data))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || !res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/true (boxes untouched)", res.Valid, res.BoxOK)
		}
		if res.DecodeErrors != 8 || res.DTSWarnings != 25 || res.Frames != 959 {
			t.Errorf("decode stats = %d/%d/%d, want 8/25/959", res.DecodeErrors, res.DTSWarnings, res.Frames)
		}
		checkExactReasons(t, res, "ffmpeg reported 8 decode error line(s)")
	})

	t.Run("flipped 16 moov payload bytes leaves boxes valid but fails decode", func(t *testing.T) {
		data := append([]byte{}, full...)
		for i := 300; i < 316; i++ {
			data[i] ^= 0xff
		}
		code, stdout, _ := runBinary(t, env, env.root, "-file", write("moov-flip.mp4", data))
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || !res.BoxOK {
			t.Fatalf("valid=%v box_ok=%v, want false/true (boxes untouched)", res.Valid, res.BoxOK)
		}
		if res.DurationSec != 62.88 || res.Frames != 0 {
			t.Errorf("duration=%v frames=%d, want 62.88/0", res.DurationSec, res.Frames)
		}
		if res.DecodeErrors != 1 || res.DTSWarnings != 0 {
			t.Errorf("decode stats = %d/%d, want 1/0", res.DecodeErrors, res.DTSWarnings)
		}
		checkExactReasons(t, res,
			"ffmpeg exited with code 1",
			"ffmpeg reported 1 decode error line(s)",
			"ffmpeg reported 1 unrecognised stderr line(s) treated as decode errors",
		)
	})

	t.Run("min-duration above clip length", func(t *testing.T) {
		code, stdout, _ := runBinary(t, env, env.root, "-file", src, "-min-duration", "100")
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || !res.BoxOK || res.DecodeErrors != 0 || res.DTSWarnings != 25 || res.Frames != 959 {
			t.Fatalf("unexpected result: %+v", res)
		}
		checkExactReasons(t, res, "duration 62.88 s is below min-duration 100 s")
	})

	t.Run("missing file", func(t *testing.T) {
		missing := filepath.Join(dir, "does-not-exist.mp4")
		code, stdout, _ := runBinary(t, env, env.root, "-file", missing)
		if code != 2 {
			t.Fatalf("exit code = %d, want 2\nstdout: %s", code, stdout)
		}
		res := parseBinaryResult(t, stdout)
		if res.Valid || res.SHA256 != "" || res.Size != 0 || res.BoxOK {
			t.Fatalf("unexpected result: %+v", res)
		}
		checkExactReasons(t, res, "file not found: "+missing)
	})

	t.Run("usage error exits 1 with empty stdout", func(t *testing.T) {
		code, stdout, stderr := runBinary(t, env, env.root, "-min-duration", "5")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if stdout != "" {
			t.Fatalf("stdout must be empty on usage error, got %q", stdout)
		}
		if !strings.Contains(stderr, "-file is required") || !strings.Contains(stderr, "usage: clip-validate") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("help exits 1 with empty stdout and documents strict rules", func(t *testing.T) {
		code, stdout, stderr := runBinary(t, env, env.root, "-h")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if stdout != "" {
			t.Fatalf("stdout must be empty for -h, got %q", stdout)
		}
		for _, want := range []string{
			"usage: clip-validate",
			"default 0 = strict ISO BMFF",
			"formal evidence runs must not pass it",
			"known timestamp warnings",
			"unrecognised stderr is treated as an error",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("help stderr missing %q\nstderr:\n%s", want, stderr)
			}
		}
	})
}
