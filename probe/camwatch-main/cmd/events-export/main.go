package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"camwatch/internal/config"
	"camwatch/internal/domain"
	"camwatch/internal/xiaomi/api"
	"camwatch/internal/xiaomi/auth"
)

// events-export is a local probe helper: it reads the persisted camwatch
// session, asks the Mi Home cloud eventlist for one device and writes a
// compact, token-free JSON snapshot for the CS2 adapter work.
//
// Security: it never prints or writes cookies, passToken, serviceToken or
// ssecurity. Only the exported event metadata reaches stdout and -out.
const (
	defaultConfigPath = "probe/g1/camwatch-g1.yaml"
	defaultOutPath    = "probe/cs2/events.json"
	defaultHours      = 72
	defaultLimit      = 50
	// maxFetchLimit caps the automatic limit escalation below. The cloud
	// eventlist API only exposes beginTime/endTime/limit and always sorts
	// DESC; there is no cursor/offset, so the only way to see more than one
	// page is to ask for a larger limit. Because the API cannot prove a
	// complete result when the largest page is still full, fetchEvents treats
	// that case as a hard error instead of exporting a possibly truncated set.
	maxFetchLimit = 1000
	// eventZoneOffset renders every exported timestamp as +08:00 regardless
	// of the host time zone.
	eventZoneOffset = 8 * 60 * 60
)

type options struct {
	configPath string
	outPath    string
	hours      int
	limit      int
}

// exportEvent is one row of the output document. Field order and names are
// part of the CS2 contract.
type exportEvent struct {
	EventID string `json:"event_id"`
	Type    string `json:"type"`
	Unix    int64  `json:"unix"`
	Time    string `json:"time"`
	FileID  string `json:"file_id"`
}

type exportDevice struct {
	DID    string `json:"did"`
	Model  string `json:"model"`
	Region string `json:"region"`
}

type exportDoc struct {
	FetchedAt   string        `json:"fetched_at"`
	Device      exportDevice  `json:"device"`
	WindowHours int           `json:"window_hours"`
	Events      []exportEvent `json:"events"`
}

// eventLister is the subset of *api.Client used here; an interface keeps the
// escalation logic testable without the network.
type eventLister interface {
	EventList(ctx context.Context, q domain.EventQuery) ([]domain.Event, error)
}

// listerFactory builds the event lister from the validated auth provider. It
// is a parameter of runExportWith so tests can exercise the error path without
// touching the network.
type listerFactory func(*auth.Provider) eventLister

func main() {
	opts, err := parseOptions(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if err := runExport(context.Background(), opts, os.Stdout, os.Stderr, time.Now); err != nil {
		printFatalError(os.Stderr, err)
		os.Exit(1)
	}
}

func parseOptions(args []string, errOut io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("events-export", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&opts.configPath, "config", defaultConfigPath, "path to camwatch config yaml")
	fs.StringVar(&opts.outPath, "out", defaultOutPath, "path of the JSON export to write (atomically)")
	fs.IntVar(&opts.hours, "hours", defaultHours, "event window length in hours ending now")
	fs.IntVar(&opts.limit, "limit", defaultLimit, "initial eventlist page size; doubled while a page is full, and the export fails if the page is still full at the cap (the API has no cursor, so completeness cannot be guaranteed)")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "events-export: export Mi Home cloud eventlist entries for the first configured device.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() != 0 {
		return options{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	if strings.TrimSpace(opts.configPath) == "" {
		return options{}, fmt.Errorf("-config must not be empty")
	}
	if strings.TrimSpace(opts.outPath) == "" {
		return options{}, fmt.Errorf("-out must not be empty")
	}
	if opts.hours <= 0 {
		return options{}, fmt.Errorf("-hours must be > 0, got %d", opts.hours)
	}
	if opts.limit <= 0 {
		return options{}, fmt.Errorf("-limit must be > 0, got %d", opts.limit)
	}
	return opts, nil
}

func runExport(ctx context.Context, opts options, out, errOut io.Writer, nowFn func() time.Time) error {
	return runExportWith(ctx, opts, out, errOut, nowFn, func(p *auth.Provider) eventLister {
		return api.New(p)
	})
}

// runExportWith is runExport with an injectable lister. Every error it returns
// is sanitized exactly once at the boundary, so api/auth errors carrying signed
// URLs or response bodies never reach main's stderr printer verbatim.
func runExportWith(ctx context.Context, opts options, out, errOut io.Writer, nowFn func() time.Time, makeLister listerFactory) (err error) {
	defer func() {
		if err != nil {
			err = sanitizeError(err)
		}
	}()
	now := nowFn()
	begin := now.Add(-time.Duration(opts.hours) * time.Hour)
	beginMs := begin.UnixMilli()
	endMs := now.UnixMilli()
	cst := time.FixedZone("UTC+8", eventZoneOffset)

	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if len(cfg.Devices) == 0 {
		return fmt.Errorf("config: no devices configured")
	}
	d := cfg.Devices[0]
	region := strings.TrimSpace(d.Region)
	if region == "" {
		region = "cn"
	}
	dev := domain.Device{DID: strings.TrimSpace(d.DID), Model: strings.TrimSpace(d.Model), Region: region}
	if dev.DID == "" || dev.Model == "" {
		return fmt.Errorf("config: first device needs did and model")
	}

	// EnsureValid loads the persisted session bundle from disk. With a valid
	// session file it does not rewrite it; we deliberately do not call
	// Invalidate/Refresh here, so an auth failure exits non-zero instead of
	// mutating the session file.
	p := auth.NewProvider(cfg.Xiaomi.SID, cfg.Xiaomi.SessionFile, cfg.Xiaomi.Username, cfg.Xiaomi.Password, cfg.Xiaomi.UserID, cfg.Xiaomi.PassToken)
	if _, err := p.EnsureValid(ctx); err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if p.Cloud() == nil {
		return fmt.Errorf("auth: cloud not ready")
	}
	cl := makeLister(p)

	raw, err := fetchEvents(ctx, cl, dev, beginMs, endMs, opts.limit, errOut)
	if err != nil {
		return fmt.Errorf("eventlist: %w", err)
	}

	events, stats := buildEvents(raw, beginMs, endMs, cst)
	if stats.skippedNoTime > 0 {
		fmt.Fprintf(errOut, "warning: skipped %d event(s) with no usable createTime\n", stats.skippedNoTime)
	}
	if stats.outOfWindow > 0 {
		fmt.Fprintf(errOut, "warning: dropped %d event(s) outside the requested window\n", stats.outOfWindow)
	}
	if stats.synthesizedIDs > 0 {
		fmt.Fprintf(errOut, "warning: synthesized event_id from time+type for %d event(s) without fileId\n", stats.synthesizedIDs)
	}
	if len(events) == 0 {
		fmt.Fprintf(errOut, "warning: eventlist returned 0 events in the requested window\n")
	}

	doc := exportDoc{
		FetchedAt:   nowFn().In(cst).Format(time.RFC3339),
		Device:      exportDevice{DID: dev.DID, Model: dev.Model, Region: dev.Region},
		WindowHours: opts.hours,
		Events:      events,
	}
	if err := writeExportAtomic(opts.outPath, doc); err != nil {
		return fmt.Errorf("write %s: %w", opts.outPath, err)
	}

	// Human-readable summary (event metadata only; never credentials).
	fmt.Fprintf(out, "fetched_at=%s\n", doc.FetchedAt)
	fmt.Fprintf(out, "device did=%s model=%s region=%s\n", dev.DID, dev.Model, dev.Region)
	fmt.Fprintf(out, "window begin=%s end=%s hours=%d\n", begin.In(cst).Format(time.RFC3339), now.In(cst).Format(time.RFC3339), opts.hours)
	fmt.Fprintf(out, "events=%d\n", len(events))
	for i, ev := range events {
		fmt.Fprintf(out, "event[%d] event_id=%s type=%s unix=%d time=%s\n", i, ev.EventID, ev.Type, ev.Unix, ev.Time)
	}
	if len(events) > 0 {
		fmt.Fprintf(out, "first_event=%s (%s)\n", events[0].Time, events[0].EventID)
		fmt.Fprintf(out, "last_event=%s (%s)\n", events[len(events)-1].Time, events[len(events)-1].EventID)
	} else {
		fmt.Fprintf(out, "first_event=-\nlast_event=-\n")
	}
	fmt.Fprintf(out, "wrote=%s\n", opts.outPath)
	return nil
}

// fetchEvents queries the cloud eventlist for the window. The API has no
// cursor, so when a page comes back full we re-query with a larger limit
// (doubling, capped at maxFetchLimit). If the page is still full at the cap
// the export cannot be proven complete, so fetchEvents returns an error and
// the caller exits non-zero without touching -out; partial results are never
// reported as success. A genuinely empty window is reported, not retried
// with a different window.
func fetchEvents(ctx context.Context, l eventLister, dev domain.Device, beginMs, endMs int64, limit int, warn io.Writer) ([]domain.Event, error) {
	base := domain.EventQuery{
		DID:     dev.DID,
		Model:   dev.Model,
		Region:  dev.Region,
		BeginMs: beginMs,
		EndMs:   endMs,
	}
	fetchLimit := limit
	capLimit := maxFetchLimit
	if fetchLimit > capLimit {
		capLimit = fetchLimit
	}
	for {
		q := base
		q.Limit = fetchLimit
		events, err := l.EventList(ctx, q)
		if err != nil {
			return nil, err
		}
		if len(events) < fetchLimit {
			return events, nil
		}
		if fetchLimit >= capLimit {
			return nil, fmt.Errorf("eventlist returned %d event(s), filling limit %d; the API has no cursor/offset pagination, so the result cannot be guaranteed complete (narrow -hours to inspect)", len(events), fetchLimit)
		}
		next := fetchLimit * 2
		if next > capLimit {
			next = capLimit
		}
		fmt.Fprintf(warn, "eventlist returned %d event(s) (limit %d); re-querying with limit %d because the API has no offset pagination\n", len(events), fetchLimit, next)
		fetchLimit = next
	}
}

type buildStats struct {
	synthesizedIDs int
	skippedNoTime  int
	outOfWindow    int
}

// eventZone is the fixed +08:00 rendering zone used for every exported time.
var eventZone = time.FixedZone("UTC+8", eventZoneOffset)

// eventUnixMs normalizes the cloud createTime to milliseconds. The field is
// named CreateTimeMs and the cloud sends 13-digit millisecond values, so
// values >= 1e12 are milliseconds and smaller values are treated as legacy
// second-resolution timestamps and scaled up. The 1e12 boundary itself is
// milliseconds: interpreting it as seconds would place the event in the year
// 33658, which is not a valid four-digit RFC3339 year. It reports false when
// the field is unusable or cannot be rendered as RFC3339.
func eventUnixMs(ev domain.Event) (int64, bool) {
	if ev.CreateTimeMs <= 0 {
		return 0, false
	}
	ms := ev.CreateTimeMs
	if ms < 1e12 {
		ms *= 1000
	}
	if y := time.UnixMilli(ms).In(eventZone).Year(); y < 1 || y > 9999 {
		return 0, false
	}
	return ms, true
}

// buildEvents converts raw cloud events into the sorted export rows. unix and
// time are derived from the same normalized field so time is always the
// +08:00 rendering of unix.
func buildEvents(raw []domain.Event, beginMs, endMs int64, cst *time.Location) ([]exportEvent, buildStats) {
	var stats buildStats
	events := make([]exportEvent, 0, len(raw))
	for _, ev := range raw {
		ms, ok := eventUnixMs(ev)
		if !ok {
			stats.skippedNoTime++
			continue
		}
		if ms < beginMs || ms > endMs {
			stats.outOfWindow++
			continue
		}
		// Derive unix and time from the same normalized millisecond instant
		// that the window check used, so the exported unix always renders to
		// exactly the exported +08:00 time.
		unix := ms / 1000
		tstr := time.UnixMilli(ms).In(cst).Format(time.RFC3339)
		id := ev.FileID
		if id == "" {
			// No cloud file id: fall back to a deterministic time+type id and
			// report it so a consumer knows it is synthesized.
			id = tstr + "|" + ev.EventType
			stats.synthesizedIDs++
		}
		events = append(events, exportEvent{
			EventID: id,
			Type:    ev.EventType,
			Unix:    unix,
			Time:    tstr,
			FileID:  ev.FileID,
		})
	}
	sort.SliceStable(events, func(i, j int) bool {
		if events[i].Unix != events[j].Unix {
			return events[i].Unix < events[j].Unix
		}
		return events[i].EventID < events[j].EventID
	})
	return events, stats
}

// writeExportAtomic writes doc to a temp file in the destination directory,
// fsyncs it, then renames it over path so readers never see a partial JSON.
func writeExportAtomic(path string, doc exportDoc) (err error) {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create output dir: %w", err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".events-export-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	// CreateTemp already uses 0600 on Unix; set it explicitly so the final
	// file (the temp file is renamed into place) is never group/world
	// readable regardless of the umask or platform defaults.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("restrict temp file permissions: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace output: %w", err)
	}
	cleanup = false
	return nil
}
