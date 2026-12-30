package main

import (
	"bytes"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRetryCloudNoRetryOnSuccess(t *testing.T) {
	var log bytes.Buffer
	var sleeps []time.Duration
	calls := 0
	err := retryCloud(&log, "passToken login", 3, 2*time.Second, time.Time{}, func(d time.Duration) { sleeps = append(sleeps, d) }, func(int) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 1 {
		t.Errorf("calls=%d, want 1", calls)
	}
	if len(sleeps) != 0 {
		t.Errorf("sleeps=%v, want none on first-attempt success", sleeps)
	}
	if log.Len() != 0 {
		t.Errorf("success must be quiet, got %q", log.String())
	}
}

func TestRetryCloudSucceedsAfterTransientFailures(t *testing.T) {
	var log bytes.Buffer
	var sleeps []time.Duration
	calls := 0
	err := retryCloud(&log, "passToken login", 3, 2*time.Second, time.Time{}, func(d time.Duration) { sleeps = append(sleeps, d) }, func(attempt int) error {
		calls++
		if attempt < 3 {
			// mimic net/http wrapping a transport failure in *url.Error with a query URL
			return &url.Error{Op: "Get", URL: "https://account.xiaomi.com/pass/serviceLogin?_json=true&ssecurity=SECRETVALUE", Err: errors.New("net/http: TLS handshake timeout")}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls=%d, want 3", calls)
	}
	wantSleeps := []time.Duration{2 * time.Second, 4 * time.Second}
	if len(sleeps) != len(wantSleeps) {
		t.Fatalf("sleeps=%v, want %v", sleeps, wantSleeps)
	}
	for i := range wantSleeps {
		if sleeps[i] != wantSleeps[i] {
			t.Errorf("sleeps[%d]=%s, want %s", i, sleeps[i], wantSleeps[i])
		}
	}
	out := log.String()
	for _, want := range []string{
		"sdprobe: passToken login: attempt 1/3 failed",
		"net/http: TLS handshake timeout",
		"retrying in 2s",
		"retrying in 4s",
		"attempt 3/3 succeeded",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "ssecurity") || strings.Contains(out, "SECRETVALUE") || strings.Contains(out, "serviceLogin?") {
		t.Errorf("log leaked URL query or secret: %s", out)
	}
}

func TestRetryCloudAllAttemptsFailReturnsLastError(t *testing.T) {
	var log bytes.Buffer
	var sleeps []time.Duration
	calls := 0
	err := retryCloud(&log, "miss_get_vendor", 3, 2*time.Second, time.Time{}, func(d time.Duration) { sleeps = append(sleeps, d) }, func(attempt int) error {
		calls++
		return errors.New("context deadline exceeded (Client.Timeout exceeded while awaiting headers)")
	})
	if err == nil || !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("err=%v, want the timeout error", err)
	}
	if calls != 3 {
		t.Errorf("calls=%d, want exactly 3", calls)
	}
	if len(sleeps) != 2 {
		t.Errorf("sleeps=%v, want 2 backoffs (none after the final attempt)", sleeps)
	}
	out := log.String()
	if strings.Count(out, "miss_get_vendor: attempt") != 3 {
		t.Errorf("expected one log line per attempt: %s", out)
	}
	if strings.Contains(out, "succeeded") {
		t.Errorf("no success should be logged: %s", out)
	}
}

func TestRetryCloudBudgetStopsRetrying(t *testing.T) {
	var log bytes.Buffer
	var sleeps []time.Duration
	calls := 0
	deadline := time.Now().Add(3 * time.Second)
	err := retryCloud(&log, "passToken login", 5, 2*time.Second, deadline, func(d time.Duration) { sleeps = append(sleeps, d) }, func(int) error {
		calls++
		return errors.New("net/http: TLS handshake timeout")
	})
	if err == nil {
		t.Fatal("expected an error when the budget stops retries")
	}
	// attempt 1: wait 2s fits in 3s -> sleep; attempt 2: wait 4s would cross -> stop.
	if calls != 2 {
		t.Errorf("calls=%d, want 2 (second retry crosses the budget)", calls)
	}
	if len(sleeps) != 1 || sleeps[0] != 2*time.Second {
		t.Errorf("sleeps=%v, want [2s]", sleeps)
	}
	if !strings.Contains(log.String(), "retry budget exhausted") {
		t.Errorf("log should say the budget was exhausted: %s", log.String())
	}
}

func TestRetryCloudZeroAttemptsStillRunsOnce(t *testing.T) {
	calls := 0
	err := retryCloud(nil, "x", 0, 0, time.Time{}, nil, func(int) error {
		calls++
		return errors.New("boom")
	})
	if err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d, want one call and the error", err, calls)
	}
}

func TestSanitizeErrKeepsCauseWithoutURLQuery(t *testing.T) {
	prev := redactValues
	redactValues = nil
	defer func() { redactValues = prev }()

	ue := &url.Error{
		Op:  "Get",
		URL: "https://api.io.mi.com/app/v2/device/miss_get_vendor?data=ENCRYPTED&ssecurity=SSECRET&sign=SIGVALUE&client_private=PRIVKEY",
		Err: errors.New("net/http: TLS handshake timeout"),
	}
	got := sanitizeErr(ue)
	if got != "net/http: TLS handshake timeout" {
		t.Errorf("sanitizeErr(url.Error)=%q, want only the cause", got)
	}
	for _, bad := range []string{"ssecurity", "SSECRET", "SIGVALUE", "PRIVKEY", "ENCRYPTED", "https://"} {
		if strings.Contains(got, bad) {
			t.Errorf("sanitized error leaked %q: %q", bad, got)
		}
	}

	// A URL embedded in a non-url.Error message loses its query and fragment.
	plain := errors.New(`Get "https://api.io.mi.com/app/v2/device/miss_get_vendor?data=ENCRYPTED&ssecurity=SSECRET#frag": dial tcp: connectex failed`)
	got = sanitizeErr(plain)
	if strings.Contains(got, "ssecurity") || strings.Contains(got, "SSECRET") || strings.Contains(got, "ENCRYPTED") || strings.Contains(got, "#frag") {
		t.Errorf("query/fragment not stripped: %q", got)
	}
	if !strings.Contains(got, "https://api.io.mi.com/app/v2/device/miss_get_vendor") || !strings.Contains(got, "connectex failed") {
		t.Errorf("diagnostic URL path/cause lost: %q", got)
	}
}

func TestSanitizeErrRedactsSensitiveKeys(t *testing.T) {
	prev := redactValues
	redactValues = nil
	defer func() { redactValues = prev }()

	got := sanitizeErr(errors.New("xiaomi: passToken=PTOK cookie=CK serviceToken=STOK userId=UID123 ssecurity=SSEC sign=SIGV p2p_id=PP client_private=CP key=keepme"))
	for _, bad := range []string{"PTOK", "CK", "STOK", "UID123", "SSEC", "SIGV", "PP", "CP"} {
		if strings.Contains(got, bad) {
			t.Errorf("secret %q leaked: %q", bad, got)
		}
	}
	for _, want := range []string{"passToken=[redacted]", "cookie=[redacted]", "serviceToken=[redacted]", "userId=[redacted]", "ssecurity=[redacted]", "sign=[redacted]", "key=keepme"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in %q", want, got)
		}
	}
}

func TestSanitizeErrRedactsKnownSessionValues(t *testing.T) {
	prev := redactValues
	redactValues = []string{"VerySecretPassToken123", "1000000001"}
	defer func() { redactValues = prev }()

	got := sanitizeErr(errors.New("login rejected for VerySecretPassToken123 (account 1000000001)"))
	if strings.Contains(got, "VerySecretPassToken123") || strings.Contains(got, "1000000001") {
		t.Errorf("session secret leaked: %q", got)
	}
	if !strings.Contains(got, "[redacted]") {
		t.Errorf("expected redaction marker: %q", got)
	}
}

func TestSanitizeErrTruncatesAndCollapses(t *testing.T) {
	prev := redactValues
	redactValues = nil
	defer func() { redactValues = prev }()

	got := sanitizeErr(errors.New("line1\nline2 " + strings.Repeat("x", 1000)))
	if strings.Contains(got, "\n") {
		t.Errorf("error should be single line: %q", got)
	}
	if !strings.HasSuffix(got, "...(truncated)") {
		t.Errorf("long error should be truncated: %q", got)
	}
	if len([]rune(got)) != maxErrLen+len("...(truncated)") {
		t.Errorf("unexpected truncated length %d", len([]rune(got)))
	}
	if got := sanitizeErr(errors.New("net/http: TLS handshake timeout")); got != "net/http: TLS handshake timeout" {
		t.Errorf("short diagnostic must be preserved verbatim, got %q", got)
	}
	if got := sanitizeErr(nil); got != "" {
		t.Errorf("nil error -> %q, want empty", got)
	}
}

func TestFormatFailure(t *testing.T) {
	prev := redactValues
	redactValues = nil
	defer func() { redactValues = prev }()

	ue := &url.Error{Op: "Get", URL: "https://account.xiaomi.com/pass/serviceLogin?_json=true&ssecurity=SSEC", Err: errors.New("net/http: TLS handshake timeout")}
	if got := formatFailure("passToken login", ue); got != "sdprobe: passToken login: net/http: TLS handshake timeout\n" {
		t.Errorf("formatFailure=%q", got)
	}
	got := formatFailure("miss_get_vendor", errors.New(`Post "https://api.io.mi.com/app/v2/device/miss_get_vendor?data=abc&sign=SIG": EOF`))
	if strings.Contains(got, "data=") || strings.Contains(got, "sign=") || strings.Contains(got, "SIG") {
		t.Errorf("formatFailure leaked query: %q", got)
	}
	if !strings.HasPrefix(got, "sdprobe: miss_get_vendor: ") || !strings.Contains(got, "EOF") {
		t.Errorf("formatFailure lost diagnostic: %q", got)
	}
}
