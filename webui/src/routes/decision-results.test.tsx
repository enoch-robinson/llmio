import { render, screen, within } from "@testing-library/react";
import { beforeEach, expect, it } from "vitest";
import i18n from "@/i18n";
import { DecisionResults } from "./decision-results";

beforeEach(async () => { await i18n.changeLanguage("zh-CN"); });

it("keeps unnamed, repeated and refused questions in order without coercing values", () => {
  const types = ["predicate", "choice", "score", "predicate"];
  const questions = types.map(type => ({ type, instructions: "同一题干" }));
  const answers = [
    { type: "predicate", probability: 0 },
    { type: "choice", choice: false, confidence: 0.8, probabilities: [
      { value: false, probability: 0.8 }, { value: "false", probability: 0.2 },
    ] },
    { type: "score", score: 1.25, confidence: 0.75 },
    { type: "refusal" },
  ];
  render(<DecisionResults input={JSON.stringify({ questions })} output={JSON.stringify({ answers })} />);
  const rows = screen.getAllByRole("listitem");
  expect(rows).toHaveLength(4);
  expect(rows[0]).toHaveTextContent("成立概率: 0%");
  expect(rows[0]).not.toHaveTextContent("置信度");
  expect(within(rows[1]).getByText('"false"')).toBeInTheDocument();
  expect(rows[2]).toHaveTextContent("评分: 1.25");
  expect(rows[3]).toHaveTextContent("该题拒答");
});

it("marks absent, mismatched and unreadable records without shifting later answers", () => {
  const view = render(<DecisionResults input='{"questions":[{"name":"q"},{"name":"missing"}]}' output='{"answers":[{"name":"other","type":"predicate","probability":1}]}' />);
  expect(screen.getByText(/题目和答案不匹配/)).toBeInTheDocument();
  expect(screen.getByText(/没有可读取的答案/)).toBeInTheDocument();
  expect(screen.queryByText("100%")).not.toBeInTheDocument();
  view.rerender(<DecisionResults input="bad json" output='{"answers":[{"type":"refusal"}]}' />);
  expect(screen.getByText("没有可读取的题目。")).toBeInTheDocument();
  expect(screen.getByText("该题拒答")).toBeInTheDocument();
  view.rerender(<DecisionResults input="bad json" />);
  expect(screen.getByText(/没有可读取的题目或答案/)).toBeInTheDocument();
});
