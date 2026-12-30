import { tr } from "../../i18n/index.ts";
import { useLayoutEffect, useRef, useState } from "react";
import type { ThermalSample } from "../../types/network";

function fmtHourMin(ms: number): string {
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function buildSmoothPath(pts: Array<{ x: number; y: number }>, minY: number, maxY: number): string {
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

export function ThermalTrendChart({
  samples,
  tempC,
  powerW,
  compact = false,
}: {
  samples?: ThermalSample[];
  tempC?: number;
  powerW?: number;
  compact?: boolean;
}) {
  const wrapRef = useRef<HTMLDivElement>(null);
  const [measuredW, setMeasuredW] = useState(compact ? 340 : 640);

  useLayoutEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const sync = () => {
      const w = Math.round(el.getBoundingClientRect().width);
      if (w > 120) setMeasuredW(w);
    };
    sync();
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const list: ThermalSample[] =
    samples && samples.length > 0
      ? samples
      : tempC != null || powerW != null
        ? [{ at: Date.now(), tempC, powerW }]
        : [];

  if (list.length === 0) return null;

  const W = measuredW;
  const H = 136;
  const padL = compact ? 30 : 38;
  const padR = compact ? 30 : 38;
  const padT = 16;
  const padB = 22;
  const plotW = Math.max(80, W - padL - padR);
  const plotH = H - padT - padB;

  const temps = list.map((s) => s.tempC).filter((v): v is number => typeof v === "number" && Number.isFinite(v) && v > 0);
  const powers = list.map((s) => s.powerW).filter((v): v is number => typeof v === "number" && Number.isFinite(v) && v >= 0);

  const tMinRaw = temps.length > 0 ? Math.min(...temps) : 35;
  const tMaxRaw = temps.length > 0 ? Math.max(...temps) : 75;
  const tMin = Math.max(20, Math.floor((tMinRaw - 4) / 5) * 5);
  const tMax = Math.max(tMin + 15, Math.ceil((tMaxRaw + 4) / 5) * 5);

  const pMaxRaw = powers.length > 0 ? Math.max(...powers) : 10;
  const pMax = Math.max(10, Math.ceil((pMaxRaw + 2) / 5) * 5);

  const xAt = (idx: number) =>
    list.length <= 1 ? padL + plotW : padL + (idx / (list.length - 1)) * plotW;
  const yTemp = (t: number) =>
    padT + plotH - (Math.max(0, Math.min(1, (t - tMin) / (tMax - tMin))) * plotH);
  const yPower = (p: number) =>
    padT + plotH - (Math.max(0, Math.min(1, p / pMax)) * plotH);

  const buildSeries = (getter: (s: ThermalSample) => number | undefined, yFn: (v: number) => number) => {
    const pts: Array<{ x: number; y: number }> = [];
    list.forEach((s, i) => {
      const v = getter(s);
      if (typeof v === "number" && Number.isFinite(v)) {
        pts.push({ x: xAt(i), y: yFn(v) });
      }
    });
    if (pts.length === 0) return { line: "", area: "", last: undefined as { x: number; y: number } | undefined };
    const line =
      pts.length === 1
        ? `M ${padL.toFixed(1)} ${pts[0].y.toFixed(1)} L ${(padL + plotW).toFixed(1)} ${pts[0].y.toFixed(1)}`
        : buildSmoothPath(pts, padT, padT + plotH);
    const firstX = pts.length === 1 ? padL : pts[0].x;
    const lastX = pts.length === 1 ? padL + plotW : pts[pts.length - 1].x;
    const area = `${line} L ${lastX.toFixed(1)} ${(padT + plotH).toFixed(1)} L ${firstX.toFixed(1)} ${(padT + plotH).toFixed(1)} Z`;
    return { line, area, last: pts[pts.length - 1] };
  };

  const tempSeries = buildSeries((s) => (s.tempC && s.tempC > 0 ? s.tempC : undefined), yTemp);
  const powerSeries = buildSeries((s) => (typeof s.powerW === "number" && s.powerW >= 0 ? s.powerW : undefined), yPower);

  const firstTs = list[0].at;
  const midTs = list[Math.floor(list.length / 2)].at;
  const lastTs = list[list.length - 1].at;
  const latestTemp = temps.length > 0 ? temps[temps.length - 1] : tempC;
  const latestPower = powers.length > 0 ? powers[powers.length - 1] : powerW;

  return (
    <div ref={wrapRef} className="w-full pt-1">
      <div className="mb-1 flex flex-wrap items-center justify-between gap-2 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
        <div className="flex items-center gap-3">
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-full bg-[var(--u5-ok)]" />
            <span>{tr("温度")}</span>
            {typeof latestTemp === "number" && (
              <strong className="u5-mono font-semibold text-[var(--u5-ink)]">{Math.round(latestTemp)}°C</strong>
            )}
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2 w-2 rounded-full bg-[var(--u5-blue)]" />
            <span>{tr("功耗")}</span>
            {typeof latestPower === "number" && (
              <strong className="u5-mono font-semibold text-[var(--u5-ink)]">{latestPower.toFixed(1)}W</strong>
            )}
          </span>
        </div>
        <span className="u5-mono text-[var(--u5-ink-3)]">
          {fmtHourMin(firstTs)} – {fmtHourMin(lastTs)}
        </span>
      </div>

      <svg
        width="100%"
        height={H}
        viewBox={`0 0 ${W} ${H}`}
        className="block overflow-visible"
        role="img"
        aria-label={`${tr("温度")} / ${tr("功耗")}`}
      >
        <defs>
          <linearGradient id="u5ThermalTempGrad" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="var(--u5-ok)" stopOpacity="0.16" />
            <stop offset="100%" stopColor="var(--u5-ok)" stopOpacity="0.01" />
          </linearGradient>
          <linearGradient id="u5ThermalPowerGrad" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="var(--u5-blue)" stopOpacity="0.14" />
            <stop offset="100%" stopColor="var(--u5-blue)" stopOpacity="0.01" />
          </linearGradient>
        </defs>

        {[0, 0.5, 1].map((f) => {
          const gy = padT + plotH * (1 - f);
          const tTick = Math.round(tMin + (tMax - tMin) * f);
          const pTick = Math.round(pMax * f);
          return (
            <g key={f}>
              <line
                x1={padL}
                y1={gy}
                x2={W - padR}
                y2={gy}
                stroke="var(--u5-hairline)"
                strokeWidth="1"
                strokeDasharray={f === 0.5 ? "3 3" : undefined}
              />
              <text
                x={padL - 5}
                y={gy + 3.5}
                textAnchor="end"
                fontSize="11"
                fill="var(--u5-ok)"
                fontFamily="ui-monospace, monospace"
              >
                {tTick}°
              </text>
              <text
                x={W - padR + 5}
                y={gy + 3.5}
                textAnchor="start"
                fontSize="11"
                fill="var(--u5-blue)"
                fontFamily="ui-monospace, monospace"
              >
                {pTick}W
              </text>
            </g>
          );
        })}

        {tempSeries.area && <path d={tempSeries.area} fill="url(#u5ThermalTempGrad)" />}
        {powerSeries.area && <path d={powerSeries.area} fill="url(#u5ThermalPowerGrad)" />}
        {tempSeries.line && (
          <path d={tempSeries.line} fill="none" stroke="var(--u5-ok)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        )}
        {powerSeries.line && (
          <path d={powerSeries.line} fill="none" stroke="var(--u5-blue)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        )}

        {tempSeries.last && (
          <circle cx={tempSeries.last.x} cy={tempSeries.last.y} r="3.5" fill="var(--u5-ok)" stroke="var(--u5-surface)" strokeWidth="1.8" />
        )}
        {powerSeries.last && (
          <circle cx={powerSeries.last.x} cy={powerSeries.last.y} r="3.5" fill="var(--u5-blue)" stroke="var(--u5-surface)" strokeWidth="1.8" />
        )}

        <text x={padL} y={H - 4} fontSize="11" fill="var(--u5-ink-3)" fontFamily="ui-monospace, monospace">
          {fmtHourMin(firstTs)}
        </text>
        {list.length >= 4 && (
          <text x={padL + plotW / 2} y={H - 4} textAnchor="middle" fontSize="11" fill="var(--u5-ink-3)" fontFamily="ui-monospace, monospace">
            {fmtHourMin(midTs)}
          </text>
        )}
        <text x={W - padR} y={H - 4} textAnchor="end" fontSize="11" fill="var(--u5-ink-3)" fontFamily="ui-monospace, monospace">
          {fmtHourMin(lastTs)}
        </text>
      </svg>
    </div>
  );
}
