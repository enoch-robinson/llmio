import { act, render, screen } from "@testing-library/react";
import { userEvent } from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { getAuthKeysList } from "@/lib/api";
import { copyToClipboard } from "@/lib/utils";
import { setupChatgpt, type ChatgptStatus, type ChatgptSetupResponse } from "./chatgpt-api";
import { ChatgptQuickSetupDialog } from "./chatgpt-quick-setup";

vi.mock("@/lib/api", () => ({ getAuthKeysList: vi.fn() }));
vi.mock("./chatgpt-api", () => ({ setupChatgpt: vi.fn() }));
vi.mock("@/lib/utils", async (original) => ({
  ...await original<typeof import("@/lib/utils")>(),
  copyToClipboard: vi.fn(),
}));

const status = {
  models: [{ id: "gpt-test", name: "Display name" }],
  authorized_at: "2026-12-23T01:02:03Z",
} as ChatgptStatus;
const created = { key_id: 7, key: "test-private-key", model: "gpt-test", device: "ChatGPT-02" };
const dialog = (open: boolean) => (
  <ChatgptQuickSetupDialog open={open} status={status} onOpenChange={vi.fn()} />
);
const button = (name: string) => screen.getByRole("button", { name });

beforeEach(async () => {
  await (await import("@/i18n")).default.changeLanguage("zh-CN");
  vi.clearAllMocks();
  vi.mocked(getAuthKeysList).mockResolvedValue([{ id: 1, name: "ChatGPT-01" }]);
  vi.mocked(setupChatgpt).mockResolvedValue(created);
});

it("默认用上游 ID 和未占用名称，按需复制接入信息，关闭后清除密钥", async () => {
  const user = userEvent.setup();
  const { rerender } = render(dialog(true));
  expect(await screen.findByDisplayValue("ChatGPT-02")).toBeInTheDocument();
  expect(screen.getByLabelText("对外模型名")).toHaveValue("gpt-test");
  await user.click(button("创建模型与密钥"));
  expect(setupChatgpt).toHaveBeenCalledWith({
    upstream: "gpt-test", model: "gpt-test", device: "ChatGPT-02", authorized_at: status.authorized_at,
  });
  expect(screen.queryByText(created.key)).not.toBeInTheDocument();
  expect(copyToClipboard).not.toHaveBeenCalled();
  for (const [label, value] of [
    ["Base URL", `${location.origin}/v1`], ["API Key", created.key], ["模型", created.model],
  ]) {
    await user.click(button(`复制 ${label}`));
    expect(copyToClipboard).toHaveBeenLastCalledWith(value);
  }
  await user.click(button("显示密钥"));
  expect(screen.getByText(created.key)).toBeInTheDocument();
  expect(JSON.stringify(window.localStorage)).not.toContain(created.key);
  expect(JSON.stringify(window.sessionStorage)).not.toContain(created.key);
  rerender(dialog(false));
  rerender(dialog(true));
  await screen.findByDisplayValue("ChatGPT-02");
  expect(screen.queryByText(created.key)).not.toBeInTheDocument();
  expect(screen.queryByText("创建成功")).not.toBeInTheDocument();
});

it("勾选 Fast 后自动跟随对外名，拒绝重名并允许复制独立别名", async () => {
  const user = userEvent.setup();
  vi.mocked(setupChatgpt).mockResolvedValue({ ...created, model: "gpt-test-x", fast_model: "speed" });
  render(dialog(true));
  await screen.findByDisplayValue("ChatGPT-02");
  await user.click(screen.getByRole("checkbox", { name: "同时创建 Fast 别名" }));
  await user.type(screen.getByLabelText("对外模型名"), "-x");
  const fast = screen.getByLabelText("Fast 模型名");
  expect(fast).toHaveValue("gpt-test-x-fast");
  await user.clear(fast);
  expect(button("创建模型与密钥")).toBeDisabled();
  await user.type(fast, " gpt-test-x ");
  expect(button("创建模型与密钥")).toBeDisabled();
  await user.clear(fast);
  await user.type(fast, " speed ");
  expect(screen.getByText("新密钥仅允许访问这两个模型。")).toBeVisible();
  await user.click(button("创建模型与密钥"));
  expect(setupChatgpt).toHaveBeenCalledWith(expect.objectContaining({ model: "gpt-test-x", fast_model: "speed" }));
  await user.click(button("复制 Fast 模型名"));
  expect(copyToClipboard).toHaveBeenCalledWith("speed");
  expect(screen.queryByText(created.key)).not.toBeInTheDocument();
});

it("只提交管理员确认的订阅能力，切换上游时重置", async () => {
  const user = userEvent.setup();
  const catalog = { ...status, models: [...status.models, { id: "gpt-other", name: "Other" }] };
  render(<ChatgptQuickSetupDialog open status={catalog} onOpenChange={vi.fn()} />);
  await screen.findByDisplayValue("ChatGPT-02");
  const image = screen.getByRole("checkbox", { name: "图片输入" });
  expect(image).not.toBeChecked();
  await user.click(image);
  await user.click(screen.getByRole("combobox"));
  await user.click(screen.getByRole("option", { name: "Other" }));
  expect(screen.getByRole("checkbox", { name: "图片输入" })).not.toBeChecked();
  await user.click(screen.getByRole("checkbox", { name: "工具调用" }));
  await user.click(screen.getByRole("checkbox", { name: "结构化输出" }));
  await user.click(button("创建模型与密钥"));
  expect(setupChatgpt).toHaveBeenCalledWith(expect.objectContaining({
    upstream: "gpt-other", capabilities: { tool_call: false, image: false, structured_output: true },
  }));
});

it("提示重名，模型映射冲突时保留输入", async () => {
  const user = userEvent.setup();
  vi.mocked(setupChatgpt).mockRejectedValueOnce(new Error("Model conflicts with existing configuration"));
  render(dialog(true));
  const name = await screen.findByDisplayValue("ChatGPT-02");
  await user.clear(name);
  await user.type(name, "ChatGPT-01");
  expect(button("创建模型与密钥")).toBeDisabled();
  await user.type(name, "-custom");
  await user.type(screen.getByLabelText("对外模型名"), "-custom");
  await user.click(button("创建模型与密钥"));
  expect(screen.getByRole("alert")).toHaveTextContent("请更换对外模型名");
  expect(screen.getByLabelText("对外模型名")).toHaveValue("gpt-test-custom");
});

it("切换上游时跟随模型 ID，但不覆盖手动输入的别名", async () => {
  const user = userEvent.setup();
  const catalog = { ...status, models: [...status.models, { id: "gpt-other", name: "Other" }] };
  render(<ChatgptQuickSetupDialog open status={catalog} onOpenChange={vi.fn()} />);
  await screen.findByDisplayValue("ChatGPT-02");
  await user.click(screen.getByRole("combobox"));
  await user.click(screen.getByRole("option", { name: "Other" }));
  const alias = screen.getByLabelText("对外模型名");
  expect(alias).toHaveValue("gpt-other");
  await user.clear(alias);
  await user.type(alias, "private-chat");
  await user.click(screen.getByRole("combobox"));
  await user.click(screen.getByRole("option", { name: "Display name" }));
  await user.click(button("创建模型与密钥"));
  expect(setupChatgpt).toHaveBeenCalledWith(expect.objectContaining({
    upstream: "gpt-test", model: "private-chat",
  }));
});

it("关闭后返回的创建结果不会出现在新对话框或剪贴板", async () => {
  const user = userEvent.setup();
  let resolve!: (value: ChatgptSetupResponse) => void;
  vi.mocked(setupChatgpt).mockReturnValueOnce(new Promise((done) => { resolve = done; }));
  const { rerender } = render(dialog(true));
  await screen.findByDisplayValue("ChatGPT-02");
  await user.click(button("创建模型与密钥"));
  rerender(dialog(false));
  rerender(dialog(true));
  await act(async () => resolve(created));
  expect(button("创建模型与密钥")).toBeEnabled();
  expect(copyToClipboard).not.toHaveBeenCalled();
});
