import { useEffect, useReducer } from "react";

export type HelperOs = "windows" | "darwin" | "linux";
export type HelperArch = "amd64" | "arm64";

export const HELPER_OS: HelperOs[] = ["windows", "darwin", "linux"];
export const HELPER_ARCH: HelperArch[] = ["amd64", "arm64"];

export function detectHelperOs(): HelperOs {
  if (typeof navigator === "undefined") return "linux";
  const probe = `${navigator.platform ?? ""} ${navigator.userAgent ?? ""}`.toLowerCase();
  if (probe.includes("mac") || probe.includes("darwin")) return "darwin";
  if (probe.includes("win")) return "windows";
  return "linux";
}

export function detectHelperArch(): HelperArch {
  if (typeof navigator === "undefined") return "amd64";
  const probe = `${navigator.platform ?? ""} ${navigator.userAgent ?? ""}`.toLowerCase();
  return /arm64|aarch64/.test(probe) ? "arm64" : "amd64";
}

export function helperFileName(os: HelperOs, arch: HelperArch): string {
  return `llmio-auth-${os}-${arch}${os === "windows" ? ".exe" : ""}`;
}

/** Accept only helper names from the server's fixed naming contract. */
export function controlledHelpers(helpers: string[] | undefined): string[] {
  const result: string[] = [];
  for (const name of helpers ?? []) {
    const match = /^llmio-auth-(windows|darwin|linux)-(amd64|arm64)(\.exe)?$/.exec(name);
    if (!match) continue;
    const windows = match[1] === "windows";
    if (windows !== Boolean(match[3])) continue;
    result.push(name);
  }
  return result;
}

export function pairingSeconds(expiresAt?: string): number | null {
  if (!expiresAt) return null;
  const ms = Date.parse(expiresAt) - Date.now();
  return Number.isFinite(ms) ? Math.max(0, Math.ceil(ms / 1000)) : null;
}

// 重试时直接按新期限计算，避免上一张卡的倒计时沿用到新配对码。
export function usePairingCountdown(expiresAt?: string) {
  const [, tick] = useReducer(n => n + 1, 0);
  const remaining = pairingSeconds(expiresAt);
  const ticking = remaining !== null && remaining > 0;
  useEffect(() => {
    if (!ticking) return;
    const timer = window.setInterval(tick, 1000);
    return () => window.clearInterval(timer);
  }, [ticking, expiresAt]);
  return remaining;
}

export function formatCountdown(seconds: number): string {
  const safe = Math.max(0, Math.floor(seconds));
  const minutes = Math.floor(safe / 60);
  const rest = safe % 60;
  return `${minutes}:${String(rest).padStart(2, "0")}`;
}

export type ChatGptPairingStepsProps = {
  command: string;
  code?: string;
  started: boolean;
  remaining: number | null;
  helperOs: HelperOs;
  helperArch: HelperArch;
  helperName: string;
  helperAvailable: boolean;
  helperBusy: boolean;
  disabled: boolean;
  cancelling: boolean;
  retrying: boolean;
  onHelperOsChange: (os: HelperOs) => void;
  onHelperArchChange: (arch: HelperArch) => void;
  onDownload: () => void;
  onCopy: (text: string) => Promise<boolean>;
  onRetry: () => void;
  onCancel: () => void;
};
