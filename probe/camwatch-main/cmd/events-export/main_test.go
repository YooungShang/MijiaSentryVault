package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"camwatch/internal/domain"
)

func fixedNow() time.Time {
	return time.Date(2026, 12, 29, 20, 54, 16, 0, time.FixedZone("UTC+8", eventZoneOffset))
}

func TestParseOptionsDefaults(t *testing.T) {
	var buf bytes.Buffer
	opts, err := parseOptions(nil, &buf)
	if err != nil {
		t.Fatalf("parseOptions: %v", err)
	}
	if opts.configPath != defaultConfigPath || opts.outPath != defaultOutPath || opts.hours != defaultHours || opts.limit != defaultLimit {
		t.Fatalf("unexpected defaults: %+v", opts)
	}
	if opts.configPath != "probe/g1/camwatch-g1.yaml" || opts.outPath != "probe/cs2/events.json" || opts.hours != 72 || opts.limit != 50 {
		t.Fatalf("defaults drifted from the documented CLI: %+v", opts)
	}
}

func TestParseOptionsRejectsBadValues(t *testing.T) {
	for name, args := range map[string][]string{
		"hours zero":   {"-hours", "0"},
		"hours neg":    {"-hours", "-5"},
		"limit zero":   {"-limit", "0"},
		"empty out":    {"-out", ""},
		"extra arg":    {"-hours", "24", "stray"},
		"bad int":      {"-limit", "abc"},
		"empty config": {"-config", "  "},
	} {
		var buf bytes.Buffer
		if _, err := parseOptions(args, &buf); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	var buf bytes.Buffer
	if _, err := parseOptions([]string{"-h"}, &buf); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: expected flag.ErrHelp, got %v", err)
	}
}

func TestBuildEventsSortsFormatsAndFallsBack(t *testing.T) {
	cst := time.FixedZone("UTC+8", eventZoneOffset)
	begin := time.Date(2026, 12, 28, 0, 0, 0, 0, cst)
	end := time.Date(2026, 12, 29, 0, 0, 0, 0, cst)
	raw := []domain.Event{
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "b", CreateTimeMs: time.Date(2026, 12, 28, 10, 42, 21, 0, cst).UnixMilli()},
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "a", CreateTimeMs: time.Date(2026, 12, 28, 10, 0, 14, 0, cst).UnixMilli()},
		{DID: "1000000001", EventType: "Pet", FileID: "", CreateTimeMs: time.Date(2026, 12, 28, 10, 30, 0, 0, cst).UnixMilli()},
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "secs", CreateTimeMs: time.Date(2026, 12, 28, 10, 20, 0, 0, cst).Unix()},
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "late", CreateTimeMs: end.Add(time.Millisecond).UnixMilli()},
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "early", CreateTimeMs: begin.Add(-time.Millisecond).UnixMilli()},
		{DID: "1000000001", EventType: "PeopleMotion", FileID: "zero", CreateTimeMs: 0},
	}
	events, stats := buildEvents(raw, begin.UnixMilli(), end.UnixMilli(), cst)
	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d: %+v", len(events), events)
	}
	if stats.synthesizedIDs != 1 || stats.skippedNoTime != 1 || stats.outOfWindow != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	wantIDs := []string{"a", "secs", "2026-12-28T10:30:00+08:00|Pet", "b"}
	wantTimes := []string{
		"2026-12-28T10:00:14+08:00",
		"2026-12-28T10:20:00+08:00",
		"2026-12-28T10:30:00+08:00",
		"2026-12-28T10:42:21+08:00",
	}
	for i, ev := range events {
		if ev.EventID != wantIDs[i] {
			t.Errorf("event[%d] id=%q want %q", i, ev.EventID, wantIDs[i])
		}
		if ev.Time != wantTimes[i] {
			t.Errorf("event[%d] time=%q want %q", i, ev.Time, wantTimes[i])
		}
		parsed, err := time.Parse(time.RFC3339, ev.Time)
		if err != nil {
			t.Errorf("event[%d] time not RFC3339: %v", i, err)
			continue
		}
		if parsed.Unix() != ev.Unix {
			t.Errorf("event[%d] unix=%d does not match time %s (%d)", i, ev.Unix, ev.Time, parsed.Unix())
		}
		if !strings.HasSuffix(ev.Time, "+08:00") {
			t.Errorf("event[%d] time=%q is not +08:00", i, ev.Time)
		}
	}
	if events[0].FileID != "a" || events[2].FileID != "" {
		t.Errorf("file_id must stay the raw cloud value: %+v", events)
	}
	if events[0].Unix != time.Date(2026, 12, 28, 10, 0, 14, 0, cst).Unix() {
		t.Errorf("unexpected unix for first event: %d", events[0].Unix)
	}
	// Input order must not leak into output order.
	if events[0].Unix > events[1].Unix || events[1].Unix > events[2].Unix || events[2].Unix > events[3].Unix {
		t.Errorf("events not sorted ascending by unix: %+v", events)
	}
}

func TestBuildEventsEmptyIsNonNil(t *testing.T) {
	cst := time.FixedZone("UTC+8", eventZoneOffset)
	events, _ := buildEvents(nil, 0, 1, cst)
	if events == nil {
		t.Fatal("expected empty slice, got nil (JSON would be null)")
	}
	b, err := json.Marshal(exportDoc{Events: events})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"events":[]`) {
		t.Fatalf("expected events:[], got %s", b)
	}
}

// TestBuildEventsUnifiesTimeAndUnixAtBoundary locks in that unix and time are
// both derived from the single normalized millisecond instant used for the
// window check, including the value exactly at the 1e12 seconds/milliseconds
// heuristic boundary. CreateTimeMs is a millisecond field: 1e12 is
// 2001-09-09T09:46:40+08:00 and must not be read as seconds (year 33658).
func TestBuildEventsUnifiesTimeAndUnixAtBoundary(t *testing.T) {
	cst := time.FixedZone("UTC+8", eventZoneOffset)
	const boundaryMs = int64(1e12) // 1e12 interpreted as milliseconds
	raw := []domain.Event{
		{EventType: "PeopleMotion", FileID: "exact", CreateTimeMs: boundaryMs},
		{EventType: "PeopleMotion", FileID: "above", CreateTimeMs: boundaryMs + 1},
		// One below 1e12 takes the legacy seconds branch, which lands in the
		// year 33658 and has no four-digit RFC3339 rendering: it must be
		// dropped as unusable instead of emitting an invalid "time".
		{EventType: "PeopleMotion", FileID: "below", CreateTimeMs: boundaryMs - 1},
		// A normal 10-digit legacy seconds value still works.
		{EventType: "PeopleMotion", FileID: "secs", CreateTimeMs: 1_798_509_373},
		// A real 13-digit millisecond value with a sub-second component.
		{EventType: "PeopleMotion", FileID: "ms", CreateTimeMs: 1_798_509_373_987},
	}
	// The window spans from the epoch to the 2026 millisecond instant, so
	// every usable value above belongs to it.
	beginMs := int64(0)
	endMs := int64(1_798_509_373_987)
	events, stats := buildEvents(raw, beginMs, endMs, cst)
	if stats.skippedNoTime != 1 || stats.outOfWindow != 0 || stats.synthesizedIDs != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(events) != 4 {
		t.Fatalf("expected 4 events inside the window, got %d: %+v", len(events), events)
	}
	byID := make(map[string]exportEvent, len(events))
	for _, ev := range events {
		byID[ev.EventID] = ev
		parsed, err := time.Parse(time.RFC3339, ev.Time)
		if err != nil {
			t.Errorf("event %s: time %q is not RFC3339: %v", ev.EventID, ev.Time, err)
			continue
		}
		if parsed.Unix() != ev.Unix {
			t.Errorf("event %s: unix=%d does not match time %s (%d)", ev.EventID, ev.Unix, ev.Time, parsed.Unix())
		}
		if !strings.HasSuffix(ev.Time, "+08:00") {
			t.Errorf("event %s: time=%q is not +08:00", ev.EventID, ev.Time)
		}
	}
	if ev, ok := byID["exact"]; !ok {
		t.Error("boundary event at CreateTimeMs==1e12 was dropped from a window that covers 1e12 ms")
	} else {
		if ev.Unix != 1e9 {
			t.Errorf("boundary event unix=%d want 1e9 (milliseconds interpretation)", ev.Unix)
		}
		wantTime := time.UnixMilli(boundaryMs).In(cst).Format(time.RFC3339)
		if ev.Time != wantTime {
			t.Errorf("boundary event time=%q want %q", ev.Time, wantTime)
		}
		if ev.Time != "2001-09-09T09:46:40+08:00" {
			t.Errorf("boundary event time=%q want 2001-09-09T09:46:40+08:00", ev.Time)
		}
	}
	if ev, ok := byID["ms"]; !ok {
		t.Error("millisecond event missing")
	} else if ev.Unix != 1_798_509_373 || ev.Time != "2026-12-29T09:56:13+08:00" {
		t.Errorf("millisecond event unix=%d time=%q, want 1798509373 / 2026-12-29T09:56:13+08:00", ev.Unix, ev.Time)
	}
	if ev, ok := byID["secs"]; !ok {
		t.Error("legacy seconds event missing")
	} else if ev.Unix != 1_798_509_373 || ev.Time != "2026-12-29T09:56:13+08:00" {
		t.Errorf("seconds event unix=%d time=%q, want 1798509373 / 2026-12-29T09:56:13+08:00", ev.Unix, ev.Time)
	}
	if _, ok := byID["below"]; ok {
		t.Error("below-boundary value with a non-RFC3339 year must not be exported")
	}
	// Sorting must be ascending by the unified unix.
	for i := 1; i < len(events); i++ {
		if events[i-1].Unix > events[i].Unix {
			t.Errorf("events not sorted ascending by unix: %+v", events)
		}
	}
}

type fakeLister struct {
	total    int
	requests []int
	err      error
}

func (f *fakeLister) EventList(_ context.Context, q domain.EventQuery) ([]domain.Event, error) {
	f.requests = append(f.requests, q.Limit)
	if f.err != nil {
		return nil, f.err
	}
	n := q.Limit
	if n > f.total {
		n = f.total
	}
	out := make([]domain.Event, 0, n)
	base := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < n; i++ {
		out = append(out, domain.Event{FileID: "f", EventType: "PeopleMotion", CreateTimeMs: base + int64(i)*1000})
	}
	return out, nil
}

func TestFetchEventsEscalatesWhilePagesAreFull(t *testing.T) {
	l := &fakeLister{total: 7}
	var buf bytes.Buffer
	evs, err := fetchEvents(context.Background(), l, domain.Device{DID: "did", Model: "m", Region: "cn"}, 0, 1, 3, &buf)
	if err != nil {
		t.Fatalf("fetchEvents: %v", err)
	}
	if len(evs) != 7 {
		t.Fatalf("expected all 7 events, got %d", len(evs))
	}
	want := []int{3, 6, 12}
	if len(l.requests) != len(want) {
		t.Fatalf("requests=%v want %v", l.requests, want)
	}
	for i := range want {
		if l.requests[i] != want[i] {
			t.Fatalf("requests=%v want %v", l.requests, want)
		}
	}
	if !strings.Contains(buf.String(), "no offset pagination") {
		t.Errorf("expected escalation warning, got %q", buf.String())
	}
	if strings.Contains(buf.String(), "may be truncated") {
		t.Errorf("unexpected truncation warning for a complete export: %q", buf.String())
	}
}

func TestFetchEventsStopsAtLimitCap(t *testing.T) {
	l := &fakeLister{total: 100000}
	var buf bytes.Buffer
	evs, err := fetchEvents(context.Background(), l, domain.Device{DID: "did", Model: "m", Region: "cn"}, 0, 1, 999, &buf)
	if err == nil {
		t.Fatalf("expected a truncation error once the page is still full at the cap, got %d event(s) and no error", len(evs))
	}
	if evs != nil {
		t.Errorf("truncated result must not be returned alongside the error: %d event(s)", len(evs))
	}
	for _, want := range []string{"cannot be guaranteed complete", "no cursor"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should explain the completeness limit (want %q)", err.Error(), want)
		}
	}
	if len(l.requests) != 2 || l.requests[0] != 999 || l.requests[1] != maxFetchLimit {
		t.Fatalf("requests=%v want [999 %d]", l.requests, maxFetchLimit)
	}
	if strings.Contains(buf.String(), "may be truncated") {
		t.Errorf("legacy soft-truncation warning must be gone: %q", buf.String())
	}
}

func TestFetchEventsFullDefaultPageFails(t *testing.T) {
	// Exactly defaultLimit events is indistinguishable from a truncated page
	// for a cursor-less API, so it must fail rather than look complete.
	l := &fakeLister{total: 100000}
	var buf bytes.Buffer
	evs, err := fetchEvents(context.Background(), l, domain.Device{DID: "did", Model: "m", Region: "cn"}, 0, 1, defaultLimit, &buf)
	if err == nil || evs != nil {
		t.Fatalf("expected error for a full default page, got evs=%d err=%v", len(evs), err)
	}
	want := []int{50, 100, 200, 400, 800, maxFetchLimit}
	if len(l.requests) != len(want) {
		t.Fatalf("requests=%v want %v (escalate until the cap, then fail)", l.requests, want)
	}
	for i := range want {
		if l.requests[i] != want[i] {
			t.Fatalf("requests=%v want %v", l.requests, want)
		}
	}
}

func TestFetchEventsLimitAboveCapFailsOnFullPage(t *testing.T) {
	l := &fakeLister{total: 100000}
	var buf bytes.Buffer
	evs, err := fetchEvents(context.Background(), l, domain.Device{DID: "did", Model: "m", Region: "cn"}, 0, 1, maxFetchLimit+500, &buf)
	if err == nil || evs != nil {
		t.Fatalf("expected error for a full page above the cap, got evs=%d err=%v", len(evs), err)
	}
	if len(l.requests) != 1 || l.requests[0] != maxFetchLimit+500 {
		t.Fatalf("requests=%v want [%d] (no unbounded escalation)", l.requests, maxFetchLimit+500)
	}
}

func TestFetchEventsEscalatesToCapThenFails(t *testing.T) {
	l := &fakeLister{total: 100000}
	var buf bytes.Buffer
	evs, err := fetchEvents(context.Background(), l, domain.Device{DID: "did", Model: "m", Region: "cn"}, 0, 1, 51, &buf)
	if err == nil || evs != nil {
		t.Fatalf("expected error after the cap is reached, got evs=%d err=%v", len(evs), err)
	}
	// 51 -> 102 -> 204 -> 408 -> 816 -> 1000 (last page full, cap hit).
	want := []int{51, 102, 204, 408, 816, maxFetchLimit}
	if len(l.requests) != len(want) {
		t.Fatalf("requests=%v want %v", l.requests, want)
	}
	for i := range want {
		if l.requests[i] != want[i] {
			t.Fatalf("requests=%v want %v", l.requests, want)
		}
	}
}

func TestFetchEventsPropagatesError(t *testing.T) {
	l := &fakeLister{err: errors.New("boom")}
	var buf bytes.Buffer
	if _, err := fetchEvents(context.Background(), l, domain.Device{DID: "d", Model: "m", Region: "cn"}, 0, 1, 50, &buf); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected propagated error, got %v", err)
	}
}

func TestWriteExportAtomicReplacesAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "events.json")
	first := exportDoc{
		FetchedAt:   "2026-12-29T20:54:16+08:00",
		Device:      exportDevice{DID: "1000000001", Model: "xiaomi.camera.093ac1", Region: "cn"},
		WindowHours: 72,
		Events: []exportEvent{
			{EventID: "600000000000000001", Type: "PeopleMotion", Unix: 1798423214, Time: "2026-12-28T10:00:14+08:00", FileID: "600000000000000001"},
		},
	}
	if err := writeExportAtomic(path, first); err != nil {
		t.Fatalf("first write: %v", err)
	}
	second := first
	second.Events = append(second.Events, exportEvent{EventID: "600000000000000002", Type: "PeopleMotion", Unix: 1798425741, Time: "2026-12-28T10:42:21+08:00", FileID: "600000000000000002"})
	if err := writeExportAtomic(path, second); err != nil {
		t.Fatalf("second write: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		t.Errorf("output should end with a newline")
	}
	var got exportDoc
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if got.FetchedAt != second.FetchedAt || got.WindowHours != 72 || got.Device.DID != "1000000001" || len(got.Events) != 2 {
		t.Errorf("unexpected round-trip doc: %+v", got)
	}
	for _, key := range []string{`"fetched_at"`, `"window_hours"`, `"event_id"`, `"type"`, `"unix"`, `"time"`, `"file_id"`, `"did"`, `"model"`, `"region"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("output missing key %s", key)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".events-export-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind: %v", leftovers)
	}
}

func TestWriteExportAtomicPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.json")
	doc := exportDoc{Events: []exportEvent{}}
	if err := writeExportAtomic(path, doc); err != nil {
		t.Fatalf("writeExportAtomic: %v", err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".events-export-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind after successful rename: %v", leftovers)
	}
	if runtime.GOOS == "windows" {
		// os.Chmod on Windows only toggles the read-only bit; 0600 is enforced
		// on Unix only.
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("output permissions = %o, want 600", perm)
	}
}

func TestWriteExportAtomicFailureCleansTemp(t *testing.T) {
	dir := t.TempDir()
	// A directory at the destination path makes the final rename fail after
	// the temp file has been written.
	path := filepath.Join(dir, "events.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("mkdir destination: %v", err)
	}
	if err := writeExportAtomic(path, exportDoc{Events: []exportEvent{}}); err == nil {
		t.Fatal("expected the rename over a directory to fail")
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".events-export-*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temp files left behind after failure: %v", leftovers)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat destination: %v", err)
	}
	if !info.IsDir() {
		t.Error("failed write must leave the existing destination untouched")
	}
}

func TestRunExportBadConfigDoesNotWriteOutput(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "events.json")
	opts := options{configPath: filepath.Join(dir, "missing.yaml"), outPath: outPath, hours: 72, limit: 50}
	var out, errOut bytes.Buffer
	err := runExport(context.Background(), opts, &out, &errOut, fixedNow)
	if err == nil || !strings.Contains(err.Error(), "config:") {
		t.Fatalf("expected config error, got %v", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Errorf("output must not be created on failure (stat err=%v)", statErr)
	}
}
