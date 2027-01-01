package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const (
	netwatchHistoryFile   = "netwatch-history.json"
	netwatchMaxSamples    = 6000 // up to 7d (dense recent + compacted older)
	netwatchRetention     = 7 * 24 * time.Hour
	netwatchMaxEvents     = 200
	netwatchAlertCooldown = 3 * time.Minute
	netwatchICMPInterval  = 15 * time.Second
	netwatchFlushInterval = 3 * time.Minute
	netwatchDefaultProxy  = "http://127.0.0.1:7890"
)

// NetwatchTarget describes a monitored endpoint across LAN, ISP, HTTP, or DNS.
type NetwatchTarget struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  string `json:"host"`
	Group string `json:"group"` // "lan" | "isp" | "http" | "dns"
	Kind  string `json:"kind"`  // "icmp" | "http" | "http_proxy" | "dns"
}

// NetwatchMetric is one measurement result for a single target.
type NetwatchMetric struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Host      string   `json:"host"`
	Group     string   `json:"group"`
	Kind      string   `json:"kind"`
	OK        bool     `json:"ok"`
	LatencyMs *float64 `json:"latencyMs,omitempty"`
	MaxMs     *float64 `json:"maxMs,omitempty"`
	JitterMs  *float64 `json:"jitterMs,omitempty"`
	LossPct   float64  `json:"lossPct"`
	Status    string   `json:"status"` // "ok" | "warn" | "down" | "pending"
	Detail    string   `json:"detail,omitempty"`
	UpdatedAt int64    `json:"updatedAt"`
}

// NetwatchSample is a timestamped slice of latency/loss values across targets.
type NetwatchSample struct {
	At      int64              `json:"at"` // unix ms
	Latency map[string]float64 `json:"latency"`
	Loss    map[string]float64 `json:"loss,omitempty"`
}

// NetwatchEvent records an automatically detected network anomaly or recovery.
type NetwatchEvent struct {
	ID       string `json:"id"`
	At       int64  `json:"at"`       // unix ms
	Severity string `json:"severity"` // "error" | "warn" | "info"
	TargetID string `json:"targetId"`
	Target   string `json:"target"`
	Group    string `json:"group"`
	Message  string `json:"message"`
}

// NetwatchSummary aggregates top-level KPIs for the network quality dashboard.
type NetwatchSummary struct {
	OverallStatus string   `json:"overallStatus"` // "ok" | "warn" | "down" | "pending"
	LanAvgMs      *float64 `json:"lanAvgMs,omitempty"`
	IspAvgMs      *float64 `json:"ispAvgMs,omitempty"`
	HttpAvgMs     *float64 `json:"httpAvgMs,omitempty"`
	DnsAvgMs      *float64 `json:"dnsAvgMs,omitempty"`
	MaxLossPct    float64  `json:"maxLossPct"`
	Events24h     int      `json:"events24h"`
	Probing       bool     `json:"probing"`
	LastProbeAt   int64    `json:"lastProbeAt"`
}

// NetwatchSnapshot is returned by GET /api/v1/netwatch/status.
type NetwatchSnapshot struct {
	OK      bool             `json:"ok"`
	Range   string           `json:"range"`
	Summary NetwatchSummary  `json:"summary"`
	Targets []NetwatchMetric `json:"targets"`
	Samples []NetwatchSample `json:"samples"`
	Events  []NetwatchEvent  `json:"events"`
}

type netwatchDiskState struct {
	Samples []NetwatchSample `json:"samples"`
	Events  []NetwatchEvent  `json:"events"`
}

// NetwatchMonitor runs periodic multi-target ICMP/HTTP/DNS quality probes and persists history.
type NetwatchMonitor struct {
	mu           sync.RWMutex
	dataDir      string
	targets      []NetwatchTarget
	latest       map[string]NetwatchMetric
	samples      []NetwatchSample
	events       []NetwatchEvent
	wasDown      map[string]bool
	lastAlertAt  map[string]time.Time
	lastProbeAt  int64
	probing      bool
	dirty        bool
	triggerCh    chan struct{}
	directClient *http.Client
	proxyClient  *http.Client
}

func buildNetwatchTargets(site *config.SiteConfig) []NetwatchTarget {
	var out []NetwatchTarget
	seen := make(map[string]bool)
	add := func(t NetwatchTarget) {
		t.ID = strings.TrimSpace(t.ID)
		t.Host = strings.TrimSpace(t.Host)
		if t.ID == "" || t.Host == "" || seen[t.ID] {
			return
		}
		seen[t.ID] = true
		out = append(out, t)
	}

	if site != nil {
		for _, ap := range site.APNodes {
			ip := strings.TrimSpace(ap.IP)
			if ip == "" {
				continue
			}
			name := strings.TrimSpace(ap.Name)
			if name == "" {
				name = ap.ID
			}
			add(NetwatchTarget{ID: "lan-" + ap.ID, Name: name, Host: ip, Group: "lan", Kind: "icmp"})
		}
		for _, custom := range site.NetwatchTargets {
			grp := custom.Group
			if grp == "" {
				grp = "lan"
			}
			kind := custom.Kind
			if kind == "" {
				kind = "icmp"
			}
			add(NetwatchTarget{ID: custom.ID, Name: custom.Name, Host: custom.Host, Group: grp, Kind: kind})
		}
	}

	add(NetwatchTarget{ID: "isp-ali", Name: "阿里 DNS", Host: "223.5.5.5", Group: "isp", Kind: "icmp"})
	add(NetwatchTarget{ID: "isp-tencent", Name: "腾讯 DNS", Host: "119.29.29.29", Group: "isp", Kind: "icmp"})
	add(NetwatchTarget{ID: "isp-cf", Name: "Cloudflare", Host: "1.1.1.1", Group: "isp", Kind: "icmp"})

	add(NetwatchTarget{ID: "http-bili", Name: "哔哩哔哩", Host: "https://www.bilibili.com", Group: "http", Kind: "http"})
	add(NetwatchTarget{ID: "http-vqq", Name: "腾讯视频", Host: "https://v.qq.com", Group: "http", Kind: "http"})
	add(NetwatchTarget{ID: "http-baidu", Name: "百度", Host: "https://www.baidu.com", Group: "http", Kind: "http"})
	add(NetwatchTarget{ID: "http-ytb", Name: "YouTube (代理)", Host: "https://www.youtube.com/generate_204", Group: "http", Kind: "http_proxy"})

	add(NetwatchTarget{ID: "dns-local", Name: "本机 DNS", Host: "127.0.0.1:53", Group: "dns", Kind: "dns"})
	add(NetwatchTarget{ID: "dns-ali", Name: "阿里公共 DNS", Host: "223.5.5.5:53", Group: "dns", Kind: "dns"})
	return out
}

func NewNetwatchMonitor(dataDir string, site *config.SiteConfig) *NetwatchMonitor {
	proxyURL, _ := url.Parse(netwatchDefaultProxy)
	m := &NetwatchMonitor{
		dataDir:     dataDir,
		targets:     buildNetwatchTargets(site),
		latest:      make(map[string]NetwatchMetric),
		wasDown:     make(map[string]bool),
		lastAlertAt: make(map[string]time.Time),
		triggerCh:   make(chan struct{}, 1),
		directClient: &http.Client{
			Timeout:   6 * time.Second,
			Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil},
		},
		proxyClient: &http.Client{
			Timeout:   6 * time.Second,
			Transport: &http.Transport{DisableKeepAlives: true, Proxy: http.ProxyURL(proxyURL)},
		},
	}
	for _, t := range m.targets {
		m.latest[t.ID] = NetwatchMetric{
			ID: t.ID, Name: t.Name, Host: t.Host, Group: t.Group, Kind: t.Kind, Status: "pending",
		}
	}
	m.loadFromDisk()
	return m
}

func (m *NetwatchMonitor) historyPath() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, netwatchHistoryFile)
}

func (m *NetwatchMonitor) loadFromDisk() {
	p := m.historyPath()
	if p == "" {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return
	}
	var disk netwatchDiskState
	if err := json.Unmarshal(b, &disk); err != nil {
		return
	}
	cutoff := time.Now().Add(-netwatchRetention).UnixMilli()
	for _, s := range disk.Samples {
		if s.At >= cutoff {
			m.samples = append(m.samples, s)
		}
	}
	if len(m.samples) > netwatchMaxSamples {
		m.samples = m.samples[len(m.samples)-netwatchMaxSamples:]
	}
	if len(disk.Events) > netwatchMaxEvents {
		disk.Events = disk.Events[:netwatchMaxEvents]
	}
	m.events = disk.Events
}

func (m *NetwatchMonitor) flushToDisk() {
	p := m.historyPath()
	if p == "" {
		return
	}
	m.mu.Lock()
	if !m.dirty {
		m.mu.Unlock()
		return
	}
	snap := netwatchDiskState{
		Samples: append([]NetwatchSample(nil), m.samples...),
		Events:  append([]NetwatchEvent(nil), m.events...),
	}
	m.dirty = false
	m.mu.Unlock()

	if b, err := json.Marshal(snap); err == nil {
		_ = sysx.Replace(p, b, 0o600, false)
	}
}

// TriggerProbeNow requests an immediate probe round without blocking.
func (m *NetwatchMonitor) TriggerProbeNow() {
	select {
	case m.triggerCh <- struct{}{}:
	default:
	}
}

// Run executes periodic probes until ctx is canceled.
func (m *NetwatchMonitor) Run(ctx context.Context) {
	if !installedRouter {
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.triggerCh:
				m.probeRound(ctx, true)
			}
		}
	}

	initTimer := time.NewTimer(4 * time.Second)
	defer initTimer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-initTimer.C:
		m.probeRound(ctx, true)
		m.flushToDisk()
	case <-m.triggerCh:
		m.probeRound(ctx, true)
	}

	icmpTick := time.NewTicker(netwatchICMPInterval)
	flushTick := time.NewTicker(netwatchFlushInterval)
	defer icmpTick.Stop()
	defer flushTick.Stop()

	round := 0
	for {
		select {
		case <-ctx.Done():
			m.flushToDisk()
			return
		case <-m.triggerCh:
			m.probeRound(ctx, true)
		case <-icmpTick.C:
			round++
			m.probeRound(ctx, round%2 == 0)
		case <-flushTick.C:
			m.flushToDisk()
		}
	}
}

func (m *NetwatchMonitor) evaluateAlertLocked(r NetwatchMetric, now time.Time) {
	keyDown := r.ID + ":down"
	keyHigh := r.ID + ":high"
	wasDown := m.wasDown[r.ID]

	if !r.OK || r.LossPct >= 100 {
		m.wasDown[r.ID] = true
		if m.canAlertLocked(keyDown, now) {
			msg := fmt.Sprintf("%s 不可达或 100%% 丢包", r.Name)
			if r.Detail != "" {
				msg += " (" + r.Detail + ")"
			}
			m.appendEventLocked(NetwatchEvent{
				ID: fmt.Sprintf("nw-%d-%s", now.UnixMilli(), r.ID), At: now.UnixMilli(),
				Severity: "error", TargetID: r.ID, Target: r.Name, Group: r.Group, Message: msg,
			})
		}
		return
	}

	if wasDown {
		m.wasDown[r.ID] = false
		latStr := ""
		if r.LatencyMs != nil {
			latStr = fmt.Sprintf("（当前 %.1f ms）", *r.LatencyMs)
		}
		m.appendEventLocked(NetwatchEvent{
			ID: fmt.Sprintf("nw-%d-%s-ok", now.UnixMilli(), r.ID), At: now.UnixMilli(),
			Severity: "info", TargetID: r.ID, Target: r.Name, Group: r.Group,
			Message: fmt.Sprintf("%s 已恢复连通%s", r.Name, latStr),
		})
	}

	lossThreshold := 30.0
	if r.ID == "isp-cf" {
		lossThreshold = 67.0
	}
	if r.LossPct >= lossThreshold {
		if m.canAlertLocked(keyHigh, now) {
			m.appendEventLocked(NetwatchEvent{
				ID: fmt.Sprintf("nw-%d-%s-loss", now.UnixMilli(), r.ID), At: now.UnixMilli(),
				Severity: "warn", TargetID: r.ID, Target: r.Name, Group: r.Group,
				Message: fmt.Sprintf("%s 检测到丢包 %.0f%%", r.Name, r.LossPct),
			})
		}
		return
	}

	if r.LatencyMs != nil {
		threshold := netwatchAlertThreshold(r.Group, r.ID)
		if *r.LatencyMs >= threshold && m.canAlertLocked(keyHigh, now) {
			m.appendEventLocked(NetwatchEvent{
				ID: fmt.Sprintf("nw-%d-%s-lat", now.UnixMilli(), r.ID), At: now.UnixMilli(),
				Severity: "warn", TargetID: r.ID, Target: r.Name, Group: r.Group,
				Message: fmt.Sprintf("%s 延迟突增至 %.1f ms（阈值 %.0f ms）", r.Name, *r.LatencyMs, threshold),
			})
		}
	}
}

func netwatchAlertThreshold(group, id string) float64 {
	if id == "isp-cf" {
		return 400.0
	}
	switch group {
	case "lan":
		return 25.0
	case "isp":
		return 80.0
	case "http":
		return 1800.0
	case "dns":
		return 200.0
	default:
		return 100.0
	}
}

func (m *NetwatchMonitor) canAlertLocked(key string, now time.Time) bool {
	if last, ok := m.lastAlertAt[key]; ok && now.Sub(last) < netwatchAlertCooldown {
		return false
	}
	m.lastAlertAt[key] = now
	return true
}

func (m *NetwatchMonitor) appendEventLocked(ev NetwatchEvent) {
	m.events = append([]NetwatchEvent{ev}, m.events...)
	if len(m.events) > netwatchMaxEvents {
		m.events = m.events[:netwatchMaxEvents]
	}
	m.dirty = true
}

// Snapshot returns the latest probe status, filtered history series, and anomaly timeline.
func (m *NetwatchMonitor) Snapshot(rangeKey string) NetwatchSnapshot {
	dur := time.Hour
	switch rangeKey {
	case "6h":
		dur = 6 * time.Hour
	case "24h":
		dur = 24 * time.Hour
	case "3d":
		dur = 72 * time.Hour
	case "7d":
		dur = 7 * 24 * time.Hour
	default:
		rangeKey = "1h"
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	targets := make([]NetwatchMetric, 0, len(m.targets))
	var lanVals, ispVals, httpVals, dnsVals []float64
	var maxLoss float64
	overall := "pending"
	hasAny, hasWarn, hasDown := false, false, false

	for _, t := range m.targets {
		cur := m.latest[t.ID]
		targets = append(targets, cur)
		if cur.Status == "pending" {
			continue
		}
		hasAny = true
		if cur.LossPct > maxLoss {
			maxLoss = cur.LossPct
		}
		if cur.Status == "down" && t.Kind != "http_proxy" {
			hasDown = true
		} else if cur.Status == "warn" || cur.Status == "down" {
			hasWarn = true
		}
		if cur.LatencyMs != nil {
			switch cur.Group {
			case "lan":
				lanVals = append(lanVals, *cur.LatencyMs)
			case "isp":
				ispVals = append(ispVals, *cur.LatencyMs)
			case "http":
				if t.Kind == "http" {
					httpVals = append(httpVals, *cur.LatencyMs)
				}
			case "dns":
				dnsVals = append(dnsVals, *cur.LatencyMs)
			}
		}
	}

	if hasAny {
		switch {
		case hasDown:
			overall = "down"
		case hasWarn:
			overall = "warn"
		default:
			overall = "ok"
		}
	}

	cutoff := time.Now().Add(-dur).UnixMilli()
	var filtered []NetwatchSample
	for _, s := range m.samples {
		if s.At >= cutoff {
			filtered = append(filtered, s)
		}
	}
	filtered = downsampleNetwatch(filtered, 180)

	cutoff24 := time.Now().Add(-24 * time.Hour).UnixMilli()
	events24h := 0
	for _, ev := range m.events {
		if ev.At >= cutoff24 && ev.Severity != "info" {
			events24h++
		}
	}

	events := append([]NetwatchEvent(nil), m.events...)
	if events == nil {
		events = []NetwatchEvent{}
	}
	if filtered == nil {
		filtered = []NetwatchSample{}
	}

	return NetwatchSnapshot{
		OK:    true,
		Range: rangeKey,
		Summary: NetwatchSummary{
			OverallStatus: overall,
			LanAvgMs:      avgFloatPtr(lanVals),
			IspAvgMs:      avgFloatPtr(ispVals),
			HttpAvgMs:     avgFloatPtr(httpVals),
			DnsAvgMs:      avgFloatPtr(dnsVals),
			MaxLossPct:    sysx.Round1(maxLoss),
			Events24h:     events24h,
			Probing:       m.probing,
			LastProbeAt:   m.lastProbeAt,
		},
		Targets: targets,
		Samples: filtered,
		Events:  events,
	}
}

func avgFloatPtr(vals []float64) *float64 {
	if len(vals) == 0 {
		return nil
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	v := sysx.Round1(sum / float64(len(vals)))
	return &v
}

func downsampleNetwatch(in []NetwatchSample, maxPts int) []NetwatchSample {
	if len(in) <= maxPts || maxPts < 2 {
		return in
	}
	// Preserve worst-case loss/outage samples within each bucket so brief outages never disappear.
	out := make([]NetwatchSample, 0, maxPts)
	bucketSize := float64(len(in)) / float64(maxPts)
	for i := 0; i < maxPts; i++ {
		start := int(math.Floor(float64(i) * bucketSize))
		end := int(math.Floor(float64(i+1) * bucketSize))
		if end <= start {
			end = start + 1
		}
		if end > len(in) {
			end = len(in)
		}
		best := in[end-1]
		bestLoss := maxSampleLoss(best)
		for j := start; j < end-1; j++ {
			if l := maxSampleLoss(in[j]); l > bestLoss {
				bestLoss = l
				best = in[j]
			}
		}
		out = append(out, best)
	}
	return out
}

func maxSampleLoss(s NetwatchSample) float64 {
	var maxL float64
	for _, v := range s.Loss {
		if v > maxL {
			maxL = v
		}
	}
	return maxL
}
