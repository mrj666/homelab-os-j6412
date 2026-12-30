package main

import (
	"encoding/json"
	"os"
	"strings"
	"time"

	"homelab-agent/internal/config"
)

const rememberedUplinksFile = "ap_uplinks.json"

type rememberedAPUplink struct {
	UplinkNode string `json:"uplinkNode"`
	Band       string `json:"band,omitempty"`
	SSID       string `json:"ssid,omitempty"`
	UpdatedAt  int64  `json:"updatedAt,omitempty"`
}

func (w *agentWirelessState) loadRememberedUplinks() {
	path := strings.TrimSpace(w.uplinksPath)
	if path == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return
	}
	var loaded map[string]rememberedAPUplink
	if err := json.Unmarshal(b, &loaded); err != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rememberedUplinks == nil {
		w.rememberedUplinks = make(map[string]rememberedAPUplink, len(loaded))
	}
	for mac, u := range loaded {
		key := strings.ToUpper(strings.TrimSpace(mac))
		if key == "" || u.UplinkNode == "" || u.UplinkNode == config.RouterNode {
			continue
		}
		w.rememberedUplinks[key] = u
	}
}

// updateRememberedUplinksLocked records every client's latest AP attachment under w.mu.
// Returns a copy to persist when any entry was added or changed.
func (w *agentWirelessState) updateRememberedUplinksLocked(clients map[string]apClientInfo, now time.Time) map[string]rememberedAPUplink {
	if w.rememberedUplinks == nil {
		w.rememberedUplinks = make(map[string]rememberedAPUplink)
	}
	changed := false
	nowUnix := now.Unix()
	for mac, info := range clients {
		key := strings.ToUpper(strings.TrimSpace(mac))
		if key == "" || info.UplinkNode == "" || info.UplinkNode == config.RouterNode {
			continue
		}
		prev, exists := w.rememberedUplinks[key]
		if !exists || prev.UplinkNode != info.UplinkNode || prev.Band != info.Band || prev.SSID != info.SSID {
			w.rememberedUplinks[key] = rememberedAPUplink{
				UplinkNode: info.UplinkNode,
				Band:       info.Band,
				SSID:       info.SSID,
				UpdatedAt:  nowUnix,
			}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	out := make(map[string]rememberedAPUplink, len(w.rememberedUplinks))
	for k, v := range w.rememberedUplinks {
		out[k] = v
	}
	return out
}

func (w *agentWirelessState) saveRememberedUplinks(snapshot map[string]rememberedAPUplink) {
	if len(snapshot) == 0 {
		return
	}
	path := strings.TrimSpace(w.uplinksPath)
	if path == "" {
		return
	}
	b, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func snapshotRememberedUplinks(a *Agent) map[string]rememberedAPUplink {
	a.wireless.mu.Lock()
	defer a.wireless.mu.Unlock()
	if len(a.wireless.rememberedUplinks) == 0 {
		return nil
	}
	out := make(map[string]rememberedAPUplink, len(a.wireless.rememberedUplinks))
	for k, v := range a.wireless.rememberedUplinks {
		out[k] = v
	}
	return out
}
