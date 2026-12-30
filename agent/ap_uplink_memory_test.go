package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"homelab-agent/internal/deco"
)

func TestRememberedAPUplinks_PersistsAndPreventsWiredFallback(t *testing.T) {
	tmp := t.TempDir()
	uplinksFile := filepath.Join(tmp, rememberedUplinksFile)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := &Agent{
		life: agentLifecycle{
			ctx:    ctx,
			cancel: cancel,
		},
		clients: agentClientIdentity{
			aliases:      make(map[string]string),
			clientModels: make(map[string]string),
		},
		wireless: agentWirelessState{
			apClients:         make(map[string]apClientInfo),
			rememberedUplinks: make(map[string]rememberedAPUplink),
			uplinksPath:       uplinksFile,
		},
	}

	iotMAC := "02:00:00:00:00:AA"
	wiredMAC := "02:00:00:00:00:BB"

	// 1. AP sees IoT device on ap-1 / iot / Lab-IOT
	a.applyAPClients(map[string]apClientInfo{
		iotMAC: {
			UplinkNode: "ap-1",
			Band:       "iot",
			SSID:       "Lab-IOT",
			Online:     true,
			SignalDbm:  -45,
		},
	}, deco.OK, true)

	// 2. Next poll: IoT device enters sleep and disappears from live AP table
	a.applyAPClients(map[string]apClientInfo{}, deco.OK, true)

	byMAC := map[string]*ClientTelemetry{
		iotMAC: {
			MAC:        iotMAC,
			IP:         "192.0.2.125",
			Hostname:   "sleepy-doorbell",
			Online:     true,
			Band:       "wired",
			UplinkNode: "router",
		},
		wiredMAC: {
			MAC:        wiredMAC,
			IP:         "192.0.2.4",
			Hostname:   "lab-switch",
			Online:     true,
			Band:       "wired",
			UplinkNode: "router",
		},
	}
	bestByIP := map[string]string{
		"192.0.2.125": iotMAC,
		"192.0.2.4":   wiredMAC,
	}

	list, _, _, _ := buildClientsAndIPv4Maps(a, byMAC, bestByIP, snapshotAPClients(a), map[string]bool{iotMAC: true, wiredMAC: true})
	byResult := make(map[string]ClientTelemetry, len(list))
	for _, c := range list {
		byResult[c.MAC] = c
	}

	gotIoT := byResult[iotMAC]
	if gotIoT.UplinkNode != "ap-1" || gotIoT.Band != "iot" || gotIoT.SSID != "Lab-IOT" {
		t.Fatalf("expected sleeping IoT client to keep remembered AP attachment, got uplink=%q band=%q ssid=%q", gotIoT.UplinkNode, gotIoT.Band, gotIoT.SSID)
	}
	gotWired := byResult[wiredMAC]
	if gotWired.UplinkNode != "router" || gotWired.Band != "wired" || gotWired.SSID != "有线直连 (ETH)" {
		t.Fatalf("expected true wired client to stay wired, got uplink=%q band=%q ssid=%q", gotWired.UplinkNode, gotWired.Band, gotWired.SSID)
	}

	// 3. Reload into a fresh Agent to verify disk persistence across restarts
	a2 := &Agent{
		wireless: agentWirelessState{
			apClients:         make(map[string]apClientInfo),
			rememberedUplinks: make(map[string]rememberedAPUplink),
			uplinksPath:       uplinksFile,
		},
	}
	a2.wireless.loadRememberedUplinks()
	rem := snapshotRememberedUplinks(a2)
	if u, ok := rem[iotMAC]; !ok || u.UplinkNode != "ap-1" || u.Band != "iot" || u.SSID != "Lab-IOT" || u.UpdatedAt == 0 {
		t.Fatalf("expected persisted uplink after reload, got %+v (ok=%v, now=%d)", u, ok, time.Now().Unix())
	}
}
