import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { RefreshCw } from "lucide-react";
import type { TFunction } from "i18next";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { formatNumber } from "@/lib/format";
import type { ModelMetadataCandidate, ModelMetadataSuggestion } from "@/lib/api";
import {
  referencePriceReason,
  type AutofillFailureReason,
  type AutofillField,
  type ReferencePriceReason,
} from "@/lib/model-autofill";
import type { ModelAutofillState } from "./use-model-provider-form";

/**
 * 关联弹窗里的自动填写区（§5.1）。
 *
 * 三条交互约定都体现在这个组件里：
 *
 * - **失败不阻塞保存**：这里出现的任何一句话都不改提交按钮的可用性，也不
 *   拦截 onSubmit。数据源不可用时弹窗照常可填可存。
 * - **原因要分开**：`catalog_unavailable`（数据还没准备好，稍后自己会重试）
 *   与 `no_model_match`（确实没有这个模型）不能都写成「未找到」——前者让人
 *   白等，后者让人去改模型名，改错方向。
 * - **候选不自动填**：候选列表只提供「采用」按钮，不进预填路径。提示里必须
 *   同时写出被匹配的上游名与模型名，那是用户判断"这是不是我要的那家"的
 *   唯一依据。
 */

type Props = {
  state: ModelAutofillState;
  /** 上游与上游模型都填好了才让点「重新识别」——否则这次查询无从发起 */
  canRefresh: boolean;
  onRefresh: () => void;
  onAdopt: (candidate: ModelMetadataCandidate) => void;
};

/** 字段名按界面上的顺序列出来，用顿号连成一句。 */
function candidateKey(candidate: ModelMetadataCandidate): string {
  return `${candidate.source}\u0000${candidate.provider}\u0000${candidate.model}`;
}

/**
 * 未命中原因对应的那句话。
 *
 * 用一个 switch 而不是 `t(\`...reason.${failure}\`)`：词条是按 zh-CN 做了
 * 类型增强的，拼出来的键过不了类型检查。而这里恰好是最不该拼错的地方
 * ——五种原因对应五句给用户看的话，拼错一处就会退化成键路径本身，
 * 而它在界面上看起来只是"一句奇怪的英文"。
 */
function reasonText(t: TFunction<"models">, failure: AutofillFailureReason): string {
  switch (failure) {
    case "no_provider_match":
      return t("association_form.autofill.reason.no_provider_match");
    case "no_model_match":
      return t("association_form.autofill.reason.no_model_match");
    case "catalog_unavailable":
      return t("association_form.autofill.reason.catalog_unavailable");
    case "deprecated_model":
      return t("association_form.autofill.reason.deprecated_model");
    default:
      return t("association_form.autofill.reason.unknown");
  }
}

function referenceReasonText(t: TFunction<"models">, reason: ReferencePriceReason): string {
  switch (reason) {
    case "provider_match":
      return t("association_form.autofill.reference_reason.provider_match");
    case "model_diff":
      return t("association_form.autofill.reference_reason.model_diff");
    case "provider_quotes":
      return t("association_form.autofill.reference_reason.provider_quotes");
    default:
      return t("association_form.autofill.reference_reason.variable");
  }
}

/** 0 照常显示为 0；null、负数或非有限数都当作未知，不把坏数据展示成报价。 */
function formatPriceValue(value: number | null | undefined, unknown: string): string {
  if (value === null || value === undefined || !Number.isFinite(value) || value < 0) {
    return unknown;
  }
  return String(value);
}

function formatCurrency(currency: string | undefined, unknown: string): string {
  const normalized = (currency ?? "").trim().toUpperCase();
  return normalized === "CNY" || normalized === "USD" ? normalized : unknown;
}

type PriceFields = Pick<
  ModelMetadataSuggestion,
  "input_price" | "cache_read_price" | "output_price" | "currency"
>;

function PriceQuote({ prices, t }: { prices: PriceFields; t: TFunction<"models"> }) {
  const unknown = t("association_form.autofill.unknown");
  return (
    <p className="text-[11px] text-muted-foreground">
      {t("association_form.autofill.price_line", {
        input: formatPriceValue(prices.input_price, unknown),
        cache_read: formatPriceValue(prices.cache_read_price, unknown),
        output: formatPriceValue(prices.output_price, unknown),
        currency: formatCurrency(prices.currency, unknown),
      })}
    </p>
  );
}

/**
 * 「采用参考价」用的候选：能力字段全部置 null，并带显式仅价格标记。
 *
 * 复用候选的 `onAdopt` 手动通道，但源没给的（这里主动写成 null 的）能力
 * 不会被写入，只有价格在用户确认后落到表单里。
 */
function priceOnlyCandidate(suggestion: ModelMetadataSuggestion): ModelMetadataCandidate {
  const candidate = {
    source: suggestion.source ?? "",
    provider: suggestion.provider ?? "",
    provider_name: suggestion.provider_name ?? "",
    model: suggestion.model ?? "",
    tool_call: null,
    structured_output: null,
    image: null,
    input_price: suggestion.input_price,
    cache_read_price: suggestion.cache_read_price,
    output_price: suggestion.output_price,
    currency: suggestion.currency ?? "",
    context_limit: suggestion.context_limit,
    output_limit: suggestion.output_limit,
    same_protocol: true,
    price_only: true,
  };
  return candidate;
}

export function ModelAutofillPanel({ state, canRefresh, onRefresh, onAdopt }: Props) {
  const { t } = useTranslation(["models"]);
  const [showAllCandidates, setShowAllCandidates] = useState(false);

  /**
   * 字段名到界面标签。用界面上的说法（`image` 在界面上叫「视觉」），
   * 不然提示里会冒出一个用户没见过的词。
   */
  const fieldLabels: Record<AutofillField, string> = {
    tool_call: t("association_form.tool_call"),
    structured_output: t("association_form.structured_output"),
    image: t("association_form.vision"),
    input_price: t("association_form.input_price"),
    cache_read_price: t("association_form.cache_read_price"),
    output_price: t("association_form.output_price"),
  };
  const listFields = (fields: AutofillField[]) => fields.map((field) => fieldLabels[field]).join("、");

  const report = state.report;
  const candidates = state.suggestion?.candidates ?? [];
  const candidateSetKey = candidates.map(candidateKey).join("\u0001");
  const providerLabel =
    state.suggestion?.provider_name || state.suggestion?.provider || t("association_form.autofill.this_provider");
  const visibleCandidates = showAllCandidates ? candidates : candidates.slice(0, 1);
  const unknown = t("association_form.autofill.unknown");
  const filledFields = report ? report.result.fill.map((item) => item.field) : [];
  const keptSkipped = report
    ? report.result.skipped.filter((item) => item.reason === "existing" || item.reason === "edited")
    : [];
  const invalidSkipped = report
    ? report.result.skipped.filter((item) => item.reason === "invalid")
    : [];

  useEffect(() => {
    setShowAllCandidates(false);
  }, [candidateSetKey]);

  return (
    <div className="space-y-2 rounded-md border bg-muted/30 p-3">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="text-sm font-medium">{t("association_form.autofill.title")}</span>
          {state.loading ? <Spinner className="size-3.5" /> : null}
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            if (state.enabled) onRefresh();
          }}
          disabled={!state.enabled || !canRefresh || state.loading}
          title={
            state.enabled
              ? t("association_form.autofill.refill_hint")
              : t("association_form.autofill.disabled")
          }
        >
          <RefreshCw className="size-3.5" aria-hidden="true" />
          {t("association_form.autofill.refill")}
        </Button>
      </div>

      {!state.enabled ? (
        <p className="text-xs text-muted-foreground">{t("association_form.autofill.disabled")}</p>
      ) : state.error ? (
        // 端点本身没答上来（网络 / 服务端错误）。与"源里没有这个模型"不同，
        // 所以不带任何关于模型的判断，只报这次没查成。
        <p className="text-xs text-status-warning-ink">
          {t("association_form.autofill.query_failed", { message: state.error })}
        </p>
      ) : state.failure ? (
        <div className="space-y-2">
          <p className="text-xs text-muted-foreground">
            {state.failure === "no_model_match" && candidates.length > 0
              ? t("association_form.autofill.candidates.title", { provider: providerLabel })
              : reasonText(t, state.failure)}
          </p>
          {candidates.length > 0 ? (
            <>
              <ul className="space-y-1.5">
                {visibleCandidates.map((candidate) => (
                  <li
                    key={candidateKey(candidate)}
                    className="flex items-start justify-between gap-2 rounded border bg-background px-2 py-1.5"
                  >
                    <div className="min-w-0 space-y-0.5">
                      <p className="break-all text-xs">
                        <span className="font-medium">{candidate.provider_name || candidate.provider}</span>
                        <span className="text-muted-foreground"> · </span>
                        <code className="break-all text-[11px]">{candidate.model}</code>
                      </p>
                      <PriceQuote prices={candidate} t={t} />
                      <p className="text-[11px] text-muted-foreground">
                        {[
                          candidate.same_protocol ? t("association_form.autofill.candidates.same_protocol") : null,
                          candidate.context_limit
                            ? t("association_form.autofill.candidates.context", {
                                value: formatNumber(candidate.context_limit),
                              })
                            : null,
                        ]
                          .filter(Boolean)
                          .join(" · ")}
                      </p>
                    </div>
                    <Button type="button" size="sm" variant="outline" onClick={() => onAdopt(candidate)}>
                      {t("association_form.autofill.candidates.adopt")}
                    </Button>
                  </li>
                ))}
              </ul>
              {candidates.length > 1 ? (
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() => setShowAllCandidates((prev) => !prev)}
                >
                  {showAllCandidates
                    ? t("association_form.autofill.candidates.less")
                    : t("association_form.autofill.candidates.more", { count: candidates.length - 1 })}
                </Button>
              ) : null}
              <p className="text-[11px] text-muted-foreground">
                {t("association_form.autofill.candidates.note")}
              </p>
            </>
          ) : null}
        </div>
      ) : report ? (
        <div className="space-y-1 text-xs text-muted-foreground">
          {report.providerLabel || report.modelLabel || report.suggestion.source ? (
            <p className="break-all text-[11px]">
              {t("association_form.autofill.source_line", {
                source: report.suggestion.source || unknown,
                provider: report.providerLabel || t("association_form.autofill.this_provider"),
                model: report.modelLabel || unknown,
              })}
            </p>
          ) : null}
          {!report.result.priceReferenceUnavailable ? (
            <PriceQuote prices={report.suggestion} t={t} />
          ) : null}
          {filledFields.length > 0 ? (
            <p>
              {report.result.priceOnlyAdoption
                ? t("association_form.autofill.adopted_reference", {
                    count: filledFields.length,
                    fields: listFields(filledFields),
                  })
                : state.manual
                  ? t("association_form.autofill.adopted", {
                      count: filledFields.length,
                      fields: listFields(filledFields),
                    })
                  : t("association_form.autofill.filled", {
                      count: filledFields.length,
                      fields: listFields(filledFields),
                    })}
            </p>
          ) : null}
          {report.result.consistent.length > 0 ? (
            <p>
              {t("association_form.autofill.consistent", {
                count: report.result.consistent.length,
                fields: listFields(report.result.consistent),
              })}
            </p>
          ) : null}
          {keptSkipped.length > 0 ? (
            <p>
              {t("association_form.autofill.kept", {
                count: keptSkipped.length,
                fields: listFields(keptSkipped.map((item) => item.field)),
              })}
            </p>
          ) : null}
          {report.result.missing.length > 0 ? (
            <p>
              {t("association_form.autofill.missing", {
                count: report.result.missing.length,
                fields: listFields(report.result.missing),
              })}
            </p>
          ) : null}
          {invalidSkipped.length > 0 ? (
            <p>
              {t("association_form.autofill.invalid_price", {
                count: invalidSkipped.length,
                fields: listFields(invalidSkipped.map((item) => item.field)),
              })}
            </p>
          ) : null}
          {report.result.currencyConflict ? (
            <p className="text-status-warning-ink">
              {t("association_form.autofill.currency_conflict", {
                currency: formatCurrency(report.suggestion.currency, unknown),
              })}
            </p>
          ) : null}
          {report.result.reference.length > 0 || report.result.priceReferenceUnavailable ? (
            <div className="flex flex-wrap items-center gap-2">
              <p>
                {referenceReasonText(
                  t,
                  referencePriceReason(report.suggestion, report.result.priceReferenceUnavailable),
                )}
              </p>
              {report.result.reference.length > 0 ? (
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => onAdopt(priceOnlyCandidate(report.suggestion))}
                >
                  {t("association_form.autofill.adopt_reference_price")}
                </Button>
              ) : null}
            </div>
          ) : null}
        </div>
      ) : (
        <p className="text-xs text-muted-foreground">{t("association_form.autofill.idle")}</p>
      )}

      <p className="text-[11px] text-muted-foreground">{t("association_form.autofill.note")}</p>
    </div>
  );
}
