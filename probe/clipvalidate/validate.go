// Package main implements clip-validate, a standalone MP4 clip validator.
//
// Validation combines four independent signals:
//   - the file exists, is a non-empty regular file, and hashes cleanly;
//   - the top-level ISO BMFF box structure is well formed and carries
//     ftyp + moov + (moof or mdat);
//   - ffprobe reports a video stream with a usable duration;
//   - ffmpeg can decode the whole file with no error lines: every non-empty
//     stderr line from -v error is classified, and only recognised timestamp
//     warnings are tolerated.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// VideoInfo describes the first video stream reported by ffprobe.
type VideoInfo struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Result is the single JSON object written to stdout. Field order and names
// are part of the CLI contract consumed by evidence-agent.
type Result struct {
	Valid        bool      `json:"valid"`
	SHA256       string    `json:"sha256"`
	Size         int64     `json:"size"`
	DurationSec  float64   `json:"duration_sec"`
	Frames       int64     `json:"frames"`
	Video        VideoInfo `json:"video"`
	DecodeErrors int       `json:"decode_errors"`
	DTSWarnings  int       `json:"dts_warnings"`
	BoxOK        bool      `json:"box_ok"`
	Reasons      []string  `json:"reasons"`
}

type options struct {
	file        string
	ffmpeg      string
	ffprobe     string
	minDuration float64
	// mdatTailSlack is the maximum number of bytes by which the final
	// top-level mdat box may declare more data than the file actually
	// contains. 0 means strict (any overrun is a box problem).
	//
	// The default is 0 (strict). The six legacy clips in probe/cs2/clips each
	// have a final mdat that declares 4 bytes more than the file holds; that
	// truncation was a sdprobe transfer bug (fixed) and the retained legacy
	// files must be rejected by default. A non-zero value is only for an
	// explicit, written exemption; formal evidence runs never pass it.
	mdatTailSlack int64
}

// commandRunner abstracts process execution so the validation flow can be
// unit-tested without real ffmpeg/ffprobe binaries.
type commandRunner interface {
	Run(ctx context.Context, name string, args []string) (stdout, stderr []byte, err error)
}

// exitError marks a process that started and then exited with a non-zero
// status. Any other error from a runner means the process could not be
// started and is treated as an internal error.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }
func (e *exitError) Unwrap() error { return e.err }

type execRunner struct{}

// Run executes name with args, capturing stdout and stderr separately so
// nothing leaks onto clip-validate's own stdout.
func (execRunner) Run(ctx context.Context, name string, args []string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), errb.Bytes(), &exitError{code: ee.ExitCode(), err: err}
		}
		return out.Bytes(), errb.Bytes(), err
	}
	return out.Bytes(), errb.Bytes(), nil
}

// validate performs the full validation. A non-nil error means an internal
// or environment failure (not a property of the clip). A nil error always
// yields a Result whose Reasons slice is non-nil.
func validate(ctx context.Context, opts options, r commandRunner) (Result, error) {
	res := Result{Video: VideoInfo{}, Reasons: []string{}}
	add := func(format string, a ...any) {
		res.Reasons = append(res.Reasons, fmt.Sprintf(format, a...))
	}
	file := opts.file

	// 1. File presence / type / content hash.
	info, err := os.Stat(file)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			add("file not found: %s", file)
			return res, nil
		}
		return res, fmt.Errorf("cannot stat %s: %w", file, err)
	}
	if !info.Mode().IsRegular() {
		add("not a regular file: %s", file)
		return res, nil
	}
	sum, n, err := fileSHA256(file)
	if err != nil {
		return res, fmt.Errorf("cannot read %s for hashing: %w", file, err)
	}
	res.SHA256 = sum
	res.Size = n
	if res.Size == 0 {
		add("file is empty")
		return res, nil
	}

	// 2. Top-level MP4 box structure.
	f, err := os.Open(file)
	if err != nil {
		return res, fmt.Errorf("cannot open %s: %w", file, err)
	}
	_, boxProblems := parseTopLevelBoxes(f, res.Size, opts.mdatTailSlack)
	f.Close()
	res.BoxOK = len(boxProblems) == 0
	for _, p := range boxProblems {
		add("box: %s", p)
	}

	// 3. ffprobe: first video stream, container duration, decoded frame count.
	probeArgs := []string{
		"-v", "error",
		"-count_frames",
		"-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height,avg_frame_rate,nb_read_frames",
		"-show_entries", "format=duration,size",
		"-of", "json",
		file,
	}
	probeOut, probeErr, probeRunErr := r.Run(ctx, opts.ffprobe, probeArgs)
	probeOK := false
	hasVideo := false
	if probeRunErr != nil {
		var ee *exitError
		if errors.As(probeRunErr, &ee) {
			add("ffprobe exited with code %d%s", ee.code, stderrSuffix(probeErr))
		} else {
			return res, fmt.Errorf("ffprobe: cannot run %q: %w", opts.ffprobe, probeRunErr)
		}
	} else {
		pinfo, perr := parseFFProbe(probeOut)
		if perr != nil {
			add("ffprobe output could not be parsed: %v", perr)
		} else {
			probeOK = true
			hasVideo = pinfo.HasVideo
			res.DurationSec = pinfo.DurationSec
			res.Frames = pinfo.Frames
			if hasVideo {
				res.Video = VideoInfo{Codec: pinfo.Codec, Width: pinfo.Width, Height: pinfo.Height}
			} else {
				add("ffprobe found no video stream")
			}
		}
	}

	// 4. ffmpeg: full decode to the null muxer, classify stderr.
	ffmpegArgs := []string{"-hide_banner", "-v", "error", "-i", file, "-f", "null", "-"}
	_, ffErr, ffRunErr := r.Run(ctx, opts.ffmpeg, ffmpegArgs)
	ffmpegOK := false
	if ffRunErr != nil {
		var ee *exitError
		if errors.As(ffRunErr, &ee) {
			add("ffmpeg exited with code %d", ee.code)
		} else {
			return res, fmt.Errorf("ffmpeg: cannot run %q: %w", opts.ffmpeg, ffRunErr)
		}
	} else {
		ffmpegOK = true
	}
	var unknownStderr int
	res.DecodeErrors, res.DTSWarnings, unknownStderr = classifyFFmpegStderr(string(ffErr))
	if res.DecodeErrors > 0 {
		add("ffmpeg reported %d decode error line(s)", res.DecodeErrors)
	}
	if unknownStderr > 0 {
		add("ffmpeg reported %d unrecognised stderr line(s) treated as decode errors", unknownStderr)
	}

	// 5. Final verdict.
	valid := res.BoxOK && probeOK && hasVideo && ffmpegOK && res.DecodeErrors == 0
	if res.DurationSec <= 0 {
		add("duration is zero or unavailable")
		valid = false
	} else if res.DurationSec < opts.minDuration {
		add("duration %s s is below min-duration %s s", formatNumber(res.DurationSec), formatNumber(opts.minDuration))
		valid = false
	}
	res.Valid = valid
	return res, nil
}

// fileSHA256 hashes the whole file and returns the lower-hex digest plus the
// number of bytes actually read.
func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

const maxTopLevelBoxes = 1_000_000

// parseTopLevelBoxes walks the top-level ISO BMFF boxes of an MP4 file and
// returns the box types in file order plus every structural or completeness
// problem found. An empty problem list means box_ok is true.
//
// Size handling follows ISO/IEC 14496-12:
//   - size32 >= 8: box spans size32 bytes;
//   - size32 == 1: 64-bit largesize follows the type field (must be >= 16);
//   - size32 == 0: box extends to the end of the file;
//   - any other value, a size that runs past EOF, or a trailing fragment too
//     short to hold a header is a structural problem.
//
// mdatTailSlack > 0 relaxes exactly one case: when the last top-level box is
// an mdat whose declared size exceeds the remaining file size by at most
// mdatTailSlack bytes, the box is accepted as the final box. Every other box
// type, any earlier box, and any larger overrun stay structural problems.
func parseTopLevelBoxes(r io.ReaderAt, size int64, mdatTailSlack int64) (types []string, problems []string) {
	toleratedTailShortfall := func(typ string, overrun int64) bool {
		return mdatTailSlack > 0 && typ == "mdat" && overrun > 0 && overrun <= mdatTailSlack
	}
	hdr := make([]byte, 16)
	// seen records every box type whose header could be read, including a box
	// whose declared size later turns out to be illegal. types only lists boxes
	// with a valid boundary.
	seen := make(map[string]bool)
	off := int64(0)
	for off < size {
		remain := size - off
		if remain < 8 {
			problems = append(problems, fmt.Sprintf("truncated box header at offset %d (%d trailing byte(s))", off, remain))
			break
		}
		if _, err := r.ReadAt(hdr[:8], off); err != nil {
			problems = append(problems, fmt.Sprintf("cannot read box header at offset %d: %v", off, err))
			break
		}
		size32 := binary.BigEndian.Uint32(hdr[0:4])
		typ := string(hdr[4:8])
		seen[typ] = true

		// size==0: the box extends to the end of the file and ends the walk.
		if size32 == 0 {
			types = append(types, typ)
			break
		}

		var boxSize int64
		if size32 == 1 {
			if remain < 16 {
				problems = append(problems, fmt.Sprintf("truncated 64-bit box size for %q at offset %d", typ, off))
				break
			}
			if _, err := r.ReadAt(hdr[8:16], off+8); err != nil {
				problems = append(problems, fmt.Sprintf("cannot read 64-bit box size for %q at offset %d: %v", typ, off, err))
				break
			}
			u := binary.BigEndian.Uint64(hdr[8:16])
			if u < 16 {
				problems = append(problems, fmt.Sprintf("illegal 64-bit box size %d for %q at offset %d", u, typ, off))
				break
			}
			if u > uint64(remain) {
				overrun := u - uint64(remain)
				if overrun <= uint64(math.MaxInt64) && toleratedTailShortfall(typ, int64(overrun)) {
					// Accepted final mdat with a short tail; nothing follows it.
					types = append(types, typ)
					break
				}
				problems = append(problems, fmt.Sprintf("box %q at offset %d declares size %d, exceeding remaining file size %d", typ, off, u, remain))
				break
			}
			boxSize = int64(u)
		} else {
			if size32 < 8 {
				problems = append(problems, fmt.Sprintf("illegal box size %d for %q at offset %d", size32, typ, off))
				break
			}
			boxSize = int64(size32)
			if boxSize > remain {
				if toleratedTailShortfall(typ, boxSize-remain) {
					// Accepted final mdat with a short tail; nothing follows it.
					types = append(types, typ)
					break
				}
				problems = append(problems, fmt.Sprintf("box %q at offset %d declares size %d, exceeding remaining file size %d", typ, off, boxSize, remain))
				break
			}
		}
		types = append(types, typ)
		off += boxSize
		if len(types) > maxTopLevelBoxes {
			problems = append(problems, fmt.Sprintf("too many top-level boxes (more than %d)", maxTopLevelBoxes))
			break
		}
	}
	if !seen["ftyp"] {
		problems = append(problems, "required ftyp box not found")
	}
	if !seen["moov"] {
		problems = append(problems, "required moov box not found")
	}
	if !seen["moof"] && !seen["mdat"] {
		problems = append(problems, "neither moof nor mdat box found")
	}
	return types, problems
}

// flexNumber accepts JSON numbers and numeric strings. null, "", "N/A" and
// NaN/Inf are reported as 0, matching ffprobe's habit of printing "N/A" for
// unknown values. Any other non-numeric text is an error.
func flexNumber(b []byte) (float64, error) {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return 0, nil
	}
	if len(s) > 0 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return 0, err
		}
		s = strings.TrimSpace(str)
	}
	if s == "" || strings.EqualFold(s, "N/A") || strings.EqualFold(s, "nan") {
		return 0, nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid numeric value %q", s)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, nil
	}
	return v, nil
}

type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	v, err := flexNumber(b)
	if err != nil {
		return err
	}
	*f = flexFloat(v)
	return nil
}

type flexInt int64

func (i *flexInt) UnmarshalJSON(b []byte) error {
	v, err := flexNumber(b)
	if err != nil {
		return err
	}
	*i = flexInt(int64(v))
	return nil
}

type probeStreamInfo struct {
	CodecName    string  `json:"codec_name"`
	Width        flexInt `json:"width"`
	Height       flexInt `json:"height"`
	NbReadFrames flexInt `json:"nb_read_frames"`
}

type probeFormatInfo struct {
	Duration flexFloat `json:"duration"`
	Size     flexInt   `json:"size"`
}

type rawProbeOutput struct {
	Streams []probeStreamInfo `json:"streams"`
	Format  probeFormatInfo   `json:"format"`
}

type probeInfo struct {
	HasVideo    bool
	Codec       string
	Width       int
	Height      int
	DurationSec float64
	Frames      int64
}

// parseFFProbe parses the JSON emitted by
// ffprobe -v error -count_frames -select_streams v:0 -show_entries stream=... -show_entries format=... -of json
// The first stream in "streams" is the first video stream. Missing or "N/A"
// numeric values become 0.
func parseFFProbe(out []byte) (probeInfo, error) {
	var raw rawProbeOutput
	if err := json.Unmarshal(out, &raw); err != nil {
		return probeInfo{}, fmt.Errorf("invalid JSON: %v", err)
	}
	info := probeInfo{DurationSec: float64(raw.Format.Duration)}
	if len(raw.Streams) > 0 {
		s := raw.Streams[0]
		info.HasVideo = true
		info.Codec = s.CodecName
		info.Width = int(s.Width)
		info.Height = int(s.Height)
		info.Frames = int64(s.NbReadFrames)
		if info.Frames < 0 {
			info.Frames = 0
		}
	}
	return info, nil
}

// decodeErrorMarkers are the stderr substrings (lower case) that mark a known
// decode/NAL/container error. Matching is case-insensitive and a line is
// counted at most once even if it matches several markers.
var decodeErrorMarkers = []string{
	"invalid nal",
	"error splitting",
	"could not find ref",
	"error parsing",
	"invalid data found",
	"corrupt",
	"header missing",
}

// dtsWarningMarkers are the known muxer timestamp warnings emitted by the
// null muxer ("Application provided invalid, non monotonically increasing
// dts ..."). These are tolerated and never count as decode errors.
var dtsWarningMarkers = []string{
	"non monotonically increasing dts",
	"application provided invalid",
}

// classifyFFmpegStderr classifies every non-empty line of ffmpeg -v error
// stderr output (case-insensitive, surrounding whitespace ignored):
//
//   - a line containing a known timestamp warning marker counts only as a
//     dts warning, even if it also contains a decode marker;
//   - otherwise a line containing a known decode/NAL/container marker counts
//     as a decode error;
//   - any other non-empty line is unrecognised. Strict policy: it counts as a
//     decode error (so valid becomes false) and is additionally reported in
//     unknownLines so callers can see how many errors came from unknown text.
//
// decodeErrors counts all error lines (known + unrecognised); unknownLines is
// a subset of decodeErrors. Real complete clips from the fixed sdprobe emit
// either nothing or only the known timestamp warnings, so the strict rule
// does not reject them.
func classifyFFmpegStderr(stderr string) (decodeErrors, dtsWarnings, unknownLines int) {
	for _, raw := range strings.Split(stderr, "\n") {
		line := strings.ToLower(strings.TrimSpace(raw))
		if line == "" {
			continue
		}
		if containsAny(line, dtsWarningMarkers) {
			dtsWarnings++
			continue
		}
		if containsAny(line, decodeErrorMarkers) {
			decodeErrors++
			continue
		}
		decodeErrors++
		unknownLines++
	}
	return decodeErrors, dtsWarnings, unknownLines
}

func containsAny(line string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

// stderrSuffix returns ": <first non-empty stderr line>" (truncated), or ""
// when stderr is empty.
func stderrSuffix(b []byte) string {
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		r := []rune(line)
		if len(r) > 300 {
			line = string(r[:300]) + "..."
		}
		return ": " + line
	}
	return ""
}

func formatNumber(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
