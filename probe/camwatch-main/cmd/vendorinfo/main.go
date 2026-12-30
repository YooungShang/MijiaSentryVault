package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"camwatch/internal/config"
	"camwatch/internal/xiaomi/api"
	"camwatch/internal/xiaomi/auth"
	xcrypto "camwatch/internal/xiaomi/crypto"
	"github.com/google/uuid"
)

// vendorinfo prints only the non-secret vendor metadata needed to probe CS2
// remote connectivity (vendor id, p2p_id, init_string). It never prints keys.
func main() {
	cfgPath := flag.String("config", "configs/camwatch.yaml", "config")
	flag.Parse()
	cfg, err := config.Load(*cfgPath)
	if err != nil { fmt.Fprintln(os.Stderr, "config:", err); os.Exit(1) }
	if len(cfg.Devices) == 0 { fmt.Fprintln(os.Stderr, "no devices"); os.Exit(1) }
	d := cfg.Devices[0]
	p := auth.NewProvider(cfg.Xiaomi.SID, cfg.Xiaomi.SessionFile, cfg.Xiaomi.Username, cfg.Xiaomi.Password, cfg.Xiaomi.UserID, cfg.Xiaomi.PassToken)
	ctx := context.Background()
	if _, err := p.EnsureValid(ctx); err != nil { fmt.Fprintln(os.Stderr, "auth:", err); os.Exit(1) }
	cl := p.Cloud()
	if cl == nil { fmt.Fprintln(os.Stderr, "auth cloud not ready"); os.Exit(1) }
	c := api.New(p)
	_ = c.WakeUp(ctx, d.DID, d.Region)
	appPub, _, err := xcrypto.GenerateKey()
	if err != nil { fmt.Fprintln(os.Stderr, "key:", err); os.Exit(1) }
	raw, err := c.MissGetVendor(ctx, d.Region, d.DID, "TUTK_CS2_MTP", hex.EncodeToString(appPub), uuid.NewString())
	if err != nil { fmt.Fprintln(os.Stderr, "miss_get_vendor:", err); os.Exit(1) }
	var v struct {
		Vendor struct {
			ID     byte `json:"vendor"`
			Params struct {
				P2PID     string `json:"p2p_id"`
				InitString string `json:"init_string"`
				License   string `json:"license"`
				CRCKey    string `json:"crc_key"`
			} `json:"vendor_params"`
		} `json:"vendor"`
	}
	if err := json.Unmarshal(raw, &v); err != nil { fmt.Fprintln(os.Stderr, "decode:", err); os.Exit(1) }
	fmt.Printf("vendor=%d p2p_id=%s init_string=%s\n", v.Vendor.ID, v.Vendor.Params.P2PID, v.Vendor.Params.InitString)
	fmt.Printf("has_license=%v has_crc_key=%v raw_len=%d\n", v.Vendor.Params.License != "", v.Vendor.Params.CRCKey != "", len(raw))
}
