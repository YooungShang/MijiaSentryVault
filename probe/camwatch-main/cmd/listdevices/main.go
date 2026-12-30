package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"camwatch/internal/config"
	"camwatch/internal/xiaomi/api"
	"camwatch/internal/xiaomi/auth"
)

// listdevices is a small local probe helper: after `camwatch login` has written
// the session file, it asks the Mi Home cloud for the device list and prints
// only the fields needed for G1 (did / model / name / region / online).
// It never prints cookies, tokens, local control tokens, or raw responses.
func main() {
	cfgPath := flag.String("config", "configs/camwatch.yaml", "path to config yaml")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(1)
	}
	p := auth.NewProvider(cfg.Xiaomi.SID, cfg.Xiaomi.SessionFile, cfg.Xiaomi.Username, cfg.Xiaomi.Password, cfg.Xiaomi.UserID, cfg.Xiaomi.PassToken)
	ctx := context.Background()
	if _, err := p.EnsureValid(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "auth:", err)
		os.Exit(1)
	}
	cl := p.Cloud()
	if cl == nil {
		fmt.Fprintln(os.Stderr, "auth: cloud not ready")
		os.Exit(1)
	}

	regions := map[string]bool{}
	for _, d := range cfg.Devices {
		r := strings.TrimSpace(d.Region)
		if r == "" {
			r = "cn"
		}
		regions[r] = true
	}
	for region := range regions {
		start := ""
		for page := 0; page < 100; page++ {
			params := fmt.Sprintf(`{"start_did":"%s","limit":200}`, start)
			raw, err := cl.Request(api.BaseURL(region), "/v2/home/device_list_page", params, nil)
			if err != nil {
				fmt.Fprintf(os.Stderr, "device list region=%s failed: %v\n", region, err)
				os.Exit(1)
			}
			var res struct {
				List []struct {
					DID      string `json:"did"`
					Name     string `json:"name"`
					Model    string `json:"model"`
					IsOnline bool   `json:"isOnline"`
					ParentID string `json:"parent_id"`
				} `json:"list"`
				HasMore      bool   `json:"has_more"`
				NextStartDID string `json:"next_start_did"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				fmt.Fprintf(os.Stderr, "device list decode failed: %v\n", err)
				os.Exit(1)
			}
			for _, d := range res.List {
				fmt.Printf("region=%s did=%s model=%s name=%q online=%v parent=%q\n", region, d.DID, d.Model, d.Name, d.IsOnline, d.ParentID)
			}
			if !res.HasMore || res.NextStartDID == "" || res.NextStartDID == start {
				break
			}
			start = res.NextStartDID
		}
	}
}
