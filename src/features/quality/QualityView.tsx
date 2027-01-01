import { tr } from "../../i18n/index.ts";
import { useCallback, useEffect, useMemo, useState } from "react";
import { pollVisible } from "../../engine/visiblePolling";
import { useCompactLayout } from "../../hooks/useCompactLayout";
import { CapsuleSeg, OutlineSeg } from "../../components/v5/UniFiPrimitives";
import { IconRefresh } from "../../components/v5/KubaiIcons";
import {
  fetchNetwatchStatus,
  triggerNetwatchProbe,
  type NetwatchGroup,
  type NetwatchMetric,
  type NetwatchRange,
  type NetwatchSample,
  type NetwatchSnapshot,
} from "./netwatchApi";
import { QualityTrendChart } from "./QualityTrendChart";

function fmtTimeFull(ms: number): string {
  if (!ms) return "—";
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function fmtMs(v?: number): string {
  if (typeof v !== "number" || !Number.isFinite(v)) return "—";
  return v >= 100 ? `${Math.round(v)} ms` : `${v.toFixed(1)} ms`;
}

function statusDotColor(status: NetwatchMetric["status"]): string {
  switch (status) {
    case "ok":
      return "var(--u5-ok)";
    case "warn":
      return "var(--u5-warn)";
    case "down":
      return "var(--u5-bad)";
    default:
      return "var(--u5-ink-3)";
  }
}

function statusLabel(status: NetwatchSnapshot["summary"]["overallStatus"]): string {
  switch (status) {
    case "ok":
      return tr("全链路平稳");
    case "warn":
      return tr("检测到波动");
    case "down":
      return tr("存在链路异常");
    default:
      return tr("初始化探测中");
  }
}

const RANGE_DURATION_MS: Record<NetwatchRange, number> = {
  "1h": 60 * 60 * 1000,
  "6h": 6 * 60 * 60 * 1000,
  "24h": 24 * 60 * 60 * 1000,
  "3d": 3 * 24 * 60 * 60 * 1000,
  "7d": 7 * 24 * 60 * 60 * 1000,
};

function fmtBucketTime(ms: number, range: NetwatchRange): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  if (range === "3d" || range === "7d") {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function TargetCard({
  target,
  samples,
  range,
}: {
  target: NetwatchMetric;
  samples: NetwatchSample[];
  range: NetwatchRange;
}) {
  const bucketCount = 48;
  const warnThreshold =
    target.id === "isp-cf"
      ? 380
      : target.group === "lan"
        ? 20
        : target.group === "isp"
          ? 60
          : target.group === "http"
            ? 1200
            : 120;
  const lossWarnThreshold = target.id === "isp-cf" ? 67 : 1;

  const { buckets, spanStartMs, spanEndMs } = useMemo(() => {
    const endMs = samples.length > 0 ? samples[samples.length - 1].at : Date.now();
    const durMs = RANGE_DURATION_MS[range];
    const startMs = endMs - durMs;
    const stepMs = durMs / bucketCount;

    const list: Array<{ state: "empty" | "ok" | "warn" | "down"; tip: string }> = Array.from(
      { length: bucketCount },
      (_, i) => ({
        state: "empty",
        tip: `${fmtBucketTime(startMs + i * stepMs, range)} - ${fmtBucketTime(startMs + (i + 1) * stepMs, range)}`,
      }),
    );

    for (const s of samples) {
      if (s.at < startMs || s.at > endMs) continue;
      const idx = Math.min(bucketCount - 1, Math.max(0, Math.floor((s.at - startMs) / stepMs)));
      const loss = s.loss?.[target.id] ?? 0;
      const lat = s.latency?.[target.id];
      if (lat == null && loss === 0) continue;

      let curState: "ok" | "warn" | "down" = "ok";
      if (loss >= 100 || lat == null) curState = "down";
      else if (loss >= lossWarnThreshold || lat >= warnThreshold) curState = "warn";

      const prev = list[idx].state;
      // Worst-case priority: down > warn > ok > empty
      const rank = { empty: 0, ok: 1, warn: 2, down: 3 } as const;
      if (rank[curState] > rank[prev]) {
        list[idx].state = curState;
        const label =
          curState === "down"
            ? tr("断网/超时")
            : curState === "warn"
              ? loss > 0
                ? tr("丢包 {0}%", loss.toFixed(0))
                : `${lat!.toFixed(1)} ms`
              : `${lat!.toFixed(1)} ms`;
        list[idx].tip = `${fmtBucketTime(s.at, range)} · ${label}`;
      }
    }
    return { buckets: list, spanStartMs: startMs, spanEndMs: endMs };
  }, [samples, range, target.id, warnThreshold]);

  return (
    <div className="u5-m-card flex flex-col gap-2.5 p-3.5">
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            <span
              className="inline-block h-2 w-2 shrink-0 rounded-full"
              style={{ background: statusDotColor(target.status) }}
            />
            <span className="truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
              {target.name}
            </span>
          </div>
          <div className="u5-mono mt-0.5 truncate text-[11px] text-[var(--u5-ink-3)]">
            {target.host.replace(/^https?:\/\//, "")}
          </div>
        </div>
        <div className="shrink-0 text-right">
          <div
            className="u5-mono text-[length:var(--u5-fs-md)] font-semibold"
            style={{
              color:
                target.status === "down"
                  ? "var(--u5-bad)"
                  : target.status === "warn"
                    ? "var(--u5-warn)"
                    : "var(--u5-ink)",
            }}
          >
            {target.status === "down" ? tr("超时") : fmtMs(target.latencyMs)}
          </div>
          <div className="u5-mono text-[11px] text-[var(--u5-ink-3)]">
            {target.kind === "icmp"
              ? tr("±{0}ms · 丢包 {1}%", (target.jitterMs ?? 0).toFixed(1), target.lossPct.toFixed(0))
              : target.detail || (target.ok ? "OK" : "—")}
          </div>
        </div>
      </div>

      {/* 48-bucket full-window worst-case status bar */}
      <div className="flex flex-col gap-1">
        <div className="flex h-3 items-end gap-[2px]">
          {buckets.map((b, i) => {
            const bg =
              b.state === "down"
                ? "var(--u5-bad)"
                : b.state === "warn"
                  ? "var(--u5-warn)"
                  : b.state === "ok"
                    ? "var(--u5-ok)"
                    : "var(--u5-hairline)";
            return (
              <span
                key={i}
                title={b.tip}
                className="h-full flex-1 rounded-[2px] opacity-85"
                style={{ background: bg }}
              />
            );
          })}
        </div>
        <div className="u5-mono flex items-center justify-between text-[11px] text-[var(--u5-ink-3)]">
          <span>{fmtBucketTime(spanStartMs, range)}</span>
          <span>{fmtBucketTime(spanEndMs, range)}</span>
        </div>
      </div>
    </div>
  );
}

const GROUP_SECTIONS: Array<{ id: NetwatchGroup; title: string; subtitle: string }> = [
  { id: "lan", title: tr("内网链路"), subtitle: tr("AP 与核心内网设备连通性，排查 Wi-Fi / 交换机抖动") },
  { id: "isp", title: tr("国内出口与国际基准"), subtitle: tr("运营商标杆延迟、抖动与微丢包") },
  { id: "http", title: tr("视频与网站 HTTP 响应"), subtitle: tr("国内视频站直连与代理链路访问耗时") },
  { id: "dns", title: tr("DNS 解析耗时"), subtitle: tr("本地与公共 DNS 域名解析速度") },
];

export function QualityView() {
  const compact = useCompactLayout();
  const [range, setRange] = useState<NetwatchRange>("1h");
  const [chartGroup, setChartGroup] = useState<NetwatchGroup>("isp");
  const [data, setData] = useState<NetwatchSnapshot | null>(null);
  const [probing, setProbing] = useState(false);

  const load = useCallback(
    async (signal?: AbortSignal) => {
      const next = await fetchNetwatchStatus(range, signal);
      if (next && !signal?.aborted) {
        setData(next);
      }
    },
    [range],
  );

  useEffect(() => {
    let ctl: AbortController | undefined;
    const stop = pollVisible(
      async () => {
        ctl = new AbortController();
        await load(ctl.signal);
      },
      () => ctl?.abort(),
      15000,
      true,
    );
    return () => stop();
  }, [load]);

  const handleProbeNow = async () => {
    setProbing(true);
    try {
      await triggerNetwatchProbe();
      window.setTimeout(() => {
        void load();
        setProbing(false);
      }, 2800);
    } catch (err) {
      console.warn("[QualityView] trigger probe failed:", err);
      setProbing(false);
    }
  };

  const targetsByGroup = useMemo(() => {
    const map: Record<NetwatchGroup, NetwatchMetric[]> = {
      lan: [],
      isp: [],
      http: [],
      dns: [],
    };
    for (const t of data?.targets ?? []) {
      if (map[t.group]) map[t.group].push(t);
    }
    return map;
  }, [data]);

  const summary = data?.summary;
  const chartTargets = targetsByGroup[chartGroup] ?? [];

  return (
    <div className="u5-page shrink-0 flex flex-col gap-4 pb-8">
      {/* Header & controls */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <span className="u5-sec-title">{tr("网络质量监测")}</span>
          <span className="inline-flex items-center gap-1.5 rounded-full border border-[var(--u5-border)] bg-[var(--u5-surface)] px-2.5 py-0.5 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-2)]">
            <span
              className="inline-block h-2 w-2 rounded-full"
              style={{
                background: statusDotColor(summary?.overallStatus ?? "pending"),
              }}
            />
            {statusLabel(summary?.overallStatus ?? "pending")}
          </span>
          {summary?.lastProbeAt ? (
            <span className="u5-mono hidden text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)] sm:inline">
              {tr("更新于")} {fmtTimeFull(summary.lastProbeAt)}
            </span>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {compact ? (
            <OutlineSeg
              ariaLabel={tr("时间跨度")}
              value={range}
              onChange={(v) => setRange(v as NetwatchRange)}
              options={[
                { id: "1h", label: tr("1小时") },
                { id: "6h", label: tr("6小时") },
                { id: "24h", label: tr("24小时") },
                { id: "3d", label: tr("3天") },
                { id: "7d", label: tr("7天") },
              ]}
            />
          ) : (
            <CapsuleSeg
              value={range}
              onChange={(v) => setRange(v as NetwatchRange)}
              options={[
                { id: "1h", label: tr("1小时") },
                { id: "6h", label: tr("6小时") },
                { id: "24h", label: tr("24小时") },
                { id: "3d", label: tr("3天") },
                { id: "7d", label: tr("7天") },
              ]}
            />
          )}
          <button
            type="button"
            disabled={probing}
            onClick={() => void handleProbeNow()}
            className="inline-flex items-center gap-1.5 rounded-full border border-[var(--u5-border)] bg-[var(--u5-surface)] px-3 py-1.5 text-[length:var(--u5-fs-xs)] font-medium text-[var(--u5-ink)] transition hover:border-[var(--u5-blue)] disabled:opacity-50"
          >
            <IconRefresh size={13} className={probing ? "animate-spin" : ""} />
            <span>{probing ? tr("探测中…") : tr("立即探测")}</span>
          </button>
        </div>
      </div>

      {/* Top 4-column KPI strip (matching HardwareThermalSection style) */}
      <section className="u5-m-card shrink-0 p-4">
        <div className="grid grid-cols-2 gap-y-3 divide-x divide-[var(--u5-border)] text-center sm:grid-cols-4">
          <div className="px-2">
            <div className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("内网平均延迟")}</div>
            <div className="u5-mono mt-0.5 text-[length:var(--u5-fs-lg)] font-semibold text-[var(--u5-ok)]">
              {fmtMs(summary?.lanAvgMs)}
            </div>
          </div>
          <div className="px-2">
            <div className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("国内出口延迟")}</div>
            <div className="u5-mono mt-0.5 text-[length:var(--u5-fs-lg)] font-semibold text-[var(--u5-blue)]">
              {fmtMs(summary?.ispAvgMs)}
            </div>
          </div>
          <div className="px-2">
            <div className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("视频站 HTTP")}</div>
            <div className="u5-mono mt-0.5 text-[length:var(--u5-fs-lg)] font-semibold text-[var(--u5-ink)]">
              {fmtMs(summary?.httpAvgMs)}
            </div>
          </div>
          <div className="px-2">
            <div className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("当前丢包 / 24h 异常")}</div>
            <div
              className={`u5-mono mt-0.5 text-[length:var(--u5-fs-lg)] font-semibold ${
                (summary?.maxLossPct ?? 0) > 0
                  ? "text-[var(--u5-bad)]"
                  : (summary?.events24h ?? 0) > 0
                    ? "text-[var(--u5-warn)]"
                    : "text-[var(--u5-ok)]"
              }`}
            >
              {tr("{0}% · {1} 次", (summary?.maxLossPct ?? 0).toFixed(0), summary?.events24h ?? 0)}
            </div>
          </div>
        </div>
      </section>

      {/* Latency trend chart card */}
      <section className="u5-m-card shrink-0 flex flex-col gap-3 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <span className="u5-sec-title">{tr("延迟趋势曲线")}</span>
            <p className="mt-0.5 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
              {tr("悬停曲线可查看精确时间点各节点延迟，对比定位卡顿来源")}
            </p>
          </div>
          <CapsuleSeg
            value={chartGroup}
            onChange={(v) => setChartGroup(v as NetwatchGroup)}
            options={[
              { id: "lan", label: tr("内网") },
              { id: "isp", label: tr("出口") },
              { id: "http", label: tr("视频/网页") },
              { id: "dns", label: tr("DNS") },
            ]}
          />
        </div>
        <QualityTrendChart
          targets={chartTargets}
          samples={data?.samples ?? []}
          range={range}
          compact={compact}
        />
      </section>

      {/* Grouped probe target matrices */}
      {GROUP_SECTIONS.map((sec) => {
        const list = targetsByGroup[sec.id];
        if (!list || list.length === 0) return null;
        return (
          <section key={sec.id} className="flex flex-col gap-2.5">
            <div className="flex flex-wrap items-baseline justify-between gap-1">
              <span className="u5-sec-title">{sec.title}</span>
              <span className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                {sec.subtitle}
              </span>
            </div>
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {list.map((t) => (
                <TargetCard key={t.id} target={t} samples={data?.samples ?? []} range={range} />
              ))}
            </div>
          </section>
        );
      })}

      {/* Anomaly event timeline */}
      <section className="u5-m-card shrink-0 flex flex-col gap-3 p-4">
        <div className="flex items-center justify-between">
          <span className="u5-sec-title">{tr("异常与卡顿溯源事件")}</span>
          <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
            {tr("保留近期 200 条")}
          </span>
        </div>
        {!data?.events || data.events.length === 0 ? (
          <div className="rounded-[12px] border border-dashed border-[var(--u5-border)] py-6 text-center text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
            {tr("当前链路平稳，暂未记录到丢包、超时或延迟突增事件")}
          </div>
        ) : (
          <div className="divide-y divide-[var(--u5-hairline)]">
            {data.events.slice(0, 30).map((ev) => (
              <div
                key={ev.id}
                className="flex flex-wrap items-center justify-between gap-2 py-2 text-[length:var(--u5-fs-xs)]"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <span
                    className="inline-block h-2 w-2 shrink-0 rounded-full"
                    style={{
                      background:
                        ev.severity === "error"
                          ? "var(--u5-bad)"
                          : ev.severity === "warn"
                            ? "var(--u5-warn)"
                            : "var(--u5-ok)",
                    }}
                  />
                  <span className="font-medium text-[var(--u5-ink)]">{ev.target}</span>
                  <span className="truncate text-[var(--u5-ink-2)]">{ev.message}</span>
                </div>
                <span className="u5-mono shrink-0 text-[var(--u5-ink-3)]">
                  {fmtTimeFull(ev.at)}
                </span>
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}
