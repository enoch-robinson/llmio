import { render, screen, waitFor } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { beforeEach, describe, expect, it, vi } from "vitest"

import { QuotaEditorDialog } from "@/routes/quota-editor"
import {
  createQuotaSource,
  deleteQuotaSource,
  testQuotaSource,
  updateQuotaSource,
} from "@/lib/api"
import type { QuotaBuiltinInfo, QuotaSource } from "@/lib/quota"

vi.mock("@/lib/api", () => ({
  createQuotaSource: vi.fn(),
  updateQuotaSource: vi.fn(),
  deleteQuotaSource: vi.fn(),
  testQuotaSource: vi.fn(),
}))

const mocked = {
  create: vi.mocked(createQuotaSource),
  update: vi.mocked(updateQuotaSource),
  remove: vi.mocked(deleteQuotaSource),
  test: vi.mocked(testQuotaSource),
}
const BUILTINS: QuotaBuiltinInfo[] = [
  { id: "deepseek", label: "DeepSeek 余额", doc: "GET /user/balance", verified: true },
  {
    id: "scnet",
    label: "国家超算 TokenPlan（登录型）",
    doc: "走控制台会话：RSA 加密 SSO 登录 + cookie jar。需填账号口令",
    verified: false,
    needsLogin: true,
    envKeys: ["SCNET_USER", "SCNET_PASS"],
  },
]

const login: QuotaSource = { id: "s1", name: "超算", enabled: true, type: "builtin", builtin: "scnet" }
const http: QuotaSource = {
  id: "s3",
  name: "中转站",
  enabled: true,
  type: "http",
  url: "https://api.example.com/usage",
}
const envInput = () => screen.getByPlaceholderText(/SCNET_USER=\s*SCNET_PASS=/)

function renderDialog(source: QuotaSource | null) {
  const onSaved = vi.fn()
  render(
    <QuotaEditorDialog
      open
      onOpenChange={() => {}}
      source={source}
      builtins={BUILTINS}
      defaults={{ refresh: 60, warning: 80 }}
      onSaved={onSaved}
    />
  )
  const user = userEvent.setup()
  const click = (name: string) => user.click(screen.getByRole("button", { name }))
  const save = async () => {
    await click("保存")
    await waitFor(() => expect(mocked.update).toHaveBeenCalledTimes(1))
    return mocked.update.mock.calls[0][0]
  }
  return { user, onSaved, click, save }
}

beforeEach(async () => {
  vi.clearAllMocks()
  mocked.create.mockResolvedValue({} as QuotaSource)
  mocked.update.mockResolvedValue({} as QuotaSource)
  const i18n = (await import("@/i18n")).default
  await i18n.changeLanguage("zh-CN")
})

describe("数据源编辑器 · 新增", () => {
  it("默认是 DeepSeek，不摆出环境变量字段（它不从 env 读凭据）", () => {
    renderDialog(null)

    expect(screen.getByText("新增数据源")).toBeInTheDocument()
    expect(screen.queryByText("环境变量")).not.toBeInTheDocument()
  })
})

describe("数据源编辑器 · 登录型内置适配器", () => {
  it("超算给出环境变量输入框，占位符直接写明要填哪两个键", () => {
    // 键名由适配器读死，界面不写出来用户只能靠猜或者翻源码
    renderDialog(login)
    expect(screen.getByText("环境变量")).toBeInTheDocument()
    expect(envInput()).toBeInTheDocument()
  })

  it("填好的账号口令随保存提交", async () => {
    const { user, save } = renderDialog(login)
    await user.type(envInput(), "SCNET_USER=alice{enter}SCNET_PASS=hunter2")
    expect((await save()).env).toEqual({ SCNET_USER: "alice", SCNET_PASS: "hunter2" })
  })

  it("已保存的凭据以掩码回填，不动它就是原样回传（由服务端还原）", async () => {
    // 回填成空会让"保存一个改了超时的源"顺手把口令清掉；回填掩码则服务端
    // 认得出"没改过"，这正是 MaskSource / ResolveSourceSecrets 的约定
    const { save } = renderDialog({
      ...login,
      baseUrl: "https://www.scnet.cn",
      env: { SCNET_USER: "alice", SCNET_PASS: "****4321" },
    })

    expect(screen.getByDisplayValue("https://www.scnet.cn")).toBeInTheDocument()
    expect(envInput()).toHaveValue("SCNET_USER=alice\nSCNET_PASS=****4321")
    expect((await save()).env).toEqual({ SCNET_USER: "alice", SCNET_PASS: "****4321" })
  })
})

describe("数据源编辑器 · 编辑已有源", () => {
  it("脚本内容与 env 都回填，保存后一个不少", async () => {
    const { save } = renderDialog({
      id: "s2",
      name: "自写脚本",
      enabled: true,
      type: "script",
      scriptSource: "output({ items: [] })",
      env: { API_KEY: "****9999" },
    })

    expect(screen.getByDisplayValue("output({ items: [] })")).toBeInTheDocument()
    const sent = await save()
    expect(sent.scriptSource).toBe("output({ items: [] })")
    expect(sent.env).toEqual({ API_KEY: "****9999" })
  })

  it("高级项（请求头 / 查询参数 / 固定字段 / 字段映射）回填后仍在配置里", async () => {
    const { click, save } = renderDialog({
      ...http,
      headers: { "x-foo": "bar", "x-org": "acme" },
      query: { page: "1" },
      constants: { window: "month" },
      map: { label: "name", unit: "=CREDITS" },
    })

    expect(screen.getByDisplayValue("https://api.example.com/usage")).toBeInTheDocument()
    await click("展开高级")
    expect(screen.getByDisplayValue(/x-foo=bar\s*x-org=acme/)).toBeInTheDocument()
    expect(screen.getByDisplayValue("page=1")).toBeInTheDocument()
    expect(screen.getByDisplayValue("window=month")).toBeInTheDocument()
    expect(screen.getByDisplayValue(/label=name\s*unit==CREDITS/)).toBeInTheDocument()
    const sent = await save()
    expect(sent.headers).toEqual({ "x-foo": "bar", "x-org": "acme" })
    expect(sent.query).toEqual({ page: "1" })
    expect(sent.constants).toEqual({ window: "month" })
    expect(sent.map).toEqual({ label: "name", unit: "=CREDITS" })
  })

  it("多行填写的请求头与查询参数随保存提交", async () => {
    const { user, click, save } = renderDialog({ ...http, id: "s7" })
    await click("展开高级")
    await user.type(screen.getByPlaceholderText("如 page=1&size=20"), "page=2&size=5")
    await user.type(
      screen.getByPlaceholderText("如 x-foo=bar（一行一条）"),
      "x-foo=bar{enter}x-org=acme"
    )
    const sent = await save()
    expect(sent.headers).toEqual({ "x-foo": "bar", "x-org": "acme" })
    expect(sent.query).toEqual({ page: "2", size: "5" })
  })

  it("basic 鉴权给出用户名输入框，改过的用户名随保存提交", async () => {
    const { user, save } = renderDialog({
      ...http,
      id: "s8",
      auth: { type: "basic", user: "alice" },
    })

    const name = screen.getByPlaceholderText("用户名")
    expect(name).toHaveValue("alice")
    expect(screen.queryByPlaceholderText("x-api-key")).not.toBeInTheDocument()

    await user.clear(name)
    await user.type(name, "bob")
    expect((await save()).auth).toEqual({ type: "basic", user: "bob" })
  })

  it("bearer 鉴权不给用户名框，头名照旧可改", async () => {
    renderDialog({ ...http, id: "s9", auth: { type: "bearer", header: "Authorization" } })
    expect(screen.queryByPlaceholderText("用户名")).not.toBeInTheDocument()
    expect(screen.getByDisplayValue("Authorization")).toBeInTheDocument()
  })

  it("改一处、存一次，别的字段不受牵连", async () => {
    const { user, save } = renderDialog({
      ...login,
      id: "s4",
      baseUrl: "https://www.scnet.cn",
      path: "/console/api/plan",
      timeout: 45,
      warningAt: 90,
      env: { SCNET_USER: "alice", SCNET_PASS: "****4321" },
    })

    const name = screen.getByDisplayValue("超算")
    await user.clear(name)
    await user.type(name, "超算（主）")
    expect(await save()).toMatchObject({
      id: "s4",
      name: "超算（主）",
      builtin: "scnet",
      baseUrl: "https://www.scnet.cn",
      path: "/console/api/plan",
      timeout: 45,
      warningAt: 90,
    })
  })
})

describe("数据源编辑器 · 错误", () => {
  it("试跑失败把上游的原话摆出来，而不是只说失败", async () => {
    mocked.test.mockResolvedValue({
      ok: false,
      items: null,
      status: "unknown",
      error: "登录失败：账号或口令不对",
      durationMs: 120,
    })
    const { click } = renderDialog({ ...login, id: "s5" })
    await click("试跑（不保存）")
    expect(await screen.findByText("试跑失败")).toBeInTheDocument()
    expect(screen.getByText("登录失败：账号或口令不对")).toBeInTheDocument()
  })

  it("保存失败保留对话框，原文进 toast 之外还能重试", async () => {
    mocked.update.mockRejectedValue(new Error("数据源 id 已存在：s1"))
    const { save, onSaved } = renderDialog({ ...login, env: { SCNET_USER: "a", SCNET_PASS: "b" } })
    await save()
    expect(onSaved).not.toHaveBeenCalled()
    expect(screen.getByRole("button", { name: "保存" })).toBeEnabled()
  })
})

describe("数据源编辑器 · 删除", () => {
  it("删除按 id 发，成功后把删除事件交给页面", async () => {
    mocked.remove.mockResolvedValue(undefined)
    const { onSaved, click } = renderDialog({ ...login, id: "s6", name: "旧源", builtin: "deepseek" })
    await click("删除")
    await waitFor(() => expect(mocked.remove).toHaveBeenCalledWith("s6"))
    expect(onSaved).toHaveBeenCalledWith(expect.objectContaining({ id: "s6" }), true)
  })
})
