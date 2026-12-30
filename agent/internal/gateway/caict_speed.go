package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/model"
	"homelab-agent/internal/sysx"
)

const caictBinaryPath = "/usr/local/bin/taierspeedtest"

func hasCaictBinary() bool {
	st, err := os.Stat(caictBinaryPath)
	return err == nil && !st.IsDir()
}

type caictResultItem struct {
	Region     string  `json:"region"`
	Family     string  `json:"family"`
	RTT        string  `json:"rtt"`
	MultiUp    string  `json:"multi_up"`
	MultiDown  string  `json:"multi_down"`
	MultiUpF   float64 `json:"multi_up_f"`
	MultiDownF float64 `json:"multi_down_f"`
}

func readIfaceBytes(iface string) (uint64, uint64) {
	readVal := func(name string) uint64 {
		b, err := os.ReadFile("/sys/class/net/" + iface + "/statistics/" + name)
		if err != nil {
			return 0
		}
		v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		return v
	}
	return readVal("rx_bytes"), readVal("tx_bytes")
}

func detectWANIface() string {
	for _, name := range []string{"pppoe-wan", "eth0"} {
		if _, err := os.Stat("/sys/class/net/" + name + "/statistics/rx_bytes"); err == nil {
			return name
		}
	}
	return "eth0"
}

func parseRTTMs(raw string) float64 {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimSuffix(s, "ms")
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func runCaictWANTest(output *json.Encoder, site config.SpeedTestConfig) error {
	point := "北京电信"
	if len(site.PreferredRegions) > 0 && strings.TrimSpace(site.PreferredRegions[0]) != "" {
		point = strings.TrimSpace(site.PreferredRegions[0])
	}

	var encMu sync.Mutex
	emit := func(ev WANEvent) {
		encMu.Lock()
		_ = output.Encode(ev)
		encMu.Unlock()
	}

	emit(WANEvent{
		Phase:   "ping",
		Message: "正在连接中国信通院（全球网测）节点 " + point + "...",
	})

	wanIface := detectWANIface()
	startRx, startTx := readIfaceBytes(wanIface)
	startTime := time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()

	// Stream live WAN interface throughput samples while taierspeedtest runs.
	stopSample := make(chan struct{})
	var sampleWg sync.WaitGroup
	sampleWg.Add(1)
	go func() {
		defer func() { _ = recover() }()
		defer sampleWg.Done()
		prevRx, prevTx := startRx, startTx
		prevT := startTime
		ticker := time.NewTicker(450 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSample:
				return
			case now := <-ticker.C:
				rx, tx := readIfaceBytes(wanIface)
				dt := now.Sub(prevT).Seconds()
				if dt <= 0 {
					continue
				}
				rxMbps := 0.0
				if rx >= prevRx {
					rxMbps = sysx.Round1(float64(rx-prevRx) * 8 / 1e6 / dt)
				}
				txMbps := 0.0
				if tx >= prevTx {
					txMbps = sysx.Round1(float64(tx-prevTx) * 8 / 1e6 / dt)
				}
				ms := now.Sub(startTime).Milliseconds()
				if txMbps > rxMbps && txMbps >= 2.0 {
					emit(WANEvent{Phase: "up", SpeedSample: model.SpeedSample{Ms: ms, Mbps: txMbps}})
				} else if rxMbps >= 2.0 {
					emit(WANEvent{Phase: "down", SpeedSample: model.SpeedSample{Ms: ms, Mbps: rxMbps}})
				}
				prevRx, prevTx, prevT = rx, tx, now
			}
		}
	}()

	cmd := exec.CommandContext(ctx, caictBinaryPath,
		"--json",
		"--mode", "multi",
		"--no-image",
		"--no-ipv6",
		"--duration", "5",
		"--points", point,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	close(stopSample)
	sampleWg.Wait()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return errors.New("信通院测速执行失败: " + msg)
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	idx := bytes.IndexByte(raw, '[')
	if idx > 0 {
		raw = raw[idx:]
	}
	var items []caictResultItem
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return errors.New("信通院测速结果解析失败")
	}

	best := items[0]
	for _, it := range items[1:] {
		if it.MultiDownF > best.MultiDownF {
			best = it
		}
	}
	if best.MultiDownF <= 0 && best.MultiUpF <= 0 {
		return errors.New("信通院测速未返回有效速率")
	}

	endRx, endTx := readIfaceBytes(wanIface)
	var downBytes, upBytes int64
	if endRx > startRx {
		downBytes = int64(endRx - startRx)
	}
	if endTx > startTx {
		upBytes = int64(endTx - startTx)
	}

	rttMs := parseRTTMs(best.RTT)
	serverName := "中国信通院 · " + strings.TrimSpace(best.Region)
	return output.Encode(WANEvent{
		Phase: "done",
		Result: &model.SpeedTestResult{
			HasResult: true,
			Server:    serverName,
			ISP:       "CAICT",
			DownMbps:  sysx.Round1(best.MultiDownF),
			UpMbps:    sysx.Round1(best.MultiUpF),
			LatencyMs: sysx.Round1(rttMs),
			JitterMs:  0,
			DownBytes: downBytes,
			UpBytes:   upBytes,
			Timestamp: time.Now().In(cstZone).Format("15:04:05"),
		},
	})
}
