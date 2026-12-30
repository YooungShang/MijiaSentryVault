package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const lockFileName = ".evidence-agent.lock"

type runner struct {
	cfg              config
	outAbs           string
	now              func() time.Time
	retries          int
	runID            string
	did              string
	lockHeld         bool
	lockToken        string
	outcomes         map[int64]*fetchOutcome
	finalOwners      map[string]string
	claimedManifests map[string]string
	stagingKeep      map[string]bool
	// quarantineMoveHook is nil in production; tests inject a failing mover to
	// exercise the "quarantine failed, evidence must be preserved" paths.
	quarantineMoveHook func(src, dst string) error
}

// downloadedClip is a validated clip that is still in staging for this run.
// Every event that maps to the same clipStart copies its own independent final
// file out of stagedPath, so no two manifests ever share a mutable final file.
type downloadedClip struct {
	stagedPath    string
	stagedDir     string
	sha           string
	size          int64
	val           Validation
	validationRaw json.RawMessage
	attempts      int
	fetchedAt     string
}

// fetchOutcome is the single fetch+validate+retry result for one clipStart in
// this run. It is reused by every event covering that clip.
type fetchOutcome struct {
	clip     *downloadedClip
	attempts int
	err      error
}

type evidenceCheck struct {
	skipped    bool
	finalFile  string
	supersedes string // quarantined old manifest, if any
}

type toolResult struct {
	exitCode int
}

func newRunner(cfg config) (*runner, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	outAbs, err := filepath.Abs(cfg.outDir)
	if err != nil {
		return nil, fmt.Errorf("resolve -out: %w", err)
	}
	// final_file trust is rooted at <out>/clips; a UNC or device path cannot be
	// verified as a local directory tree, so it is refused up front.
	if strings.HasPrefix(outAbs, `\\`) {
		return nil, fmt.Errorf("-out must be a local directory path, got a UNC/device path")
	}
	for _, tool := range []struct{ name, path string }{
		{"sdprobe", cfg.sdprobe},
		{"clip-validate", cfg.validate},
	} {
		fi, err := os.Stat(tool.path)
		if err != nil {
			return nil, fmt.Errorf("%s binary %q: %w", tool.name, tool.path, err)
		}
		if fi.IsDir() {
			return nil, fmt.Errorf("%s binary %q is a directory", tool.name, tool.path)
		}
	}
	return &runner{
		cfg:              cfg,
		outAbs:           outAbs,
		now:              time.Now,
		outcomes:         make(map[int64]*fetchOutcome),
		finalOwners:      make(map[string]string),
		claimedManifests: make(map[string]string),
		stagingKeep:      make(map[string]bool),
	}, nil
}

func fatal(w io.Writer, where string, err error) {
	fmt.Fprintf(w, "evidence-agent: %s: %v\n", where, err)
}

func (r *runner) quarantineDir() string {
	return filepath.Join(r.outAbs, "quarantine")
}

func (r *runner) manifestArchiveDir() string {
	return filepath.Join(r.outAbs, "quarantine", "manifests")
}

func (r *runner) lockPath() string {
	return filepath.Join(r.outAbs, lockFileName)
}

func (r *runner) run(stdout, stderr io.Writer) int {
	started := r.now().UTC()

	if err := os.MkdirAll(r.outAbs, 0o700); err != nil {
		fatal(stderr, "prepare output", err)
		return 2
	}
	runID, err := r.newRunID()
	if err != nil {
		fatal(stderr, "run id", err)
		return 2
	}
	r.runID = runID
	// The exclusive lock is taken before anything can call sdprobe or touch evidence.
	if err := r.acquireLock(); err != nil {
		fatal(stderr, "lock", err)
		return 2
	}
	defer r.releaseLock()
	defer r.cleanupStaging()

	eventsFile, err := readEventsFile(r.cfg.eventsPath)
	if err != nil {
		fatal(stderr, "events", err)
		return 2
	}
	events, dups := dedupeEvents(eventsFile.Events)
	r.did = strings.TrimSpace(eventsFile.Device.DID)

	for _, sub := range []string{
		"clips", "manifests", "quarantine",
		filepath.Join("quarantine", "manifests"),
		".staging", "reports", "runs",
	} {
		if err := os.MkdirAll(filepath.Join(r.outAbs, sub), 0o700); err != nil {
			fatal(stderr, "prepare output", err)
			return 2
		}
	}
	// Refuse to run against output directories that are symlinks / reparse
	// points: writing "inside <out>" would otherwise land somewhere else.
	if err := r.ensureOutputDirsTrusted(); err != nil {
		fatal(stderr, "prepare output", err)
		return 2
	}

	report := &RunReport{
		RunID:       r.runID,
		StartedAt:   started.Format(time.RFC3339),
		Device:      eventsFile.Device,
		EventsTotal: len(events),
		Results:     make([]EventResult, 0, len(events)),
	}

	// Empty event window: do not touch the SD index or sdprobe at all, just
	// record the run and exit 0.
	if len(events) == 0 {
		report.Note = "no events to process; SD index was not fetched and sdprobe was not called"
		report.FinishedAt = r.now().UTC().Format(time.RFC3339)
		reportPath, werr := r.writeReport(report)
		if werr != nil {
			fatal(stderr, "write run report", werr)
			return 2
		}
		fmt.Fprintf(stdout, "evidence-agent: events_total=0 success=0 failed=0 skipped=0 retries=0 deduped=%d run_id=%s\n", dups, r.runID)
		fmt.Fprintf(stdout, "evidence-agent: out=%s report=%s\n", r.outAbs, reportPath)
		return 0
	}

	if r.did == "" {
		fatal(stderr, "events", errors.New("device.did must not be empty"))
		return 2
	}

	if err := r.fetchIndex(stderr); err != nil {
		fatal(stderr, "index", err)
		return 2
	}
	rawClips, err := r.readRawIndex()
	if err != nil {
		fatal(stderr, "index", err)
		return 2
	}
	clips := filterAndSortClips(rawClips, r.now().Unix())

	for _, ev := range events {
		res := r.handleEvent(eventsFile.Device, ev, clips)
		report.Results = append(report.Results, res)
		switch res.Status {
		case statusSuccess:
			report.Success++
		case statusSkipped:
			report.Skipped++
		default:
			report.Failed++
		}
	}
	report.Retries = r.retries
	report.FinishedAt = r.now().UTC().Format(time.RFC3339)

	reportPath, werr := r.writeReport(report)
	if werr != nil {
		fatal(stderr, "write run report", werr)
		return 2
	}

	fmt.Fprintf(stdout, "evidence-agent: events_total=%d success=%d failed=%d skipped=%d retries=%d deduped=%d run_id=%s\n",
		report.EventsTotal, report.Success, report.Failed, report.Skipped, report.Retries, dups, r.runID)
	fmt.Fprintf(stdout, "evidence-agent: out=%s report=%s\n", r.outAbs, reportPath)
	if report.Failed > 0 {
		return 1
	}
	return 0
}

// handleEvent resolves one event to an independent final clip + manifest.
// It never returns success/skipped unless a validated final file and its
// manifest exist. Events covering the same clipStart share one fetch group.
func (r *runner) handleEvent(dev Device, ev Event, clips []Clip) EventResult {
	res := EventResult{EventID: ev.EventID, Type: ev.Type}
	if strings.TrimSpace(ev.EventID) == "" {
		res.Status = statusFailed
		res.Error = "event_id is missing"
		return res
	}
	if strings.TrimSpace(ev.Type) == "" {
		res.Status = statusFailed
		res.Error = "event type is missing"
		return res
	}
	unixVal, err := eventUnix(ev)
	if err != nil {
		res.Status = statusFailed
		res.Error = err.Error()
		return res
	}
	res.EventUnix = unixVal

	clip, ok := matchClip(clips, unixVal)
	if !ok {
		res.Status = statusFailedNoClip
		res.Error = fmt.Sprintf("no usable index clip covers event time %d", unixVal)
		return res
	}
	res.ClipStart = clip.Start

	mpath := filepath.Join(r.outAbs, "manifests", manifestFilename(ev.EventID, clip.Start))
	claimKey := strings.ToLower(mpath)
	if owner, taken := r.claimedManifests[claimKey]; taken && owner != ev.EventID {
		res.Status = statusFailed
		res.Error = fmt.Sprintf("manifest path collision: %s is already claimed in this run by event %q", filepath.Base(mpath), owner)
		return res
	}
	r.claimedManifests[claimKey] = ev.EventID

	// Verify existing evidence (manifest trust + hash + validator). Only a fully
	// valid, trusted pair is skipped; an untrusted manifest is archived on its own
	// and refetched; damaged evidence at this event's own expected path is
	// quarantined intact and then refetched.
	check, err := r.checkExisting(dev, ev, clip, unixVal, mpath)
	if err != nil {
		res.Status = statusFailed
		res.Error = err.Error()
		return res
	}
	if check.skipped {
		res.Status = statusSkipped
		res.File = check.finalFile
		res.Manifest = mpath
		return res
	}

	outcome, fresh := r.groupFetch(dev, ev, clip)
	if outcome.err != nil {
		// Every event covering a failed clip shares the same error and attempts.
		res.Attempts = outcome.attempts
		res.Status = statusFailed
		res.Error = outcome.err.Error()
		return res
	}
	if fresh {
		res.Attempts = outcome.attempts
	} else {
		res.Reused = true
	}

	d := outcome.clip
	finalPath, ferr := r.claimFinalPath(dev, ev, unixVal, d.sha)
	if ferr != nil {
		res.Status = statusFailed
		res.Error = ferr.Error()
		return res
	}
	if err := r.placeFinal(d, finalPath, ev.EventID, clip.Start); err != nil {
		// The validated clip is still only in staging: keep it there instead of
		// letting cleanup delete it, and record where it lives.
		if d.stagedDir != "" {
			r.stagingKeep[d.stagedDir] = true
		}
		res.Status = statusFailed
		res.Error = fmt.Sprintf("%v; validated staging clip kept at %s", err, d.stagedPath)
		return res
	}
	m := buildManifest(dev, ev, unixVal, clip, d, finalPath, r.runID, check.supersedes)
	if err := r.writeManifest(mpath, m, ev, clip.Start); err != nil {
		res.Status = statusFailed
		res.Error = err.Error()
		return res
	}
	res.Status = statusSuccess
	res.File = finalPath
	res.Manifest = mpath
	return res
}

// groupFetch returns the fetch outcome for clip.Start, fetching at most once per
// run. fresh reports whether this call actually ran the fetch group.
func (r *runner) groupFetch(dev Device, ev Event, clip Clip) (*fetchOutcome, bool) {
	if o, ok := r.outcomes[clip.Start]; ok {
		return o, false
	}
	d, attempts, err := r.fetchWithRetries(ev, clip)
	if attempts > 1 {
		r.retries += attempts - 1
	}
	o := &fetchOutcome{clip: d, attempts: attempts, err: err}
	r.outcomes[clip.Start] = o
	return o, true
}

// checkExisting inspects manifests/<event>_<clip>.json for this event.
//   - absent manifest: nothing to do, fetch normally.
//   - valid manifest + expected final file + matching hash/size + validator
//     accepts: skipped.
//   - untrusted manifest (bad JSON, wrong event/clip identity, missing/sha
//     fields, final_file outside <out>/clips/<expected name>, symlink/reparse
//     point, missing target): ONLY the manifest is archived and the event is
//     refetched. Nothing the manifest points at is opened, hashed, validated,
//     moved or deleted.
//   - trusted, expected final file that fails hash/size or validation:
//     quarantined intact (never deleted, never overwritten in place) together
//     with its manifest; on quarantine failure an error is returned and the
//     event fails without refetching.
func (r *runner) checkExisting(dev Device, ev Event, clip Clip, unixVal int64, mpath string) (evidenceCheck, error) {
	var st evidenceCheck
	mfi, err := os.Lstat(mpath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, fmt.Errorf("stat existing manifest %s: %w", filepath.Base(mpath), err)
	}
	if mfi.Mode()&os.ModeSymlink != 0 || !mfi.Mode().IsRegular() {
		return st, fmt.Errorf("existing manifest %s is not a regular file (symlink/reparse point/directory); refusing to follow it", filepath.Base(mpath))
	}
	b, readErr := os.ReadFile(mpath)
	if readErr != nil {
		return st, fmt.Errorf("read existing manifest %s: %w", filepath.Base(mpath), readErr)
	}

	// archiveOnly retires just the manifest record. It is the only action taken
	// for a manifest that cannot be trusted to name our own final file.
	archiveOnly := func(why string) (evidenceCheck, error) {
		archived, aerr := r.archiveManifest(mpath, ev.EventID, clip.Start)
		if aerr != nil {
			return st, fmt.Errorf("existing manifest %s is not acceptable (%s) and could not be quarantined: %v", filepath.Base(mpath), why, aerr)
		}
		st.supersedes = archived
		return st, nil
	}

	var existing Manifest
	if jerr := json.Unmarshal(b, &existing); jerr != nil {
		return archiveOnly("not valid JSON")
	}
	// The manifest must describe exactly this event, its resolved UTC time and
	// the index clip matched for it in this run.
	if existing.Event.EventID != ev.EventID ||
		existing.Event.Unix != unixVal ||
		existing.Event.Type != ev.Type ||
		existing.Device.DID != dev.DID ||
		existing.Clip.Start != clip.Start ||
		existing.Clip.Duration != clip.Duration {
		return archiveOnly("event/clip/device identity does not match this event and index clip")
	}
	if !isLowerSHA256Hex(existing.SHA256) || existing.Size <= 0 {
		return archiveOnly("manifest lacks a verifiable sha256/size")
	}
	// The only final file this event may ever accept is the deterministic
	// <out>/clips/<did>_<utc>_<type>_<eventToken>_<sha16>.mp4 naming derived
	// from the current event and the manifest's own content hash.
	expected := expectedFinalPath(r.outAbs, dev, ev, unixVal, existing.SHA256)
	if !isSafeFinalFilePath(existing.FinalFile) || !samePathStrict(existing.FinalFile, expected) {
		return archiveOnly("final_file is not the expected <out>/clips/<name> path for this event")
	}
	if terr := r.verifyFinalPathTrust(expected); terr != nil {
		if errors.Is(terr, os.ErrNotExist) {
			return archiveOnly("final file is missing")
		}
		return archiveOnly(terr.Error())
	}

	sum, size, herr := hashFile(expected)
	ok := herr == nil && sum == existing.SHA256 && size == existing.Size
	var invalidWhy string
	if !ok {
		if herr != nil {
			invalidWhy = fmt.Sprintf("recompute sha256: %v", herr)
		} else {
			invalidWhy = fmt.Sprintf("sha256/size mismatch (manifest sha256=%s size=%d, recomputed sha256=%s size=%d)",
				existing.SHA256, existing.Size, sum, size)
		}
	}
	if ok {
		val, _, verr := r.validateFile(expected)
		switch {
		case verr != nil:
			ok = false
			invalidWhy = "clip-validate: " + verr.Error()
		case !val.Valid:
			ok = false
			invalidWhy = "clip-validate reported valid=false"
		case val.SHA256 != "" && !strings.EqualFold(val.SHA256, sum):
			ok = false
			invalidWhy = "clip-validate sha256 disagrees with the recomputed hash"
		case val.Size != size:
			ok = false
			invalidWhy = fmt.Sprintf("clip-validate size %d disagrees with the recomputed size %d", val.Size, size)
		}
	}
	if ok {
		st.skipped = true
		st.finalFile = expected
		return st, nil
	}
	archived, rerr := r.retireOldEvidence(ev, clip.Start, mpath, expected)
	if rerr != nil {
		return st, fmt.Errorf("existing evidence is not acceptable (%s) and could not be quarantined: %v", invalidWhy, rerr)
	}
	st.supersedes = archived
	return st, nil
}

// retireOldEvidence moves the old final file and its manifest into quarantine
// without overwriting anything. If any move fails the error is returned; the
// pieces already moved stay in quarantine and the rest stay at their origin.
func (r *runner) retireOldEvidence(ev Event, clipStart int64, mpath, finalPath string) (string, error) {
	if finalPath != "" {
		if fi, err := os.Lstat(finalPath); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
				return "", fmt.Errorf("old final file %s is not a regular file; refusing to move it", filepath.Base(finalPath))
			}
			stem := fmt.Sprintf("%s_%d_old-%s", sanitizeName(ev.EventID, "event"), clipStart, r.runID)
			if _, qerr := r.quarantineMove(finalPath, r.quarantineDir(), stem, ".mp4"); qerr != nil {
				return "", fmt.Errorf("quarantine old final file %s: %w", filepath.Base(finalPath), qerr)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat old final file %s: %w", filepath.Base(finalPath), err)
		}
	}
	archived, qerr := r.archiveManifest(mpath, ev.EventID, clipStart)
	if qerr != nil {
		return "", fmt.Errorf("quarantine old manifest %s: %w", filepath.Base(mpath), qerr)
	}
	return archived, nil
}

// archiveManifest moves an existing manifest into quarantine/manifests under a
// run-unique, collision-safe name (run_id already carries a UTC timestamp and
// random bytes; quarantineMove adds another random suffix and never replaces an
// existing file).
func (r *runner) archiveManifest(mpath, eventID string, clipStart int64) (string, error) {
	if _, err := os.Lstat(mpath); err != nil {
		return "", err
	}
	stem := fmt.Sprintf("%s_%d_%s", sanitizeName(eventID, "event"), clipStart, r.runID)
	return r.quarantineMove(mpath, r.manifestArchiveDir(), stem, ".json")
}

// writeManifest archives any manifest already sitting at mpath before writing,
// so an old (not-yet-accepted) manifest can never be silently overwritten.
func (r *runner) writeManifest(mpath string, m *Manifest, ev Event, clipStart int64) error {
	if _, err := os.Stat(mpath); err == nil {
		archived, aerr := r.archiveManifest(mpath, ev.EventID, clipStart)
		if aerr != nil {
			return fmt.Errorf("existing manifest %s could not be archived before rewrite: %w", filepath.Base(mpath), aerr)
		}
		if m.Supersedes == "" {
			m.Supersedes = archived
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat manifest target %s: %w", filepath.Base(mpath), err)
	}
	if err := writeJSONAtomic(mpath, m); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	return nil
}

// expectedFinalPath is the one and only final file path an event may own:
// <out>/clips/<did>_<eventTimeUTC>_<type>_<eventToken>_<sha16>.mp4.
func expectedFinalPath(outAbs string, dev Device, ev Event, unixVal int64, sha string) string {
	return filepath.Join(outAbs, "clips", clipFilename(dev.DID, ev, unixVal, sha))
}

// claimFinalPath returns the deterministic final path for this event and records
// in-run ownership. Two different events may never share a final file; a
// collision (only possible through a hash collision) fails the event instead.
func (r *runner) claimFinalPath(dev Device, ev Event, unixVal int64, sha string) (string, error) {
	path := expectedFinalPath(r.outAbs, dev, ev, unixVal, sha)
	key := strings.ToLower(path)
	if owner, taken := r.finalOwners[key]; taken && owner != ev.EventID {
		return "", fmt.Errorf("final path collision: %s is already claimed in this run by event %q", filepath.Base(path), owner)
	}
	r.finalOwners[key] = ev.EventID
	return path, nil
}

// placeFinal copies the validated staged clip to this event's own final path.
// An identical existing regular file is reused; a different existing regular
// file is moved to quarantine first (never overwritten). A symlink / reparse
// point / directory at the target, or an untrusted clips directory, is never
// followed or replaced: the event fails and the validated staging clip is kept.
func (r *runner) placeFinal(d *downloadedClip, dst, eventID string, clipStart int64) error {
	if err := r.ensureOutputDirsTrusted(); err != nil {
		return err
	}
	if fi, err := os.Lstat(dst); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return fmt.Errorf("final path %s exists but is not a regular file (symlink/reparse point/directory); refusing to replace it", filepath.Base(dst))
		}
		if sum, sz, herr := hashFile(dst); herr == nil && sum == d.sha && sz == d.size {
			return nil
		}
		stem := fmt.Sprintf("%s_%d_old-%s", sanitizeName(eventID, "event"), clipStart, r.runID)
		if _, qerr := r.quarantineMove(dst, r.quarantineDir(), stem, ".mp4"); qerr != nil {
			return fmt.Errorf("existing final file %s differs from the validated clip and could not be quarantined: %w", filepath.Base(dst), qerr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lstat final path %s: %w", filepath.Base(dst), err)
	}
	if err := copyFileAtomic(d.stagedPath, dst, 0o600); err != nil {
		return fmt.Errorf("write final clip %s: %w", filepath.Base(dst), err)
	}
	return nil
}

func buildManifest(dev Device, ev Event, unixVal int64, clip Clip, d *downloadedClip, finalPath, runID, supersedes string) *Manifest {
	me := ev
	me.Unix = unixVal
	return &Manifest{
		Device:      dev,
		Event:       me,
		Clip:        clip,
		FinalFile:   finalPath,
		SHA256:      d.sha,
		Size:        d.size,
		DurationSec: d.val.DurationSec,
		Frames:      d.val.Frames,
		Video:       d.val.Video,
		Validation:  d.validationRaw,
		Attempts:    d.attempts,
		FetchedAt:   d.fetchedAt,
		RunID:       runID,
		Supersedes:  supersedes,
	}
}

// fetchWithRetries downloads and validates one clip (one fetch group), up to
// cfg.maxRetries attempts in total. Every attempt uses a fresh, run-unique
// staging dir: <out>/.staging/<run_id>/<clipStart>/attempt-N.
func (r *runner) fetchWithRetries(ev Event, clip Clip) (*downloadedClip, int, error) {
	// attemptErrs keeps one entry per failed attempt so the final error explains every try.
	var attemptErrs []string
	attempts := 0
	for i := 1; i <= r.cfg.maxRetries; i++ {
		// Short backoff between attempts only; the attempt count is still exactly
		// maxRetries (the first attempt never sleeps).
		if i > 1 {
			retrySleep(retryDelay(fetchRetryBaseWait, i-1))
		}
		attempts++
		dir := filepath.Join(r.outAbs, ".staging", r.runID, strconv.FormatInt(clip.Start, 10), fmt.Sprintf("attempt-%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			attemptErrs = append(attemptErrs, fmt.Sprintf("attempt %d: create staging dir: %v", i, err))
			continue
		}
		tmp := filepath.Join(dir, fmt.Sprintf("clip_%d_ch%d.mp4", clip.Start, r.cfg.channel))

		res, runErr := r.runSDProbe("sdprobe fetch", []string{
			"-action", "fetch",
			"-did", r.did,
			"-start", strconv.FormatInt(clip.Start, 10),
			"-channel", strconv.FormatUint(uint64(r.cfg.channel), 10),
			"-out", dir,
		})
		if runErr != nil || res.exitCode != 0 {
			// sdprobe output is deliberately not captured: it may contain account-sensitive
			// diagnostics. Only the exit status / timeout is recorded.
			var attemptErr error
			if runErr != nil {
				attemptErr = fmt.Errorf("attempt %d: %v", i, runErr)
			} else {
				attemptErr = fmt.Errorf("attempt %d: sdprobe fetch exited with code %d", i, res.exitCode)
			}
			attemptErrs = append(attemptErrs, r.rejectAttempt(attemptErr, tmp, dir, ev.EventID, clip.Start, i).Error())
			continue
		}
		if fi, statErr := os.Stat(tmp); statErr != nil || !fi.Mode().IsRegular() {
			attemptErr := fmt.Errorf("attempt %d: sdprobe fetch exited 0 but %s is missing", i, filepath.Base(tmp))
			// Nothing usable was written; the attempt dir holds no evidence.
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				attemptErr = fmt.Errorf("%v; remove empty staging dir %s: %v", attemptErr, dir, rmErr)
			}
			attemptErrs = append(attemptErrs, attemptErr.Error())
			continue
		}

		sha, size, hashErr := hashFile(tmp)
		if hashErr != nil {
			attemptErr := fmt.Errorf("attempt %d: hash fetched clip: %v", i, hashErr)
			attemptErrs = append(attemptErrs, r.rejectAttempt(attemptErr, tmp, dir, ev.EventID, clip.Start, i).Error())
			continue
		}

		val, valRaw, verr := r.validateFile(tmp)
		shaOK := val.SHA256 != "" && strings.EqualFold(val.SHA256, sha)
		sizeOK := val.Size == size
		if verr != nil || !val.Valid || !shaOK || !sizeOK {
			attemptErr := fmt.Errorf("attempt %d: validation failed: %s", i, describeValidation(verr, val, shaOK, sizeOK, sha, size))
			attemptErrs = append(attemptErrs, r.rejectAttempt(attemptErr, tmp, dir, ev.EventID, clip.Start, i).Error())
			continue
		}
		// Keep the validated clip in staging until cleanupStaging runs at the end
		// of the run; every covering event copies it into its own final file.
		return &downloadedClip{
			stagedPath:    tmp,
			stagedDir:     dir,
			sha:           sha,
			size:          size,
			val:           val,
			validationRaw: valRaw,
			attempts:      attempts,
			fetchedAt:     r.now().UTC().Format(time.RFC3339),
		}, attempts, nil
	}
	if len(attemptErrs) == 0 {
		attemptErrs = append(attemptErrs, "no attempt was made")
	}
	return nil, attempts, fmt.Errorf("all %d attempt(s) failed: %s", attempts, truncate(strings.Join(attemptErrs, " | "), 1500))
}

// rejectAttempt quarantines a rejected attempt's file. The staging dir is only
// removed after the file is safely in quarantine; if quarantining fails the
// staging dir is preserved at its original path and the error records it.
func (r *runner) rejectAttempt(attemptErr error, tmp, dir, eventID string, clipStart int64, attempt int) error {
	if qerr := r.quarantineIfExists(tmp, eventID, clipStart, attempt); qerr != nil {
		r.stagingKeep[dir] = true
		return fmt.Errorf("%v; quarantine failed: %v; staging evidence kept at %s", attemptErr, qerr, dir)
	}
	if rmErr := os.RemoveAll(dir); rmErr != nil {
		return fmt.Errorf("%v; quarantined but removing staging dir %s failed: %v", attemptErr, dir, rmErr)
	}
	return attemptErr
}

// cleanupStaging removes this run's staging dirs except those explicitly kept
// because quarantining their evidence failed.
func (r *runner) cleanupStaging() {
	root := filepath.Join(r.outAbs, ".staging", r.runID)
	clipDirs, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, cd := range clipDirs {
		if !cd.IsDir() {
			continue
		}
		clipDir := filepath.Join(root, cd.Name())
		attempts, err := os.ReadDir(clipDir)
		if err != nil {
			continue
		}
		for _, ad := range attempts {
			if !ad.IsDir() {
				continue
			}
			dir := filepath.Join(clipDir, ad.Name())
			if r.stagingKeep[dir] {
				continue
			}
			_ = os.RemoveAll(dir)
		}
		_ = os.Remove(clipDir) // only succeeds when empty
	}
	_ = os.Remove(root)
}

// runSDProbe executes sdprobe with a timeout. Child stdout/stderr are discarded.
func (r *runner) runSDProbe(label string, args []string) (toolResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.cfg.sdprobe, args...)
	// nil Stdout/Stderr => os.DevNull. Nothing from sdprobe reaches the report or console.
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return toolResult{exitCode: 0}, nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return toolResult{exitCode: -1}, fmt.Errorf("%s timed out after %s", label, r.cfg.callTimeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return toolResult{exitCode: ee.ExitCode()}, nil
	}
	return toolResult{exitCode: -1}, fmt.Errorf("%s could not be executed: %w", label, err)
}

// runValidator executes clip-validate and returns its stdout, exit code and exec error.
func (r *runner) runValidator(path string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.cfg.validate, "-file", path)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = nil
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), 0, nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return out.Bytes(), -1, fmt.Errorf("clip-validate timed out after %s", r.cfg.callTimeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), ee.ExitCode(), nil
	}
	return out.Bytes(), -1, fmt.Errorf("clip-validate could not be executed: %w", err)
}

// validateFile runs clip-validate on path and reconciles exit code with the JSON verdict.
// Exit 0 + valid=true and exit 2 + valid=false are the two consistent verdicts.
func (r *runner) validateFile(path string) (Validation, json.RawMessage, error) {
	stdout, code, runErr := r.runValidator(path)
	if runErr != nil {
		return Validation{}, nil, runErr
	}
	line := lastNonEmptyLine(stdout)
	if len(line) == 0 {
		return Validation{}, nil, fmt.Errorf("clip-validate produced no JSON on stdout (exit code %d)", code)
	}
	var v Validation
	if err := json.Unmarshal(line, &v); err != nil {
		return Validation{}, nil, fmt.Errorf("clip-validate stdout is not valid JSON (exit code %d): %s", code, truncate(string(line), 120))
	}
	raw := append(json.RawMessage(nil), line...)
	switch {
	case code == 0 && v.Valid:
		return v, raw, nil
	case code == 2 && !v.Valid:
		return v, raw, nil
	case code == 0:
		return v, raw, errors.New("clip-validate exited 0 but reported valid=false")
	default:
		return v, raw, fmt.Errorf("clip-validate exited with code %d but reported valid=%v", code, v.Valid)
	}
}

func describeValidation(verr error, v Validation, shaOK, sizeOK bool, sha string, size int64) string {
	parts := make([]string, 0, 4)
	if verr != nil {
		parts = append(parts, verr.Error())
	}
	if !v.Valid && len(v.Reasons) > 0 {
		parts = append(parts, "reasons=["+strings.Join(v.Reasons, "; ")+"]")
	}
	if !shaOK {
		parts = append(parts, fmt.Sprintf("validator sha256 mismatch (validator=%q computed=%s)", truncate(v.SHA256, 64), sha))
	}
	if !sizeOK {
		parts = append(parts, fmt.Sprintf("validator size mismatch (validator=%d computed=%d)", v.Size, size))
	}
	if len(parts) == 0 {
		parts = append(parts, "validation returned valid=false")
	}
	return truncate(strings.Join(parts, "; "), 600)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "...(truncated)"
}

func lastNonEmptyLine(b []byte) []byte {
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		l := bytes.TrimSpace(lines[i])
		if len(l) > 0 {
			return l
		}
	}
	return nil
}

// randHex returns n random bytes, hex-encoded.
func randHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// quarantineMove archives src as <baseDir>/<stem>-<rand><ext>. stem already
// carries the run_id (UTC timestamp + random bytes) of this run; the extra
// random suffix plus the no-replace move make the destination collision-safe
// even if the same stem is requested twice in one run. A destination that
// already exists (os.ErrExist) is never replaced: a fresh name is drawn and
// retried. Any other error is returned as-is.
func (r *runner) quarantineMove(src, baseDir, stem, ext string) (string, error) {
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	var lastErr error
	for i := 0; i < 16; i++ {
		tok, terr := randHex(4)
		if terr != nil {
			return "", fmt.Errorf("generate archive name suffix: %w", terr)
		}
		dst := filepath.Join(baseDir, stem+"-"+tok+ext)
		var err error
		if r.quarantineMoveHook != nil {
			err = r.quarantineMoveHook(src, dst)
		} else {
			err = moveFileNoReplace(src, dst)
		}
		if err == nil {
			return dst, nil
		}
		if errors.Is(err, os.ErrExist) {
			lastErr = err
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("could not allocate a free archive name in %s: %w", filepath.Base(baseDir), lastErr)
}

// quarantineIfExists moves a bad clip out of staging without overwriting earlier
// quarantined evidence. The name carries the run_id and a random suffix, and
// the move itself never replaces an existing file.
func (r *runner) quarantineIfExists(tmp, eventID string, clipStart int64, attempt int) error {
	fi, err := os.Lstat(tmp)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("staged path %s is not a regular file", filepath.Base(tmp))
	}
	_, err = r.quarantineMove(tmp, r.quarantineDir(), quarantineStem(eventID, clipStart, attempt, r.runID), ".mp4")
	return err
}

// ensureOutputDirsTrusted verifies that <out> and every directory the agent
// writes into are plain directories, not symlinks or reparse points (junctions,
// mount points, ...). A reparse point would let writes escape <out>.
func (r *runner) ensureOutputDirsTrusted() error {
	for _, rel := range []string{
		".", "clips", "manifests", "quarantine",
		filepath.Join("quarantine", "manifests"),
		".staging", "reports", "runs",
	} {
		dir := filepath.Join(r.outAbs, rel)
		fi, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("output directory %s: %w", rel, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("output directory %s is a symlink/reparse point or not a directory; refusing to use it", dir)
		}
	}
	return nil
}

// verifyFinalPathTrust checks that path is a regular file that lives directly
// in <out>/clips, that <out>, <out>/clips and the file itself are not symlinks
// / reparse points, and that resolving symlinks leaves the file as a direct
// child of the resolved clips directory. Any failure (including EvalSymlinks
// failing) makes the path untrusted.
func (r *runner) verifyFinalPathTrust(path string) error {
	if !isSafeFinalFilePath(path) {
		return fmt.Errorf("final path is not a clean absolute local path")
	}
	clipsDir := filepath.Join(r.outAbs, "clips")
	if filepath.Dir(path) != clipsDir {
		return fmt.Errorf("final path %s is not directly inside %s", filepath.Base(path), clipsDir)
	}
	for _, dir := range []string{r.outAbs, clipsDir} {
		fi, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("output directory %s: %w", dir, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("output directory %s is a symlink/reparse point or not a directory", dir)
		}
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (symlink/reparse point/directory)", filepath.Base(path))
	}
	resolvedClips, err := filepath.EvalSymlinks(clipsDir)
	if err != nil {
		return fmt.Errorf("resolve clips directory: %w", err)
	}
	resolvedFinal, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve final path: %w", err)
	}
	if !samePathStrict(resolvedFinal, filepath.Join(resolvedClips, filepath.Base(path))) ||
		!samePathStrict(filepath.Dir(resolvedFinal), resolvedClips) {
		return fmt.Errorf("final path resolves outside the clips directory (%s)", filepath.Base(resolvedFinal))
	}
	return nil
}

// isSafeFinalFilePath accepts only a clean, absolute, local (non-UNC, non-device)
// path with no "." / ".." segments. Forward slashes, doubled separators and
// trailing separators are rejected because Clean would change them.
func isSafeFinalFilePath(p string) bool {
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return false
	}
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
		return false
	}
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

// samePathStrict compares two absolute clean paths segment by segment: the
// volume name (drive letter on Windows) may differ in case only, every other
// byte must match exactly. UNC/device paths never compare equal.
func samePathStrict(a, b string) bool {
	if !isSafeFinalFilePath(a) || !isSafeFinalFilePath(b) {
		return false
	}
	va, vb := filepath.VolumeName(a), filepath.VolumeName(b)
	if !strings.EqualFold(va, vb) {
		return false
	}
	return a[len(va):] == b[len(vb):]
}

// isLowerSHA256Hex reports whether s is exactly 64 lowercase hex characters.
func isLowerSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// newRunID builds a UTC timestamp + short random run_id and guarantees the
// archive directory <out>/runs/<run_id> does not exist yet.
func (r *runner) newRunID() (string, error) {
	stamp := r.now().UTC().Format("20060102T150405Z")
	for i := 0; i < 32; i++ {
		b := make([]byte, 4)
		if _, err := rand.Read(b); err != nil {
			return "", fmt.Errorf("generate run_id: %w", err)
		}
		id := stamp + "-" + hex.EncodeToString(b)
		_, err := os.Stat(filepath.Join(r.outAbs, "runs", id))
		if errors.Is(err, os.ErrNotExist) {
			return id, nil
		}
		if err != nil {
			return "", fmt.Errorf("check run_id collision: %w", err)
		}
	}
	return "", errors.New("could not allocate a unique run_id")
}

// acquireLock creates <out>/.evidence-agent.lock exclusively and writes a
// random token into it. An existing lock is never broken automatically: it can
// mean a live run or a stale lock that a human must confirm and delete.
func (r *runner) acquireLock() error {
	f, err := os.OpenFile(r.lockPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) || os.IsExist(err) {
			return fmt.Errorf("lock file %s already exists: another evidence-agent run may be active, or a stale lock was left behind by an interrupted run; confirm no instance is running and delete the lock file manually (it is never broken automatically)", lockFileName)
		}
		return fmt.Errorf("create lock file %s: %w", lockFileName, err)
	}
	token, terr := randHex(16)
	if terr != nil {
		_ = f.Close()
		_ = os.Remove(r.lockPath())
		return fmt.Errorf("generate lock token: %w", terr)
	}
	content := fmt.Sprintf("pid=%d\nstarted_at=%s\nrun_id=%s\ntoken=%s\n", os.Getpid(), r.now().UTC().Format(time.RFC3339), r.runID, token)
	_, werr := f.WriteString(content)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(r.lockPath())
		if werr != nil {
			return fmt.Errorf("write lock file %s: %w", lockFileName, werr)
		}
		return fmt.Errorf("close lock file %s: %w", lockFileName, cerr)
	}
	r.lockToken = token
	r.lockHeld = true
	return nil
}

// releaseLock removes the lock file only if it still carries this instance's
// token. A missing lock, an unreadable lock or a lock whose token differs
// (another instance replaced it) is left untouched.
func (r *runner) releaseLock() {
	if !r.lockHeld {
		return
	}
	r.lockHeld = false
	if r.lockToken == "" {
		return
	}
	p := r.lockPath()
	b, err := os.ReadFile(p)
	if err != nil {
		return
	}
	if lockTokenFromContent(b) != r.lockToken {
		return
	}
	_ = os.Remove(p)
}

// lockTokenFromContent extracts the "token=" line written by acquireLock.
func lockTokenFromContent(b []byte) string {
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if v, ok := strings.CutPrefix(line, "token="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// writeReport writes the full report to runs/<run_id>/run-report.json (never
// overwriting an existing archive) and then refreshes <out>/run-report.json.
func (r *runner) writeReport(report *RunReport) (string, error) {
	archive := filepath.Join(r.outAbs, "runs", r.runID, "run-report.json")
	if _, err := os.Stat(archive); err == nil {
		return "", fmt.Errorf("run report archive runs/%s/run-report.json already exists; refusing to overwrite", r.runID)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat run report archive: %w", err)
	}
	if err := writeJSONAtomic(archive, report); err != nil {
		return "", fmt.Errorf("write run report archive: %w", err)
	}
	latest := filepath.Join(r.outAbs, "run-report.json")
	if err := writeJSONAtomic(latest, report); err != nil {
		return "", fmt.Errorf("write run report: %w", err)
	}
	return latest, nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// moveFileNoReplace moves a regular file src to dst without ever replacing an
// existing dst. It first tries a hard link (os.Link fails with os.ErrExist when
// dst exists) followed by removing src. Only when hard links are unavailable
// (cross-volume move, filesystem without link support) does it fall back to
// copying into a destination created with O_EXCL — again failing with
// os.ErrExist instead of overwriting. There is no stat-then-rename window.
func moveFileNoReplace(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing to move %s: not a regular file", filepath.Base(src))
	}
	linkErr := os.Link(src, dst)
	if linkErr == nil {
		if rmErr := os.Remove(src); rmErr != nil {
			// Keep the source as the single copy: undo the new link.
			_ = os.Remove(dst)
			return rmErr
		}
		return nil
	}
	if errors.Is(linkErr, os.ErrExist) {
		return linkErr
	}
	// Hard link unavailable: exclusive-create copy, then remove src.
	if cerr := copyFileExclusive(src, dst, 0o600); cerr != nil {
		return cerr
	}
	if rmErr := os.Remove(src); rmErr != nil {
		_ = os.Remove(dst)
		return rmErr
	}
	return nil
}

// copyFileExclusive streams src into a destination that must not exist yet
// (O_CREATE|O_EXCL). An existing destination yields os.ErrExist and is left
// untouched; a failed copy removes only the partially written new file.
func copyFileExclusive(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	fail := func(e error) error {
		_ = out.Close()
		_ = os.Remove(dst)
		return e
	}
	if _, err := io.Copy(out, in); err != nil {
		return fail(err)
	}
	if err := out.Sync(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	if err := os.Chmod(dst, perm); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(path, b, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(e error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return e
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// copyFileAtomic streams src into a temp file beside dst and renames it into
// place, so large clips are never held in memory and a partial write can never
// be mistaken for a final file.
func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(dst)+"-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(e error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return e
	}
	if _, err := io.Copy(tmp, in); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
