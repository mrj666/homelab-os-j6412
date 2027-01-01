import { httpGet, httpPost } from "../../lib/http.ts";

export type NetwatchRange = "1h" | "6h" | "24h" | "3d" | "7d";
export type NetwatchGroup = "lan" | "isp" | "http" | "dns";

export interface NetwatchMetric {
  id: string;
  name: string;
  host: string;
  group: NetwatchGroup;
  kind: "icmp" | "http" | "http_proxy" | "dns";
  ok: boolean;
  latencyMs?: number;
  maxMs?: number;
  jitterMs?: number;
  lossPct: number;
  status: "ok" | "warn" | "down" | "pending";
  detail?: string;
  updatedAt: number;
}

export interface NetwatchSample {
  at: number;
  latency: Record<string, number>;
  loss?: Record<string, number>;
}

export interface NetwatchEvent {
  id: string;
  at: number;
  severity: "error" | "warn" | "info";
  targetId: string;
  target: string;
  group: NetwatchGroup;
  message: string;
}

export interface NetwatchSummary {
  overallStatus: "ok" | "warn" | "down" | "pending";
  lanAvgMs?: number;
  ispAvgMs?: number;
  httpAvgMs?: number;
  dnsAvgMs?: number;
  maxLossPct: number;
  events24h: number;
  probing: boolean;
  lastProbeAt: number;
}

export interface NetwatchSnapshot {
  ok: boolean;
  range: NetwatchRange;
  summary: NetwatchSummary;
  targets: NetwatchMetric[];
  samples: NetwatchSample[];
  events: NetwatchEvent[];
}

export async function fetchNetwatchStatus(
  range: NetwatchRange,
  signal?: AbortSignal,
): Promise<NetwatchSnapshot | null> {
  try {
    const res = await httpGet<NetwatchSnapshot>(`/api/v1/netwatch/status?range=${range}`, {
      signal,
    });
    return res && res.ok ? res : null;
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") return null;
    if (err instanceof Error && err.name === "AbortError") return null;
    console.warn("[netwatchApi] fetchNetwatchStatus failed:", err);
    return null;
  }
}

export async function triggerNetwatchProbe(): Promise<boolean> {
  try {
    const res = await httpPost<{ ok?: boolean }>("/api/v1/netwatch/probe", {});
    return Boolean(res?.ok);
  } catch (err) {
    console.warn("[netwatchApi] triggerNetwatchProbe failed:", err);
    return false;
  }
}
