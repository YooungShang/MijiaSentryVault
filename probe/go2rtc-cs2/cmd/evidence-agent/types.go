package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	statusSuccess      = "success"
	statusFailed       = "failed"
	statusFailedNoClip = "failed_no_clip"
	statusSkipped      = "skipped"
)

// Device identifies the camera the events belong to (contract: events.json device).
type Device struct {
	DID    string `json:"did"`
	Model  string `json:"model"`
	Region string `json:"region"`
}

// Event is one event from events.json. FileID is kept verbatim (string or number).
type Event struct {
	EventID string          `json:"event_id"`
	Type    string          `json:"type"`
	Unix    int64           `json:"unix"`
	Time    string          `json:"time"`
	FileID  json.RawMessage `json:"file_id,omitempty"`
}

// EventsFile is the parsed events.json.
type EventsFile struct {
	Device Device  `json:"device"`
	Events []Event `json:"events"`
}

// Clip is one SD index entry as written by sdprobe.
type Clip struct {
	Start    int64 `json:"start"`
	Duration int32 `json:"duration"`
	Event    bool  `json:"event,omitempty"`
}

func (c Clip) end() int64 { return c.Start + int64(c.Duration) }

// Video is the validator's video summary.
type Video struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Validation is the clip-validate stdout contract.
type Validation struct {
	Valid        bool     `json:"valid"`
	SHA256       string   `json:"sha256"`
	Size         int64    `json:"size"`
	DurationSec  float64  `json:"duration_sec"`
	Frames       int      `json:"frames"`
	Video        Video    `json:"video"`
	DecodeErrors int      `json:"decode_errors"`
	DTSWarnings  int      `json:"dts_warnings"`
	BoxOK        bool     `json:"box_ok"`
	Reasons      []string `json:"reasons"`
}

// Manifest is the per-event success record written to manifests/<event_id>_<clipStart>.json.
// FinalFile is an absolute path so that a manifest can be verified without guessing a base dir.
type Manifest struct {
	Device      Device          `json:"device"`
	Event       Event           `json:"event"`
	Clip        Clip            `json:"clip"`
	FinalFile   string          `json:"final_file"`
	SHA256      string          `json:"sha256"`
	Size        int64           `json:"size"`
	DurationSec float64         `json:"duration_sec"`
	Frames      int             `json:"frames"`
	Video       Video           `json:"video"`
	Validation  json.RawMessage `json:"validation"`
	Attempts    int             `json:"attempts"`
	FetchedAt   string          `json:"fetched_at"`
	RunID       string          `json:"run_id"`
	// Supersedes points at the quarantined old manifest this record replaced
	// (set only when previously damaged/missing evidence was archived first).
	Supersedes string `json:"supersedes,omitempty"`
}

// EventResult is one row of run-report.json results.
type EventResult struct {
	EventID   string `json:"event_id"`
	Type      string `json:"type"`
	EventUnix int64  `json:"event_unix"`
	ClipStart int64  `json:"clip_start"`
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	File      string `json:"file"`
	Manifest  string `json:"manifest"`
	Error     string `json:"error"`
	Reused    bool   `json:"reused,omitempty"`
}

// RunReport is written to <out>/run-report.json.
type RunReport struct {
	RunID       string        `json:"run_id"`
	StartedAt   string        `json:"started_at"`
	FinishedAt  string        `json:"finished_at"`
	Device      Device        `json:"device"`
	EventsTotal int           `json:"events_total"`
	Success     int           `json:"success"`
	Failed      int           `json:"failed"`
	Skipped     int           `json:"skipped"`
	Retries     int           `json:"retries"`
	Note        string        `json:"note,omitempty"`
	Results     []EventResult `json:"results"`
}

type rawEventsFile struct {
	Device Device          `json:"device"`
	Events json.RawMessage `json:"events"`
}

func readEventsFile(path string) (*EventsFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw rawEventsFile
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(raw.Events) == 0 {
		return nil, fmt.Errorf("%s: missing \"events\" array", path)
	}
	if strings.TrimSpace(string(raw.Events)) == "null" {
		return nil, fmt.Errorf("%s: \"events\" must be an array, got null", path)
	}
	var events []Event
	if err := json.Unmarshal(raw.Events, &events); err != nil {
		return nil, fmt.Errorf("%s: parse events array: %w", path, err)
	}
	return &EventsFile{Device: raw.Device, Events: events}, nil
}

// dedupeEvents keeps the first occurrence of every non-empty event_id.
// Events with an empty id are kept so they surface as per-event failures.
func dedupeEvents(events []Event) ([]Event, int) {
	out := make([]Event, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	dups := 0
	for _, ev := range events {
		id := strings.TrimSpace(ev.EventID)
		if id != "" {
			if _, ok := seen[id]; ok {
				dups++
				continue
			}
			seen[id] = struct{}{}
		}
		out = append(out, ev)
	}
	return out, dups
}

// eventUnix prefers the explicit unix field and falls back to parsing time.
func eventUnix(ev Event) (int64, error) {
	if ev.Unix < 0 {
		return 0, fmt.Errorf("event unix must be > 0, got %d", ev.Unix)
	}
	if ev.Unix > 0 {
		return ev.Unix, nil
	}
	t := strings.TrimSpace(ev.Time)
	if t == "" {
		return 0, errors.New("event has neither unix nor time")
	}
	withZone := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05-0700",
	}
	for _, layout := range withZone {
		if parsed, err := time.Parse(layout, t); err == nil {
			u := parsed.Unix()
			if u <= 0 {
				return 0, fmt.Errorf("event time %q resolves to non-positive unix", t)
			}
			return u, nil
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if parsed, err := time.ParseInLocation(layout, t, time.Local); err == nil {
			u := parsed.Unix()
			if u <= 0 {
				return 0, fmt.Errorf("event time %q resolves to non-positive unix", t)
			}
			return u, nil
		}
	}
	return 0, fmt.Errorf("cannot parse event time %q", t)
}

// sanitizeName reduces an arbitrary identifier to a safe filename component.
func sanitizeName(s, fallback string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if len(out) > 64 {
		out = out[:64]
	}
	out = strings.Trim(out, "._-")
	if out == "" {
		out = fallback
	}
	return out
}

func compactUTC(unix int64) string {
	return time.Unix(unix, 0).UTC().Format("20060102T150405Z")
}

// eventIDToken derives a deterministic, filename-safe token from an event_id.
//   - a non-empty sanitized id becomes "<sanitized>-<sha256(raw event_id)[:12]>"
//     so that ids which sanitize to the same string (or differ only in case on
//     a case-insensitive filesystem) still never share a file name;
//   - an id that is empty after sanitizing becomes "<sha256(raw event_id)[:12]>".
//
// The token never contains a path separator or a ".." component: sanitizeName
// replaces unsafe characters and trims leading/trailing dots, dashes and
// underscores.
func eventIDToken(eventID string) string {
	sum := sha256.Sum256([]byte(eventID))
	if safe := sanitizeName(eventID, ""); safe != "" {
		return safe + "-" + hex.EncodeToString(sum[:6])
	}
	return hex.EncodeToString(sum[:6])
}

// clipFilename is <did>_<eventTimeUTC>_<type>_<eventIDToken>_<sha256 first 16>.mp4.
// The event token is either "<sanitizedEventID>-<eventID hash12>" or, when the
// sanitized id is empty, "<eventID hash12>"; the last component is derived from
// the clip content hash.
func clipFilename(did string, ev Event, eventUnixVal int64, sha string) string {
	prefix := sha
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	return fmt.Sprintf("%s_%s_%s_%s_%s.mp4",
		sanitizeName(did, "unknown"),
		compactUTC(eventUnixVal),
		sanitizeName(ev.Type, "event"),
		eventIDToken(ev.EventID),
		prefix,
	)
}

func manifestFilename(eventID string, clipStart int64) string {
	return fmt.Sprintf("%s_%d.json", sanitizeName(eventID, "event"), clipStart)
}

// quarantineStem is the run-unique prefix of a quarantined rejected attempt.
// The runner appends a random suffix and never overwrites an existing file.
func quarantineStem(eventID string, clipStart int64, attempt int, runID string) string {
	return fmt.Sprintf("%s_%d_attempt-%d_%s", sanitizeName(eventID, "event"), clipStart, attempt, runID)
}

// filterAndSortClips drops stale/future slots and implausible durations, then sorts by start.
// Rules: start <= now+300s and 1 <= duration <= 3600.
func filterAndSortClips(clips []Clip, nowUnix int64) []Clip {
	out := make([]Clip, 0, len(clips))
	limit := nowUnix + 300
	for _, c := range clips {
		if c.Start > limit {
			continue
		}
		if c.Duration < 1 || c.Duration > 3600 {
			continue
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		if out[i].Duration != out[j].Duration {
			return out[i].Duration < out[j].Duration
		}
		return !out[i].Event && out[j].Event
	})
	return out
}

// matchClip returns the covering clip with the latest start (closest preceding clip).
// Cover means start <= eventUnix < start+duration.
func matchClip(clips []Clip, eventUnixVal int64) (Clip, bool) {
	var best Clip
	found := false
	for _, c := range clips {
		if c.Start <= eventUnixVal && eventUnixVal < c.end() {
			if !found || c.Start >= best.Start {
				best = c
				found = true
			}
		}
	}
	return best, found
}
