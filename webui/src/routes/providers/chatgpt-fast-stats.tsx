import { useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Spinner } from "@/components/ui/spinner";
import { getFastStats, type FastStats } from "./chatgpt-api";

export function ChatgptFastStats({ authorizedAt, refreshAccount }: {
  authorizedAt: string;
  refreshAccount: () => Promise<unknown>;
}) {
  const { t, i18n } = useTranslation("providers");
  const [pending, setPending] = useState(false);
  const [stats, setStats] = useState<FastStats | null>();
  async function load() {
    if (pending) return;
    setPending(true);
    try {
      setStats(await getFastStats(authorizedAt));
    } catch {
      setStats(null);
      // apiRequest strips envelope codes. Recheck identity rather than matching
      // server messages or retrying statistics without the authorization time.
      await refreshAccount();
    } finally {
      setPending(false);
    }
  }
  const number = (value: number) => value.toLocaleString(i18n.language, { maximumFractionDigits: 2 });
  const measurement = (value: number) => value > 0 ? number(value) : "—";
  const percent = (count: number, total: number) => total > 0
    ? (count / total).toLocaleString(i18n.language, { style: "percent", maximumFractionDigits: 1 }) : "—";

  return (
    <Collapsible onOpenChange={open => { if (open) void load(); }}>
      <CollapsibleTrigger asChild>
        <Button variant="ghost" size="sm" className="group">
          {t("chatgpt.fast.stats")}<ChevronDown className="group-data-[state=open]:rotate-180" />
        </Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="space-y-3 pt-2 text-xs [overflow-wrap:anywhere]">
        {pending ? <Spinner /> : !stats ? (
          <div role="alert">
            {t("chatgpt.fast.stats_failed")}
            <Button size="sm" variant="ghost" onClick={load}>{t("retry")}</Button>
          </div>
        ) : !stats.requests ? <p>{t("chatgpt.fast.empty")}</p> : (
          <>
            <dl className="grid grid-cols-2 gap-3 tabular-nums sm:grid-cols-4">
              {([
                ["requests", `${number(stats.fast_requests)} / ${number(stats.requests)} (${percent(stats.fast_requests, stats.requests)})`],
                ["verified", `${number(stats.verified)} (${percent(stats.verified, stats.fast_requests)})`],
                ["downgraded", number(stats.downgraded)],
                ["tokens", number(stats.fast_tokens)],
              ] as const).map(([label, value]) => (
                <div key={label}>
                  <dt className="text-muted-foreground">{t(`chatgpt.fast.${label}`)}</dt>
                  <dd className="text-sm font-medium">{value}</dd>
                </div>
              ))}
            </dl>
            <table className="w-full table-fixed text-end tabular-nums">
              <thead className="text-muted-foreground">
                <tr><td /><th scope="col">Fast</th><th scope="col">{t("chatgpt.fast.standard")}</th></tr>
              </thead>
              <tbody>
                <tr><th className="text-start" scope="row">{t("chatgpt.fast.first")}</th>
                  <td>{measurement(stats.fast_first_ms)}</td><td>{measurement(stats.standard_first_ms)}</td></tr>
                <tr><th className="text-start" scope="row">{t("chatgpt.fast.speed")}</th>
                  <td>{measurement(stats.fast_tps)}</td><td>{measurement(stats.standard_tps)}</td></tr>
              </tbody>
            </table>
          </>
        )}
        <p className="text-muted-foreground">{t("chatgpt.fast.note")}</p>
      </CollapsibleContent>
    </Collapsible>
  );
}
