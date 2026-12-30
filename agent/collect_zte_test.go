package main

import (
	"testing"

	"homelab-agent/internal/config"
	"homelab-agent/internal/zte"
)

func TestZTEAPClientsMapping(t *testing.T) {
	site := &config.SiteConfig{
		APNodes: []config.APNode{
			{ID: "zte-ap-1", Name: "问天 BE7200 Pro+", IP: "192.0.2.2", MAC: "02:00:00:00:00:02", Source: config.APSourceZTE, UplinkSSID: "ETH 2.5G"},
			{ID: "zte-ap-2", Name: "中兴 E2638", IP: "192.0.2.3", MAC: "02:00:00:00:00:03", IsMesh: true, UplinkNode: "zte-ap-1"},
		},
	}

	mesh := zte.Mesh{
		Units: []zte.Unit{
			{InstID: "MESH.CONTROLLER", Role: "controller", Name: "问天BE7200 Pro+", MAC: "02:00:00:00:00:02", IP: "192.0.2.2", Online: true},
			{InstID: "MESH.AGENT1", Role: "agent", Name: "E2638", MAC: "02:00:00:00:00:03", IP: "192.0.2.3", ParentID: "MESH.CONTROLLER", AccessType: "ETH", LinkSpeedMbps: 2500, Online: true},
		},
		Stations: []zte.Station{
			{MAC: "02:00:00:00:00:24", Name: "AppleTV", ParentID: "MESH.AGENT1", SSID: "1601", Band: "5g", RSSI: -32, SNR: 65, LinkSpeedMbps: 1201, Online: true},
		},
	}

	got := zteAPClients(site, mesh)
	atv, ok := got["02:00:00:00:00:24"]
	if !ok {
		t.Fatal("missing AppleTV station")
	}
	if atv.UplinkNode != "zte-ap-2" || atv.Band != "5g" || atv.SignalDbm != -32 || atv.SNR != 65 || atv.LinkSpeedMbps != 1201 {
		t.Fatalf("unexpected AppleTV client info: %+v", atv)
	}

	ap2, ok := got["02:00:00:00:00:03"]
	if !ok {
		t.Fatal("missing zte-ap-2 backhaul entry")
	}
	if !ap2.Online || ap2.UplinkNode != "zte-ap-1" || ap2.SSID != "ETH 2.5G" || ap2.LinkSpeedMbps != 2500 {
		t.Fatalf("unexpected zte-ap-2 entry: %+v", ap2)
	}
}

func TestZTERadiosSynthesis(t *testing.T) {
	mesh := zte.Mesh{
		Units: []zte.Unit{
			{InstID: "MESH.CONTROLLER", Role: "controller", Channel24g: 1, Channel5g: 153, Online: true},
		},
		Stations: []zte.Station{
			{MAC: "02:00:00:00:00:24", Band: "5g", SSID: "1601", RSSI: -32, SNR: 65, LinkSpeedMbps: 1201, Online: true},
			{MAC: "02:00:00:00:00:25", Band: "iot", SSID: "1601-IOT", RSSI: -40, SNR: 56, LinkSpeedMbps: 96, Online: true},
		},
	}

	radios := zteRadios(mesh)
	if len(radios) != 3 {
		t.Fatalf("radios = %d, want 3 (5g, 2.4g, iot)", len(radios))
	}
	if radios[0].Band != "5g" || radios[0].Channel != 153 || radios[0].FreqGHz != "5.765" || radios[0].NoiseFloorDbm != -97 || radios[0].MaxRateMbps != 1201 || radios[0].ClientsCount != 1 {
		t.Fatalf("unexpected 5g radio: %+v", radios[0])
	}
	if radios[2].Band != "iot" || radios[2].SSID != "1601-IOT" || radios[2].Channel != 1 || radios[2].FreqGHz != "2.412" || radios[2].NoiseFloorDbm != -96 {
		t.Fatalf("unexpected iot radio: %+v", radios[2])
	}
}
