import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { isNum, isObj, parseArgs, str } from "@/lib/chat-io/util";

function entries(raw: string | null | undefined, key: string): unknown[] {
  const { value } = parseArgs(raw);
  return isObj(value) && Array.isArray(value[key]) ? value[key] : [];
}

function percent(value: unknown, locale: string) {
  if (!isNum(value) || value < 0 || value > 1) return "—";
  return value.toLocaleString(locale, { style: "percent", maximumSignificantDigits: 5 });
}

function option(value: unknown) {
  // The protocol distinguishes boolean true from the string "true".
  return typeof value === "boolean" || typeof value === "string" ? JSON.stringify(value) : "—";
}

function Answer({ answer }: { answer: Record<string, unknown> }) {
  const { t, i18n } = useTranslation("logs");
  if (answer.type === "refusal") return <Badge variant="secondary">{t("decision.refusal")}</Badge>;
  if (answer.type === "predicate") {
    return <p>{t("decision.probability")}: <strong>{percent(answer.probability, i18n.language)}</strong></p>;
  }
  if (answer.type !== "choice" && answer.type !== "score") return <p>{t("decision.unknown")}</p>;
  const choice = answer.type === "choice";
  const result = choice ? option(answer.choice) : isNum(answer.score) ? String(answer.score) : "—";
  return (
    <>
      <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
        <p>{t(choice ? "decision.choice" : "decision.score")}: <strong>{result}</strong></p>
        <span className="text-muted-foreground">{t("decision.confidence")}: {percent(answer.confidence, i18n.language)}</span>
      </div>
      {Array.isArray(answer.probabilities) && answer.probabilities.length > 0 && (
        <details className="mt-2">
          <summary className="cursor-pointer text-muted-foreground">{t("decision.distribution")}</summary>
          <dl className="mt-2 max-w-lg divide-y">
            {answer.probabilities.map((item: unknown, index: number) => {
              const row = isObj(item) ? item : {};
              return <div key={index} className="flex justify-between gap-4 py-1">
                <dt>{choice ? option(row.value) : str(row.label) ?? "—"}</dt>
                <dd className="shrink-0 tabular-nums">{percent(row.probability, i18n.language)}</dd>
              </div>;
            })}
          </dl>
        </details>
      )}
    </>
  );
}

export function DecisionResults({ input, output }: { input: string; output?: string | null }) {
  const { t } = useTranslation("logs");
  const questions = useMemo(() => entries(input, "questions"), [input]);
  const answers = useMemo(() => entries(output, "answers"), [output]);
  const count = Math.max(questions.length, answers.length);
  return (
    <Card>
      <CardHeader><CardTitle>{t("decision.title")}</CardTitle></CardHeader>
      <CardContent>
        {!count && <p className="text-sm text-muted-foreground">{t("decision.empty")}</p>}
        <ol className="divide-y">
          {Array.from({ length: count }, (_, index) => {
            const question = questions[index];
            const answer = answers[index];
            const q = isObj(question) ? question : {};
            const a = isObj(answer) ? answer : {};
            const instructions = Array.isArray(q.instructions)
              ? q.instructions.filter(isObj).map(part => str(part.text)).filter(Boolean).join("\n")
              : str(q.instructions);
            const mismatch = (str(q.name) && str(a.name) && q.name !== a.name) ||
              (q.type && a.type && a.type !== "refusal" && q.type !== a.type);
            return <li key={index} className="space-y-2 break-words py-4 text-sm first:pt-0 last:pb-0">
              <h3 className="flex flex-wrap items-baseline gap-2 font-medium">
                <span className="text-muted-foreground tabular-nums">#{index + 1}</span>
                {str(q.name) ?? str(a.name)}
                {str(q.type ?? a.type) && <Badge variant="outline">{String(q.type ?? a.type)}</Badge>}
              </h3>
              {instructions && <p className="whitespace-pre-wrap">{instructions}</p>}
              {!isObj(question) && <p className="text-muted-foreground">{t("decision.no_question")}</p>}
              {mismatch ? <p>{t("decision.mismatch")}</p> : isObj(answer)
                ? <Answer answer={answer} /> : <p>{t("decision.no_answer")}</p>}
            </li>;
          })}
        </ol>
      </CardContent>
    </Card>
  );
}
