import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { RefreshCw } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { formatNumber } from "@/lib/format";
import type { ModelMetadataCandidate, ModelMetadataSuggestion } from "@/lib/api";
import { referencePriceReason, type AutofillField, type AutofillReport } from "@/lib/model-autofill";
import type { ModelAutofillState } from "./use-model-provider-form";

type Props = {
  state: ModelAutofillState;
  canRefresh: boolean;
  onRefresh: () => void;
  onAdopt: (candidate: ModelMetadataCandidate) => void;
};

function candidateKey(candidate: ModelMetadataCandidate) {
  return `${candidate.source}\u0000${candidate.provider}\u0000${candidate.model}`;
}

function formatCurrency(currency: string | undefined, unknown: string) {
  const normalized = currency?.trim().toUpperCase();
  return normalized === "CNY" || normalized === "USD" ? normalized : unknown;
}

function PriceQuote({ prices }: { prices: ModelMetadataSuggestion | ModelMetadataCandidate }) {
  const { t } = useTranslation("models", { keyPrefix: "association_form.autofill" });
  const unknown = t("unknown");
  const price = (value: number | null) =>
    value != null && Number.isFinite(value) && value >= 0 ? String(value) : unknown;
  return (
    <p className="text-[11px] text-muted-foreground">
      {t("price_line", {
        input: price(prices.input_price),
        cache_read: price(prices.cache_read_price),
        output: price(prices.output_price),
        currency: formatCurrency(prices.currency, unknown),
      })}
    </p>
  );
}

function priceOnlyCandidate(suggestion: ModelMetadataSuggestion): ModelMetadataCandidate & { price_only: true } {
  return {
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
}

type ReportProps = Pick<Props, "onAdopt"> & { report: AutofillReport; manual: boolean };

function Report({ report, manual, onAdopt }: ReportProps) {
  const { t } = useTranslation("models", { keyPrefix: "association_form" });
  const { suggestion, result, providerLabel, modelLabel } = report;
  const { fill, skipped, consistent, missing, reference, priceReferenceUnavailable } = result;
  const unknown = t("autofill.unknown");
  const filled = result.priceOnlyAdoption ? "adopted_reference" : manual ? "adopted" : "filled";
  const kept = skipped.filter(({ reason }) => reason === "existing" || reason === "edited");
  const invalid = skipped.filter(({ reason }) => reason === "invalid");
  const fieldOf = ({ field }: { field: AutofillField }) => field;

  function summary(
    key: typeof filled | "consistent" | "kept" | "missing" | "invalid_price",
    fields: AutofillField[],
  ) {
    if (!fields.length) return null;
    const labels = fields.map((field) => t(field === "image" ? "vision" : field));
    return <p>{t(`autofill.${key}`, { count: fields.length, fields: labels.join("、") })}</p>;
  }

  return (
    <div className="space-y-1 text-xs text-muted-foreground">
      {providerLabel || modelLabel || suggestion.source ? (
        <p className="break-all text-[11px]">
          {t("autofill.source_line", {
            source: suggestion.source || unknown,
            provider: providerLabel || t("autofill.this_provider"),
            model: modelLabel || unknown,
          })}
        </p>
      ) : null}
      {!priceReferenceUnavailable && <PriceQuote prices={suggestion} />}
      {summary(filled, fill.map(fieldOf))}
      {summary("consistent", consistent)}
      {summary("kept", kept.map(fieldOf))}
      {summary("missing", missing)}
      {summary("invalid_price", invalid.map(fieldOf))}
      {result.currencyConflict && (
        <p className="text-status-warning-ink">
          {t("autofill.currency_conflict", { currency: formatCurrency(suggestion.currency, unknown) })}
        </p>
      )}
      {(reference.length > 0 || priceReferenceUnavailable) && (
        <div className="flex flex-wrap items-center gap-2">
          <p>{t(`autofill.reference_reason.${referencePriceReason(suggestion, priceReferenceUnavailable)}`)}</p>
          {reference.length > 0 && (
            <Button type="button" variant="outline" size="sm" onClick={() => onAdopt(priceOnlyCandidate(suggestion))}>
              {t("autofill.adopt_reference_price")}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

export function ModelAutofillPanel({ state, canRefresh, onRefresh, onAdopt }: Props) {
  const { t } = useTranslation("models", { keyPrefix: "association_form.autofill" });
  const { enabled, loading, error, failure, suggestion, report, manual } = state;
  const [showAll, setShowAll] = useState(false);
  const candidates = suggestion?.candidates ?? [];
  const candidateSetKey = candidates.map(candidateKey).join("\u0001");
  const provider = suggestion?.provider_name || suggestion?.provider || t("this_provider");
  const visible = showAll ? candidates : candidates.slice(0, 1);

  useEffect(() => {
    setShowAll(false);
  }, [candidateSetKey]);

  function renderCandidate(candidate: ModelMetadataCandidate) {
    const details = [
      candidate.same_protocol ? t("candidates.same_protocol") : null,
      candidate.context_limit ? t("candidates.context", { value: formatNumber(candidate.context_limit) }) : null,
    ];
    return (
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
          <PriceQuote prices={candidate} />
          <p className="text-[11px] text-muted-foreground">{details.filter(Boolean).join(" · ")}</p>
        </div>
        <Button type="button" size="sm" variant="outline" onClick={() => onAdopt(candidate)}>
          {t("candidates.adopt")}
        </Button>
      </li>
    );
  }

  return (
    <div className="space-y-2 rounded-md border bg-muted/30 p-3">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <span className="text-sm font-medium">{t("title")}</span>
          {loading && <Spinner className="size-3.5" />}
        </div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => enabled && onRefresh()}
          disabled={!enabled || !canRefresh || loading}
          title={enabled ? t("refill_hint") : t("disabled")}
        >
          <RefreshCw className="size-3.5" aria-hidden="true" />
          {t("refill")}
        </Button>
      </div>
      {!enabled ? (
        <p className="text-xs text-muted-foreground">{t("disabled")}</p>
      ) : error ? (
        <p className="text-xs text-status-warning-ink">{t("query_failed", { message: error })}</p>
      ) : failure ? (
        <div className="space-y-2">
          <p className="text-xs text-muted-foreground">
            {failure === "no_model_match" && candidates.length > 0
              ? t("candidates.title", { provider })
              : t(`reason.${failure}`)}
          </p>
          {candidates.length > 0 && <ul className="space-y-1.5">{visible.map(renderCandidate)}</ul>}
          {candidates.length > 1 && (
            <Button type="button" size="sm" variant="ghost" onClick={() => setShowAll((prev) => !prev)}>
              {showAll ? t("candidates.less") : t("candidates.more", { count: candidates.length - 1 })}
            </Button>
          )}
          {candidates.length > 0 && <p className="text-[11px] text-muted-foreground">{t("candidates.note")}</p>}
        </div>
      ) : report ? (
        <Report report={report} manual={manual} onAdopt={onAdopt} />
      ) : (
        <p className="text-xs text-muted-foreground">{t("idle")}</p>
      )}
      <p className="text-[11px] text-muted-foreground">{t("note")}</p>
    </div>
  );
}
