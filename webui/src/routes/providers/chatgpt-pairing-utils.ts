import { useEffect, useState } from "react";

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

function parseDeadline(expiresAt: string | undefined): number | null {
  if (!expiresAt) return null;
  const parsed = Date.parse(expiresAt);
  return Number.isFinite(parsed) ? parsed : null;
}

/** True only while the one-time code itself can still expire. */
export function pairingExpired(
  expiresAt: string | undefined,
  started = false,
  now = Date.now()
): boolean {
  if (started) return false;
  const deadline = parseDeadline(expiresAt);
  return deadline !== null && now >= deadline;
}

export type PairingCountdown = {
  hasDeadline: boolean;
  remainingSeconds: number | null;
  expired: boolean;
};

function readCountdown(deadline: number | null, now: number): PairingCountdown {
  if (deadline === null) {
    return { hasDeadline: false, remainingSeconds: null, expired: false };
  }
  const remainingMs = deadline - now;
  return {
    hasDeadline: true,
    remainingSeconds: Math.max(0, Math.ceil(remainingMs / 1000)),
    expired: remainingMs <= 0,
  };
}

export function usePairingCountdown(
  expiresAt: string | undefined,
  active: boolean
): PairingCountdown {
  const deadline = active ? parseDeadline(expiresAt) : null;
  const [countdown, setCountdown] = useState<PairingCountdown>(() =>
    readCountdown(deadline, Date.now())
  );

  useEffect(() => {
    setCountdown(readCountdown(deadline, Date.now()));
    if (deadline === null) return;
    const timer = window.setInterval(() => {
      const next = readCountdown(deadline, Date.now());
      setCountdown(next);
      if (next.expired) window.clearInterval(timer);
    }, 1000);
    return () => window.clearInterval(timer);
  }, [deadline]);

  return countdown;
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
  countdown: PairingCountdown;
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
