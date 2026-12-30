// Fake sdprobe used only by evidence-agent tests. It mimics the CLI surface:
//
//	-action index -did DID -channel N -out DIR
//	-action fetch -start S -did DID -channel N -out DIR
//
// Behaviour is driven by environment variables:
//
//	FAKE_SD_STATE        directory for per-start attempt counters and invocation log (required)
//	FAKE_SD_INDEX_SRC    path whose bytes are copied to out/sd-index-chN.json
//	FAKE_SD_INDEX_EXIT   if non-zero, index exits with this code without writing
//	FAKE_SD_INDEX_FAIL_TIMES  if >0, only the first N index invocations fail
//	                     (with FAKE_SD_INDEX_EXIT, default 1); later ones succeed
//	FAKE_SD_INDEX_NOFILE if "1", index exits 0 without writing
//	FAKE_SD_FETCH_PLAN   JSON {"<start>":["ok"|"fail"|"invalid"|"nofile"|"sleep", ...]};
//	                     attempts beyond the list default to "ok"
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func main() {
	action := flag.String("action", "index", "")
	did := flag.String("did", "", "")
	out := flag.String("out", "", "")
	channel := flag.Uint("channel", 0, "")
	start := flag.Int64("start", 0, "")
	flag.Parse()

	if strings.TrimSpace(*did) == "" {
		fmt.Fprintln(os.Stderr, "fake sdprobe: -did is required")
		os.Exit(3)
	}

	stateDir := os.Getenv("FAKE_SD_STATE")
	if stateDir == "" {
		fmt.Fprintln(os.Stderr, "fake sdprobe: FAKE_SD_STATE not set")
		os.Exit(3)
	}
	logInvocation(stateDir, *action)

	switch *action {
	case "index":
		code, _ := strconv.Atoi(os.Getenv("FAKE_SD_INDEX_EXIT"))
		failTimes, _ := strconv.Atoi(os.Getenv("FAKE_SD_INDEX_FAIL_TIMES"))
		if failTimes > 0 {
			// Transient mode: only the first failTimes invocations fail, later
			// ones succeed even though FAKE_SD_INDEX_EXIT is set.
			if nextIndexAttempt(stateDir) <= failTimes {
				if code == 0 {
					code = 1
				}
				fmt.Fprintln(os.Stderr, "fake sdprobe: index forced transient failure")
				os.Exit(code)
			}
		} else if code != 0 {
			fmt.Fprintln(os.Stderr, "fake sdprobe: index forced failure")
			os.Exit(code)
		}
		if os.Getenv("FAKE_SD_INDEX_NOFILE") == "1" {
			return
		}
		data, err := os.ReadFile(os.Getenv("FAKE_SD_INDEX_SRC"))
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake sdprobe: index source:", err)
			os.Exit(3)
		}
		if err := os.MkdirAll(*out, 0o755); err != nil {
			os.Exit(3)
		}
		if err := os.WriteFile(filepath.Join(*out, fmt.Sprintf("sd-index-ch%d.json", *channel)), data, 0o600); err != nil {
			os.Exit(3)
		}
		return
	case "fetch":
		if *start <= 0 || *out == "" {
			fmt.Fprintln(os.Stderr, "fake sdprobe: bad fetch flags")
			os.Exit(3)
		}
		n := nextAttempt(stateDir, *start)
		behavior := behaviorFor(*start, n)
		if behavior == "sleep" {
			time.Sleep(60 * time.Second)
			behavior = "ok"
		}
		if err := os.MkdirAll(*out, 0o755); err != nil {
			os.Exit(3)
		}
		dst := filepath.Join(*out, fmt.Sprintf("clip_%d_ch%d.mp4", *start, *channel))
		switch behavior {
		case "fail":
			_ = os.WriteFile(dst, []byte(fmt.Sprintf("PARTIAL-fake-attempt-%d", n)), 0o600)
			fmt.Fprintln(os.Stderr, "fake sdprobe: fetch forced failure")
			os.Exit(1)
		case "nofile":
			return
		case "invalid":
			_ = os.WriteFile(dst, []byte(fmt.Sprintf("BAD-fake-attempt-%d", n)), 0o600)
		default:
			_ = os.WriteFile(dst, []byte(fmt.Sprintf("GOOD-fake-mp4-start-%d-attempt-%d", *start, n)), 0o600)
		}
		return
	default:
		fmt.Fprintln(os.Stderr, "fake sdprobe: unknown action")
		os.Exit(3)
	}
}

func nextAttempt(stateDir string, start int64) int {
	p := filepath.Join(stateDir, fmt.Sprintf("count_%d", start))
	n := 1
	if b, err := os.ReadFile(p); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			n = v + 1
		}
	}
	_ = os.WriteFile(p, []byte(strconv.Itoa(n)), 0o600)
	return n
}

func nextIndexAttempt(stateDir string) int {
	p := filepath.Join(stateDir, "count_index")
	n := 1
	if b, err := os.ReadFile(p); err == nil {
		if v, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			n = v + 1
		}
	}
	_ = os.WriteFile(p, []byte(strconv.Itoa(n)), 0o600)
	return n
}

func behaviorFor(start int64, attempt int) string {
	planRaw := os.Getenv("FAKE_SD_FETCH_PLAN")
	if planRaw == "" {
		return "ok"
	}
	var plan map[string][]string
	if err := json.Unmarshal([]byte(planRaw), &plan); err != nil {
		return "ok"
	}
	list := plan[strconv.FormatInt(start, 10)]
	if attempt >= 1 && attempt <= len(list) {
		return list[attempt-1]
	}
	return "ok"
}

func logInvocation(stateDir, action string) {
	line, _ := json.Marshal(map[string]any{
		"action": action,
		"args":   os.Args[1:],
		"at":     time.Now().UTC().Format(time.RFC3339Nano),
	})
	f, err := os.OpenFile(filepath.Join(stateDir, "invocations.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
