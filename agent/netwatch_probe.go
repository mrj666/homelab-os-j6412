package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"homelab-agent/internal/sysx"
)

func (m *NetwatchMonitor) probeRound(ctx context.Context, includeSlow bool) {
	m.mu.Lock()
	if m.probing {
		m.mu.Unlock()
		return
	}
	m.probing = true
	targets := append([]NetwatchTarget(nil), m.targets...)
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.probing = false
		m.mu.Unlock()
	}()

	results := make([]NetwatchMetric, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		if !includeSlow && t.Kind != "icmp" {
			continue
		}
		wg.Add(1)
		go func(idx int, target NetwatchTarget) {
			defer recoverTask("netwatch-probe")
			defer wg.Done()
			results[idx] = m.probeOne(ctx, target)
		}(i, t)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	now := time.Now()
	nowMs := now.UnixMilli()

	m.mu.Lock()
	defer m.mu.Unlock()

	hasAnomaly := false
	for _, r := range results {
		if r.ID == "" {
			continue
		}
		m.latest[r.ID] = r
		m.evaluateAlertLocked(r, now)
		if !r.OK || r.LossPct > 0 {
			hasAnomaly = true
		}
	}
	m.lastProbeAt = nowMs

	// Always record every 15s ICMP round (and immediately on any anomaly/outage) so brief disconnects are never missed.
	if hasAnomaly || includeSlow || len(m.samples) == 0 || nowMs-m.samples[len(m.samples)-1].At >= 14000 {
		latMap := make(map[string]float64, len(m.latest))
		lossMap := make(map[string]float64)
		for _, t := range m.targets {
			cur, ok := m.latest[t.ID]
			if !ok || cur.Status == "pending" {
				continue
			}
			if cur.LatencyMs != nil {
				latMap[t.ID] = *cur.LatencyMs
			}
			if cur.LossPct > 0 {
				lossMap[t.ID] = cur.LossPct
			}
		}
		if len(latMap) > 0 || len(lossMap) > 0 {
			m.samples = append(m.samples, NetwatchSample{At: nowMs, Latency: latMap, Loss: lossMap})
			cutoff := now.Add(-netwatchRetention).UnixMilli()
			trim := 0
			for trim < len(m.samples) && m.samples[trim].At < cutoff {
				trim++
			}
			if trim > 0 {
				m.samples = append([]NetwatchSample(nil), m.samples[trim:]...)
			}
			if len(m.samples) > netwatchMaxSamples {
				m.samples = compactOldNetwatchSamples(m.samples, now.Add(-24*time.Hour).UnixMilli(), netwatchMaxSamples)
			}
			m.dirty = true
		}
	}
}

// compactOldNetwatchSamples keeps the recent 24h at full density and thins older samples (>24h)
// while preserving any sample that recorded packet loss or outage.
func compactOldNetwatchSamples(in []NetwatchSample, recentCutoffMs int64, limit int) []NetwatchSample {
	if len(in) <= limit {
		return in
	}
	split := 0
	for split < len(in) && in[split].At < recentCutoffMs {
		split++
	}
	oldPart := in[:split]
	recentPart := in[split:]
	budget := limit - len(recentPart)
	if budget <= 0 {
		return append([]NetwatchSample(nil), in[len(in)-limit:]...)
	}
	compactedOld := downsampleNetwatch(oldPart, budget)
	out := make([]NetwatchSample, 0, len(compactedOld)+len(recentPart))
	out = append(out, compactedOld...)
	out = append(out, recentPart...)
	return out
}

func (m *NetwatchMonitor) probeOne(ctx context.Context, t NetwatchTarget) NetwatchMetric {
	base := NetwatchMetric{
		ID: t.ID, Name: t.Name, Host: t.Host, Group: t.Group, Kind: t.Kind, UpdatedAt: time.Now().UnixMilli(),
	}

	switch t.Kind {
	case "icmp":
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := sysx.Command(c, "ping", "-c", "3", "-W", "1", t.Host).CombinedOutput()
		avg, maxMs, jitter, lossPct, ok := parseMultiPing(string(out))
		base.LossPct = lossPct
		base.OK = ok
		if ok {
			base.LatencyMs = &avg
			base.MaxMs = &maxMs
			base.JitterMs = &jitter
			base.Status = classifyStatus(t.Group, t.ID, avg, lossPct)
		} else {
			base.Status = "down"
			if err != nil {
				base.Detail = "ping timeout"
			}
		}
		return base

	case "http", "http_proxy":
		client := m.directClient
		if t.Kind == "http_proxy" {
			client = m.proxyClient
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Host, nil)
		if err != nil {
			base.Status = "down"
			base.LossPct = 100
			base.Detail = err.Error()
			return base
		}
		req.Header.Set("User-Agent", "HomeLab-Netwatch/1.0")
		start := time.Now()
		resp, err := client.Do(req)
		elapsed := sysx.Round1(float64(time.Since(start).Microseconds()) / 1000.0)
		if err != nil {
			base.Status = "down"
			base.LossPct = 100
			base.Detail = "connect failed"
			return base
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			base.OK = true
			base.LatencyMs = &elapsed
			base.LossPct = 0
			base.Status = classifyStatus(t.Group, t.ID, elapsed, 0)
			base.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		} else {
			base.OK = false
			base.LossPct = 100
			base.Status = "down"
			base.Detail = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return base

	case "dns":
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		r := &net.Resolver{
			PreferGo: true,
			Dial: func(dctx context.Context, network, address string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dctx, "udp", t.Host)
			},
		}
		start := time.Now()
		addrs, err := r.LookupHost(c, "www.bilibili.com")
		elapsed := sysx.Round1(float64(time.Since(start).Microseconds()) / 1000.0)
		if err != nil || len(addrs) == 0 {
			base.Status = "down"
			base.LossPct = 100
			base.Detail = "dns failed"
			return base
		}
		base.OK = true
		base.LatencyMs = &elapsed
		base.LossPct = 0
		base.Status = classifyStatus("dns", t.ID, elapsed, 0)
		base.Detail = addrs[0]
		return base
	}

	base.Status = "pending"
	return base
}

func classifyStatus(group, id string, ms float64, lossPct float64) string {
	if lossPct >= 100 {
		return "down"
	}
	if id == "isp-cf" {
		if lossPct >= 67 || ms >= 380 {
			return "warn"
		}
		return "ok"
	}
	if lossPct > 0 {
		return "warn"
	}
	switch group {
	case "lan":
		if ms >= 20 {
			return "warn"
		}
	case "isp":
		if ms >= 60 {
			return "warn"
		}
	case "http":
		if ms >= 1200 {
			return "warn"
		}
	case "dns":
		if ms >= 120 {
			return "warn"
		}
	}
	return "ok"
}

var (
	rePingTime = regexp.MustCompile(`time=([0-9]+(?:\.[0-9]+)?)\s*ms`)
	rePingLoss = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)%\s*packet loss`)
)

// parseMultiPing extracts avg/max/jitter/loss from BusyBox or iputils `ping -c 3` output.
func parseMultiPing(out string) (avg, maxMs, jitter, lossPct float64, ok bool) {
	lossPct = 100
	if m := rePingLoss.FindStringSubmatch(out); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			lossPct = sysx.Round1(v)
		}
	}

	matches := rePingTime.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		return 0, 0, 0, lossPct, false
	}

	times := make([]float64, 0, len(matches))
	var sum float64
	for _, m := range matches {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v >= 0 {
			times = append(times, v)
			sum += v
			if v > maxMs {
				maxMs = v
			}
		}
	}
	if len(times) == 0 {
		return 0, 0, 0, lossPct, false
	}

	avg = sysx.Round1(sum / float64(len(times)))
	maxMs = sysx.Round1(maxMs)
	if len(times) > 1 {
		var diffSum float64
		for i := 1; i < len(times); i++ {
			diffSum += math.Abs(times[i] - times[i-1])
		}
		jitter = sysx.Round1(diffSum / float64(len(times)-1))
	}
	if lossPct == 100 && len(times) > 0 {
		lossPct = 0
	}
	return avg, maxMs, jitter, lossPct, true
}
