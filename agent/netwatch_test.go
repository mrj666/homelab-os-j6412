package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"homelab-agent/internal/config"
)

func TestParseMultiPing(t *testing.T) {
	out := `PING 223.5.5.5 (223.5.5.5): 56 data bytes
64 bytes from 223.5.5.5: seq=0 ttl=117 time=6.130 ms
64 bytes from 223.5.5.5: seq=1 ttl=117 time=6.530 ms
64 bytes from 223.5.5.5: seq=2 ttl=117 time=6.130 ms

--- 223.5.5.5 ping statistics ---
3 packets transmitted, 3 packets received, 0% packet loss
round-trip min/avg/max = 6.130/6.263/6.530 ms`

	avg, maxMs, jitter, loss, ok := parseMultiPing(out)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if avg < 6.2 || avg > 6.3 {
		t.Fatalf("unexpected avg: %v", avg)
	}
	if maxMs != 6.5 {
		t.Fatalf("unexpected maxMs: %v", maxMs)
	}
	if jitter != 0.4 {
		t.Fatalf("unexpected jitter: %v", jitter)
	}
	if loss != 0 {
		t.Fatalf("unexpected loss: %v", loss)
	}

	_, _, _, loss2, ok2 := parseMultiPing("3 packets transmitted, 0 packets received, 100% packet loss")
	if ok2 || loss2 != 100 {
		t.Fatalf("expected timeout loss=100 ok=false, got loss=%v ok=%v", loss2, ok2)
	}
}

func TestNetwatchMonitorTargetsAndAlerting(t *testing.T) {
	dir := t.TempDir()
	site := &config.SiteConfig{
		APNodes: []config.APNode{
			{ID: "ap-main", Name: "主 AP", IP: "192.0.2.2"},
		},
		NetwatchTargets: []config.NetwatchTargetConfig{
			{ID: "lan-nas", Name: "测试 NAS", Host: "192.0.2.5", Group: "lan", Kind: "icmp"},
		},
	}

	m := NewNetwatchMonitor(dir, site)
	snap := m.Snapshot("1h")
	if !snap.OK || len(snap.Targets) < 8 {
		t.Fatalf("unexpected initial snapshot: ok=%v targets=%d", snap.OK, len(snap.Targets))
	}

	now := time.Now()
	m.mu.Lock()
	m.evaluateAlertLocked(NetwatchMetric{
		ID: "lan-nas", Name: "测试 NAS", Group: "lan", OK: false, LossPct: 100, Status: "down",
	}, now)
	lat := 2.4
	m.evaluateAlertLocked(NetwatchMetric{
		ID: "lan-nas", Name: "测试 NAS", Group: "lan", OK: true, LatencyMs: &lat, LossPct: 0, Status: "ok",
	}, now.Add(time.Second))
	m.mu.Unlock()

	snap2 := m.Snapshot("24h")
	if len(snap2.Events) != 2 {
		t.Fatalf("expected 2 events (down + recovery), got %d", len(snap2.Events))
	}
	if snap2.Events[0].Severity != "info" || snap2.Events[1].Severity != "error" {
		t.Fatalf("unexpected event severities: %+v", snap2.Events)
	}

	// Verify persistence roundtrip.
	m.flushToDisk()
	m2 := NewNetwatchMonitor(dir, site)
	if len(m2.Snapshot("24h").Events) != 2 {
		t.Fatalf("expected persisted events after reload")
	}
}

func TestNetwatchRoutes(t *testing.T) {
	a := &Agent{
		sub: agentSubsystems{
			netwatch: NewNetwatchMonitor(t.TempDir(), nil),
		},
	}
	mux := http.NewServeMux()
	(monitoringRoutes{a}).register(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/netwatch/status?range=6h", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var body NetwatchSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if !body.OK || body.Range != "6h" {
		t.Fatalf("unexpected response: %+v", body)
	}
}
