import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { AlertCircle, Check, Copy, Download, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { cn } from "@/lib/utils";
import {
  HELPER_ARCH,
  HELPER_OS,
  formatCountdown,
  type ChatGptPairingStepsProps,
  type HelperArch,
  type HelperOs,
} from "./chatgpt-pairing-utils";

function CopyButton({
  label,
  copiedLabel,
  disabled,
  onCopy,
}: {
  label: string;
  copiedLabel: string;
  disabled?: boolean;
  onCopy: () => Promise<boolean>;
}) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    },
    []
  );

  const handleCopy = async () => {
    const ok = await onCopy();
    if (!ok) return;
    setCopied(true);
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    timerRef.current = window.setTimeout(() => {
      timerRef.current = null;
      setCopied(false);
    }, 1500);
  };

  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      disabled={disabled}
      className="shrink-0"
      onClick={() => void handleCopy()}
    >
      {copied ? (
        <Check className="size-3.5" aria-hidden="true" />
      ) : (
        <Copy className="size-3.5" aria-hidden="true" />
      )}
      {copied ? copiedLabel : label}
    </Button>
  );
}

function CopyField({
  value,
  label,
  copiedLabel,
  disabled,
  scroll,
  onCopy,
}: {
  value: string;
  label: string;
  copiedLabel: string;
  disabled: boolean;
  scroll?: boolean;
  onCopy: (text: string) => Promise<boolean>;
}) {
  return (
    <div className="flex min-w-0 items-start gap-2 rounded-md border bg-background px-2 py-1.5">
      <code
        className={cn(
          "min-w-0 flex-1 rounded px-1 py-0.5 font-mono",
          scroll
            ? "overflow-x-auto overflow-y-hidden whitespace-nowrap text-xs"
            : "break-all text-sm"
        )}
      >
        {value}
      </code>
      <CopyButton
        label={label}
        copiedLabel={copiedLabel}
        disabled={disabled}
        onCopy={() => onCopy(value)}
      />
    </div>
  );
}

export function ChatGptPairingSteps({
  command,
  code,
  started,
  countdown,
  helperOs,
  helperArch,
  helperName,
  helperAvailable,
  helperBusy,
  disabled,
  cancelling,
  retrying,
  onHelperOsChange,
  onHelperArchChange,
  onDownload,
  onCopy,
  onRetry,
  onCancel,
}: ChatGptPairingStepsProps) {
  const { t } = useTranslation("providers");
  const copiedLabel = t("chatgpt.pairing.copied");
  const remaining = countdown.remainingSeconds;
  const expired = !started && countdown.expired;
  const expiringSoon = !expired && remaining !== null && remaining <= 60;

  return (
    <div className="min-w-0 space-y-4 rounded-md border bg-muted/40 p-3">
      <div className="flex min-w-0 items-start gap-2">
        {expired ? (
          <AlertCircle
            className="mt-0.5 size-4 shrink-0 text-status-critical-ink"
            aria-hidden="true"
          />
        ) : (
          <Spinner aria-label={t("chatgpt.pairing.waiting")} className="mt-0.5" />
        )}
        <div className="min-w-0">
          <p className="text-sm font-medium">
            {expired ? t("chatgpt.pairing.expired_title") : t("chatgpt.pairing.title")}
          </p>
          <p className="text-xs text-muted-foreground">
            {expired ? t("chatgpt.pairing.expired_desc") : t("chatgpt.pairing.desc")}
          </p>
        </div>
      </div>

      <ol className="min-w-0 space-y-4">
        <li className="min-w-0 space-y-2" aria-labelledby="chatgpt-pair-step-download">
          <p id="chatgpt-pair-step-download" className="text-sm font-medium">
            {t("chatgpt.pairing.step_download")}
          </p>
          <div className="flex flex-wrap items-end gap-2">
            <div className="space-y-1">
              <Label htmlFor="chatgpt-helper-os" className="text-xs text-muted-foreground">
                {t("chatgpt.helper.os_label")}
              </Label>
              <Select value={helperOs} onValueChange={(value) => onHelperOsChange(value as HelperOs)}>
                <SelectTrigger id="chatgpt-helper-os" size="sm" className="w-28">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {HELPER_OS.map((value) => (
                    <SelectItem key={value} value={value}>
                      {t(`chatgpt.helper.os_${value}`)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1">
              <Label htmlFor="chatgpt-helper-arch" className="text-xs text-muted-foreground">
                {t("chatgpt.helper.arch_label")}
              </Label>
              <Select
                value={helperArch}
                onValueChange={(value) => onHelperArchChange(value as HelperArch)}
              >
                <SelectTrigger id="chatgpt-helper-arch" size="sm" className="w-28">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {HELPER_ARCH.map((value) => (
                    <SelectItem key={value} value={value}>
                      {t(`chatgpt.helper.arch_${value}`)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            {helperAvailable ? (
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={disabled || helperBusy}
                onClick={onDownload}
              >
                {helperBusy ? (
                  <Spinner aria-label={t("chatgpt.helper.downloading")} />
                ) : (
                  <Download className="size-3.5" aria-hidden="true" />
                )}
                {helperBusy
                  ? t("chatgpt.helper.downloading")
                  : t("chatgpt.helper.download")}
              </Button>
            ) : null}
          </div>
          {!helperAvailable ? (
            <p className="text-xs text-muted-foreground">
              {t("chatgpt.helper.missing", { name: helperName })}
            </p>
          ) : null}
        </li>

        <li className="min-w-0 space-y-1.5" aria-labelledby="chatgpt-pair-step-command">
          <p id="chatgpt-pair-step-command" className="text-sm font-medium">
            {t("chatgpt.pairing.step_command")}
          </p>
          <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.command_hint")}</p>
          <CopyField
            value={command}
            label={t("chatgpt.pairing.copy_command")}
            copiedLabel={copiedLabel}
            disabled={disabled}
            scroll
            onCopy={onCopy}
          />
        </li>

        <li className="min-w-0 space-y-1.5" aria-labelledby="chatgpt-pair-step-code">
          <p id="chatgpt-pair-step-code" className="text-sm font-medium">
            {t("chatgpt.pairing.step_code")}
          </p>
          {started ? (
            <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.restart_hint")}</p>
          ) : expired ? (
            <div className="min-w-0 space-y-2">
              <p role="status" className="text-xs text-status-critical-ink">
                {t("chatgpt.pairing.expired")}
              </p>
              <Button type="button" size="sm" disabled={disabled} onClick={onRetry}>
                {retrying ? (
                  <Spinner aria-label={t("chatgpt.pairing.retry")} />
                ) : (
                  <RefreshCw className="size-3.5" aria-hidden="true" />
                )}
                {t("chatgpt.pairing.retry")}
              </Button>
            </div>
          ) : code ? (
            <>
              <p className="text-xs text-muted-foreground">{t("chatgpt.pairing.code_hint")}</p>
              <CopyField
                value={code}
                label={t("chatgpt.pairing.copy_code")}
                copiedLabel={copiedLabel}
                disabled={disabled}
                onCopy={onCopy}
              />
              {countdown.hasDeadline && remaining !== null ? (
                <p
                  role="status"
                  className={cn(
                    "text-xs",
                    expiringSoon
                      ? "font-medium text-status-warning-ink"
                      : "text-muted-foreground"
                  )}
                >
                  {expiringSoon
                    ? t("chatgpt.pairing.expiring_soon", { time: formatCountdown(remaining) })
                    : t("chatgpt.pairing.expires_in", { time: formatCountdown(remaining) })}
                </p>
              ) : null}
            </>
          ) : null}
        </li>
      </ol>

      <div className="flex flex-wrap items-center justify-between gap-2">
        {!expired ? (
          <p role="status" className="text-xs text-muted-foreground">
            {t("chatgpt.pairing.waiting")}
          </p>
        ) : (
          <span />
        )}
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={disabled}
          onClick={onCancel}
        >
          {cancelling ? t("chatgpt.pairing.cancelling") : t("chatgpt.pairing.cancel")}
        </Button>
      </div>
    </div>
  );
}
