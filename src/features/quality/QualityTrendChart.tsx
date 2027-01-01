import { tr } from "../../i18n/index.ts";
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import type { NetwatchMetric, NetwatchRange, NetwatchSample } from "./netwatchApi";

const PALETTE = [
  "var(--u5-blue)",
  "var(--u5-ok)",
  "var(--u5-warn)",
  "var(--u5-bad)",
  "var(--u5-ink-2)",
];

function fmtAxisTime(ms: number, range: NetwatchRange): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  if (range === "3d" || range === "7d") {
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function buildSmoothSegment(pts: Array<{ x: number; y: number }>, minY: number, maxY: number): string {
  if (pts.length === 0) return "";
  if (pts.length === 1) return "";
  if (pts.length === 2) {
    return `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)} L ${pts[1].x.toFixed(1)} ${pts[1].y.toFixed(1)}`;
  }
  const clampY = (y: number) => Math.max(minY, Math.min(maxY, y));
  let d = `M ${pts[0].x.toFixed(1)} ${pts[0].y.toFixed(1)}`;
  for (let i = 0; i < pts.length - 1; i++) {
    const p0 = pts[Math.max(0, i - 1)];
    const p1 = pts[i];
    const p2 = pts[i + 1];
    const p3 = pts[Math.min(pts.length - 1, i + 2)];
    const cp1x = p1.x + (p2.x - p0.x) / 6;
    const cp1y = clampY(p1.y + (p2.y - p0.y) / 6);
    const cp2x = p2.x - (p3.x - p1.x) / 6;
    const cp2y = clampY(p2.y - (p3.y - p1.y) / 6);
    d += ` C ${cp1x.toFixed(1)} ${cp1y.toFixed(1)}, ${cp2x.toFixed(1)} ${cp2y.toFixed(1)}, ${p2.x.toFixed(1)} ${p2.y.toFixed(1)}`;
  }
  return d;
}

export function QualityTrendChart({
  targets,
  samples,
  range = "1h",
  compact = false,
}: {
  targets: NetwatchMetric[];
  samples: NetwatchSample[];
  range?: NetwatchRange;
  compact?: boolean;
}) {
  const wrapRef = useRef<HTMLDivElement>(null);
  const [measuredW, setMeasuredW] = useState(compact ? 340 : 720);
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);

  useLayoutEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const sync = () => {
      const w = Math.round(el.getBoundingClientRect().width);
      if (w > 140) setMeasuredW(w);
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const W = measuredW;
  const H = compact ? 168 : 196;
  const padL = compact ? 38 : 46;
  const padR = 14;
  const padT = 16;
  const padB = 24;
  const plotW = Math.max(100, W - padL - padR);
  const plotH = H - padT - padB;

  const xAt = (idx: number) =>
    samples.length <= 1 ? padL + plotW : padL + (idx / (samples.length - 1)) * plotW;

  const { maxVal, series, outageBands } = useMemo(() => {
    let rawMax = 0;
    for (const s of samples) {
      for (const t of targets) {
        const v = s.latency?.[t.id];
        if (typeof v === "number" && Number.isFinite(v) && v > rawMax) {
          rawMax = v;
        }
      }
    }
    const niceMax =
      rawMax <= 5
        ? 5
        : rawMax <= 10
          ? 10
          : rawMax <= 25
            ? 25
            : rawMax <= 50
              ? 50
              : rawMax <= 100
                ? 100
                : Math.ceil((rawMax * 1.15) / 50) * 50;

    const yAt = (v: number) =>
      padT + plotH - Math.max(0, Math.min(1, v / niceMax)) * plotH;

    // Detect samples where any target in this group experienced 100% loss/outage or partial loss.
    const bands: Array<{ x: number; w: number; severity: "down" | "loss" }> = [];
    const stepW = samples.length > 1 ? Math.max(4, plotW / (samples.length - 1)) : 8;
    samples.forEach((s, i) => {
      let hasDown = false;
      let hasLoss = false;
      for (const t of targets) {
        const loss = s.loss?.[t.id] ?? 0;
        const lat = s.latency?.[t.id];
        if (loss >= 100 || (lat == null && loss > 0)) {
          hasDown = true;
          break;
        }
        if (loss > 0) {
          hasLoss = true;
        }
      }
      if (hasDown || hasLoss) {
        const cx = xAt(i);
        bands.push({
          x: Math.max(padL, cx - stepW / 2),
          w: Math.min(stepW, padL + plotW - Math.max(padL, cx - stepW / 2)),
          severity: hasDown ? "down" : "loss",
        });
      }
    });

    // Build segmented paths so lines cleanly break across outages instead of bridging over them.
    const built = targets.map((t, tIdx) => {
      const color = PALETTE[tIdx % PALETTE.length];
      const segments: Array<Array<{ x: number; y: number }>> = [];
      let cur: Array<{ x: number; y: number }> = [];
      const dots: Array<{ x: number; y: number }> = [];

      samples.forEach((s, i) => {
        const loss = s.loss?.[t.id] ?? 0;
        const v = s.latency?.[t.id];
        if (typeof v === "number" && Number.isFinite(v) && loss < 100) {
          cur.push({ x: xAt(i), y: yAt(v) });
        } else {
          if (cur.length > 0) {
            segments.push(cur);
            cur = [];
          }
        }
      });
      if (cur.length > 0) segments.push(cur);

      const paths: string[] = [];
      for (const seg of segments) {
        if (seg.length === 1) {
          dots.push(seg[0]);
        } else {
          paths.push(buildSmoothSegment(seg, padT, padT + plotH));
        }
      }
      const lastSeg = segments[segments.length - 1];
      const last = lastSeg ? lastSeg[lastSeg.length - 1] : undefined;

      return { target: t, color, paths, dots, last };
    });

    return { maxVal: niceMax, series: built, outageBands: bands };
  }, [samples, targets, padL, padT, plotW, plotH]);

  const yTicks = [0, maxVal / 2, maxVal];
  const activeSample = hoverIdx != null && samples[hoverIdx] ? samples[hoverIdx] : null;

  return (
    <div ref={wrapRef} className="w-full">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-3 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-2)]">
          {series.map((s) => {
            const loss = activeSample
              ? (activeSample.loss?.[s.target.id] ?? 0)
              : s.target.lossPct;
            const val = activeSample
              ? activeSample.latency?.[s.target.id]
              : s.target.latencyMs;
            const isDown = loss >= 100 || (activeSample != null && val == null && loss > 0);
            return (
              <span key={s.target.id} className="inline-flex items-center gap-1.5">
                <span
                  className="inline-block h-2 w-2 rounded-full"
                  style={{ background: isDown ? "var(--u5-bad)" : s.color }}
                />
                <span>{s.target.name}</span>
                <span
                  className="u5-mono font-semibold"
                  style={{ color: isDown ? "var(--u5-bad)" : loss > 0 ? "var(--u5-warn)" : "var(--u5-ink)" }}
                >
                  {isDown
                    ? tr("断网")
                    : typeof val === "number"
                      ? loss > 0
                        ? tr("{0} ms / 丢包 {1}%", val.toFixed(1), loss.toFixed(0))
                        : `${val.toFixed(1)} ms`
                      : "—"}
                </span>
              </span>
            );
          })}
          {outageBands.length > 0 && (
            <span className="inline-flex items-center gap-1 text-[var(--u5-bad)]">
              <span
                className="inline-block h-2.5 w-2 rounded-[2px] opacity-35"
                style={{ background: "var(--u5-bad)" }}
              />
              <span>{tr("红带=断网/丢包")}</span>
            </span>
          )}
        </div>
        {activeSample && (
          <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
            {fmtAxisTime(activeSample.at, range)}
          </span>
        )}
      </div>

      {samples.length === 0 ? (
        <div className="flex h-[156px] items-center justify-center rounded-[12px] border border-dashed border-[var(--u5-border)] text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
          {tr("正在采集首批延迟样本，约 15 秒后自动绘制曲线…")}
        </div>
      ) : (
        <svg
          width="100%"
          height={H}
          viewBox={`0 0 ${W} ${H}`}
          className="block select-none overflow-visible"
          onMouseLeave={() => setHoverIdx(null)}
          onMouseMove={(e) => {
            if (samples.length < 2) return;
            const rect = e.currentTarget.getBoundingClientRect();
            const relX = e.clientX - rect.left - padL;
            const ratio = Math.max(0, Math.min(1, relX / plotW));
            setHoverIdx(Math.round(ratio * (samples.length - 1)));
          }}
        >
          {/* Outage / packet-loss vertical highlight bands */}
          {outageBands.map((b, i) => (
            <rect
              key={`band-${i}`}
              x={b.x}
              y={padT}
              width={Math.max(3, b.w)}
              height={plotH}
              fill={b.severity === "down" ? "var(--u5-bad)" : "var(--u5-warn)"}
              fillOpacity={b.severity === "down" ? 0.18 : 0.14}
            />
          ))}

          {yTicks.map((tick, i) => {
            const y = padT + plotH - (tick / maxVal) * plotH;
            return (
              <g key={i}>
                <line
                  x1={padL}
                  y1={y}
                  x2={padL + plotW}
                  y2={y}
                  stroke="var(--u5-hairline)"
                  strokeDasharray={i === 0 ? undefined : "3 3"}
                />
                <text
                  x={padL - 6}
                  y={y + 3.5}
                  textAnchor="end"
                  fontSize="10"
                  fill="var(--u5-ink-3)"
                  className="u5-mono"
                >
                  {tick >= 100 ? Math.round(tick) : tick.toFixed(0)}ms
                </text>
              </g>
            );
          })}

          {series.map((s) => (
            <g key={s.target.id}>
              {s.paths.map((d, idx) => (
                <path
                  key={idx}
                  d={d}
                  fill="none"
                  stroke={s.color}
                  strokeWidth={2}
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              ))}
              {s.dots.map((pt, idx) => (
                <circle key={`dot-${idx}`} cx={pt.x} cy={pt.y} r={2.5} fill={s.color} />
              ))}
              {s.last && (
                <circle cx={s.last.x} cy={s.last.y} r={3} fill={s.color} />
              )}
            </g>
          ))}

          {hoverIdx != null && samples[hoverIdx] && (
            <line
              x1={xAt(hoverIdx)}
              y1={padT}
              x2={xAt(hoverIdx)}
              y2={padT + plotH}
              stroke="var(--u5-ink-3)"
              strokeWidth={1}
              strokeDasharray="2 2"
            />
          )}

          {samples.length > 0 && (
            <>
              <text
                x={padL}
                y={H - 5}
                textAnchor="start"
                fontSize="10"
                fill="var(--u5-ink-3)"
                className="u5-mono"
              >
                {fmtAxisTime(samples[0].at, range)}
              </text>
              {samples.length > 2 && (
                <text
                  x={padL + plotW / 2}
                  y={H - 5}
                  textAnchor="middle"
                  fontSize="10"
                  fill="var(--u5-ink-3)"
                  className="u5-mono"
                >
                  {fmtAxisTime(samples[Math.floor(samples.length / 2)].at, range)}
                </text>
              )}
              <text
                x={padL + plotW}
                y={H - 5}
                textAnchor="end"
                fontSize="10"
                fill="var(--u5-ink-3)"
                className="u5-mono"
              >
                {fmtAxisTime(samples[samples.length - 1].at, range)}
              </text>
            </>
          )}
        </svg>
      )}
    </div>
  );
}
