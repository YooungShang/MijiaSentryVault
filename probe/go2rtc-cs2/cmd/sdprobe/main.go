package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/xiaomi"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/crypto"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/miss"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/recordings"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/sd"
)

const (
	defaultRetryAttempts = 3
	defaultRetryDelay    = 2 * time.Second
	defaultRetryBudget   = 120 * time.Second
	maxErrLen            = 240
)

// retrySleep is a variable so tests can observe/override the backoff without waiting.
var retrySleep = time.Sleep

// sdprobe is a local R&D probe: cloud-signalled CS2 relay connection, RDT
// channel 1 catalogue, and original-MP4 fetch. It reads userId/passToken from
// the local session.json and never prints them.
func main() {
	sessionPath := flag.String("session", "probe/g1/data/session.json", "session json")
	did := flag.String("did", "", "device did (required; use events.json device.did)")
	model := flag.String("model", "xiaomi.camera.093ac1", "device model")
	region := flag.String("region", "cn", "account region")
	relays := flag.String("relay", "42.157.163.87,110.43.39.78,110.43.68.124", "comma-separated CS2 relay IPs")
	channel := flag.Uint("channel", 0, "SD storage channel")
	action := flag.String("action", "index", "index|fetch")
	start := flag.Int64("start", 0, "clip start unix seconds for fetch")
	out := flag.String("out", "probe/cs2", "output directory/file")
	inFile := flag.String("in", "", "input raw file for action=decrypt")
	offset := flag.Int("offset", 0, "offset for action=decrypt")
	length := flag.Int("length", 0, "length for action=decrypt")
	retryAttempts := flag.Int("retry-attempts", defaultRetryAttempts, "max attempts for cloud login and miss_get_vendor")
	retryDelay := flag.Duration("retry-delay", defaultRetryDelay, "base backoff between cloud attempts (doubles each retry)")
	retryBudget := flag.Duration("retry-budget", defaultRetryBudget, "overall budget for the cloud phase (login + vendor sign); <=0 disables")
	flag.Parse()
	if strings.TrimSpace(*did) == "" {
		fail("flags", errors.New("-did is required"))
	}
	if *retryAttempts < 1 {
		fail("flags", fmt.Errorf("-retry-attempts must be >= 1, got %d", *retryAttempts))
	}
	if *retryDelay < 0 {
		fail("flags", fmt.Errorf("-retry-delay must be >= 0, got %s", *retryDelay))
	}

	raw, err := os.ReadFile(*sessionPath)
	if err != nil {
		fail("session", err)
	}
	var sess struct {
		UserID    string `json:"userId"`
		PassToken string `json:"passToken"`
	}
	if err := json.Unmarshal(raw, &sess); err != nil {
		fail("session json", err)
	}
	if sess.UserID == "" || sess.PassToken == "" {
		fail("session", fmt.Errorf("userId/passToken missing"))
	}
	// Exact-value redaction so a token echoed back by any error can never reach stderr.
	redactValues = []string{sess.PassToken, sess.UserID}

	var deadline time.Time
	if *retryBudget > 0 {
		deadline = time.Now().Add(*retryBudget)
	}

	// A fresh Cloud per attempt: LoginWithToken mutates ssecurity/cookies/passToken
	// in place, so retrying on the same object could reuse half-updated auth state.
	var cloud *xiaomi.Cloud
	err = retryCloud(os.Stderr, "passToken login", *retryAttempts, *retryDelay, deadline, retrySleep, func(int) error {
		c := xiaomi.NewCloud("xiaomiio")
		if err := c.LoginWithToken(sess.UserID, sess.PassToken); err != nil {
			return err
		}
		cloud = c
		return nil
	})
	if err != nil {
		fail("passToken login", err)
	}

	appPub, appPriv, err := crypto.GenerateKey()
	if err != nil {
		fail("keygen", err)
	}
	params := fmt.Sprintf(`{"app_pubkey":"%x","did":"%s","support_vendors":"TUTK_CS2_MTP"}`, appPub, *did)
	// cloud.Request derives a fresh nonce/signature per call and only reads the
	// auth fields, so retrying it on the logged-in Cloud is safe.
	var vraw []byte
	err = retryCloud(os.Stderr, "miss_get_vendor", *retryAttempts, *retryDelay, deadline, retrySleep, func(int) error {
		b, err := cloud.Request(cloudBaseURL(*region), "/v2/device/miss_get_vendor", params, nil)
		if err != nil {
			return err
		}
		vraw = b
		return nil
	})
	if err != nil {
		fail("miss_get_vendor", err)
	}
	var v struct {
		Vendor struct {
			ID     byte `json:"vendor"`
			Params struct {
				P2PID string `json:"p2p_id"`
			} `json:"vendor_params"`
		} `json:"vendor"`
		PublicKey string `json:"public_key"`
		Sign      string `json:"sign"`
	}
	if err := json.Unmarshal(vraw, &v); err != nil {
		fail("vendor json", err)
	}
	if v.Vendor.ID != 4 || v.Vendor.Params.P2PID == "" {
		fail("vendor", fmt.Errorf("expected vendor 4 with p2p_id, got vendor=%d", v.Vendor.ID))
	}

	relayList := strings.Split(*relays, ",")
	q := strings.Builder{}
	q.WriteString("did=" + *did + "&model=" + *model + "&vendor=cs2&subtype=sd")
	q.WriteString("&p2p_id=" + v.Vendor.Params.P2PID)
	q.WriteString("&device_public=" + v.PublicKey + "&sign=" + v.Sign)
	q.WriteString("&client_public=" + hex.EncodeToString(appPub) + "&client_private=" + hex.EncodeToString(appPriv))
	if len(relayList) > 1 {
		q.WriteString("&relay_alt=" + strings.Join(relayList[1:], ","))
	}
	rawURL := "xiaomi://" + relayList[0] + "?" + q.String()

	fmt.Printf("dialing CS2 relay=%s p2p_id=%s channel=%d action=%s\n", relayList[0], v.Vendor.Params.P2PID, *channel, *action)
	client, err := miss.NewClient(rawURL)
	if err != nil {
		fail("cs2 dial/login", err)
	}
	defer client.Close()
	fmt.Printf("connected: dial_ms=%d login_ms=%d\n", client.DialMs, client.LoginMs)

	s := sd.New(client)
	defer s.Close()

	switch *action {
	case "decrypt":
		data, err := os.ReadFile(*inFile)
		if err != nil {
			fail("read", err)
		}
		if *offset < 0 || *length <= 0 || *offset+*length > len(data) {
			fail("decrypt", fmt.Errorf("bad offset/length"))
		}
		chunk := data[*offset : *offset+*length]
		if err := os.MkdirAll(*out, 0o755); err != nil {
			fail("mkdir", err)
		}
		variants := map[string][]byte{"raw": chunk}
		if d, err := client.DecodeRDT(chunk); err == nil {
			variants["direct"] = d
		}
		if d, err := client.DecodeRDT(chunk[4:]); err == nil {
			variants["skip4"] = d
		}
		for name, b := range variants {
			p := filepath.Join(*out, fmt.Sprintf("anomaly-%s.bin", name))
			if err := os.WriteFile(p, b, 0o600); err != nil {
				fail("write", err)
			}
			fmt.Printf("decrypt variant %s len=%d head=%x\n", name, len(b), b[:min(12, len(b))])
		}
	case "index":
		clips, err := s.Recordings(uint32(*channel))
		if err != nil {
			fail("index", err)
		}
		fmt.Printf("index ok: clips=%d\n", len(clips))
		if n := len(clips); n > 0 {
			first, last := clips[0], clips[n-1]
			fmt.Printf("first start=%d dur=%d event=%v; last start=%d dur=%d event=%v\n", first.Start, first.Duration, first.Event, last.Start, last.Duration, last.Event)
			for i := 0; i < n && i < 3; i++ {
				fmt.Printf("  clip[%d] start=%d dur=%d event=%v\n", i, clips[i].Start, clips[i].Duration, clips[i].Event)
			}
		}
		if err := os.MkdirAll(*out, 0o755); err != nil {
			fail("mkdir", err)
		}
		b, _ := json.MarshalIndent(clips, "", "  ")
		p := filepath.Join(*out, fmt.Sprintf("sd-index-ch%d.json", *channel))
		if err := os.WriteFile(p, b, 0o600); err != nil {
			fail("write index", err)
		}
		fmt.Printf("index written: %s\n", p)
	case "fetch":
		if *start <= 0 {
			fail("fetch", fmt.Errorf("missing -start"))
		}
		body, err := s.FetchRecording(*start, uint32(*channel))
		if err != nil {
			fail("fetch", err)
		}
		fmt.Printf("fetch ok: bytes=%d looks_mp4=%v\n", len(body), recordings.LooksLikeMP4(body))
		if err := os.MkdirAll(*out, 0o755); err != nil {
			fail("mkdir", err)
		}
		p := filepath.Join(*out, fmt.Sprintf("clip_%d_ch%d.mp4", *start, *channel))
		if err := os.WriteFile(p, body, 0o600); err != nil {
			fail("write clip", err)
		}
		sum := sha256.Sum256(body)
		fmt.Printf("written: %s sha256=%x\n", p, sum)
	default:
		fail("action", fmt.Errorf("unknown action %q", *action))
	}
}

func fail(where string, err error) {
	fmt.Fprint(os.Stderr, formatFailure(where, err))
	os.Exit(1)
}

// formatFailure renders the single-line diagnostic written by fail. The error
// goes through sanitizeErr so manual runs never echo URL query parameters or
// credential-like values.
func formatFailure(where string, err error) string {
	return fmt.Sprintf("sdprobe: %s: %s\n", where, sanitizeErr(err))
}

// retryCloud runs fn up to attempts times, sleeping baseDelay, 2*baseDelay, ...
// between failed attempts. It retries only on error and returns the last error.
// deadline (zero = none) caps the whole phase: a retry whose wait would cross it
// is not started. Every failed attempt is logged (sanitized) to stderr.
func retryCloud(stderr io.Writer, label string, attempts int, baseDelay time.Duration, deadline time.Time, sleep func(time.Duration), fn func(attempt int) error) error {
	if attempts < 1 {
		attempts = 1
	}
	if baseDelay < 0 {
		baseDelay = 0
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		started := time.Now()
		err := fn(attempt)
		if err == nil {
			if attempt > 1 && stderr != nil {
				fmt.Fprintf(stderr, "sdprobe: %s: attempt %d/%d succeeded after %s\n", label, attempt, attempts, time.Since(started).Round(time.Millisecond))
			}
			return nil
		}
		lastErr = err
		msg := fmt.Sprintf("sdprobe: %s: attempt %d/%d failed after %s: %s", label, attempt, attempts, time.Since(started).Round(time.Millisecond), sanitizeErr(err))
		if attempt == attempts {
			if stderr != nil {
				fmt.Fprintln(stderr, msg)
			}
			break
		}
		delay := baseDelay << uint(attempt-1)
		if !deadline.IsZero() {
			now := time.Now()
			if !now.Before(deadline) || now.Add(delay).After(deadline) {
				if stderr != nil {
					fmt.Fprintf(stderr, "%s; retry budget exhausted, giving up after %d/%d attempts\n", msg, attempt, attempts)
				}
				break
			}
		}
		if stderr != nil {
			fmt.Fprintf(stderr, "%s; retrying in %s\n", msg, delay)
		}
		if delay > 0 {
			sleep(delay)
		}
	}
	return lastErr
}

var (
	// redactValues holds exact secret values (passToken/userId) loaded from the session.
	redactValues []string

	// secretKVRe matches credential-like key=value pairs that can appear in errors,
	// redirect locations or xiaomi:// query strings.
	secretKVRe = regexp.MustCompile(`(?i)\b(pass_?token|service_?token|ssecurity|cookies?|user_?id|cuserid|sign|signature|p2p_?id|client_?private|client_?public|device_?public|app_?pubkey|deviceid|ick|token|nonce|_nonce|rc4_hash__)=([^&\s"';,)]*)`)
	// urlQueryRe / urlFragRe strip the query and fragment of any URL in a message.
	urlQueryRe = regexp.MustCompile(`(?i)((?:https?|xiaomi)://[^\s"'<>?]+)\?[^\s"'<>]*`)
	urlFragRe  = regexp.MustCompile(`(?i)((?:https?|xiaomi)://[^\s"'<>?#]+)#[^\s"'<>]*`)
)

// sanitizeErr turns an error into a one-line, bounded diagnostic that never
// carries URL query parameters or credential-like values. For *url.Error only
// the underlying cause is kept (e.g. "net/http: TLS handshake timeout"), which
// is what actually explains a cloud outage.
func sanitizeErr(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return truncateErr(scrub(ue.Err.Error()))
	}
	return truncateErr(scrub(err.Error()))
}

func scrub(s string) string {
	s = urlQueryRe.ReplaceAllString(s, "$1")
	s = urlFragRe.ReplaceAllString(s, "$1")
	s = secretKVRe.ReplaceAllString(s, "$1=[redacted]")
	for _, v := range redactValues {
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return strings.Join(strings.Fields(s), " ")
}

func truncateErr(s string) string {
	r := []rune(s)
	if len(r) <= maxErrLen {
		return s
	}
	return string(r[:maxErrLen]) + "...(truncated)"
}

func cloudBaseURL(region string) string {
	switch region {
	case "de", "i2", "ru", "sg", "us":
		return "https://" + region + ".api.io.mi.com/app"
	}
	return "https://api.io.mi.com/app"
}
