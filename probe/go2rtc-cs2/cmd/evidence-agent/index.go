package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// indexAttempts is the total number of sdprobe -action index invocations
	// before the index phase is considered fatal.
	indexAttempts = 3
	// indexRetryBaseWait is the first backoff between index attempts; it doubles
	// for each further retry (2s, 4s with the default of 3 attempts).
	indexRetryBaseWait = 2 * time.Second
	// fetchRetryBaseWait is the first backoff between fetch attempts of one clip
	// (1s, 2s, 4s ...). Max-attempts semantics (-max-retries = total attempts)
	// are unchanged.
	fetchRetryBaseWait = 1 * time.Second
)

// retrySleep is a seam so tests do not wait for real backoff.
var retrySleep = time.Sleep

// retryDelay returns the exponential backoff before retry number attempt
// (attempt is 1-based: baseDelay, 2*baseDelay, 4*baseDelay ...).
func retryDelay(baseDelay time.Duration, attempt int) time.Duration {
	if baseDelay <= 0 || attempt < 1 {
		return 0
	}
	return baseDelay << uint(attempt-1)
}

func (r *runner) indexDir() string {
	return filepath.Join(r.outAbs, "index")
}

func (r *runner) indexFileName() string {
	return fmt.Sprintf("sd-index-ch%d.json", r.cfg.channel)
}

func (r *runner) indexFilePath() string {
	return filepath.Join(r.indexDir(), r.indexFileName())
}

// fetchIndex asks sdprobe for the SD catalogue. A stale index from a previous run is
// removed first so that an sdprobe that exits 0 without writing cannot be mistaken
// for a successful refresh.
//
// Transient cloud failures (TLS handshake timeout, miss_get_vendor deadline) are
// common, so a non-zero exit or timeout is retried up to indexAttempts times with
// exponential backoff. sdprobe's own output is discarded; only a short,
// credential-free summary of each failed attempt is logged to stderr.
func (r *runner) fetchIndex(stderr io.Writer) error {
	dir := r.indexDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create index dir: %w", err)
	}
	if err := os.Remove(r.indexFilePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale index: %w", err)
	}
	var lastErr error
	attempt := 0
	for attempt = 1; attempt <= indexAttempts; attempt++ {
		res, err := r.runSDProbe("sdprobe index", []string{
			"-action", "index",
			"-did", r.did,
			"-channel", strconv.FormatUint(uint64(r.cfg.channel), 10),
			"-out", dir,
		})
		switch {
		case err != nil:
			lastErr = err
		case res.exitCode != 0:
			lastErr = fmt.Errorf("sdprobe index exited with code %d", res.exitCode)
		default:
			return nil
		}
		if attempt == indexAttempts {
			break
		}
		delay := retryDelay(indexRetryBaseWait, attempt)
		if stderr != nil {
			fmt.Fprintf(stderr, "evidence-agent: index attempt %d/%d failed: %v; retrying in %s\n", attempt, indexAttempts, lastErr, delay)
		}
		retrySleep(delay)
	}
	if lastErr == nil {
		lastErr = errors.New("sdprobe index did not run")
	}
	return fmt.Errorf("%w (after %d attempt(s))", lastErr, attempt)
}

// readRawIndex parses <out>/index/sd-index-ch<channel>.json.
func (r *runner) readRawIndex() ([]Clip, error) {
	b, err := os.ReadFile(r.indexFilePath())
	if err != nil {
		return nil, fmt.Errorf("read index: %w", err)
	}
	var clips []Clip
	if err := json.Unmarshal(b, &clips); err != nil {
		return nil, fmt.Errorf("parse index: %w", err)
	}
	if clips == nil {
		clips = []Clip{}
	}
	return clips, nil
}
