// Command clip-validate validates a single MP4 clip for evidence use.
//
// Usage:
//
//	clip-validate -file <mp4> [-ffmpeg <path>] [-ffprobe <path>] [-min-duration <sec>] [-mdat-tail-slack <bytes>]
//
// Strict evidence defaults: -mdat-tail-slack is 0 (the final top-level mdat
// must fit inside the file) and any non-empty ffmpeg -v error stderr line
// that is not a recognised timestamp warning counts as a decode error.
//
// stdout carries exactly one JSON object for every validation run (valid,
// invalid, or internal error). Diagnostics go to stderr.
//
// Exit codes: 0 = valid, 2 = invalid, 1 = usage or internal error.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

const usageLine = "usage: clip-validate -file <mp4> [-ffmpeg <path>] [-ffprobe <path>] [-min-duration <sec>] [-mdat-tail-slack <bytes>]"

// defaultMdatTailSlack is 0: strict ISO BMFF boundaries are the default
// evidence standard. The six legacy clips in probe/cs2/clips each have a
// final mdat that declares exactly 4 bytes more than the file holds; that
// was a truncated-transfer artifact (sdprobe dropped the last 4 bytes, now
// fixed), not a camera convention. Fixed sdprobe output is complete and
// passes strict validation. The flag is kept so a documented, written
// exemption can be passed explicitly (e.g. forensic review of the retained
// legacy clips); formal evidence runs must not pass it.
const defaultMdatTailSlack = 0

// Default tool locations, relative to the repository root (the workspace that
// contains .tools/). They are resolved at run time by defaultToolPath.
var (
	defaultFFmpegRel  = filepath.Join(".tools", "ffbin", "node_modules", "@ffmpeg-installer", "win32-x64", "ffmpeg.exe")
	defaultFFprobeRel = filepath.Join(".tools", "ffbin", "node_modules", "@ffprobe-installer", "win32-x64", "ffprobe.exe")
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, execRunner{}))
}

// run is the testable entry point. It never writes logs to stdout; the only
// thing written to stdout is the single result JSON.
func run(args []string, stdout, stderr io.Writer, r commandRunner) int {
	fs := flag.NewFlagSet("clip-validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, usageLine)
		fs.PrintDefaults()
		fmt.Fprintln(stderr, "ffmpeg stderr (-v error) is classified line by line (strict):")
		fmt.Fprintln(stderr, "  known timestamp warnings (\"non monotonically increasing dts\", \"Application provided invalid\") -> dts_warnings only, never an error")
		fmt.Fprintln(stderr, "  known decode/NAL/container error markers -> decode_errors")
		fmt.Fprintln(stderr, "  any other non-empty stderr line -> decode_errors (unrecognised stderr is treated as an error)")
	}
	file := fs.String("file", "", "path to the MP4 clip to validate (required)")
	ffmpeg := fs.String("ffmpeg", "", "ffmpeg executable (default: <repo>\\.tools\\ffbin\\node_modules\\@ffmpeg-installer\\win32-x64\\ffmpeg.exe)")
	ffprobe := fs.String("ffprobe", "", "ffprobe executable (default: <repo>\\.tools\\ffbin\\node_modules\\@ffprobe-installer\\win32-x64\\ffprobe.exe)")
	minDuration := fs.Float64("min-duration", 1, "minimum acceptable duration in seconds")
	mdatTailSlack := fs.Int64("mdat-tail-slack", defaultMdatTailSlack, "max bytes by which the final top-level mdat box may declare beyond EOF; default 0 = strict ISO BMFF. Non-zero is only for a documented, written exemption (e.g. forensic review of retained legacy clips); formal evidence runs must not pass it")
	if err := fs.Parse(args); err != nil {
		// The flag package already printed the error and usage to stderr.
		// -h/-help also lands here (flag.ErrHelp): exit 1 so that 0 exclusively
		// means "valid".
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "clip-validate: unexpected positional argument(s): %s\n%s\n", strings.Join(fs.Args(), " "), usageLine)
		return 1
	}
	if strings.TrimSpace(*file) == "" {
		fmt.Fprintf(stderr, "clip-validate: -file is required\n%s\n", usageLine)
		return 1
	}
	if math.IsNaN(*minDuration) || math.IsInf(*minDuration, 0) || *minDuration < 0 {
		fmt.Fprintf(stderr, "clip-validate: -min-duration must be a finite number >= 0 (got %v)\n", *minDuration)
		return 1
	}
	if *mdatTailSlack < 0 {
		fmt.Fprintf(stderr, "clip-validate: -mdat-tail-slack must be >= 0 (got %d)\n", *mdatTailSlack)
		return 1
	}

	opts := options{
		file:          *file,
		ffmpeg:        *ffmpeg,
		ffprobe:       *ffprobe,
		minDuration:   *minDuration,
		mdatTailSlack: *mdatTailSlack,
	}
	if opts.ffmpeg == "" {
		opts.ffmpeg = defaultToolPath(defaultFFmpegRel)
	}
	if opts.ffprobe == "" {
		opts.ffprobe = defaultToolPath(defaultFFprobeRel)
	}

	res, err := validate(context.Background(), opts, r)
	if err != nil {
		// Internal/environment failure: still emit one structured JSON object
		// for the caller, but exit 1 so it is never mistaken for "invalid clip".
		fmt.Fprintf(stderr, "clip-validate: internal error: %v\n", err)
		res.Valid = false
		res.Reasons = append(res.Reasons, "internal error: "+err.Error())
		if werr := writeResult(stdout, res); werr != nil {
			fmt.Fprintf(stderr, "clip-validate: cannot write result: %v\n", werr)
		}
		return 1
	}
	if werr := writeResult(stdout, res); werr != nil {
		fmt.Fprintf(stderr, "clip-validate: cannot write result: %v\n", werr)
		return 1
	}
	if res.Valid {
		return 0
	}
	return 2
}

// writeResult serialises res as one JSON line without HTML escaping.
func writeResult(w io.Writer, res Result) error {
	if res.Reasons == nil {
		res.Reasons = []string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(&res); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// defaultToolPath resolves a repository-relative tool path. It checks, in
// order: the current directory, ancestors of the current directory (so the
// tool works when started from any directory inside the repository), and
// ancestors of the executable's directory (so probe\bin\clip-validate.exe
// finds <repo>\.tools even when started from elsewhere). If nothing exists
// the plain relative path is returned and process start will fail with a
// clear internal error.
func defaultToolPath(rel string) string {
	if fileExists(rel) {
		return rel
	}
	if wd, err := os.Getwd(); err == nil {
		if p, ok := searchUp(wd, rel, 8); ok {
			return p
		}
	}
	if exe, err := os.Executable(); err == nil {
		if p, ok := searchUp(filepath.Dir(exe), rel, 3); ok {
			return p
		}
	}
	return rel
}

// searchUp checks dir and up to maxDepth ancestors of dir for rel.
func searchUp(dir, rel string, maxDepth int) (string, bool) {
	for i := 0; i <= maxDepth; i++ {
		cand := filepath.Join(dir, rel)
		if fileExists(cand) {
			return cand, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
