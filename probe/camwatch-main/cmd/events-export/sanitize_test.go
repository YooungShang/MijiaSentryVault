package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"camwatch/internal/xiaomi/auth"
)

// All values below are deliberately fake and exist only to prove that the
// sanitizer removes them; none of them is a real credential or signed query.
const fakeSignedURL = "https://business.smartcamera.api.io.mi.com/common/app/get/eventlist?_nonce=FAKE_NONCE_VALUE&data=FAKE_DATA_VALUE&signature=FAKE_SIGNATURE_VALUE&ssecurity=FAKE_SSECURITY_VALUE&passToken=FAKE_PASS_TOKEN&serviceToken=FAKE_SERVICE_TOKEN&userId=FAKE_USER_VALUE"

func TestSanitizeTextRedactsSignedURLQuery(t *testing.T) {
	in := fmt.Sprintf("eventlist: Get %q: net/http: TLS handshake timeout", fakeSignedURL)
	got := sanitizeText(in)

	wantURL := "https://business.smartcamera.api.io.mi.com/common/app/get/eventlist?<redacted>"
	if !strings.Contains(got, wantURL) {
		t.Fatalf("host/path with redacted query not preserved: %q", got)
	}
	if !strings.HasPrefix(got, `eventlist: Get "`) {
		t.Errorf("error category prefix lost: %q", got)
	}
	if !strings.Contains(got, "net/http: TLS handshake timeout") {
		t.Errorf("timeout diagnostic lost: %q", got)
	}
	for _, fake := range []string{
		"FAKE_NONCE_VALUE", "FAKE_DATA_VALUE", "FAKE_SIGNATURE_VALUE", "FAKE_SSECURITY_VALUE",
		"FAKE_PASS_TOKEN", "FAKE_SERVICE_TOKEN", "FAKE_USER_VALUE",
		"_nonce=", "data=", "signature=", "ssecurity=",
	} {
		if strings.Contains(got, fake) {
			t.Errorf("sanitized text still contains %q: %q", fake, got)
		}
	}
	// The only '?' left must introduce the placeholder, never a query value.
	if i := strings.IndexByte(got, '?'); i < 0 || !strings.HasPrefix(got[i:], "?<redacted>") {
		t.Errorf("query not replaced by ?<redacted>: %q", got)
	}
	if again := sanitizeText(got); again != got {
		t.Errorf("sanitizer is not idempotent:\nfirst:  %q\nsecond: %q", got, again)
	}
}

func TestSanitizeTextRedactsURLUserinfoAndFragment(t *testing.T) {
	in := `auth: Get "https://fake-user:FAKE_PASSWORD@business.smartcamera.api.io.mi.com/common/app/get/eventlist#FAKE_FRAGMENT": denied`
	got := sanitizeText(in)

	if strings.Contains(got, "FAKE_PASSWORD") || strings.Contains(got, "FAKE_FRAGMENT") || strings.Contains(got, "fake-user") {
		t.Fatalf("userinfo or fragment leaked: %q", got)
	}
	if !strings.Contains(got, "https://<redacted>@business.smartcamera.api.io.mi.com/common/app/get/eventlist#<redacted>") {
		t.Errorf("scheme/host/path not preserved: %q", got)
	}
}

func TestSanitizeTextRedactsSensitiveValuesHeadersAndJSON(t *testing.T) {
	in := strings.Join([]string{
		"status: HTTP 502 Bad Gateway",
		`auth: ssecurity=FAKE_SSECURITY_1 signature=FAKE_SIGNATURE_1 data=FAKE_DATA_1 nonce=FAKE_NONCE_1 passToken=FAKE_PASS_1 userId=FAKE_USER_1`,
		`upper: SSecurity=FAKE_UPPER_SSECURITY SIGNATURE=FAKE_UPPER_SIGNATURE`,
		`headers: Cookie: userId=FAKE_COOKIE_USER; serviceToken=FAKE_COOKIE_SERVICE; passToken=FAKE_COOKIE_PASS`,
		`Authorization: Bearer FAKE_BEARER_TOKEN`,
		`body: {"data":"FAKE_JSON_DATA","ssecurity":"FAKE_JSON_SEC","message":"denied","code":-1}`,
		`query: /common/app/get/eventlist?_nonce=FAKE_Q_NONCE&signature=FAKE_Q_SIG&foo=bar`,
	}, "\n")
	got := sanitizeText(in)

	fakes := []string{
		"FAKE_SSECURITY_1", "FAKE_SIGNATURE_1", "FAKE_DATA_1", "FAKE_NONCE_1", "FAKE_PASS_1", "FAKE_USER_1",
		"FAKE_UPPER_SSECURITY", "FAKE_UPPER_SIGNATURE",
		"FAKE_COOKIE_USER", "FAKE_COOKIE_SERVICE", "FAKE_COOKIE_PASS", "FAKE_BEARER_TOKEN",
		"FAKE_JSON_DATA", "FAKE_JSON_SEC", "FAKE_Q_NONCE", "FAKE_Q_SIG", "foo=bar",
		"Bearer ",
	}
	for _, fake := range fakes {
		if strings.Contains(got, fake) {
			t.Errorf("sanitized text still contains %q: %q", fake, got)
		}
	}
	for _, keep := range []string{
		"status: HTTP 502 Bad Gateway",
		"ssecurity=<redacted>", "signature=<redacted>", "data=<redacted>", "nonce=<redacted>",
		"passToken=<redacted>", "userId=<redacted>",
		"Cookie: <redacted>", "Authorization: <redacted>",
		`"data":"<redacted>"`, `"ssecurity":"<redacted>"`, `"message":"denied"`, `"code":-1`,
		"/common/app/get/eventlist?<redacted>",
	} {
		if !strings.Contains(got, keep) {
			t.Errorf("sanitized text lost %q: %q", keep, got)
		}
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("multiline error must be folded into one line: %q", got)
	}
}

func TestSanitizeTextTruncatesMultilineLongErrorButKeepsDiagnostics(t *testing.T) {
	in := strings.Join([]string{
		"eventlist: HTTP 502 Bad Gateway from upstream",
		strings.Repeat("body ", 200) + "ssecurity=FAKE_MIDDLE_SECRET",
		"request: " + fakeSignedURL,
		"Cookie: userId=FAKE_COOKIE_USER; serviceToken=FAKE_COOKIE_SERVICE",
		strings.Repeat("noise ", 300) + "net/http: TLS handshake timeout ssecurity=FAKE_TAIL_SECRET",
	}, "\n")
	if utf8.RuneCountInString(in) <= maxErrorTextRunes {
		t.Fatalf("test input must exceed the limit, got %d runes", utf8.RuneCountInString(in))
	}
	got := sanitizeText(in)

	if n := utf8.RuneCountInString(got); n > maxErrorTextRunes {
		t.Errorf("sanitized error is %d runes, want <= %d", n, maxErrorTextRunes)
	}
	for _, keep := range []string{"eventlist: HTTP 502 Bad Gateway", "net/http: TLS handshake timeout", "[truncated]", "ssecurity=<redacted>"} {
		if !strings.Contains(got, keep) {
			t.Errorf("truncated error lost %q: %q", keep, got)
		}
	}
	for _, fake := range []string{
		"FAKE_MIDDLE_SECRET", "FAKE_NONCE_VALUE", "FAKE_DATA_VALUE", "FAKE_SIGNATURE_VALUE",
		"FAKE_SSECURITY_VALUE", "FAKE_COOKIE_USER", "FAKE_COOKIE_SERVICE", "FAKE_TAIL_SECRET",
	} {
		if strings.Contains(got, fake) {
			t.Errorf("sanitized text still contains %q: %q", fake, got)
		}
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("multiline error must be folded into one line: %q", got)
	}
}

func TestSanitizeTextTruncatesByRunes(t *testing.T) {
	in := "错误: " + strings.Repeat("诊断信息", 300) + " net/http: TLS handshake timeout"
	got := sanitizeText(in)

	if n := utf8.RuneCountInString(got); n > maxErrorTextRunes {
		t.Errorf("sanitized error is %d runes, want <= %d", n, maxErrorTextRunes)
	}
	if !strings.HasPrefix(got, "错误: ") {
		t.Errorf("error category prefix lost: %q", got)
	}
	if !strings.Contains(got, "net/http: TLS handshake timeout") {
		t.Errorf("tail diagnostic lost: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Error("truncation produced invalid UTF-8")
	}
}

func TestSanitizeTextLeavesHarmlessDiagnosticsAlone(t *testing.T) {
	for _, in := range []string{
		"eventlist: HTTP 401 Unauthorized",
		"config: no devices configured",
		"eventlist returned 50 event(s), filling limit 50; the API has no cursor/offset pagination",
	} {
		if got := sanitizeText(in); got != in {
			t.Errorf("harmless diagnostic changed: %q -> %q", in, got)
		}
	}
	if got := sanitizeText(""); got != "" {
		t.Errorf("empty input became %q", got)
	}
}

func TestSanitizeErrorKeepsCauseAndNil(t *testing.T) {
	if sanitizeError(nil) != nil {
		t.Fatal("sanitizeError(nil) must stay nil")
	}
	sentinel := errors.New("net/http: TLS handshake timeout")
	leak := fmt.Errorf("eventlist: Get %q: %w", fakeSignedURL, sentinel)
	got := sanitizeError(leak)
	if got == nil {
		t.Fatal("sanitizeError dropped the error")
	}
	if !errors.Is(got, sentinel) {
		t.Error("sanitized error no longer matches its cause with errors.Is")
	}
	if strings.Contains(got.Error(), "FAKE_") || strings.Contains(got.Error(), "ssecurity=") {
		t.Errorf("sanitized error leaks query values: %q", got.Error())
	}
	if again := sanitizeError(got); again.Error() != got.Error() {
		t.Errorf("sanitizeError is not stable: %q -> %q", got.Error(), again.Error())
	}
}

func TestPrintFatalErrorUsesSanitizedMessage(t *testing.T) {
	sentinel := errors.New("net/http: TLS handshake timeout")
	leak := fmt.Errorf("eventlist: Get %q: %w", fakeSignedURL, sentinel)
	var buf bytes.Buffer
	printFatalError(&buf, leak)
	got := buf.String()

	if !strings.HasPrefix(got, "events-export: eventlist: Get \"https://business.smartcamera.api.io.mi.com/common/app/get/eventlist?<redacted>\"") {
		t.Errorf("stderr prefix/host/path wrong: %q", got)
	}
	if !strings.Contains(got, "TLS handshake timeout") {
		t.Errorf("stderr lost the timeout diagnostic: %q", got)
	}
	if strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, "\n") {
		t.Errorf("stderr must be exactly one line: %q", got)
	}
	for _, fake := range []string{"FAKE_NONCE_VALUE", "FAKE_DATA_VALUE", "FAKE_SIGNATURE_VALUE", "FAKE_SSECURITY_VALUE", "ssecurity="} {
		if strings.Contains(got, fake) {
			t.Errorf("stderr still contains %q: %q", fake, got)
		}
	}
}

// TestRunExportSanitizesReturnedErrorAndWritesNoOutput drives the real
// runExportWith boundary with a fake lister, so no cloud call is made. It
// proves the returned error is sanitized, the underlying cause is still
// reachable (exit code stays 1 in main), and neither stdout nor -out is
// touched on failure.
func TestRunExportSanitizesReturnedErrorAndWritesNoOutput(t *testing.T) {
	dir := t.TempDir()
	sessionPath := filepath.Join(dir, "session.json")
	session := `{"userId":"fake-user","serviceToken":"FAKE_SESSION_SERVICE_TOKEN","ssecurity":"c2VjcmV0","cookies":"userId=fake-user; serviceToken=FAKE_SESSION_SERVICE_TOKEN"}`
	if err := os.WriteFile(sessionPath, []byte(session), 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}
	cfgPath := filepath.Join(dir, "camwatch.yaml")
	cfgYAML := fmt.Sprintf("log_only: true\ndevices:\n  - did: \"1234567890\"\n    model: \"xiaomi.camera.fake\"\n    region: \"cn\"\nxiaomi:\n  session_file: %q\n", filepath.ToSlash(sessionPath))
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	outPath := filepath.Join(dir, "events.json")

	sentinel := errors.New("net/http: TLS handshake timeout")
	leak := fmt.Errorf("Get %q: %w", fakeSignedURL, sentinel)
	lister := &fakeLister{err: leak}
	opts := options{configPath: cfgPath, outPath: outPath, hours: 72, limit: 50}
	var out, errOut bytes.Buffer
	err := runExportWith(context.Background(), opts, &out, &errOut, fixedNow, func(*auth.Provider) eventLister {
		return lister
	})
	if err == nil {
		t.Fatal("expected the lister failure to propagate")
	}
	if !errors.Is(err, sentinel) {
		t.Error("runExportWith must keep the original cause reachable for errors.Is")
	}
	got := err.Error()
	if !strings.HasPrefix(got, "eventlist: Get \"https://business.smartcamera.api.io.mi.com/common/app/get/eventlist?<redacted>\"") {
		t.Errorf("returned error prefix/host/path wrong: %q", got)
	}
	if !strings.Contains(got, "net/http: TLS handshake timeout") {
		t.Errorf("returned error lost the timeout diagnostic: %q", got)
	}
	for _, fake := range []string{"FAKE_NONCE_VALUE", "FAKE_DATA_VALUE", "FAKE_SIGNATURE_VALUE", "FAKE_SSECURITY_VALUE", "ssecurity=", "_nonce="} {
		if strings.Contains(got, fake) {
			t.Errorf("returned error still contains %q: %q", fake, got)
		}
	}
	if out.Len() != 0 {
		t.Errorf("stdout must stay untouched on failure, got %q", out.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr must stay untouched on a lister failure, got %q", errOut.String())
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Errorf("output must not be created on failure (stat err=%v)", statErr)
	}
}
