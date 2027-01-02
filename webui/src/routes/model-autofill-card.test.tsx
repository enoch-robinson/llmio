import { fireEvent, render, screen, within } from "@testing-library/react";
import { userEvent } from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import type { ModelAutofillPolicy } from "@/lib/api";
import { ModelAutofillCard } from "@/routes/model-autofill-card";
import { deferNextInAct } from "@/test/async";

const config = (value: unknown) => ({
  key: "model_autofill_policy",
  value: value === "" ? "" : JSON.stringify(value),
});

const api = vi.hoisted(() => ({
  getConfig: vi.fn(),
  updateConfig: vi.fn(),
}));

vi.mock("@/lib/api", async (original) => ({
  ...await original<typeof import("@/lib/api")>(),
  configAPI: { getConfig: api.getConfig, updateConfig: api.updateConfig },
}));

const policy = (over: Partial<ModelAutofillPolicy> = {}) => ({
  enabled: true,
  overwrite: false,
  allow_deprecated: false,
  sources: ["litellm", "models.dev"],
  ...over,
});

beforeEach(async () => {
  await (await import("@/i18n")).default.changeLanguage("zh-CN");
  vi.clearAllMocks();
  api.getConfig.mockImplementation(async (key: string) =>
    config(key === "model_autofill_policy" ? policy() : ""),
  );
  api.updateConfig.mockResolvedValue(config(""));
});

async function openAutofill() {
  const user = userEvent.setup();
  render(<ModelAutofillCard />);
  await screen.findByText(/自定义来源/);
  await user.click(screen.getByRole("button", { name: "编辑配置" }));
  const dialog = within(await screen.findByRole("dialog"));
  const click = (name: string) => user.click(dialog.getByRole("button", { name }));
  async function expand() {
    await click("展开高级来源顺序");
    return dialog.getByLabelText("来源顺序（逗号分隔）");
  }
  return { user, dialog, click, expand };
}

it("ModelAutofillCard 保存期间锁定编辑控件，保存成功后关闭并可重开", async () => {
  const pending = deferNextInAct(api.updateConfig);
  const { user, dialog, click, expand } = await openAutofill();
  const input = await expand();
  fireEvent.change(input, { target: { value: "litellm" } });
  const recommended = dialog.getByRole("button", { name: "使用推荐来源" });
  const overwrite = dialog.getByRole("switch", { name: "覆盖已有值" });
  const enabled = dialog.getByRole("switch", { name: "自动填写" });
  const advanced = dialog.getByRole("button", { name: "收起高级来源顺序" });
  await click("保存");
  expect(dialog.getByRole("button", { name: "保存" })).toBeDisabled();
  expect(input).toBeDisabled();
  expect(recommended).toBeDisabled();
  expect(overwrite).toBeDisabled();
  expect(enabled).toBeDisabled();
  expect(advanced).toBeDisabled();
  await pending.resolve(config(""));
  expect(screen.queryByRole("dialog")).toBeNull();
  await user.click(screen.getByRole("button", { name: "编辑配置" }));
  const reopened = within(await screen.findByRole("dialog"));
  expect(reopened.getByRole("switch", { name: "自动填写" })).toBeEnabled();
  expect(reopened.getByRole("button", { name: "保存" })).toBeEnabled();
});

it("保存中取消重开时新草稿保持锁定直到旧回执落地", async () => {
  const pending = deferNextInAct(api.updateConfig);
  const { user, dialog, click, expand } = await openAutofill();
  const input = await expand();
  fireEvent.change(input, { target: { value: "litellm" } });
  await click("保存");
  expect(dialog.getByRole("switch", { name: "自动填写" })).toBeDisabled();
  await click("取消");
  await user.click(screen.getByRole("button", { name: "编辑配置" }));
  const reopened = within(await screen.findByRole("dialog"));
  expect(reopened.getByRole("switch", { name: "自动填写" })).toBeDisabled();
  await pending.resolve(config(""));
  expect(reopened.getByRole("alert")).toHaveTextContent("已保存的配置有更新");
  expect(reopened.getByRole("switch", { name: "自动填写" })).toBeEnabled();
});
