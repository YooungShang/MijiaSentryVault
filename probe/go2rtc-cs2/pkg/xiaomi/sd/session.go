// Package sd is a minimal SD-card probe for the fork's CS2 cloud connection.
// It ports the RDT assembler from xiaomi-camera-viewer (MIT) and implements
// only the catalogue read and original-MP4 fetch used by the G2/G3 probe.
package sd

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AlexxIT/go2rtc/pkg/xiaomi/miss"
	"github.com/AlexxIT/go2rtc/pkg/xiaomi/recordings"
)

const (
	indexTimeout = 45 * time.Second
	fileAckWait  = 8 * time.Second
	fileTimeout  = 60 * time.Second
)

type Session struct {
	client *miss.Client
	feed   chan rdtMessage
	done   chan struct{}
	reset  atomic.Bool
	debug  bool

	scrapeMu     sync.Mutex
	scrape       []byte
	scrapeRaw    []byte
	scrapeDirect []byte
	scrapeSkip4  []byte
	scrapeN      int
	scraping     atomic.Bool
}

func New(client *miss.Client) *Session {
	s := &Session{
		client: client,
		feed:   make(chan rdtMessage, 1024),
		done:   make(chan struct{}),
		debug:  os.Getenv("SD_DEBUG") == "1",
	}
	go rdtPump(client, s.done, func(msgs []rdtMessage, lines []string) {
		if s.debug {
			for _, l := range lines {
				fmt.Fprintln(os.Stderr, "rdt:", l)
			}
		}
		for _, m := range msgs {
			select {
			case s.feed <- m:
			default:
				if s.debug {
					fmt.Fprintf(os.Stderr, "rdt: feed full, drop cmd=%d len=%d\n", m.Cmd, len(m.Payload))
				}
			}
		}
	}, func(plain []byte) { s.scrapePlain(plain) }, func(raw []byte) { s.noteTap(raw) }, &s.reset)
	return s
}

func (s *Session) Close() {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}

func (s *Session) drainFeed() {
	for {
		select {
		case <-s.feed:
		default:
			return
		}
	}
}

func (s *Session) Recordings(channel uint32) ([]recordings.Clip, error) {
	s.drainFeed()
	if err := s.client.SendRDT(recordings.IndexCommand, recordings.IndexRequest(channel)); err != nil {
		return nil, fmt.Errorf("sd: ask index: %w", err)
	}
	deadline := time.NewTimer(indexTimeout)
	defer deadline.Stop()
	for {
		select {
		case msg := <-s.feed:
			if msg.Err != nil {
				return nil, msg.Err
			}
			if s.debug {
				fmt.Fprintf(os.Stderr, "sd: index feed cmd=%d len=%d\n", msg.Cmd, len(msg.Payload))
			}
			if msg.Cmd != recordings.IndexCommand {
				continue
			}
			clips, err := recordings.ParseIndex(msg.Payload)
			if err != nil {
				return nil, err
			}
			return clips, nil
		case <-deadline.C:
			return nil, fmt.Errorf("sd: no recording index after %s", indexTimeout)
		case <-s.done:
			return nil, fmt.Errorf("sd: session closed")
		}
	}
}

// FetchRecording asks for one original MP4 using the exact clip start second.
func (s *Session) FetchRecording(start int64, channel uint32) ([]byte, error) {
	if start <= 0 || start > int64(^uint32(0)) {
		return nil, fmt.Errorf("sd: invalid recording start %d", start)
	}
	s.drainFeed()
	s.beginScrape()
	defer s.endScrape()
	s.reset.Store(true)
	time.Sleep(30 * time.Millisecond)
	if err := s.client.SendRDT(recordings.FileCommand, recordings.FileRequest(uint32(start), channel)); err != nil {
		return nil, fmt.Errorf("sd: ask file: %w", err)
	}
	deadline := time.Now().Add(fileTimeout)
	ackDeadline := time.Now().Add(fileAckWait)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	largest := 0
	for {
		select {
		case msg := <-s.feed:
			if msg.Err != nil {
				return nil, msg.Err
			}
			if s.debug {
				fmt.Fprintf(os.Stderr, "sd: file feed cmd=%d len=%d\n", msg.Cmd, len(msg.Payload))
			}
			if msg.Cmd != recordings.FileCommand {
				continue
			}
			body := recordings.MP4FromRDT(msg.Payload)
			if len(msg.Payload) > largest {
				largest = len(msg.Payload)
			}
			// Only a file whose top-level boxes close exactly on its last
			// byte is accepted. LooksLikeMP4 alone matched files whose mdat
			// claimed four bytes more than were present.
			if mp4Complete(body) && len(body) > 4096 {
				return body, nil
			}
		case <-tick.C:
			body, sizes, total := s.bestScrape()
			if total > largest {
				largest = total
			}
			if time.Now().After(ackDeadline) && total <= 64 {
				return nil, fmt.Errorf("sd: camera acknowledged the request but sent no file (%s)", sizes)
			}
			if time.Now().After(deadline) {
				if os.Getenv("SD_DUMP") == "1" {
					s.dumpCandidates()
				}
				// Same rule as the viewer: a scrape candidate is only accepted
				// at the deadline, because an MP4 header (ftyp/moov) can arrive
				// long before the mdat is complete.
				if mp4Complete(body) && len(body) > 4096 {
					return body, nil
				}
				return nil, fmt.Errorf("sd: no recording file after %s (%s, %d chunks, largest=%d)", fileTimeout, sizes, s.scrapeChunks(), largest)
			}
		case <-s.done:
			return nil, fmt.Errorf("sd: session closed")
		}
	}
}

func (s *Session) dumpCandidates() {
	s.scrapeMu.Lock()
	defer s.scrapeMu.Unlock()
	cands := map[string][]byte{
		"framed": s.scrape,
		"raw":    s.scrapeRaw,
		"direct": s.scrapeDirect,
		"skip4":  s.scrapeSkip4,
	}
	for name, data := range cands {
		_ = os.WriteFile("probe/cs2/debug-rdt-"+name+".bin", data, 0o600)
	}
}

func (s *Session) beginScrape() {
	s.scrapeMu.Lock()
	s.scrape, s.scrapeRaw, s.scrapeDirect, s.scrapeSkip4 = nil, nil, nil, nil
	s.scrapeN = 0
	s.scrapeMu.Unlock()
	s.scraping.Store(true)
}

func (s *Session) endScrape() {
	s.scraping.Store(false)
	s.scrapeMu.Lock()
	s.scrape, s.scrapeRaw, s.scrapeDirect, s.scrapeSkip4 = nil, nil, nil, nil
	s.scrapeN = 0
	s.scrapeMu.Unlock()
}

func (s *Session) scrapePlain(plain []byte) {
	if !s.scraping.Load() {
		return
	}
	s.scrapeMu.Lock()
	s.scrape = append(s.scrape, plain...)
	s.scrapeMu.Unlock()
}

// noteTap mirrors the viewer's fallback collection for cases where the file
// reply is not framed like an RDT message header. Ported from
// xiaomi-camera-viewer (MIT).
func (s *Session) noteTap(raw []byte) {
	if !s.scraping.Load() {
		return
	}
	var direct, skip []byte
	if len(raw) >= 8 {
		direct, _ = s.client.DecodeRDT(raw)
	}
	if len(raw) >= 12 {
		skip, _ = s.client.DecodeRDT(raw[4:])
	}
	s.scrapeMu.Lock()
	s.scrapeRaw = append(s.scrapeRaw, raw...)
	s.scrapeDirect = append(s.scrapeDirect, direct...)
	s.scrapeSkip4 = append(s.scrapeSkip4, skip...)
	s.scrapeN++
	s.scrapeMu.Unlock()
}

func (s *Session) scrapeChunks() int {
	s.scrapeMu.Lock()
	defer s.scrapeMu.Unlock()
	return s.scrapeN
}

func (s *Session) bestScrape() (body []byte, sizes string, total int) {
	s.scrapeMu.Lock()
	defer s.scrapeMu.Unlock()
	cands := []struct {
		name string
		data []byte
	}{
		{"framed", s.scrape},
		{"raw", s.scrapeRaw},
		{"direct", s.scrapeDirect},
		{"skip4", s.scrapeSkip4},
	}
	var parts []string
	for _, c := range cands {
		total += len(c.data)
		mark := ""
		extracted := mp4Prefix(c.data)
		if extracted != nil {
			mark = "+ftyp"
			if len(extracted) > len(body) {
				body = extracted
				if s.debug {
					fmt.Fprintf(os.Stderr, "sd: bestScrape picks %s len=%d extracted=%d\n", c.name, len(c.data), len(extracted))
				}
			}
		}
		parts = append(parts, fmt.Sprintf("%s=%d%s", c.name, len(c.data), mark))
	}
	if body != nil {
		body = append([]byte(nil), body...)
	}
	return body, strings.Join(parts, " "), total
}
