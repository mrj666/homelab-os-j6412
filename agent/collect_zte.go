package main

import (
	"fmt"
	"strings"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/deco"
	"homelab-agent/internal/zte"
)

func zteNode(site *config.SiteConfig, u zte.Unit) (config.APNode, bool) {
	if ap, ok := site.APByMAC(u.MAC); ok {
		return ap, true
	}
	for _, ap := range site.APNodes {
		if u.IP != "" && ap.IP == u.IP {
			return ap, true
		}
	}
	return config.APNode{}, false
}

func zteAPClients(site *config.SiteConfig, mesh zte.Mesh) map[string]apClientInfo {
	res := make(map[string]apClientInfo)
	instToNodeID := make(map[string]string, len(mesh.Units))
	nodeByInst := make(map[string]config.APNode, len(mesh.Units))

	for _, u := range mesh.Units {
		node, ok := zteNode(site, u)
		if ok && node.ID != "" {
			instToNodeID[u.InstID] = node.ID
			nodeByInst[u.InstID] = node
		}
	}

	for _, st := range mesh.Stations {
		if st.MAC == "" {
			continue
		}
		uplink := instToNodeID[st.ParentID]
		res[st.MAC] = apClientInfo{
			UplinkNode:    uplink,
			Band:          st.Band,
			SSID:          st.SSID,
			Hostname:      st.Name,
			Online:        st.Online,
			UptimeSec:     st.AssocTimeSec,
			SignalDbm:     st.RSSI,
			SNR:           st.SNR,
			LinkSpeedMbps: st.LinkSpeedMbps,
			RxMbps:        round4(st.RxMbps),
			TxMbps:        round4(st.TxMbps),
		}
	}

	// Register mesh units themselves so quiet wired APs stay accurately online
	// and carry their backhaul speed/topology in HomeLab OS.
	for _, u := range mesh.Units {
		node := nodeByInst[u.InstID]
		mac := u.MAC
		if node.MAC != "" {
			mac = strings.ToUpper(strings.TrimSpace(node.MAC))
		}
		if mac == "" {
			continue
		}
		if u.Role == "controller" {
			res[mac] = apClientInfo{
				UplinkNode:    config.RouterNode,
				Band:          "wired",
				SSID:          node.UplinkSSID,
				Hostname:      u.Name,
				Online:        u.Online,
				LinkSpeedMbps: u.LinkSpeedMbps,
			}
			continue
		}
		parentID := instToNodeID[u.ParentID]
		if parentID == "" {
			parentID = node.UplinkNode
		}
		band, ssid := zteBackhaul(u)
		res[mac] = apClientInfo{
			UplinkNode:    parentID,
			Band:          band,
			SSID:          ssid,
			Hostname:      u.Name,
			Online:        u.Online,
			LinkSpeedMbps: u.LinkSpeedMbps,
		}
	}

	return res
}

func zteBackhaul(u zte.Unit) (band, ssid string) {
	if strings.EqualFold(u.AccessType, "ETH") {
		switch {
		case u.LinkSpeedMbps >= 1000:
			return "wired", fmt.Sprintf("ETH %gG", float64(u.LinkSpeedMbps)/1000)
		case u.LinkSpeedMbps > 0:
			return "wired", fmt.Sprintf("ETH %dM", u.LinkSpeedMbps)
		default:
			return "wired", "ETH"
		}
	}
	return "5g", "5G Mesh 回程"
}

func (a *Agent) ztePoller() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		start := time.Now()
		a.pollZTE()
		done := time.Now()
		for wait := true; wait; {
			select {
			case <-a.life.ctx.Done():
				return
			case now := <-ticker.C:
				wait = now.Sub(done) < decoPollPause(a.uiActive(), done.Sub(start))
			}
		}
	}
}

func (a *Agent) pollZTE() {
	site := activeSite()
	ap, ok := site.ZTEAP()
	if !ok {
		return
	}
	mesh, st := a.wireless.zte.Poll(a.life.ctx, ap.IP, ap.PasswordFile, time.Now())
	var clients map[string]apClientInfo
	state := deco.Failed
	switch st {
	case zte.StateOK:
		state = deco.OK
		clients = zteAPClients(site, mesh)
	case zte.StatePaused:
		state = deco.Paused
	}
	a.applyAPClients(clients, state, true)
	if st == zte.StateOK {
		radios := zteRadios(mesh)
		if len(radios) > 0 {
			now := time.Now()
			a.wireless.mu.Lock()
			a.wireless.cachedRadios = radios
			a.wireless.radiosChecked = now
			a.wireless.radiosSampled = now
			a.wireless.radiosUpdatedAt = now.In(cstZone).Format("15:04:05")
			a.wireless.mu.Unlock()
			if a.sub.radioHistory != nil {
				a.sub.radioHistory.Record(now, radios, clients)
			}
		}
	}
}

func zteRadios(mesh zte.Mesh) []RadioTelemetry {
	var ch24, ch5 int
	for _, u := range mesh.Units {
		if u.Role == "controller" || (ch24 == 0 && ch5 == 0) {
			if u.Channel24g > 0 {
				ch24 = u.Channel24g
			}
			if u.Channel5g > 0 {
				ch5 = u.Channel5g
			}
		}
	}

	type bandAgg struct {
		ssid       string
		clients    int
		maxRate    float64
		noiseSum   int
		noiseCount int
	}
	aggs := map[string]*bandAgg{
		"5g":   {},
		"2.4g": {},
		"iot":  {},
	}
	for _, st := range mesh.Stations {
		agg, ok := aggs[st.Band]
		if !ok {
			continue
		}
		agg.clients++
		if agg.ssid == "" && st.SSID != "" {
			agg.ssid = st.SSID
		}
		if float64(st.LinkSpeedMbps) > agg.maxRate {
			agg.maxRate = float64(st.LinkSpeedMbps)
		}
		if st.RSSI < 0 && st.SNR > 0 {
			nf := st.RSSI - st.SNR
			if nf >= -110 && nf <= -70 {
				agg.noiseSum += nf
				agg.noiseCount++
			}
		}
	}

	avgNoise := func(a *bandAgg) int {
		if a.noiseCount == 0 {
			return -95
		}
		return a.noiseSum / a.noiseCount
	}

	var out []RadioTelemetry
	if ch5 > 0 || aggs["5g"].clients > 0 {
		a5 := aggs["5g"]
		ssid := a5.ssid
		if ssid == "" {
			ssid = "WLAN 5G"
		}
		out = append(out, RadioTelemetry{
			Iface:         "zte-5g",
			SSID:          ssid,
			Band:          "5g",
			Channel:       ch5,
			FreqGHz:       zteChannelFreqGHz("5g", ch5),
			NoiseFloorDbm: avgNoise(a5),
			MaxRateMbps:   a5.maxRate,
			StrongestDbm:  -100,
			ClientsCount:  a5.clients,
		})
	}
	if ch24 > 0 || aggs["2.4g"].clients > 0 {
		a24 := aggs["2.4g"]
		ssid := a24.ssid
		if ssid == "" {
			ssid = "WLAN 2.4G"
		}
		out = append(out, RadioTelemetry{
			Iface:         "zte-24g",
			SSID:          ssid,
			Band:          "2.4g",
			Channel:       ch24,
			FreqGHz:       zteChannelFreqGHz("2.4g", ch24),
			NoiseFloorDbm: avgNoise(a24),
			MaxRateMbps:   a24.maxRate,
			StrongestDbm:  -100,
			ClientsCount:  a24.clients,
		})
	}
	if aggs["iot"].clients > 0 {
		ai := aggs["iot"]
		ssid := ai.ssid
		if ssid == "" {
			ssid = "IoT WLAN"
		}
		out = append(out, RadioTelemetry{
			Iface:         "zte-iot",
			SSID:          ssid,
			Band:          "iot",
			Channel:       ch24,
			FreqGHz:       zteChannelFreqGHz("2.4g", ch24),
			NoiseFloorDbm: avgNoise(ai),
			MaxRateMbps:   ai.maxRate,
			StrongestDbm:  -100,
			ClientsCount:  ai.clients,
		})
	}
	return out
}

func zteChannelFreqGHz(band string, ch int) string {
	if ch <= 0 {
		return ""
	}
	if band == "5g" {
		return fmt.Sprintf("%.3f", float64(5000+ch*5)/1000.0)
	}
	if ch == 14 {
		return "2.484"
	}
	return fmt.Sprintf("%.3f", float64(2407+ch*5)/1000.0)
}
