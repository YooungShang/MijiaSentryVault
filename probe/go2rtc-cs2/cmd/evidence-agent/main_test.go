package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeBinDir holds the fake sdprobe / clip-validate binaries built by TestMain.
var fakeBinDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "evidence-agent-fakes-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "test setup:", err)
		os.Exit(1)
	}
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if runtime.GOOS == "windows" {
		goBin += ".exe"
	}
	if _, err := os.Stat(goBin); err != nil {
		goBin = "go"
	}
	pkgDir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "test setup:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	for _, name := range []string{"fakesdprobe", "fakevalidate"} {
		cmd := exec.Command(goBin, "build", "-o", filepath.Join(dir, name+exeName("")), "./testdata/"+name)
		cmd.Dir = pkgDir
		cmd.Env = os.Environ()
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build fake %s: %v\n%s\n", name, err, out)
			os.RemoveAll(dir)
			os.Exit(1)
		}
	}
	fakeBinDir = dir
	// Backoff sleeps are injected; keep the test suite fast. Tests that assert
	// the backoff schedule replace retrySleep with a recorder.
	retrySleep = func(time.Duration) {}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// exeName appends .exe on Windows; exeName("") returns just the suffix.
func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

type testEnv struct {
	t         *testing.T
	base      string
	outDir    string
	stateDir  string
	eventsSrc string
	indexSrc  string
	stdout    bytes.Buffer
	stderr    bytes.Buffer
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	base := t.TempDir()
	e := &testEnv{
		t:         t,
		base:      base,
		outDir:    filepath.Join(base, "evidence-run"),
		stateDir:  filepath.Join(base, "fake-state"),
		eventsSrc: filepath.Join(base, "events.json"),
		indexSrc:  filepath.Join(base, "index.json"),
	}
	if err := os.MkdirAll(e.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SD_STATE", e.stateDir)
	t.Setenv("FAKE_SD_INDEX_SRC", e.indexSrc)
	t.Setenv("FAKE_SD_INDEX_EXIT", "")
	t.Setenv("FAKE_SD_INDEX_FAIL_TIMES", "")
	t.Setenv("FAKE_SD_INDEX_NOFILE", "")
	t.Setenv("FAKE_SD_FETCH_PLAN", "")
	t.Setenv("FAKE_VALIDATE_EXIT", "")
	t.Setenv("FAKE_VALIDATE_SHA_MISMATCH", "")
	t.Setenv("FAKE_VALIDATE_SLEEP_MS", "")
	t.Setenv("FAKE_VALIDATE_STATE", e.stateDir)
	return e
}

func (e *testEnv) writeEvents(dev Device, events []Event) {
	e.t.Helper()
	b, err := json.MarshalIndent(EventsFile{Device: dev, Events: events}, "", "  ")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.eventsSrc, b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) writeIndex(clips []Clip) {
	e.t.Helper()
	b, err := json.MarshalIndent(clips, "", "  ")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.indexSrc, b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) runAgent(extra ...string) (int, string, string) {
	e.stdout.Reset()
	e.stderr.Reset()
	args := []string{
		"-events", e.eventsSrc,
		"-out", e.outDir,
		"-sdprobe", filepath.Join(fakeBinDir, exeName("fakesdprobe")),
		"-validate", filepath.Join(fakeBinDir, exeName("fakevalidate")),
		"-call-timeout", "10s",
	}
	args = append(args, extra...)
	code := run(args, &e.stdout, &e.stderr)
	return code, e.stdout.String(), e.stderr.String()
}

func (e *testEnv) report() RunReport {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.outDir, "run-report.json"))
	if err != nil {
		e.t.Fatalf("read run-report: %v", err)
	}
	var rep RunReport
	if err := json.Unmarshal(b, &rep); err != nil {
		e.t.Fatalf("parse run-report: %v", err)
	}
	return rep
}

func (e *testEnv) manifest(name string) Manifest {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.outDir, "manifests", name))
	if err != nil {
		e.t.Fatalf("read manifest %s: %v", name, err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		e.t.Fatalf("parse manifest %s: %v", name, err)
	}
	return m
}

func (e *testEnv) actionCount(action string) int {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.stateDir, "invocations.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		e.t.Fatal(err)
	}
	return strings.Count(string(b), `"action":"`+action+`"`)
}

func (e *testEnv) dirEntries(sub string) []string {
	e.t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.outDir, sub))
	if err != nil {
		e.t.Fatalf("read dir %s: %v", sub, err)
	}
	names := make([]string, 0, len(entries))
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		names = append(names, en.Name())
	}
	return names
}

func (e *testEnv) manifestNames() []string {
	return e.dirEntries("manifests")
}

// validatorCalls counts invocations of the fake clip-validate binary.
func (e *testEnv) validatorCalls() int {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.stateDir, "validate.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		e.t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// fetchOutDirs returns the -out argument of every sdprobe fetch invocation in order.
func (e *testEnv) fetchOutDirs() []string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.stateDir, "invocations.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		e.t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var rec struct {
			Action string   `json:"action"`
			Args   []string `json:"args"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			e.t.Fatalf("parse invocation log line: %v", err)
		}
		if rec.Action != "fetch" {
			continue
		}
		for i := 0; i+1 < len(rec.Args); i++ {
			if rec.Args[i] == "-out" {
				out = append(out, rec.Args[i+1])
			}
		}
	}
	return out
}

// runAgentWithHook drives the runner directly so a failing quarantine mover can
// be injected. Everything else behaves like a normal CLI run.
func (e *testEnv) runAgentWithHook(hook func(src, dst string) error, maxRetries int) (int, string, string) {
	e.t.Helper()
	cfg := config{
		eventsPath:  e.eventsSrc,
		outDir:      e.outDir,
		sdprobe:     filepath.Join(fakeBinDir, exeName("fakesdprobe")),
		validate:    filepath.Join(fakeBinDir, exeName("fakevalidate")),
		maxRetries:  maxRetries,
		channel:     0,
		callTimeout: 10 * time.Second,
	}
	r, err := newRunner(cfg)
	if err != nil {
		e.t.Fatalf("newRunner: %v", err)
	}
	r.quarantineMoveHook = hook
	e.stdout.Reset()
	e.stderr.Reset()
	code := r.run(&e.stdout, &e.stderr)
	return code, e.stdout.String(), e.stderr.String()
}

func (e *testEnv) lockPath() string {
	return filepath.Join(e.outDir, lockFileName)
}

// recordRetrySleeps replaces the injectable backoff with a recorder and returns
// the durations the runner asked to sleep for, in order.
func recordRetrySleeps(t *testing.T) *[]time.Duration {
	t.Helper()
	var sleeps []time.Duration
	prev := retrySleep
	retrySleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	t.Cleanup(func() { retrySleep = prev })
	return &sleeps
}

func durationsString(ds []time.Duration) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.String()
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func hasName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// namesWithPrefix returns the entries of names that start with prefix.
func namesWithPrefix(names []string, prefix string) []string {
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	return out
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

const testDID = "1000000001"

// ---------- pure unit tests ----------

func TestFilterAndSortClips(t *testing.T) {
	now := int64(1_000_000)
	in := []Clip{
		{Start: now + 300, Duration: 60, Event: true}, // allowed: boundary now+300
		{Start: now + 301, Duration: 60, Event: true}, // future slot -> dropped
		{Start: now - 1000, Duration: 1},              // min duration -> kept
		{Start: now - 900, Duration: 3600},            // max duration -> kept
		{Start: now - 500, Duration: 0},               // dropped
		{Start: now - 400, Duration: 3601},            // dropped
		{Start: now - 300, Duration: -7},              // dropped
		{Start: now - 100, Duration: 60, Event: true}, // kept
		{Start: now - 100, Duration: 30},              // same start, sorted after shorter duration
	}
	got := filterAndSortClips(in, now)
	want := []Clip{
		{Start: now - 1000, Duration: 1},
		{Start: now - 900, Duration: 3600},
		{Start: now - 100, Duration: 30},
		{Start: now - 100, Duration: 60, Event: true},
		{Start: now + 300, Duration: 60, Event: true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d clips, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("clip[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestMatchClip(t *testing.T) {
	clips := []Clip{
		{Start: 100, Duration: 60},              // covers [100,160)
		{Start: 160, Duration: 60, Event: true}, // covers [160,220)
		{Start: 190, Duration: 30},              // overlapping later clip [190,220)
		{Start: 400, Duration: 60},
	}
	cases := []struct {
		unix    int64
		want    int64
		covered bool
	}{
		{100, 100, true}, // start inclusive
		{159, 100, true}, // end exclusive
		{160, 160, true}, // boundary belongs to next clip only
		{200, 190, true}, // overlapping: picks covering clip with latest start
		{219, 190, true},
		{220, 0, false}, // gap
		{399, 0, false},
		{99, 0, false},
		{460, 0, false},
	}
	for _, c := range cases {
		got, ok := matchClip(clips, c.unix)
		if ok != c.covered {
			t.Errorf("unix=%d covered=%v, want %v", c.unix, ok, c.covered)
			continue
		}
		if ok && got.Start != c.want {
			t.Errorf("unix=%d picked start=%d, want %d", c.unix, got.Start, c.want)
		}
	}
}

func TestEventUnix(t *testing.T) {
	cases := []struct {
		ev      Event
		want    int64
		wantErr bool
	}{
		{Event{Unix: 1798423214, Time: "ignored"}, 1798423214, false},
		{Event{Time: "2026-12-28T10:00:14+08:00"}, 1798423214, false},
		{Event{Time: "2026-12-28T10:00:14+0800"}, 1798423214, false},
		{Event{Time: "2026-12-28 10:00:14"}, mustLocalUnix(t, "2006-01-02 15:04:05", "2026-12-28 10:00:14"), false},
		{Event{}, 0, true},
		{Event{Time: "not a time"}, 0, true},
	}
	for i, c := range cases {
		got, err := eventUnix(c.ev)
		if c.wantErr {
			if err == nil {
				t.Errorf("case %d: expected error, got unix=%d", i, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("case %d: unexpected error %v", i, err)
			continue
		}
		if got != c.want {
			t.Errorf("case %d: unix=%d, want %d", i, got, c.want)
		}
	}
}

func mustLocalUnix(t *testing.T, layout, s string) int64 {
	t.Helper()
	parsed, err := time.ParseInLocation(layout, s, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Unix()
}

func TestSanitizeAndNames(t *testing.T) {
	got := sanitizeName("  abc/../d ef", "x")
	if got != "abc_.._d_ef" {
		t.Errorf("sanitizeName = %q, want abc_.._d_ef", got)
	}
	for _, bad := range []string{"/", "\\", " ", ":", "*", "?", "\""} {
		if strings.Contains(got, bad) {
			t.Errorf("sanitizeName left path/unsafe char %q in %q", bad, got)
		}
	}
	if got := sanitizeName("", "fallback"); got != "fallback" {
		t.Errorf("empty name -> %q, want fallback", got)
	}
	if got := sanitizeName("...", "fallback"); got != "fallback" {
		t.Errorf("dots-only name -> %q, want fallback", got)
	}
	if got := strings.Repeat("a", 100); sanitizeName(got, "x") != strings.Repeat("a", 64) {
		t.Errorf("long name was not truncated to 64 chars")
	}

	// The event token is "<sanitized event_id>-<sha256(raw event_id)[:12]>".
	tokSum := sha256.Sum256([]byte("evt-a"))
	if got, want := eventIDToken("evt-a"), "evt-a-"+hex.EncodeToString(tokSum[:6]); got != want {
		t.Errorf("eventIDToken(evt-a) = %q, want %q", got, want)
	}
	if len(eventIDToken("evt-a")) != len("evt-a-")+12 {
		t.Errorf("eventIDToken does not end in a 12-hex event_id hash: %q", eventIDToken("evt-a"))
	}
	// Empty / un-sanitizable ids fall back to sha256(raw event_id)[:12].
	for _, empty := range []string{"", "...", "  "} {
		sum := sha256.Sum256([]byte(empty))
		if got, want := eventIDToken(empty), hex.EncodeToString(sum[:6]); got != want {
			t.Errorf("eventIDToken(%q) = %q, want %q", empty, got, want)
		}
	}
	// Different event_ids must not collapse to the same token, even when their
	// sanitized forms (or lower-cased forms) are identical.
	tokens := map[string]string{}
	for _, id := range []string{"evt-1", "evt-2", "evt/1", "evt:1", "evt-1 ", "EVT-1", "事件一", "事件二"} {
		tok := eventIDToken(id)
		if tok == "" {
			t.Errorf("eventIDToken(%q) is empty", id)
		}
		for _, bad := range []string{"/", "\\", ":", "*", "?", "\"", " ", ".."} {
			if strings.Contains(tok, bad) {
				t.Errorf("eventIDToken(%q) = %q contains unsafe %q", id, tok, bad)
			}
		}
		if strings.HasPrefix(tok, ".") || strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "_") {
			t.Errorf("eventIDToken(%q) = %q starts with a dot/dash/underscore", id, tok)
		}
		if prev, dup := tokens[strings.ToLower(tok)]; dup {
			t.Errorf("eventIDToken(%q) and eventIDToken(%q) collide: %q", id, prev, tok)
		}
		tokens[strings.ToLower(tok)] = id
	}

	ev := Event{EventID: "evt-a", Type: "peopleMotion"}
	sha := "699724385b0bf1fcb3ffc68e10702d14508fe7399d51e895a1b11e4f6fbf4284"
	// 2026-12-28T10:00:14+08:00 == 1798423214 == 2026-12-28T02:00:14Z
	want := "1000000001_20261228T020014Z_peopleMotion_" + eventIDToken("evt-a") + "_699724385b0bf1fc.mp4"
	if got := clipFilename(testDID, ev, 1798423214, sha); got != want {
		t.Errorf("clipFilename = %q, want %q", got, want)
	}
	// Same did/time/type/content hash, different event_id -> different names.
	other := clipFilename(testDID, Event{EventID: "evt-b", Type: "peopleMotion"}, 1798423214, sha)
	if other == want {
		t.Errorf("different event_ids share a clip filename: %q", other)
	}
	wantFallback := "unknown_20261228T024221Z_event_" + eventIDToken("") + "_d2e3086edd76d8fc.mp4"
	if got := clipFilename("", Event{Type: ""}, 1798425741, "d2e3086edd76d8fc"); got != wantFallback {
		t.Errorf("clipFilename fallback = %q, want %q", got, wantFallback)
	}
	if got := manifestFilename("evt/../a", 950); got != "evt_.._a_950.json" {
		t.Errorf("manifestFilename = %q", got)
	}
	if got := quarantineStem("evt-a", 950, 2, "20261229T000000Z-abcd1234"); got != "evt-a_950_attempt-2_20261229T000000Z-abcd1234" {
		t.Errorf("quarantineStem = %q", got)
	}
	if got := quarantineStem("evt-a", 950, 2, "20261229T000000Z-abcd1234"); !strings.Contains(got, "20261229T000000Z") {
		t.Errorf("quarantineStem should carry the UTC timestamp: %q", got)
	}
}

func TestDedupeEvents(t *testing.T) {
	events := []Event{
		{EventID: "a", Unix: 1},
		{EventID: "b", Unix: 2},
		{EventID: "a", Unix: 3},
		{EventID: "", Unix: 4},
		{EventID: "", Unix: 5},
	}
	got, dups := dedupeEvents(events)
	if dups != 1 {
		t.Errorf("dups=%d, want 1", dups)
	}
	if len(got) != 4 {
		t.Fatalf("len=%d, want 4", len(got))
	}
	if got[0].Unix != 1 || got[1].Unix != 2 || got[2].Unix != 4 || got[3].Unix != 5 {
		t.Errorf("kept wrong events: %+v", got)
	}
}

// ---------- integration tests with fake tools ----------

func TestRunHappyPathReuseDedupeAndSkips(t *testing.T) {
	e := newTestEnv(t)
	now := time.Now().Unix()
	e.writeIndex([]Clip{
		{Start: 950, Duration: 100, Event: true},
		{Start: 1950, Duration: 60, Event: true},
		{Start: now + 10000, Duration: 60}, // future slot -> filtered out
		{Start: 500, Duration: 0},          // bad duration
		{Start: 600, Duration: 4000},       // bad duration
		{Start: 900, Duration: -5},         // bad duration
		{Start: 10, Duration: 60},          // valid but covers no event
	})
	dev := Device{DID: testDID, Model: "xiaomi.camera.093ac1", Region: "cn"}
	e.writeEvents(dev, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000, Time: "2026-12-28T10:00:14+08:00", FileID: json.RawMessage(`"f1"`)},
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000, Time: "2026-12-28T10:00:14+08:00", FileID: json.RawMessage(`"f1"`)},
		{EventID: "evt-b", Type: "peopleMotion", Unix: 1010, Time: "2026-12-28T19:10:42+08:00"},
		{EventID: "evt-c", Type: "doorbell", Unix: 2000, Time: "2026-12-28T19:20:00+08:00"},
		{EventID: "evt-d", Type: "peopleMotion", Unix: 5000, Time: "2026-12-28T20:10:00+08:00"},
	})

	// ---- first run ----
	code, stdout, stderr := e.runAgent()
	if code != 1 {
		t.Fatalf("exit=%d, want 1 (evt-d has no clip). stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=4 success=3 failed=1 skipped=0 retries=0 deduped=1") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	if !strings.Contains(stdout, e.outDir) {
		t.Errorf("summary does not mention output path: %q", stdout)
	}
	if strings.Contains(stdout+stderr, "passToken") || strings.Contains(stdout+stderr, "cookie") {
		t.Errorf("sensitive keywords leaked to console: %q %q", stdout, stderr)
	}
	for _, sub := range []string{"clips", "manifests", "quarantine", "runs", "reports", "index"} {
		if _, err := os.Stat(filepath.Join(e.outDir, sub)); err != nil {
			t.Errorf("expected dir %s: %v", sub, err)
		}
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "quarantine", "manifests")); err != nil {
		t.Errorf("expected dir quarantine/manifests: %v", err)
	}

	rep := e.report()
	if rep.EventsTotal != 4 || rep.Success != 3 || rep.Failed != 1 || rep.Skipped != 0 || rep.Retries != 0 {
		t.Fatalf("bad report counters: %+v", rep)
	}
	if rep.Device != dev {
		t.Errorf("report device=%+v, want %+v", rep.Device, dev)
	}
	if _, err := time.Parse(time.RFC3339, rep.StartedAt); err != nil {
		t.Errorf("started_at not RFC3339: %q", rep.StartedAt)
	}
	if _, err := time.Parse(time.RFC3339, rep.FinishedAt); err != nil {
		t.Errorf("finished_at not RFC3339: %q", rep.FinishedAt)
	}
	if len(rep.Results) != 4 {
		t.Fatalf("results len=%d, want 4", len(rep.Results))
	}
	r0, r1, r2, r3 := rep.Results[0], rep.Results[1], rep.Results[2], rep.Results[3]

	if r0.EventID != "evt-a" || r0.Status != statusSuccess || r0.Attempts != 1 || r0.ClipStart != 950 || r0.EventUnix != 1000 || r0.Reused {
		t.Errorf("unexpected evt-a result: %+v", r0)
	}
	if base := filepath.Base(r0.File); !strings.HasPrefix(base, testDID+"_19700101T001640Z_peopleMotion_") || !strings.HasSuffix(base, ".mp4") {
		t.Errorf("unexpected evt-a file name: %q", base)
	}
	if filepath.Dir(r0.File) != filepath.Join(e.outDir, "clips") {
		t.Errorf("evt-a file not in clips dir: %q", r0.File)
	}
	if r0.Manifest != filepath.Join(e.outDir, "manifests", "evt-a_950.json") {
		t.Errorf("evt-a manifest path: %q", r0.Manifest)
	}
	if content := readText(t, r0.File); content != "GOOD-fake-mp4-start-950-attempt-1" {
		t.Errorf("evt-a file content: %q", content)
	}

	if r1.EventID != "evt-b" || r1.Status != statusSuccess || r1.Attempts != 0 || !r1.Reused || r1.ClipStart != 950 || r1.File == "" {
		t.Errorf("evt-b should reuse evt-a's fetched clip without fetching: %+v", r1)
	}
	if r1.File == r0.File {
		t.Errorf("evt-b must get its own independent final file, got shared %q", r1.File)
	}
	if filepath.Dir(r1.File) != filepath.Join(e.outDir, "clips") {
		t.Errorf("evt-b file not in clips dir: %q", r1.File)
	}
	if content := readText(t, r1.File); content != "GOOD-fake-mp4-start-950-attempt-1" {
		t.Errorf("evt-b file content: %q", content)
	}
	if r1.Manifest != filepath.Join(e.outDir, "manifests", "evt-b_950.json") {
		t.Errorf("evt-b manifest path: %q", r1.Manifest)
	}

	if r2.EventID != "evt-c" || r2.Status != statusSuccess || r2.Attempts != 1 || r2.ClipStart != 1950 || r2.Reused {
		t.Errorf("unexpected evt-c result: %+v", r2)
	}
	if base := filepath.Base(r2.File); !strings.HasPrefix(base, testDID+"_19700101T003320Z_doorbell_") {
		t.Errorf("unexpected evt-c file name: %q", base)
	}

	if r3.EventID != "evt-d" || r3.Status != statusFailedNoClip || r3.ClipStart != 0 || r3.Attempts != 0 || r3.File != "" || r3.Manifest != "" || r3.Error == "" {
		t.Errorf("unexpected evt-d result: %+v", r3)
	}

	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch invocations=%d, want 2 (start 950 once, start 1950 once)", got)
	}
	if got := e.actionCount("index"); got != 1 {
		t.Errorf("index invocations=%d, want 1", got)
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean after run: %v", got)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("quarantine should be empty: %v", got)
	}
	if got := e.manifestNames(); len(got) != 3 || !hasName(got, "evt-a_950.json") || !hasName(got, "evt-b_950.json") || !hasName(got, "evt-c_1950.json") {
		t.Errorf("unexpected manifests: %v", got)
	}
	if got := e.dirEntries("clips"); len(got) != 3 {
		t.Errorf("clips dir should hold 3 independent files, got %v", got)
	}

	// manifest evt-a
	ma := e.manifest("evt-a_950.json")
	if ma.FinalFile != r0.File || ma.SHA256 == "" || ma.Size != int64(len("GOOD-fake-mp4-start-950-attempt-1")) {
		t.Errorf("manifest evt-a file/sha/size wrong: %+v", ma)
	}
	sum, size, err := hashFile(r0.File)
	if err != nil {
		t.Fatal(err)
	}
	if ma.SHA256 != sum || ma.Size != size {
		t.Errorf("manifest evt-a sha/size do not match final file")
	}
	if ma.Device != dev || ma.Event.EventID != "evt-a" || ma.Event.Unix != 1000 || ma.Event.Type != "peopleMotion" || string(ma.Event.FileID) != `"f1"` {
		t.Errorf("manifest evt-a device/event wrong: %+v", ma.Event)
	}
	if ma.Clip.Start != 950 || ma.Clip.Duration != 100 || !ma.Clip.Event {
		t.Errorf("manifest evt-a clip wrong: %+v", ma.Clip)
	}
	if ma.Attempts != 1 {
		t.Errorf("manifest evt-a attempts=%d, want 1", ma.Attempts)
	}
	if ma.RunID != rep.RunID || rep.RunID == "" {
		t.Errorf("manifest evt-a run_id=%q, report run_id=%q", ma.RunID, rep.RunID)
	}
	if ma.Supersedes != "" {
		t.Errorf("fresh manifest must not carry supersedes: %q", ma.Supersedes)
	}
	if _, err := time.Parse(time.RFC3339, ma.FetchedAt); err != nil {
		t.Errorf("fetched_at not RFC3339: %q", ma.FetchedAt)
	}
	var mv Validation
	if err := json.Unmarshal(ma.Validation, &mv); err != nil {
		t.Fatalf("manifest validation not JSON: %v", err)
	}
	if !mv.Valid || mv.Size != ma.Size || mv.SHA256 != ma.SHA256 || mv.Frames != ma.Frames || mv.Video != ma.Video {
		t.Errorf("manifest evt-a validation inconsistent: %+v", mv)
	}
	if ma.DurationSec != mv.DurationSec || ma.Frames != mv.Frames || ma.Video != mv.Video || !mv.BoxOK {
		t.Errorf("manifest evt-a summary fields not taken from validator: %+v", ma)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(r0.File)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("final clip perm=%o, want 600", perm)
		}
		fi, err = os.Stat(r0.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("manifest perm=%o, want 600", perm)
		}
	}

	// manifest evt-b is its own record with its own final file
	mb := e.manifest("evt-b_950.json")
	if mb.FinalFile != r1.File || mb.FinalFile == r0.File || mb.SHA256 != ma.SHA256 || mb.Attempts != ma.Attempts {
		t.Errorf("manifest evt-b should reference its own final file with the same hash: %+v", mb)
	}
	if mb.Event.EventID != "evt-b" || mb.Event.Unix != 1010 || mb.Clip.Start != 950 {
		t.Errorf("manifest evt-b event/clip wrong: %+v", mb)
	}

	// ---- second run: everything already done -> skipped after re-validation ----
	callsBefore := e.validatorCalls()
	code, stdout, stderr = e.runAgent()
	if code != 1 {
		t.Fatalf("rerun exit=%d, want 1 (evt-d still has no clip). stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep = e.report()
	if rep.EventsTotal != 4 || rep.Success != 0 || rep.Failed != 1 || rep.Skipped != 3 || rep.Retries != 0 {
		t.Fatalf("bad rerun counters: %+v", rep)
	}
	if rep.RunID == "" || rep.RunID == ma.RunID {
		t.Errorf("rerun must get a new run_id: %q (prev %q)", rep.RunID, ma.RunID)
	}
	for _, r := range rep.Results[:3] {
		if r.Status != statusSkipped || r.Attempts != 0 || r.File == "" || r.Manifest == "" {
			t.Errorf("expected skipped result with pointers, got %+v", r)
		}
	}
	if rep.Results[3].Status != statusFailedNoClip {
		t.Errorf("evt-d should stay failed_no_clip on rerun: %+v", rep.Results[3])
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("rerun must not fetch; fetch invocations=%d, want 2", got)
	}
	if got := e.actionCount("index"); got != 2 {
		t.Errorf("index invocations=%d, want 2 (index always refreshed)", got)
	}
	if got := e.validatorCalls() - callsBefore; got != 3 {
		t.Errorf("skip path must re-run clip-validate for each of 3 events, got %d calls", got)
	}
	// A skipped run must not rewrite the manifests it accepted.
	if again := e.manifest("evt-a_950.json"); again.RunID != ma.RunID {
		t.Errorf("manifest evt-a was rewritten on a skipped run: run_id=%q, want %q", again.RunID, ma.RunID)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "runs", rep.RunID, "run-report.json")); err != nil {
		t.Errorf("run report archive missing for %q: %v", rep.RunID, err)
	}

	// ---- third run: final file of evt-a deleted -> old manifest archived, refetch;
	// evt-b keeps its own untouched final file and is skipped ----
	oldA := r0.File
	oldB := r1.File
	oldCFile := r2.File
	oldCManifest := r2.Manifest
	if err := os.Remove(r0.File); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = e.runAgent()
	if code != 1 {
		t.Fatalf("third run exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep = e.report()
	if rep.EventsTotal != 4 || rep.Success != 1 || rep.Failed != 1 || rep.Skipped != 2 || rep.Retries != 0 {
		t.Fatalf("bad third-run counters: %+v", rep)
	}
	r0, r1, r2 = rep.Results[0], rep.Results[1], rep.Results[2]
	if r0.Status != statusSuccess || r0.Attempts != 1 || r0.Reused || r0.File == "" || r0.File == oldA {
		t.Errorf("evt-a should have been refetched after its final file vanished: %+v", r0)
	}
	if content := readText(t, r0.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
		t.Errorf("evt-a refetched content: %q", content)
	}
	if r1.Status != statusSkipped || r1.File != oldB || r1.Attempts != 0 {
		t.Errorf("evt-b should stay skipped with its own file: %+v", r1)
	}
	if r2.Status != statusSkipped || r2.File != oldCFile || r2.Manifest != oldCManifest {
		t.Errorf("evt-c should stay skipped: %+v", r2)
	}
	if got := e.actionCount("fetch"); got != 3 {
		t.Errorf("fetch invocations=%d, want 3", got)
	}
	// evt-a's manifest points at its new file; the old manifest is kept in quarantine.
	sum, _, err = hashFile(r0.File)
	if err != nil {
		t.Fatal(err)
	}
	ma = e.manifest("evt-a_950.json")
	mb = e.manifest("evt-b_950.json")
	if ma.FinalFile != r0.File || ma.SHA256 != sum {
		t.Errorf("manifest evt-a not refreshed: %+v", ma)
	}
	if mb.FinalFile != oldB || mb.SHA256 == sum {
		t.Errorf("manifest evt-b must stay untouched and keep its own hash: %+v", mb)
	}
	if ma.Supersedes == "" {
		t.Errorf("refetched manifest evt-a should record supersedes")
	}
	if !strings.Contains(ma.Supersedes, filepath.Join("quarantine", "manifests")) {
		t.Errorf("supersedes should point into quarantine/manifests: %q", ma.Supersedes)
	}
	if oldManifest, err := os.ReadFile(ma.Supersedes); err != nil {
		t.Errorf("superseded manifest missing: %v", err)
	} else if !strings.Contains(string(oldManifest), `"event_id": "evt-a"`) {
		t.Errorf("superseded manifest is not the old evt-a manifest: %s", oldManifest)
	}
	if got := e.dirEntries("clips"); len(got) != 3 {
		t.Errorf("clips dir should still hold 3 files after refetch, got %v", got)
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean after third run: %v", got)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("no clip files should be quarantined, got %v", got)
	}
	if got := e.dirEntries(filepath.Join("quarantine", "manifests")); len(got) != 1 {
		t.Errorf("quarantine/manifests should hold 1 archived manifest, got %v", got)
	}
}

func TestRunAllSuccessExitZeroThenSkipped(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	dev := Device{DID: testDID, Model: "xiaomi.camera.093ac1", Region: "cn"}
	e.writeEvents(dev, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-b", Type: "peopleMotion", Unix: 1040},
	})

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=2 success=2 failed=0 skipped=0 retries=0") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	rep := e.report()
	if rep.Success != 2 || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("bad counters: %+v", rep)
	}
	if rep.Results[0].Attempts != 1 || rep.Results[1].Attempts != 0 || !rep.Results[1].Reused || rep.Results[1].File == rep.Results[0].File {
		t.Errorf("second event should reuse the fetched clip into its own file: %+v", rep.Results)
	}
	if got := e.dirEntries("clips"); len(got) != 2 {
		t.Errorf("each event needs its own final file, got %v", got)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("fetch invocations=%d, want 1", got)
	}

	code, stdout, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("rerun exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=2 success=0 failed=0 skipped=2 retries=0") {
		t.Errorf("unexpected rerun summary: %q", stdout)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("rerun must not fetch; fetch invocations=%d, want 1", got)
	}
}

func TestRunInvalidThenValidRetriesAndQuarantines(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["invalid","ok"]}`)

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=1 success=1 failed=0 skipped=0 retries=1") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 2 || r.ClipStart != 950 || r.Reused || r.Error != "" {
		t.Fatalf("bad result: %+v", r)
	}
	if rep.Retries != 1 {
		t.Errorf("retries=%d, want 1", rep.Retries)
	}
	if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
		t.Errorf("final content: %q", content)
	}
	m := e.manifest("evt-r_950.json")
	if m.Attempts != 2 || m.FinalFile != r.File {
		t.Errorf("manifest should record attempts=2: %+v", m)
	}
	q := e.dirEntries("quarantine")
	if len(q) != 1 || !strings.HasPrefix(q[0], "evt-r_950_attempt-1_"+rep.RunID+"-") || !strings.HasSuffix(q[0], ".mp4") {
		t.Fatalf("quarantine=%v, want [evt-r_950_attempt-1_%s-<rand>.mp4]", q, rep.RunID)
	}
	if content := readText(t, filepath.Join(e.outDir, "quarantine", q[0])); content != "BAD-fake-attempt-1" {
		t.Errorf("quarantined content: %q", content)
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean: %v", got)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch invocations=%d, want 2", got)
	}

	// rerun -> skipped, no new fetch
	code, _, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("rerun exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep = e.report()
	if rep.Skipped != 1 || rep.Success != 0 || rep.Results[0].Status != statusSkipped {
		t.Errorf("rerun should skip: %+v", rep.Results[0])
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("rerun must not fetch; fetch invocations=%d, want 2", got)
	}
}

func TestRunAllAttemptsFailThenRerunSucceeds(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["fail","invalid","ok"]}`)

	code, stdout, stderr := e.runAgent("-max-retries", "2")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=1 success=0 failed=1 skipped=0 retries=1") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusFailed || r.Attempts != 2 || r.File != "" || r.Manifest != "" || r.Error == "" {
		t.Fatalf("bad failed result: %+v", r)
	}
	if !strings.Contains(r.Error, "all 2 attempt(s) failed") || !strings.Contains(r.Error, "sdprobe fetch exited with code 1") || !strings.Contains(r.Error, "fake invalid content") {
		t.Errorf("error should explain both attempts: %q", r.Error)
	}
	if rep.Retries != 1 || rep.Success != 0 || rep.Failed != 1 {
		t.Errorf("bad counters: %+v", rep)
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty after total failure: %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 0 {
		t.Errorf("no manifest may be written for a failed event: %v", got)
	}
	q := e.dirEntries("quarantine")
	if len(q) != 2 {
		t.Fatalf("quarantine=%v, want 2 preserved files", q)
	}
	for attempt, wantContent := range map[string]string{
		"evt-r_950_attempt-1_" + rep.RunID + "-": "PARTIAL-fake-attempt-1",
		"evt-r_950_attempt-2_" + rep.RunID + "-": "BAD-fake-attempt-2",
	} {
		matches := namesWithPrefix(q, attempt)
		if len(matches) != 1 || !strings.HasSuffix(matches[0], ".mp4") {
			t.Fatalf("quarantine=%v, want exactly one %s<rand>.mp4", q, attempt)
		}
		if content := readText(t, filepath.Join(e.outDir, "quarantine", matches[0])); content != wantContent {
			t.Errorf("quarantine %s content: %q, want %q", matches[0], content, wantContent)
		}
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean: %v", got)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch invocations=%d, want 2", got)
	}

	// rerun: the fake's per-start counter continues, so the next attempt is "ok" (attempt 3).
	code, stdout, stderr = e.runAgent("-max-retries", "2")
	if code != 0 {
		t.Fatalf("rerun exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep = e.report()
	r = rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 1 || rep.Retries != 0 {
		t.Fatalf("rerun should succeed on first new attempt: %+v (retries=%d)", r, rep.Retries)
	}
	if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-3" {
		t.Errorf("rerun final content: %q", content)
	}
	m := e.manifest("evt-r_950.json")
	if m.Attempts != 1 || m.FinalFile != r.File {
		t.Errorf("manifest attempts should be 1 for the rerun: %+v", m)
	}
	if q2 := e.dirEntries("quarantine"); len(q2) != 2 {
		t.Errorf("earlier quarantined files must be preserved, got %v", q2)
	}
	if got := e.actionCount("fetch"); got != 3 {
		t.Errorf("fetch invocations=%d, want 3", got)
	}
}

func TestRunMissingFetchedFileCountsAsFailedAttempt(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["nofile","ok"]}`)

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 2 || rep.Retries != 1 {
		t.Fatalf("exit-0-without-file must trigger a retry: %+v retries=%d", r, rep.Retries)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("nothing to quarantine when no file was written, got %v", got)
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean: %v", got)
	}
}

func TestRunTimeoutIsRetried(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["sleep","ok"]}`)

	start := time.Now()
	code, stdout, stderr := e.runAgent("-call-timeout", "1s")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if elapsed > 30*time.Second {
		t.Errorf("timeout retry took too long: %s", elapsed)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 2 || rep.Retries != 1 {
		t.Fatalf("timeout should consume one attempt and be retried: %+v retries=%d", r, rep.Retries)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch invocations=%d, want 2", got)
	}
}

func TestRunTimeoutAllAttemptsFails(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["sleep","sleep"]}`)

	code, _, stderr := e.runAgent("-call-timeout", "1s", "-max-retries", "2")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusFailed || r.Attempts != 2 || rep.Retries != 1 {
		t.Fatalf("bad result: %+v retries=%d", r, rep.Retries)
	}
	if !strings.Contains(r.Error, "timed out after 1s") {
		t.Errorf("error should mention the timeout: %q", r.Error)
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty: %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 0 {
		t.Errorf("manifests must be empty: %v", got)
	}
}

func TestRunValidatorShaMismatchIsRejected(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_VALIDATE_SHA_MISMATCH", "1")

	code, _, stderr := e.runAgent("-max-retries", "2")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusFailed || r.Attempts != 2 || rep.Retries != 1 {
		t.Fatalf("bad result: %+v", r)
	}
	if !strings.Contains(r.Error, "validator sha256 mismatch") {
		t.Errorf("error should mention sha mismatch: %q", r.Error)
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty: %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 0 {
		t.Errorf("manifests must be empty: %v", got)
	}
	if got := e.dirEntries("quarantine"); len(got) != 2 {
		t.Errorf("both rejected files should be quarantined, got %v", got)
	}
}

func TestRunValidatorCrashIsRejected(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_VALIDATE_EXIT", "1")

	code, _, stderr := e.runAgent("-max-retries", "2")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusFailed || r.Attempts != 2 || !strings.Contains(r.Error, "produced no JSON") {
		t.Fatalf("bad result: %+v", r)
	}
	if got := e.dirEntries("quarantine"); len(got) != 2 {
		t.Errorf("unverifiable files should be quarantined, got %v", got)
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty: %v", got)
	}
}

func TestRunQuarantineDoesNotOverwriteEarlierEvidence(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["invalid","invalid","invalid","ok"]}`)

	// run 1: both attempts invalid -> two quarantine files
	if code, _, stderr := e.runAgent("-max-retries", "2"); code != 1 {
		t.Fatalf("run1 exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep1 := e.report()
	// run 2: first new attempt (fake attempt 3) invalid -> run-scoped name differs from run 1
	if code, _, stderr := e.runAgent("-max-retries", "1"); code != 1 {
		t.Fatalf("run2 exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep2 := e.report()
	// run 3: fake attempt 4 is ok -> success
	if code, _, stderr := e.runAgent("-max-retries", "1"); code != 0 {
		t.Fatalf("run3 exit=%d, want 0. stderr=%q", code, stderr)
	}
	q := e.dirEntries("quarantine")
	if len(q) != 3 {
		t.Fatalf("quarantine=%v, want 3 preserved files", q)
	}
	want := map[string]string{
		"evt-r_950_attempt-1_" + rep1.RunID + "-": "BAD-fake-attempt-1",
		"evt-r_950_attempt-2_" + rep1.RunID + "-": "BAD-fake-attempt-2",
		"evt-r_950_attempt-1_" + rep2.RunID + "-": "BAD-fake-attempt-3",
	}
	seen := map[string]bool{}
	for prefix, wantContent := range want {
		matches := namesWithPrefix(q, prefix)
		if len(matches) != 1 || !strings.HasSuffix(matches[0], ".mp4") {
			t.Fatalf("quarantine=%v, want exactly one %s<rand>.mp4", q, prefix)
		}
		if seen[matches[0]] {
			t.Errorf("quarantine name reused: %q", matches[0])
		}
		seen[matches[0]] = true
		if content := readText(t, filepath.Join(e.outDir, "quarantine", matches[0])); content != wantContent {
			t.Errorf("quarantined evidence %s content: %q, want %q (earlier evidence must never be overwritten)", matches[0], content, wantContent)
		}
	}
}

func TestRunIndexFailureIsFatal(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_INDEX_EXIT", "3")
	sleeps := recordRetrySleeps(t)

	code, stdout, stderr := e.runAgent()
	if code != 2 {
		t.Fatalf("exit=%d, want 2. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "sdprobe index exited with code 3") {
		t.Errorf("stderr should report the index failure: %q", stderr)
	}
	if !strings.Contains(stderr, "after 3 attempt(s)") {
		t.Errorf("stderr should report that all index attempts failed: %q", stderr)
	}
	if got := e.actionCount("index"); got != 3 {
		t.Errorf("index invocations=%d, want 3 (1 initial + 2 retries)", got)
	}
	if got := durationsString(*sleeps); got != "[2s 4s]" {
		t.Errorf("index backoff sleeps=%s, want [2s 4s]", got)
	}
	if strings.Contains(stderr, "passToken") || strings.Contains(stderr, "cookie") || strings.Contains(stderr, "ssecurity") {
		t.Errorf("stderr leaked sensitive keywords: %q", stderr)
	}
	if strings.Contains(stdout, "events_total=") {
		t.Errorf("no summary should be printed on fatal error: %q", stdout)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
		t.Errorf("run-report must not exist after a fatal index failure (err=%v)", err)
	}
	if got := e.actionCount("fetch"); got != 0 {
		t.Errorf("no fetch may run after a fatal index failure, got %d", got)
	}
}

// A transient sdprobe index failure (cloud TLS timeout) must be retried with
// backoff; success on a later attempt lets the run continue normally.
func TestRunIndexTransientFailureRetriedThenSucceeds(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_INDEX_EXIT", "1")
	t.Setenv("FAKE_SD_INDEX_FAIL_TIMES", "2")
	sleeps := recordRetrySleeps(t)

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := e.actionCount("index"); got != 3 {
		t.Errorf("index invocations=%d, want 3 (two failures then success)", got)
	}
	if got := durationsString(*sleeps); got != "[2s 4s]" {
		t.Errorf("index backoff sleeps=%s, want [2s 4s]", got)
	}
	for _, want := range []string{
		"evidence-agent: index attempt 1/3 failed: sdprobe index exited with code 1; retrying in 2s",
		"evidence-agent: index attempt 2/3 failed: sdprobe index exited with code 1; retrying in 4s",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q: %q", want, stderr)
		}
	}
	if strings.Contains(stderr, "index attempt 3/") {
		t.Errorf("successful attempt must not be logged as a failure: %q", stderr)
	}
	if !strings.Contains(stdout, "events_total=1 success=1 failed=0 skipped=0 retries=0") {
		t.Errorf("unexpected summary after recovered index: %q", stdout)
	}
	rep := e.report()
	if rep.EventsTotal != 1 || rep.Success != 1 || rep.Failed != 0 {
		t.Fatalf("bad counters after recovered index: %+v", rep)
	}
	if r := rep.Results[0]; r.Status != statusSuccess || r.Attempts != 1 {
		t.Errorf("event should have been fetched once: %+v", r)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("fetch invocations=%d, want 1", got)
	}
	if strings.Contains(stderr, "passToken") || strings.Contains(stderr, "cookie") || strings.Contains(stderr, "ssecurity") {
		t.Errorf("stderr leaked sensitive keywords: %q", stderr)
	}
}

// Successful index fetch on the first try must not sleep or retry.
func TestRunIndexNoBackoffWhenFirstAttemptSucceeds(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	sleeps := recordRetrySleeps(t)

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := e.actionCount("index"); got != 1 {
		t.Errorf("index invocations=%d, want 1", got)
	}
	if len(*sleeps) != 0 {
		t.Errorf("no backoff expected on a clean run, got %s", durationsString(*sleeps))
	}
}

// Fetch retries keep their count semantics (max-retries = total attempts) but
// now back off between attempts: 1s then 2s for three attempts.
func TestRunFetchRetryBackoffBetweenAttempts(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["fail","invalid","ok"]}`)
	sleeps := recordRetrySleeps(t)

	code, stdout, stderr := e.runAgent("-max-retries", "3")
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 3 || rep.Retries != 2 {
		t.Fatalf("bad result: %+v retries=%d", r, rep.Retries)
	}
	if got := e.actionCount("fetch"); got != 3 {
		t.Errorf("fetch invocations=%d, want exactly max-retries=3", got)
	}
	if got := durationsString(*sleeps); got != "[1s 2s]" {
		t.Errorf("fetch backoff sleeps=%s, want [1s 2s]", got)
	}
}

// Exhausting max-retries must not add a trailing sleep after the last attempt.
func TestRunFetchBackoffStopsAfterFinalAttempt(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-r", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["fail","fail","fail"]}`)
	sleeps := recordRetrySleeps(t)

	code, stdout, stderr := e.runAgent("-max-retries", "2")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := e.report()
	if rep.Results[0].Attempts != 2 || rep.Results[0].Status != statusFailed {
		t.Fatalf("bad result: %+v", rep.Results[0])
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch invocations=%d, want 2", got)
	}
	if got := durationsString(*sleeps); got != "[1s]" {
		t.Errorf("fetch backoff sleeps=%s, want [1s] only between the two attempts", got)
	}
}

func TestRetryDelaySchedule(t *testing.T) {
	cases := []struct {
		base    time.Duration
		attempt int
		want    time.Duration
	}{
		{2 * time.Second, 1, 2 * time.Second},
		{2 * time.Second, 2, 4 * time.Second},
		{2 * time.Second, 3, 8 * time.Second},
		{1 * time.Second, 1, 1 * time.Second},
		{1 * time.Second, 2, 2 * time.Second},
		{time.Second, 0, 0},
		{0, 3, 0},
		{-time.Second, 1, 0},
	}
	for _, c := range cases {
		if got := retryDelay(c.base, c.attempt); got != c.want {
			t.Errorf("retryDelay(%s, %d)=%s, want %s", c.base, c.attempt, got, c.want)
		}
	}
}

func TestRunIndexNotWrittenOrCorruptIsFatal(t *testing.T) {
	t.Run("not written", func(t *testing.T) {
		e := newTestEnv(t)
		e.writeEvents(Device{DID: testDID}, []Event{{EventID: "evt-a", Type: "peopleMotion", Unix: 1000}})
		// Seed a stale readable index from an earlier run; it must be removed before sdprobe runs.
		staleDir := filepath.Join(e.outDir, "index")
		if err := os.MkdirAll(staleDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleDir, "sd-index-ch0.json"), []byte(`[{"start":950,"duration":100}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_SD_INDEX_NOFILE", "1")
		code, stdout, stderr := e.runAgent()
		if code != 2 {
			t.Fatalf("exit=%d, want 2. stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "read index") {
			t.Errorf("stderr should report the missing index: %q", stderr)
		}
		if got := e.actionCount("fetch"); got != 0 {
			t.Errorf("no fetch may run without an index, got %d", got)
		}
	})
	t.Run("corrupt json", func(t *testing.T) {
		e := newTestEnv(t)
		e.writeEvents(Device{DID: testDID}, []Event{{EventID: "evt-a", Type: "peopleMotion", Unix: 1000}})
		if err := os.WriteFile(e.indexSrc, []byte("not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := e.runAgent()
		if code != 2 {
			t.Fatalf("exit=%d, want 2. stderr=%q", code, stderr)
		}
		if !strings.Contains(stderr, "parse index") {
			t.Errorf("stderr should report the parse failure: %q", stderr)
		}
		if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
			t.Errorf("run-report must not exist after a fatal index parse failure (err=%v)", err)
		}
	})
}

func TestRunMissingDependenciesAreFatal(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID}, []Event{{EventID: "evt-a", Type: "peopleMotion", Unix: 1000}})
	missing := filepath.Join(t.TempDir(), "does-not-exist.exe")

	code, _, stderr := e.runAgent("-validate", missing)
	if code != 2 {
		t.Fatalf("missing validator: exit=%d, want 2. stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "clip-validate") {
		t.Errorf("stderr should name clip-validate: %q", stderr)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("no sdprobe call should happen when validator is missing, got %d", got)
	}

	code, _, stderr = e.runAgent("-sdprobe", missing)
	if code != 2 {
		t.Fatalf("missing sdprobe: exit=%d, want 2. stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "sdprobe") {
		t.Errorf("stderr should name sdprobe: %q", stderr)
	}
}

func TestRunBadArguments(t *testing.T) {
	e := newTestEnv(t)
	cases := [][]string{
		{"-max-retries", "0"},
		{"-max-retries", "-1"},
		{"-call-timeout", "0s"},
		{"-bogus-flag"},
		{"positional"},
	}
	for _, extra := range cases {
		code, _, stderr := e.runAgent(extra...)
		if code != 2 {
			t.Errorf("args %v: exit=%d, want 2 (stderr=%q)", extra, code, stderr)
		}
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("no sdprobe call should happen for bad args, got %d", got)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
		t.Errorf("run-report must not exist for bad args")
	}
}

func TestRunMissingOrInvalidEventsIsFatal(t *testing.T) {
	e := newTestEnv(t)
	code, _, stderr := e.runAgent()
	if code != 2 {
		t.Fatalf("missing events file: exit=%d, want 2. stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "events") {
		t.Errorf("stderr should mention events: %q", stderr)
	}

	// events key absent
	if err := os.WriteFile(e.eventsSrc, []byte(`{"device":{"did":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = e.runAgent()
	if code != 2 || !strings.Contains(stderr, `missing "events" array`) {
		t.Fatalf("events key missing: exit=%d stderr=%q", code, stderr)
	}

	// malformed JSON
	if err := os.WriteFile(e.eventsSrc, []byte(`{"events": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, _ = e.runAgent()
	if code != 2 {
		t.Fatalf("malformed events: exit=%d, want 2", code)
	}
	// explicit null is not a valid empty array
	if err := os.WriteFile(e.eventsSrc, []byte(`{"device":{"did":"1"},"events":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = e.runAgent()
	if code != 2 || !strings.Contains(stderr, `got null`) {
		t.Fatalf("events null: exit=%d stderr=%q, want exit 2 and a null rejection", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
		t.Errorf("run-report must not exist for rejected events (err=%v)", err)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("no sdprobe call should happen with bad events, got %d", got)
	}
}

func TestRunZeroEventsDoesNotFetch(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{})

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "events_total=0 success=0 failed=0 skipped=0 retries=0") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	rep := e.report()
	if rep.Results == nil || len(rep.Results) != 0 {
		t.Errorf("results should be an empty JSON array, got %+v", rep.Results)
	}
	if rep.RunID == "" {
		t.Errorf("empty run report must still carry run_id")
	}
	if got := e.actionCount("fetch"); got != 0 {
		t.Errorf("no fetch for zero events, got %d", got)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("zero events must not fetch the SD index / dial the camera, got %d index calls", got)
	}
	raw := readText(t, filepath.Join(e.outDir, "run-report.json"))
	if !strings.Contains(raw, `"results": []`) {
		t.Errorf("run-report results should marshal as [], got: %s", raw)
	}
	if !strings.Contains(raw, `"events_total": 0`) || !strings.Contains(raw, `"failed": 0`) || !strings.Contains(raw, `"success": 0`) || !strings.Contains(raw, `"skipped": 0`) {
		t.Errorf("empty run report counters wrong: %s", raw)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "runs", rep.RunID, "run-report.json")); err != nil {
		t.Errorf("empty run report archive missing: %v", err)
	}
	if _, err := os.Stat(e.lockPath()); !os.IsNotExist(err) {
		t.Errorf("lock file must be removed after an empty run (err=%v)", err)
	}
}

func TestRunRejectsEmptyDeviceDIDBeforeSDProbe(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: "", Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})

	code, stdout, stderr := e.runAgent()
	if code != 2 {
		t.Fatalf("exit=%d, want 2. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "device.did must not be empty") {
		t.Errorf("stderr should name the missing device.did, got %q", stderr)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("sdprobe must not be called without a device DID, got %d index calls", got)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
		t.Errorf("run-report must not exist for a missing device DID (err=%v)", err)
	}
}

func TestRunEventWithMissingIDOrTimeFailsWithoutAborting(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-badtime", Type: "peopleMotion", Time: "garbage"},
		{EventID: "evt-ok", Type: "peopleMotion", Unix: 1000},
	})

	code, _, stderr := e.runAgent()
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep := e.report()
	if rep.EventsTotal != 3 || rep.Failed != 2 || rep.Success != 1 {
		t.Fatalf("bad counters: %+v", rep)
	}
	if rep.Results[0].Status != statusFailed || rep.Results[0].Error == "" {
		t.Errorf("missing event_id should fail: %+v", rep.Results[0])
	}
	if rep.Results[1].Status != statusFailed || rep.Results[1].Error == "" {
		t.Errorf("unparseable time should fail: %+v", rep.Results[1])
	}
	if rep.Results[2].Status != statusSuccess || rep.Results[2].EventUnix != 1000 {
		t.Errorf("valid event after bad ones should still succeed: %+v", rep.Results[2])
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("fetch invocations=%d, want 1", got)
	}
}

// ---------- QA round: fetch groups, evidence preservation, lock, run history ----------

// Two events covering the same clipStart must share a single fetch group even
// when every attempt fails: sdprobe is called exactly max-retries times, both
// events fail with the same error/attempts, and retries are not doubled.
func TestRunSameClipEventsShareOneFetchGroupOnFailure(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-1", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-2", Type: "peopleMotion", Unix: 1040},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["fail","invalid","fail","ok","ok"]}`)

	code, stdout, stderr := e.runAgent("-max-retries", "3")
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := e.actionCount("fetch"); got != 3 {
		t.Errorf("fetch invocations=%d, want exactly max-retries=3 for the one shared group", got)
	}
	if !strings.Contains(stdout, "events_total=2 success=0 failed=2 skipped=0 retries=2") {
		t.Errorf("unexpected summary: %q", stdout)
	}
	rep := e.report()
	if rep.Failed != 2 || rep.Success != 0 || rep.Skipped != 0 || rep.Retries != 2 {
		t.Fatalf("bad counters: %+v", rep)
	}
	if len(rep.Results) != 2 {
		t.Fatalf("results=%d, want 2", len(rep.Results))
	}
	r0, r1 := rep.Results[0], rep.Results[1]
	for i, r := range []EventResult{r0, r1} {
		if r.Status != statusFailed || r.Attempts != 3 || r.Error == "" || r.File != "" || r.Manifest != "" || r.ClipStart != 950 {
			t.Errorf("result[%d] should share the group failure: %+v", i, r)
		}
	}
	if r0.Error != r1.Error {
		t.Errorf("both events must carry the same group error:\n%d: %s\n%d: %s", len(r0.Error), r0.Error, len(r1.Error), r1.Error)
	}
	for _, want := range []string{"all 3 attempt(s) failed", "sdprobe fetch exited with code 1", "fake invalid content"} {
		if !strings.Contains(r0.Error, want) {
			t.Errorf("error should mention %q: %q", want, r0.Error)
		}
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty after a total failure: %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 0 {
		t.Errorf("no manifest may be written for failed events: %v", got)
	}
	q := e.dirEntries("quarantine")
	if len(q) != 3 {
		t.Errorf("quarantine=%v, want 3 clips from the single group", q)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		prefix := fmt.Sprintf("evt-1_950_attempt-%d_%s-", attempt, rep.RunID)
		if matches := namesWithPrefix(q, prefix); len(matches) != 1 || !strings.HasSuffix(matches[0], ".mp4") {
			t.Errorf("quarantine=%v, want exactly one %s<rand>.mp4", q, prefix)
		}
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging not clean: %v", got)
	}
	if _, err := os.Stat(e.lockPath()); !os.IsNotExist(err) {
		t.Errorf("lock file must be removed after exit 1 (err=%v)", err)
	}

	// Rerun: the fake's next attempt is ok, so both events succeed from ONE fetch.
	code, stdout, stderr = e.runAgent("-max-retries", "3")
	if code != 0 {
		t.Fatalf("rerun exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := e.actionCount("fetch"); got != 4 {
		t.Errorf("rerun fetch invocations=%d, want 4 total (one new fetch for both events)", got)
	}
	rep = e.report()
	if rep.Success != 2 || rep.Failed != 0 || rep.Skipped != 0 || rep.Retries != 0 {
		t.Fatalf("bad rerun counters: %+v", rep)
	}
	if rep.Results[0].Status != statusSuccess || rep.Results[0].Attempts != 1 || rep.Results[0].Reused {
		t.Errorf("first event should own the new fetch: %+v", rep.Results[0])
	}
	if rep.Results[1].Status != statusSuccess || rep.Results[1].Attempts != 0 || !rep.Results[1].Reused {
		t.Errorf("second event should reuse the group fetch: %+v", rep.Results[1])
	}
	if rep.Results[0].File == "" || rep.Results[1].File == "" || rep.Results[0].File == rep.Results[1].File {
		t.Errorf("events must land on independent final files: %q vs %q", rep.Results[0].File, rep.Results[1].File)
	}
	if rep.Results[0].Manifest == rep.Results[1].Manifest {
		t.Errorf("events must have distinct manifests: %q", rep.Results[0].Manifest)
	}
	if got := e.dirEntries("clips"); len(got) != 2 {
		t.Errorf("clips dir should hold 2 independent files, got %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 2 {
		t.Errorf("manifests dir should hold 2 files, got %v", got)
	}
}

// Two events in the same clip with identical time/type would collide on the
// base clip filename; each must still get its own final file and manifest.
func TestRunSameClipSameTimeEventsGetIndependentFinals(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-1", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-2", Type: "peopleMotion", Unix: 1000},
	})

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("fetch invocations=%d, want 1 shared group fetch", got)
	}
	rep := e.report()
	if rep.Success != 2 {
		t.Fatalf("bad counters: %+v", rep)
	}
	r0, r1 := rep.Results[0], rep.Results[1]
	if r0.File == r1.File || r0.File == "" || r1.File == "" {
		t.Fatalf("identical time/type events must not share a final file: %q vs %q", r0.File, r1.File)
	}
	for _, r := range []EventResult{r0, r1} {
		if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-1" {
			t.Errorf("content of %s: %q", filepath.Base(r.File), content)
		}
		m := e.manifest(filepath.Base(r.Manifest))
		if m.FinalFile != r.File {
			t.Errorf("manifest %s points at %q, want %q", filepath.Base(r.Manifest), m.FinalFile, r.File)
		}
		if m.SHA256 == "" || m.Size == 0 {
			t.Errorf("manifest %s lacks sha/size: %+v", filepath.Base(r.Manifest), m)
		}
	}
	if got := e.dirEntries("clips"); len(got) != 2 {
		t.Errorf("clips dir should hold 2 independent files, got %v", got)
	}
}

// A skipped event is only accepted after revalidating: the file hash/size must
// match the manifest and clip-validate must exit 0 + valid=true. Tampered
// evidence is quarantined intact and refetched; the new manifest supersedes it.
func TestRunSkipRevalidatesAndQuarantinesTamperedEvidence(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})

	code, _, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("run1 exit=%d, want 0. stderr=%q", code, stderr)
	}
	callsAfterRun1 := e.validatorCalls()
	if callsAfterRun1 != 1 {
		t.Fatalf("run1 validator calls=%d, want 1", callsAfterRun1)
	}
	m1 := e.manifest("evt-a_950.json")
	f1 := m1.FinalFile

	// run2: valid evidence -> skipped, but the validator must have been re-run.
	code, _, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep := e.report()
	if rep.Skipped != 1 || rep.Success != 0 || rep.Results[0].Status != statusSkipped {
		t.Fatalf("run2 should skip: %+v", rep.Results[0])
	}
	if got := e.validatorCalls() - callsAfterRun1; got != 1 {
		t.Errorf("skip must re-run clip-validate, got %d new calls", got)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("skip must not fetch, got %d fetches", got)
	}
	m2 := e.manifest("evt-a_950.json")
	if m2.RunID != m1.RunID || m2.FinalFile != f1 {
		t.Errorf("skipped run must not rewrite the manifest: %+v", m2)
	}

	// run3: tamper with the final file -> hash mismatch -> quarantine + refetch.
	if err := os.WriteFile(f1, []byte("TAMPERED-fake-mp4"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("run3 exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep = e.report()
	if rep.Success != 1 || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("tampered evidence should be refetched: %+v", rep)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("tampered evidence must trigger a refetch, fetch calls=%d", got)
	}
	r := rep.Results[0]
	if r.Status != statusSuccess || r.File == f1 {
		t.Errorf("tampered final must be replaced by a new file: %+v", r)
	}
	if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
		t.Errorf("new final content: %q", content)
	}
	m3 := e.manifest("evt-a_950.json")
	if m3.Supersedes == "" || !strings.Contains(m3.Supersedes, filepath.Join("quarantine", "manifests")) {
		t.Fatalf("new manifest should supersede the quarantined old manifest: %+v", m3)
	}
	oldManifest := readText(t, m3.Supersedes)
	if !strings.Contains(oldManifest, `"run_id": "`+m1.RunID+`"`) {
		t.Errorf("superseded manifest is not the original one: %s", oldManifest)
	}
	q := e.dirEntries("quarantine")
	if len(q) != 1 {
		t.Fatalf("quarantine should hold the tampered old final, got %v", q)
	}
	if content := readText(t, filepath.Join(e.outDir, "quarantine", q[0])); content != "TAMPERED-fake-mp4" {
		t.Errorf("quarantined old final was altered: %q", content)
	}
	if len(q) != 1 || !strings.HasPrefix(q[0], "evt-a_950_old-"+rep.RunID+"-") || !strings.HasSuffix(q[0], ".mp4") {
		t.Errorf("quarantined old final should be named evt-a_950_old-<run_id>-<rand>.mp4: %v", q)
	}
}

// Deleting the final file while the manifest remains archives the old manifest
// (nothing is overwritten) and refetches.
func TestRunMissingFinalArchivesManifestAndRefetches(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	m1 := e.manifest("evt-a_950.json")
	if err := os.Remove(m1.FinalFile); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep := e.report()
	if rep.Success != 1 || rep.Skipped != 0 {
		t.Fatalf("missing final should refetch: %+v", rep)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch calls=%d, want 2", got)
	}
	m2 := e.manifest("evt-a_950.json")
	if m2.Supersedes == "" {
		t.Fatal("new manifest should record the archived old manifest")
	}
	if old := readText(t, m2.Supersedes); !strings.Contains(old, `"run_id": "`+m1.RunID+`"`) {
		t.Errorf("archived manifest is not the original: %s", old)
	}
	arch := e.dirEntries(filepath.Join("quarantine", "manifests"))
	if len(arch) != 1 || !strings.HasSuffix(arch[0], ".json") {
		t.Errorf("quarantine/manifests=%v, want the 1 archived manifest", arch)
	}
	if content := readText(t, m2.FinalFile); content != "GOOD-fake-mp4-start-950-attempt-2" {
		t.Errorf("refetched content: %q", content)
	}
}

// A corrupt manifest is archived (original bytes preserved) before refetching.
func TestRunCorruptManifestArchivedBeforeRefetch(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	mpath := filepath.Join(e.outDir, "manifests", "evt-a_950.json")
	if err := os.WriteFile(mpath, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep := e.report()
	m2 := e.manifest("evt-a_950.json")
	if m2.Supersedes == "" {
		t.Fatal("corrupt manifest should be recorded in supersedes")
	}
	if got := readText(t, m2.Supersedes); got != "not-json" {
		t.Errorf("archived corrupt manifest content=%q, want original bytes", got)
	}
	if !strings.Contains(m2.Supersedes, rep.RunID) {
		t.Errorf("archived manifest name should contain the run_id: %q", m2.Supersedes)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch calls=%d, want 2", got)
	}
	if rep.Success != 1 {
		t.Errorf("corrupt manifest should lead to a fresh success: %+v", rep)
	}
}

// If quarantining a rejected attempt fails, the bad staging file must be kept
// at its original path and the event still fails.
func TestRunQuarantineFailureKeepsBadStagingEvidence(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["invalid"]}`)

	hook := func(src, dst string) error { return errors.New("injected quarantine failure") }
	code, stdout, stderr := e.runAgentWithHook(hook, 1)
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusFailed || r.Attempts != 1 {
		t.Fatalf("bad result: %+v", r)
	}
	for _, want := range []string{"injected quarantine failure", "quarantine failed", ".staging"} {
		if !strings.Contains(r.Error, want) {
			t.Errorf("error should mention %q: %q", want, r.Error)
		}
	}
	if got := e.dirEntries("clips"); len(got) != 0 {
		t.Errorf("clips must be empty: %v", got)
	}
	if got := e.dirEntries("manifests"); len(got) != 0 {
		t.Errorf("manifests must be empty: %v", got)
	}
	staged := filepath.Join(e.outDir, ".staging", rep.RunID, "950", "attempt-1", "clip_950_ch0.mp4")
	if content := readText(t, staged); content != "BAD-fake-attempt-1" {
		t.Errorf("staging evidence was moved or deleted: %q", content)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("quarantine should be empty when the move failed: %v", got)
	}
}

// If damaged existing evidence cannot be quarantined, the event fails, nothing
// is refetched and both the old final file and manifest stay untouched.
func TestRunQuarantineFailureKeepsOldEvidence(t *testing.T) {
	setup := func(t *testing.T) (*testEnv, string, string, Manifest) {
		t.Helper()
		e := newTestEnv(t)
		e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
		e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
			{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		})
		if code, _, stderr := e.runAgent(); code != 0 {
			t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
		}
		m := e.manifest("evt-a_950.json")
		return e, m.FinalFile, filepath.Join(e.outDir, "manifests", "evt-a_950.json"), m
	}
	hook := func(src, dst string) error { return errors.New("injected quarantine failure") }

	t.Run("tampered final", func(t *testing.T) {
		e, f1, mpath, m1 := setup(t)
		if err := os.WriteFile(f1, []byte("TAMPERED-fake-mp4"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := e.runAgentWithHook(hook, 3)
		if code != 1 {
			t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
		}
		rep := e.report()
		r := rep.Results[0]
		if r.Status != statusFailed || !strings.Contains(r.Error, "could not be quarantined") || !strings.Contains(r.Error, "injected quarantine failure") {
			t.Fatalf("bad failed result: %+v", r)
		}
		if got := e.actionCount("fetch"); got != 1 {
			t.Errorf("must not refetch when quarantining failed, fetch calls=%d", got)
		}
		if content := readText(t, f1); content != "TAMPERED-fake-mp4" {
			t.Errorf("old final must stay untouched: %q", content)
		}
		if got := e.manifest("evt-a_950.json"); got.RunID != m1.RunID {
			t.Errorf("old manifest must stay in place: run_id=%q want %q", got.RunID, m1.RunID)
		}
		if _, err := os.Stat(mpath); err != nil {
			t.Errorf("old manifest path must still exist: %v", err)
		}
		if got := e.dirEntries("quarantine"); len(got) != 0 {
			t.Errorf("quarantine clips should be empty: %v", got)
		}
		if got := e.dirEntries(filepath.Join("quarantine", "manifests")); len(got) != 0 {
			t.Errorf("quarantine/manifests should be empty: %v", got)
		}
	})

	t.Run("manifest with missing final", func(t *testing.T) {
		e, f1, mpath, m1 := setup(t)
		if err := os.Remove(f1); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := e.runAgentWithHook(hook, 3)
		if code != 1 {
			t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
		}
		rep := e.report()
		r := rep.Results[0]
		if r.Status != statusFailed || !strings.Contains(r.Error, "could not be quarantined") {
			t.Fatalf("bad failed result: %+v", r)
		}
		if got := e.actionCount("fetch"); got != 1 {
			t.Errorf("must not refetch when archiving the manifest failed, fetch calls=%d", got)
		}
		if got := e.manifest("evt-a_950.json"); got.RunID != m1.RunID {
			t.Errorf("old manifest must stay in place: run_id=%q want %q", got.RunID, m1.RunID)
		}
		if _, err := os.Stat(mpath); err != nil {
			t.Errorf("old manifest path must still exist: %v", err)
		}
	})

	t.Run("existing final at target path differs", func(t *testing.T) {
		e := newTestEnv(t)
		e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
		e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
			{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		})
		// Pre-create a different file at the exact final path the fresh fetch
		// will target, so accepting it would require quarantining that file.
		shaSum := sha256.Sum256([]byte("GOOD-fake-mp4-start-950-attempt-1"))
		name := clipFilename(testDID, Event{EventID: "evt-a", Type: "peopleMotion"}, 1000, hex.EncodeToString(shaSum[:]))
		target := filepath.Join(e.outDir, "clips", name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("UNRELATED-OLD-CONTENT"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := e.runAgentWithHook(hook, 1)
		if code != 1 {
			t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
		}
		rep := e.report()
		r := rep.Results[0]
		if r.Status != statusFailed || !strings.Contains(r.Error, "could not be quarantined") || !strings.Contains(r.Error, "injected quarantine failure") {
			t.Fatalf("bad failed result: %+v", r)
		}
		if got := readText(t, target); got != "UNRELATED-OLD-CONTENT" {
			t.Errorf("existing final must not be overwritten: %q", got)
		}
		if got := e.dirEntries("manifests"); len(got) != 0 {
			t.Errorf("no manifest may be written when accepting the final failed: %v", got)
		}
		staged := filepath.Join(e.outDir, ".staging", rep.RunID, "950", "attempt-1", "clip_950_ch0.mp4")
		if got := readText(t, staged); got != "GOOD-fake-mp4-start-950-attempt-1" {
			t.Errorf("validated staging clip must be preserved: %q", got)
		}
		if !strings.Contains(r.Error, staged) {
			t.Errorf("error should record the preserved staging path %q: %q", staged, r.Error)
		}
	})
}

// The lock file is exclusive: an existing lock is fatal (exit 2) before any
// sdprobe call, is never removed automatically, and is removed on normal or
// failing (exit 1) runs the agent owns.
func TestRunLockIsExclusiveAndReleased(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	if err := os.MkdirAll(e.outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleContent := "pid=999999\nstarted_at=2026-01-01T00:00:00Z\nrun_id=stale\n"
	if err := os.WriteFile(e.lockPath(), []byte(staleContent), 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := e.runAgent()
	if code != 2 {
		t.Fatalf("locked run exit=%d, want 2. stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{"lock", "manually", lockFileName} {
		if !strings.Contains(stderr, want) {
			t.Errorf("lock error should mention %q: %q", want, stderr)
		}
	}
	if got := readText(t, e.lockPath()); got != staleContent {
		t.Errorf("stale lock must not be touched: %q", got)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("no index call may happen while locked, got %d", got)
	}
	if got := e.actionCount("fetch"); got != 0 {
		t.Errorf("no fetch call may happen while locked, got %d", got)
	}
	if _, err := os.Stat(filepath.Join(e.outDir, "run-report.json")); !os.IsNotExist(err) {
		t.Errorf("run-report must not exist when locked (err=%v)", err)
	}

	// Remove the stale lock manually; a normal run then succeeds and cleans up.
	if err := os.Remove(e.lockPath()); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("unlocked run exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	if _, err := os.Stat(e.lockPath()); !os.IsNotExist(err) {
		t.Errorf("lock must be released after a successful run (err=%v)", err)
	}

	// A run that ends with exit 1 must also release its lock.
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-x", Type: "peopleMotion", Unix: 5000},
	})
	code, _, stderr = e.runAgent()
	if code != 1 {
		t.Fatalf("uncovered event exit=%d, want 1. stderr=%q", code, stderr)
	}
	if _, err := os.Stat(e.lockPath()); !os.IsNotExist(err) {
		t.Errorf("lock must be released after exit 1 (err=%v)", err)
	}
}

// Every run gets its own run_id, writes <out>/run-report.json and archives an
// immutable copy under runs/<run_id>/run-report.json.
func TestRunReportArchivedPerRunWithRunID(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	rep1 := e.report()
	if rep1.RunID == "" || !strings.Contains(stdout, "run_id="+rep1.RunID) {
		t.Fatalf("run1 report run_id=%q stdout=%q", rep1.RunID, stdout)
	}
	archive1 := filepath.Join(e.outDir, "runs", rep1.RunID, "run-report.json")
	if got := readText(t, archive1); !strings.Contains(got, `"run_id": "`+rep1.RunID+`"`) {
		t.Errorf("archive1 content wrong: %s", got)
	}
	firstArchiveBytes := readText(t, archive1)

	code, stdout, stderr = e.runAgent()
	if code != 0 {
		t.Fatalf("run2 exit=%d stderr=%q", code, stderr)
	}
	rep2 := e.report()
	if rep2.RunID == "" || rep2.RunID == rep1.RunID {
		t.Fatalf("run2 must get a new run_id: %q", rep2.RunID)
	}
	if !strings.Contains(stdout, "run_id="+rep2.RunID) {
		t.Errorf("run2 summary lacks run_id: %q", stdout)
	}
	if got := readText(t, filepath.Join(e.outDir, "runs", rep2.RunID, "run-report.json")); !strings.Contains(got, `"run_id": "`+rep2.RunID+`"`) {
		t.Errorf("archive2 content wrong: %s", got)
	}
	if got := readText(t, archive1); got != firstArchiveBytes {
		t.Errorf("first archive was modified by the second run")
	}
	if rep2.Skipped != 1 {
		t.Errorf("run2 should skip: %+v", rep2)
	}
	if m := e.manifest("evt-a_950.json"); m.RunID != rep1.RunID {
		t.Errorf("manifest run_id=%q, want the run that produced it %q", m.RunID, rep1.RunID)
	}
}

// Each attempt fetches into a unique .staging/<run_id>/<clipStart>/attempt-N
// directory; no two attempts or clips share a staging path.
func TestRunStagingDirsUniquePerRunClipAndAttempt(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{
		{Start: 950, Duration: 100, Event: true},
		{Start: 1950, Duration: 100, Event: true},
	})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-b", Type: "peopleMotion", Unix: 2000},
	})
	t.Setenv("FAKE_SD_FETCH_PLAN", `{"950":["invalid","ok"]}`)

	code, stdout, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stdout=%q stderr=%q", code, stdout, stderr)
	}
	rep := e.report()
	dirs := e.fetchOutDirs()
	want := []string{
		filepath.Join(e.outDir, ".staging", rep.RunID, "950", "attempt-1"),
		filepath.Join(e.outDir, ".staging", rep.RunID, "950", "attempt-2"),
		filepath.Join(e.outDir, ".staging", rep.RunID, "1950", "attempt-1"),
	}
	if len(dirs) != len(want) {
		t.Fatalf("fetch -out dirs=%v, want %v", dirs, want)
	}
	seen := map[string]bool{}
	for i, d := range dirs {
		if d != want[i] {
			t.Errorf("fetch[%d] -out=%q, want %q", i, d, want[i])
		}
		if seen[d] {
			t.Errorf("staging dir reused: %q", d)
		}
		seen[d] = true
	}
	if got := e.dirEntries(".staging"); len(got) != 0 {
		t.Errorf("staging should be cleaned after the run: %v", got)
	}
}

// Input validation: negative unix and empty event type are reported as failed
// events (not skipped silently); valid events still succeed.
func TestRunRejectsNegativeUnixAndEmptyType(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-neg", Type: "peopleMotion", Unix: -5, Time: "2026-12-29T00:00:00+08:00"},
		{EventID: "evt-notype", Type: "  ", Unix: 1000},
		{EventID: "evt-ok", Type: "peopleMotion", Unix: 1000},
	})

	code, _, stderr := e.runAgent()
	if code != 1 {
		t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
	}
	rep := e.report()
	if rep.EventsTotal != 3 || rep.Failed != 2 || rep.Success != 1 {
		t.Fatalf("bad counters: %+v", rep)
	}
	if r := rep.Results[0]; r.Status != statusFailed || !strings.Contains(r.Error, "unix must be > 0") {
		t.Errorf("negative unix must fail explicitly: %+v", r)
	}
	if r := rep.Results[1]; r.Status != statusFailed || !strings.Contains(r.Error, "type is missing") {
		t.Errorf("empty type must fail explicitly: %+v", r)
	}
	if r := rep.Results[2]; r.Status != statusSuccess || r.EventUnix != 1000 {
		t.Errorf("valid event after bad ones should still succeed: %+v", r)
	}
	if got := e.actionCount("fetch"); got != 1 {
		t.Errorf("fetch invocations=%d, want 1 (bad events must not fetch)", got)
	}
	if strings.Contains(readText(t, filepath.Join(e.outDir, "run-report.json")), "passToken") {
		t.Errorf("run-report must not contain sensitive tokens")
	}
}

// ---------- security hardening round 2: path trust, naming, lock ownership ----------

// writeTestFile creates parent directories and writes content to path.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) manifestPath(eventID string, clipStart int64) string {
	return filepath.Join(e.outDir, "manifests", manifestFilename(eventID, clipStart))
}

// rewriteManifest reads the manifest at path, applies mutate and writes it back.
func (e *testEnv) rewriteManifest(path string, mutate func(*Manifest)) {
	e.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatalf("read manifest %s: %v", path, err)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		e.t.Fatalf("parse manifest %s: %v", path, err)
	}
	mutate(&m)
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// validatorPaths returns the -file argument of every clip-validate invocation.
func (e *testEnv) validatorPaths() []string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.stateDir, "validate.log"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		e.t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var rec struct {
			File string `json:"file"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			e.t.Fatalf("parse validate.log: %v", err)
		}
		out = append(out, rec.File)
	}
	return out
}

// A manifest whose final_file is not exactly <out>/clips/<expected name> is
// untrusted: only the manifest is archived and the event is refetched. The
// target the manifest names is never read, validated, moved or modified.
func TestRunUntrustedManifestFinalFileNeverTouchesTarget(t *testing.T) {
	const victimContent = "GOOD-VICTIM-DO-NOT-TOUCH"
	ev := Event{EventID: "evt-a", Type: "peopleMotion", Unix: 1000}
	cases := []struct {
		name   string
		mutate func(t *testing.T, e *testEnv, victim string, m *Manifest)
	}{
		{
			name: "relative traversal path",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				m.FinalFile = `..\..\probe\g1\data\session.json`
			},
		},
		{
			name: "absolute path outside outDir",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				m.FinalFile = victim
			},
		},
		{
			name: "UNC path",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				m.FinalFile = `\\127.0.0.1\share\clips\session.json`
			},
		},
		{
			name: "forward slashes instead of separators",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				m.FinalFile = strings.ReplaceAll(m.FinalFile, `\`, `/`)
			},
		},
		{
			name: "expected path smuggled through dot-dot segments",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				// filepath.Clean of this is exactly the expected final path, but the
				// raw string contains "..\"; it must still be rejected.
				expectedBase := clipFilename(testDID, ev, 1000, m.SHA256)
				clipsDir := filepath.Join(e.outDir, "clips")
				m.FinalFile = filepath.Join(clipsDir, "x") + `\..\clips\` + expectedBase
			},
		},
		{
			name: "empty final_file",
			mutate: func(t *testing.T, e *testEnv, victim string, m *Manifest) {
				m.FinalFile = ""
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
			e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{ev})
			if code, _, stderr := e.runAgent(); code != 0 {
				t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
			}
			m1 := e.manifest("evt-a_950.json")
			oldFinal := m1.FinalFile
			const oldFinalContent = "GOOD-fake-mp4-start-950-attempt-1"

			victim := filepath.Join(e.base, "outside", "session.json")
			writeTestFile(t, victim, victimContent)
			vsum, vsize, err := hashFile(victim)
			if err != nil {
				t.Fatal(err)
			}
			mpath := e.manifestPath("evt-a", 950)
			e.rewriteManifest(mpath, func(m *Manifest) {
				// The manifest claims the victim's content, so an agent that trusted
				// final_file would hash+validate the victim and skip or quarantine it.
				m.SHA256 = vsum
				m.Size = vsize
				c.mutate(t, e, victim, m)
			})
			tamperedBytes := readText(t, mpath)
			validatorCallsBefore := e.validatorCalls()

			code, _, stderr := e.runAgent()
			if code != 0 {
				t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
			}
			rep := e.report()
			r := rep.Results[0]
			if r.Status != statusSuccess || r.Attempts != 1 || r.Reused {
				t.Fatalf("untrusted manifest must lead to a normal refetch success: %+v", r)
			}
			if got := e.actionCount("fetch"); got != 2 {
				t.Errorf("fetch calls=%d, want 2 (fresh fetch after archiving the untrusted manifest)", got)
			}
			// The victim was never read by the validator and never altered/moved.
			if got := readText(t, victim); got != victimContent {
				t.Errorf("victim file was modified: %q", got)
			}
			for _, p := range e.validatorPaths() {
				if p == victim || strings.HasSuffix(p, "session.json") {
					t.Errorf("validator was pointed at the untrusted target %q", p)
				}
			}
			// Exactly one validator call: the freshly fetched staging clip. The
			// untrusted target was never handed to clip-validate.
			if calls := e.validatorCalls() - validatorCallsBefore; calls != 1 {
				t.Errorf("run2 validator calls=%d, want 1 (fresh staging clip only)", calls)
			}
			// Nothing the manifest referenced was quarantined; the old (now
			// unreferenced) final of this event is left alone, too.
			if got := e.dirEntries("quarantine"); len(got) != 0 {
				t.Errorf("no clip file may be quarantined from an untrusted manifest, got %v", got)
			}
			if got := readText(t, oldFinal); got != oldFinalContent {
				t.Errorf("previously created final was moved or altered: %q", got)
			}
			if r.File == oldFinal || r.File == victim {
				t.Errorf("fresh final must be a new file: %q", r.File)
			}
			// Only the manifest was archived, byte-for-byte.
			m2 := e.manifest("evt-a_950.json")
			if m2.Supersedes == "" || !strings.Contains(m2.Supersedes, filepath.Join("quarantine", "manifests")) {
				t.Fatalf("new manifest should record the archived untrusted manifest: %q", m2.Supersedes)
			}
			if got := readText(t, m2.Supersedes); got != tamperedBytes {
				t.Errorf("archived manifest bytes differ from the quarantined manifest")
			}
			if got := e.dirEntries("clips"); len(got) != 2 {
				t.Errorf("clips=%v, want old untouched final + fresh final", got)
			}
			if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
				t.Errorf("refetched content: %q", content)
			}
			if m2.FinalFile != r.File {
				t.Errorf("new manifest final_file=%q, want %q", m2.FinalFile, r.File)
			}
		})
	}
}

// A manifest whose identity fields disagree with the current event / index clip
// is untrusted: the manifest is archived, the existing (otherwise valid) final
// file is NOT moved, and the event is refetched to a fresh final file.
func TestRunManifestIdentityMismatchArchivesOnlyButKeepsFinal(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(m *Manifest)
	}{
		{"event_id", func(m *Manifest) { m.Event.EventID = "evt-intruder" }},
		{"event unix", func(m *Manifest) { m.Event.Unix = 1001 }},
		{"event type", func(m *Manifest) { m.Event.Type = "doorbell" }},
		{"device did", func(m *Manifest) { m.Device.DID = "999999" }},
		{"clip start", func(m *Manifest) { m.Clip.Start = 951 }},
		{"clip duration", func(m *Manifest) { m.Clip.Duration = 99 }},
		{"sha256 not lowercase hex", func(m *Manifest) { m.SHA256 = "zz" + m.SHA256[2:] }},
		{"sha256 empty", func(m *Manifest) { m.SHA256 = "" }},
		{"size zero", func(m *Manifest) { m.Size = 0 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
			e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
				{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
			})
			if code, _, stderr := e.runAgent(); code != 0 {
				t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
			}
			m1 := e.manifest("evt-a_950.json")
			oldFinal := m1.FinalFile
			mpath := e.manifestPath("evt-a", 950)
			e.rewriteManifest(mpath, c.mutate)
			tamperedBytes := readText(t, mpath)

			code, _, stderr := e.runAgent()
			if code != 0 {
				t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
			}
			rep := e.report()
			r := rep.Results[0]
			if r.Status != statusSuccess || r.Attempts != 1 {
				t.Fatalf("untrusted manifest should be archived and refetched: %+v", r)
			}
			if r.File == oldFinal || r.File == "" {
				t.Errorf("fresh final must differ from the old one: %q", r.File)
			}
			if got := readText(t, oldFinal); got != "GOOD-fake-mp4-start-950-attempt-1" {
				t.Errorf("old final must not be moved or altered by an untrusted manifest: %q", got)
			}
			if got := e.dirEntries("quarantine"); len(got) != 0 {
				t.Errorf("no clip may be quarantined for an untrusted manifest, got %v", got)
			}
			if got := e.actionCount("fetch"); got != 2 {
				t.Errorf("fetch calls=%d, want 2", got)
			}
			if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
				t.Errorf("refetched content: %q", content)
			}
			m2 := e.manifest("evt-a_950.json")
			if m2.Supersedes == "" {
				t.Fatal("new manifest should record the archived old manifest")
			}
			if got := readText(t, m2.Supersedes); got != tamperedBytes {
				t.Errorf("archived manifest bytes differ from the quarantined manifest")
			}
			if m2.FinalFile != r.File {
				t.Errorf("new manifest final_file=%q, want %q", m2.FinalFile, r.File)
			}
		})
	}
}

// Pointing evt-a's manifest at evt-other's final (a real file in clips with the
// same content hash but another event's name) must archive only the manifest:
// evt-other's file stays exactly where it is and evt-other still skips.
func TestRunManifestPointingAtOtherEventsClipArchivesOnly(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		{EventID: "evt-other", Type: "peopleMotion", Unix: 1010},
	})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	rep := e.report()
	if rep.Success != 2 {
		t.Fatalf("run1 counters: %+v", rep)
	}
	fileA := rep.Results[0].File
	fileOther := rep.Results[1].File
	if fileA == fileOther || fileA == "" || fileOther == "" {
		t.Fatalf("events must own independent finals: %q vs %q", fileA, fileOther)
	}
	const originalContent = "GOOD-fake-mp4-start-950-attempt-1"

	mpathA := e.manifestPath("evt-a", 950)
	e.rewriteManifest(mpathA, func(m *Manifest) { m.FinalFile = fileOther })
	tamperedBytes := readText(t, mpathA)

	code, _, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("run2 exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep = e.report()
	ra, ro := rep.Results[0], rep.Results[1]
	if ra.Status != statusSuccess || ra.Attempts != 1 {
		t.Fatalf("evt-a should be refetched: %+v", ra)
	}
	if ra.File == fileOther || ra.File == fileA || ra.File == "" {
		t.Errorf("evt-a must land on its own fresh final: %q", ra.File)
	}
	if ro.Status != statusSkipped || ro.File != fileOther {
		t.Errorf("evt-other must stay skipped with its own file: %+v", ro)
	}
	if got := readText(t, fileOther); got != originalContent {
		t.Errorf("other event's file was altered or moved: %q", got)
	}
	if got := readText(t, fileA); got != originalContent {
		t.Errorf("old evt-a file is unknown to the tampered manifest and must not be moved: %q", got)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("no clip may be quarantined: %v", got)
	}
	if got := e.dirEntries("clips"); len(got) != 3 {
		t.Errorf("clips=%v, want old evt-a + evt-other + fresh evt-a", got)
	}
	m2 := e.manifest("evt-a_950.json")
	if got := readText(t, m2.Supersedes); got != tamperedBytes {
		t.Errorf("archived manifest must be the tampered one byte-for-byte")
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch calls=%d, want 2", got)
	}
}

// After a manifest is rejected as untrusted, refetching may produce a fresh
// clip with a new hash (new final name) or byte-identical content (same name).
// With a directory planted at the old final path:
//   - fresh content -> new name, event succeeds, the directory is untouched;
//   - identical content -> the fresh expected path is the directory; placement
//     is refused without touching it, no manifest is written and the validated
//     staging clip is kept.
func TestRunDirectoryAtFinalPathIsNotReplaced(t *testing.T) {
	setup := func(t *testing.T) (*testEnv, string, string) {
		t.Helper()
		e := newTestEnv(t)
		e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
		e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
			{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
		})
		if code, _, stderr := e.runAgent(); code != 0 {
			t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
		}
		m1 := e.manifest("evt-a_950.json")
		if err := os.Remove(m1.FinalFile); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(m1.FinalFile, 0o700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(m1.FinalFile, "marker.txt"), "KEEP")
		return e, m1.FinalFile, readText(t, e.manifestPath("evt-a", 950))
	}

	t.Run("fresh clip gets a new name", func(t *testing.T) {
		e, oldFinal, oldManifestBytes := setup(t)
		code, _, stderr := e.runAgent()
		if code != 0 {
			t.Fatalf("exit=%d, want 0. stderr=%q", code, stderr)
		}
		rep := e.report()
		r := rep.Results[0]
		if r.Status != statusSuccess || r.Attempts != 1 || r.File == oldFinal || r.File == "" {
			t.Fatalf("fresh content should land on a new final: %+v", r)
		}
		if got := readText(t, filepath.Join(oldFinal, "marker.txt")); got != "KEEP" {
			t.Errorf("directory content was touched: %q", got)
		}
		if fi, err := os.Lstat(oldFinal); err != nil || !fi.IsDir() {
			t.Errorf("directory at the old final path must stay in place: fi=%v err=%v", fi, err)
		}
		if got := e.dirEntries("quarantine"); len(got) != 0 {
			t.Errorf("no clip may be quarantined: %v", got)
		}
		m2 := e.manifest("evt-a_950.json")
		if got := readText(t, m2.Supersedes); got != oldManifestBytes {
			t.Errorf("archived manifest bytes differ from the old manifest")
		}
	})

	t.Run("identical fresh clip hits the occupied expected path", func(t *testing.T) {
		e, oldFinal, oldManifestBytes := setup(t)
		// Restart the fake's per-clip counter so the refetch returns byte-identical
		// content: the expected final name is then exactly the planted directory.
		if err := os.Remove(filepath.Join(e.stateDir, "count_950")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		code, _, stderr := e.runAgent()
		if code != 1 {
			t.Fatalf("exit=%d, want 1. stderr=%q", code, stderr)
		}
		rep := e.report()
		r := rep.Results[0]
		if r.Status != statusFailed || !strings.Contains(r.Error, "not a regular file") {
			t.Fatalf("placement onto a directory must fail safely: %+v", r)
		}
		if got := e.actionCount("fetch"); got != 2 {
			t.Errorf("fetch calls=%d, want 2", got)
		}
		if got := readText(t, filepath.Join(oldFinal, "marker.txt")); got != "KEEP" {
			t.Errorf("directory content was touched: %q", got)
		}
		if fi, err := os.Lstat(oldFinal); err != nil || !fi.IsDir() {
			t.Errorf("directory at the expected final path must stay in place: fi=%v err=%v", fi, err)
		}
		if got := e.dirEntries("manifests"); len(got) != 0 {
			t.Errorf("no manifest may be written when placement failed: %v", got)
		}
		arch := e.dirEntries(filepath.Join("quarantine", "manifests"))
		if len(arch) != 1 {
			t.Fatalf("quarantine/manifests=%v, want the archived old manifest", arch)
		}
		if got := readText(t, filepath.Join(e.outDir, "quarantine", "manifests", arch[0])); got != oldManifestBytes {
			t.Errorf("archived manifest bytes differ")
		}
		if got := e.dirEntries("quarantine"); len(got) != 0 {
			t.Errorf("no clip may be quarantined: %v", got)
		}
		if !strings.Contains(r.Error, ".staging") {
			t.Errorf("validated staging clip should be kept and reported: %q", r.Error)
		}
		staged := filepath.Join(e.outDir, ".staging", rep.RunID, "950", "attempt-1", "clip_950_ch0.mp4")
		if got := readText(t, staged); got != "GOOD-fake-mp4-start-950-attempt-1" {
			t.Errorf("staged validated clip content: %q", got)
		}
	})
}

// A symlink at the expected final path is never followed: its target is never
// validated, moved or modified, and the event refetches to a fresh final. The
// symlink itself is left in place. Skipped when the OS refuses symlink creation
// (missing privilege).
func TestRunSymlinkAtFinalPathIsNotFollowed(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	m1 := e.manifest("evt-a_950.json")
	if err := os.Remove(m1.FinalFile); err != nil {
		t.Fatal(err)
	}
	const victimContent = "GOOD-VICTIM-SYMLINK-TARGET"
	victim := filepath.Join(e.base, "outside", "victim.mp4")
	writeTestFile(t, victim, victimContent)
	if err := os.Symlink(victim, m1.FinalFile); err != nil {
		t.Skipf("symlink not available in this environment: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(m1.FinalFile) })
	oldManifestBytes := readText(t, e.manifestPath("evt-a", 950))
	validatorCallsBefore := e.validatorCalls()

	code, _, stderr := e.runAgent()
	if code != 0 {
		t.Fatalf("exit=%d, want 0. stderr=%q", code, stderr)
	}
	rep := e.report()
	r := rep.Results[0]
	if r.Status != statusSuccess || r.Attempts != 1 || r.File == m1.FinalFile || r.File == "" {
		t.Fatalf("symlink must be ignored and a fresh final fetched: %+v", r)
	}
	if got := readText(t, victim); got != victimContent {
		t.Errorf("symlink target was modified: %q", got)
	}
	for _, p := range e.validatorPaths() {
		if p == victim || strings.HasSuffix(p, "victim.mp4") {
			t.Errorf("symlink target was passed to the validator: %q", p)
		}
	}
	if calls := e.validatorCalls() - validatorCallsBefore; calls != 1 {
		t.Errorf("run2 validator calls=%d, want 1 (fresh staging clip only)", calls)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("symlink target must not be quarantined: %v", got)
	}
	if fi, err := os.Lstat(m1.FinalFile); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("symlink must stay untouched: fi=%v err=%v", fi, err)
	}
	m2 := e.manifest("evt-a_950.json")
	if got := readText(t, m2.Supersedes); got != oldManifestBytes {
		t.Errorf("archived manifest bytes differ")
	}
	if content := readText(t, r.File); content != "GOOD-fake-mp4-start-950-attempt-2" {
		t.Errorf("refetched content: %q", content)
	}
}

// <out>/clips replaced by a directory junction (reparse point) is refused before
// any index/fetch call; nothing is written through the link.
func TestRunClipsDirReparsePointIsRefused(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("directory junction test is Windows-specific")
	}
	e := newTestEnv(t)
	if err := os.MkdirAll(e.outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(e.base, "outside-clips")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.outDir, "clips")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Skipf("cannot create directory junction: %v (%s)", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", link).Run() })
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	e.writeEvents(Device{DID: testDID, Model: "m", Region: "cn"}, []Event{
		{EventID: "evt-a", Type: "peopleMotion", Unix: 1000},
	})

	code, _, stderr := e.runAgent()
	if code != 2 {
		t.Fatalf("exit=%d, want 2. stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "symlink/reparse point") {
		t.Errorf("stderr should explain the reparse-point rejection: %q", stderr)
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("agent wrote through the junction: %v", entries)
	}
	if got := e.actionCount("fetch"); got != 0 {
		t.Errorf("must not fetch when clips is a reparse point, got %d", got)
	}
	if got := e.actionCount("index"); got != 0 {
		t.Errorf("must not fetch the index when clips is a reparse point, got %d", got)
	}
	if _, err := os.Stat(e.lockPath()); !os.IsNotExist(err) {
		t.Errorf("lock must be released after a fatal exit (err=%v)", err)
	}
}

// Same event time/type/clip and byte-identical content but a different event_id
// must land on a different final file, also across runs. Final names are
// <did>_<utc>_<type>_<eventToken>_<sha16>.mp4 with the event_id token always
// present.
func TestRunSameTimeDifferentEventIDsNeverShareFinal(t *testing.T) {
	e := newTestEnv(t)
	e.writeIndex([]Clip{{Start: 950, Duration: 100, Event: true}})
	dev := Device{DID: testDID, Model: "m", Region: "cn"}
	ev1 := Event{EventID: "evt-1", Type: "peopleMotion", Unix: 1000}
	ev2 := Event{EventID: "evt-2", Type: "peopleMotion", Unix: 1000}

	// Run 1: evt-1 alone.
	e.writeEvents(dev, []Event{ev1})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run1 exit=%d stderr=%q", code, stderr)
	}
	rep1 := e.report()
	file1 := rep1.Results[0].File
	m1 := e.manifest("evt-1_950.json")
	if m1.FinalFile != file1 {
		t.Fatalf("manifest final_file=%q, want %q", m1.FinalFile, file1)
	}
	want1 := clipFilename(testDID, ev1, 1000, m1.SHA256)
	if got := filepath.Base(file1); got != want1 {
		t.Errorf("evt-1 final name = %q, want %q", got, want1)
	}

	// Reset the fake's per-clip counter so run 2 fetches byte-identical content
	// (identical sha256): the exact cross-run collision case from the audit.
	if err := os.Remove(filepath.Join(e.stateDir, "count_950")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	e.writeEvents(dev, []Event{ev2})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run2 exit=%d stderr=%q", code, stderr)
	}
	rep2 := e.report()
	file2 := rep2.Results[0].File
	m2 := e.manifest("evt-2_950.json")
	if m2.SHA256 != m1.SHA256 {
		t.Fatalf("test setup: run2 sha %q differs from run1 sha %q", m2.SHA256, m1.SHA256)
	}
	if file1 == file2 {
		t.Fatalf("different event_id with same time/type/content share a final: %q", file1)
	}
	want2 := clipFilename(testDID, ev2, 1000, m2.SHA256)
	if got := filepath.Base(file2); got != want2 {
		t.Errorf("evt-2 final name = %q, want %q", got, want2)
	}
	if want1 == want2 {
		t.Fatalf("event tokens did not differentiate the final names: %q", want1)
	}
	const content = "GOOD-fake-mp4-start-950-attempt-1"
	if got := readText(t, file1); got != content {
		t.Errorf("evt-1 final content: %q", got)
	}
	if got := readText(t, file2); got != content {
		t.Errorf("evt-2 final content: %q", got)
	}
	if got := e.dirEntries("clips"); len(got) != 2 {
		t.Errorf("clips=%v, want two independent finals", got)
	}
	if got := e.dirEntries("quarantine"); len(got) != 0 {
		t.Errorf("no quarantine expected: %v", got)
	}

	// Run 3: both events in one run; both skip against their own final.
	e.writeEvents(dev, []Event{ev1, ev2})
	if code, _, stderr := e.runAgent(); code != 0 {
		t.Fatalf("run3 exit=%d stderr=%q", code, stderr)
	}
	rep3 := e.report()
	if rep3.Skipped != 2 || rep3.Success != 0 || rep3.Failed != 0 {
		t.Fatalf("run3 should skip both events: %+v", rep3)
	}
	if rep3.Results[0].File != file1 || rep3.Results[1].File != file2 {
		t.Errorf("run3 finals: %q, %q; want %q, %q", rep3.Results[0].File, rep3.Results[1].File, file1, file2)
	}
	if got := e.actionCount("fetch"); got != 2 {
		t.Errorf("fetch calls=%d, want 2 (no fetch on the all-skipped run)", got)
	}
}

// releaseLock removes the lock only while it still carries this run's token.
func TestLockReleaseOnlyRemovesOwnLock(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, lockFileName)
	r := &runner{outAbs: dir, now: time.Now, runID: "20261229T000000Z-aaaa0001"}
	if err := r.acquireLock(); err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	b, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(b)
	for _, want := range []string{"pid=", "started_at=", "run_id=", "token="} {
		if !strings.Contains(content, want) {
			t.Errorf("lock content lacks %q: %q", want, content)
		}
	}
	tok := lockTokenFromContent(b)
	if len(tok) != 32 {
		t.Errorf("lock token = %q, want 32 hex chars", tok)
	}
	if tok == r.runID {
		t.Errorf("lock token must be independent random data, not the run_id: %q", tok)
	}

	// Another instance now owns the lock file at the same path. Releasing must
	// not delete or modify it.
	other := "pid=4242\nstarted_at=2026-12-29T00:00:00Z\nrun_id=other-run\ntoken=0123456789abcdef0123456789abcdef\n"
	if err := os.WriteFile(lockPath, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	r.releaseLock()
	if got := readText(t, lockPath); got != other {
		t.Errorf("releaseLock removed/replaced a lock owned by another token: %q", got)
	}
	r.releaseLock() // already released: must be a no-op
	if got := readText(t, lockPath); got != other {
		t.Errorf("second releaseLock changed the foreign lock: %q", got)
	}

	// A fresh instance acquires its own token and releases its own lock.
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	r2 := &runner{outAbs: dir, now: time.Now, runID: "20261229T000001Z-bbbb0002"}
	if err := r2.acquireLock(); err != nil {
		t.Fatalf("acquireLock 2: %v", err)
	}
	b2, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if t2 := lockTokenFromContent(b2); t2 == "" || t2 == tok {
		t.Errorf("lock token must be fresh per acquisition: %q vs %q", t2, tok)
	}
	r2.releaseLock()
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("own lock must be removed on release (err=%v)", err)
	}

	// Missing lock: release is a no-op and never recreates the file.
	r3 := &runner{outAbs: dir, runID: "x", lockHeld: true, lockToken: "deadbeef"}
	r3.releaseLock()
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Errorf("releaseLock must not create a missing lock (err=%v)", err)
	}
}

// moveFileNoReplace never overwrites an existing destination and refuses
// non-regular sources.
func TestMoveFileNoReplaceNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	writeTestFile(t, src, "SRC-CONTENT")
	writeTestFile(t, dst, "DST-CONTENT")
	err := moveFileNoReplace(src, dst)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto existing dst: err=%v, want os.ErrExist", err)
	}
	if got := readText(t, dst); got != "DST-CONTENT" {
		t.Errorf("existing dst was overwritten: %q", got)
	}
	if got := readText(t, src); got != "SRC-CONTENT" {
		t.Errorf("src must stay intact when the move is refused: %q", got)
	}
	dst2 := filepath.Join(dir, "dst2.bin")
	if err := moveFileNoReplace(src, dst2); err != nil {
		t.Fatalf("move to fresh dst: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("src must be gone after a successful move (err=%v)", err)
	}
	if got := readText(t, dst2); got != "SRC-CONTENT" {
		t.Errorf("moved content: %q", got)
	}
	dirSrc := filepath.Join(dir, "adir")
	if err := os.MkdirAll(dirSrc, 0o700); err != nil {
		t.Fatal(err)
	}
	dst3 := filepath.Join(dir, "dst3.bin")
	if err := moveFileNoReplace(dirSrc, dst3); err == nil {
		t.Errorf("moving a directory must be refused")
	}
	if _, err := os.Stat(dst3); !os.IsNotExist(err) {
		t.Errorf("no destination may be created for a non-regular source (err=%v)", err)
	}
}

// copyFileExclusive creates the destination with O_EXCL and never replaces it.
func TestCopyFileExclusiveNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	writeTestFile(t, src, "SRC")
	dst := filepath.Join(dir, "dst.bin")
	writeTestFile(t, dst, "KEEP")
	if err := copyFileExclusive(src, dst, 0o600); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copy onto existing dst: err=%v, want os.ErrExist", err)
	}
	if got := readText(t, dst); got != "KEEP" {
		t.Errorf("existing dst overwritten: %q", got)
	}
	dst2 := filepath.Join(dir, "new.bin")
	if err := copyFileExclusive(src, dst2, 0o600); err != nil {
		t.Fatalf("copy to fresh dst: %v", err)
	}
	if got := readText(t, dst2); got != "SRC" {
		t.Errorf("copy content: %q", got)
	}
}

// quarantineMove draws a new name and retries when the destination exists;
// any other error is returned immediately.
func TestQuarantineMoveRetriesOnCollision(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	writeTestFile(t, src, "X")
	r := &runner{outAbs: dir}
	var tried []string
	calls := 0
	r.quarantineMoveHook = func(s, d string) error {
		calls++
		tried = append(tried, filepath.Base(d))
		if calls == 1 {
			return &os.LinkError{Op: "link", Old: s, New: d, Err: os.ErrExist}
		}
		return nil
	}
	got, err := r.quarantineMove(src, filepath.Join(dir, "quarantine"), "evt_950_attempt-1_run-abc", ".mp4")
	if err != nil {
		t.Fatalf("quarantineMove: %v", err)
	}
	if calls != 2 {
		t.Fatalf("hook calls=%d, want 2 (collision then retry with a new name)", calls)
	}
	if len(tried) != 2 || tried[0] == tried[1] {
		t.Errorf("collision must be retried with a different name: %v", tried)
	}
	for _, n := range tried {
		if !strings.HasPrefix(n, "evt_950_attempt-1_run-abc-") || !strings.HasSuffix(n, ".mp4") {
			t.Errorf("bad archive name %q", n)
		}
	}
	if filepath.Base(got) != tried[1] {
		t.Errorf("returned %q, want %q", got, tried[1])
	}
	// The hook is the only mover in this unit test.
	if _, err := os.Stat(src); err != nil {
		t.Errorf("hook must be the only mover; src must still exist: %v", err)
	}
}
