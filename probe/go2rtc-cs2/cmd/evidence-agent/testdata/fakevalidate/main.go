// Fake clip-validate used only by evidence-agent tests. It follows the contract:
// stdout is a single line of JSON; exit 0 when valid, 2 when invalid.
//
// Content starting with "GOOD" is valid. Environment overrides for failure paths:
//
//	FAKE_VALIDATE_EXIT          exit immediately with this code and no stdout
//	FAKE_VALIDATE_SHA_MISMATCH  "1": report valid=true but a wrong sha256
//	FAKE_VALIDATE_SLEEP_MS      sleep before answering (to exercise timeouts)
//	FAKE_VALIDATE_STATE         optional dir; every call appends a JSON line to
//	                            <dir>/validate.log so tests can assert whether
//	                            existing evidence was re-validated on skip
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type video struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type result struct {
	Valid        bool     `json:"valid"`
	SHA256       string   `json:"sha256"`
	Size         int64    `json:"size"`
	DurationSec  float64  `json:"duration_sec"`
	Frames       int      `json:"frames"`
	Video        video    `json:"video"`
	DecodeErrors int      `json:"decode_errors"`
	DTSWarnings  int      `json:"dts_warnings"`
	BoxOK        bool     `json:"box_ok"`
	Reasons      []string `json:"reasons"`
}

func main() {
	file := flag.String("file", "", "")
	flag.Parse()
	logCall(*file)

	if code, _ := strconv.Atoi(os.Getenv("FAKE_VALIDATE_EXIT")); code != 0 {
		fmt.Fprintln(os.Stderr, "fake validate: forced exit")
		os.Exit(code)
	}
	if ms, _ := strconv.Atoi(os.Getenv("FAKE_VALIDATE_SLEEP_MS")); ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}

	b, err := os.ReadFile(*file)
	if err != nil {
		emit(result{Valid: false, Reasons: []string{"read failed"}})
		os.Exit(2)
	}
	sum := sha256.Sum256(b)
	if os.Getenv("FAKE_VALIDATE_SHA_MISMATCH") == "1" {
		sum = [32]byte{}
	}
	ok := strings.HasPrefix(string(b), "GOOD")
	r := result{
		Valid:        ok,
		SHA256:       hex.EncodeToString(sum[:]),
		Size:         int64(len(b)),
		DurationSec:  1.5,
		Frames:       30,
		Video:        video{Codec: "hevc", Width: 2880, Height: 1620},
		DecodeErrors: 0,
		DTSWarnings:  0,
		BoxOK:        ok,
		Reasons:      []string{},
	}
	if !ok {
		r.Reasons = []string{"fake invalid content"}
	}
	emit(r)
	if ok {
		os.Exit(0)
	}
	os.Exit(2)
}

func emit(r result) {
	b, _ := json.Marshal(r)
	fmt.Println(string(b))
}

func logCall(file string) {
	stateDir := os.Getenv("FAKE_VALIDATE_STATE")
	if stateDir == "" {
		return
	}
	line, _ := json.Marshal(map[string]any{
		"file": file,
		"at":   time.Now().UTC().Format(time.RFC3339Nano),
	})
	f, err := os.OpenFile(filepath.Join(stateDir, "validate.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
