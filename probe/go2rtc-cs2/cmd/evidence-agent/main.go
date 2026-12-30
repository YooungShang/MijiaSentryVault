// Command evidence-agent is the minimal automated evidence loop for CS2 SD clips:
// events.json -> SD index match -> serial sdprobe fetch -> clip-validate -> retry /
// quarantine -> manifest + run-report.
//
// Exit codes: 0 all events success/skipped, 1 at least one event failed (including
// failed_no_clip), 2 bad arguments or a fatal error (events/index/report).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const (
	defaultEventsPath  = "probe/cs2/events.json"
	defaultOutDir      = "probe/cs2/evidence-run"
	defaultSDProbe     = "probe/bin/sdprobe.exe"
	defaultValidate    = "probe/bin/clip-validate.exe"
	defaultMaxRetries  = 3
	defaultChannel     = 0
	defaultCallTimeout = 180 * time.Second
)

type config struct {
	eventsPath  string
	outDir      string
	sdprobe     string
	validate    string
	maxRetries  int
	channel     uint
	callTimeout time.Duration
}

func (c config) check() error {
	if strings.TrimSpace(c.eventsPath) == "" {
		return errors.New("-events must not be empty")
	}
	if strings.TrimSpace(c.outDir) == "" {
		return errors.New("-out must not be empty")
	}
	if strings.TrimSpace(c.sdprobe) == "" {
		return errors.New("-sdprobe must not be empty")
	}
	if strings.TrimSpace(c.validate) == "" {
		return errors.New("-validate must not be empty")
	}
	if c.maxRetries < 1 {
		return fmt.Errorf("-max-retries must be >= 1, got %d", c.maxRetries)
	}
	if c.callTimeout <= 0 {
		return fmt.Errorf("-call-timeout must be > 0, got %s", c.callTimeout)
	}
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is split out from main so tests can drive the whole workflow in-process.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("evidence-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg config
	fs.StringVar(&cfg.eventsPath, "events", defaultEventsPath, "events JSON path")
	fs.StringVar(&cfg.outDir, "out", defaultOutDir, "output directory")
	fs.StringVar(&cfg.sdprobe, "sdprobe", defaultSDProbe, "sdprobe executable path")
	fs.StringVar(&cfg.validate, "validate", defaultValidate, "clip-validate executable path")
	fs.IntVar(&cfg.maxRetries, "max-retries", defaultMaxRetries, "max fetch attempts per clip")
	fs.UintVar(&cfg.channel, "channel", defaultChannel, "SD storage channel")
	fs.DurationVar(&cfg.callTimeout, "call-timeout", defaultCallTimeout, "timeout for each sdprobe/validator call")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "evidence-agent: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}

	r, err := newRunner(cfg)
	if err != nil {
		fatal(stderr, "config", err)
		return 2
	}
	return r.run(stdout, stderr)
}
