import { fireEvent, render, screen, waitFor, within } from "@testing-library/react"
import { userEvent } from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { beforeEach, describe, expect, it, vi } from "vitest"

import i18n from "@/i18n"
import { deferNextInAct } from "@/test/async"
import * as api from "@/lib/api"
import { defaultCalendar, holidaySync, saveFailure, syncFailure } from "@/lib/peak-test-fixtures"
import { PeakCalendarCard } from "@/routes/peak-calendar"

vi.mock("@/lib/api", () => ({
  getPeakCalendar: vi.fn(),
  updatePeakCalendar: vi.fn(),
  syncPeakHolidays: vi.fn(),
}))

const { getPeakCalendar: get, updatePeakCalendar: update, syncPeakHolidays: sync } = vi.mocked(api)
const synced = holidaySync()
const source = /同步自 bundled:holidays\/2026\.json/
const zone = "Asia/Shanghai"
const weekdays = ["周一", "周二", "周三", "周四", "周五"]
const list = { name: "按日期覆盖" }
const editButton = { name: "编辑日历" }
let user: ReturnType<typeof userEvent.setup>

beforeEach(async () => {
  vi.resetAllMocks()
  get.mockResolvedValue(defaultCalendar)
  sync.mockResolvedValue(synced)
  update.mockResolvedValue(defaultCalendar)
  user = userEvent.setup()
  await i18n.changeLanguage("zh-CN")
})

function renderCard() {
  render(<PeakCalendarCard />, { wrapper: MemoryRouter })
}

async function openEditor() {
  await user.click(await screen.findByRole("button", editButton))
  const form = within(await screen.findByRole("dialog"))
  const button = (name: string) => form.getByRole("button", { name })
  const click = (name: string) => user.click(button(name))
  const timezone = () => form.getByPlaceholderText(zone)
  const rows = () => within(form.getByRole("list", list)).getAllByRole("listitem").map(row => within(row))

  async function changeZone(value: string) {
    await user.clear(timezone())
    await user.type(timezone(), value)
  }

  async function save() {
    await click("保存")
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1))
    return update.mock.calls[0][0]
  }

  return { form, button, click, timezone, rows, changeZone, save }
}

function edit(calendar = defaultCalendar) {
  get.mockResolvedValue(calendar)
  renderCard()
  return openEditor()
}

function closed() {
  return waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument())
}

describe("工作日日历卡片", () => {
  it("加载期间不展示默认值", async () => {
    get.mockReturnValue(new Promise(() => {}))
    renderCard()
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("加载中"))
    expect(screen.queryByText(zone)).not.toBeInTheDocument()
    expect(screen.getByRole("button", editButton)).toBeDisabled()
  })

  it("默认值、模型入口和按需展开的未同步说明", async () => {
    renderCard()
    expect(await screen.findByText(zone)).toBeInTheDocument()
    for (const text of ["周一至周五", "无", "从未同步"]) {
      expect(screen.getByText(text)).toBeInTheDocument()
    }
    expect(screen.getByRole("link", { name: /配置模型 × 上游时段/ })).toHaveAttribute("href", "/models")
    expect(screen.queryByText(/未同步节假日时/)).not.toBeInTheDocument()
    await user.click(screen.getByRole("button", { name: "峰谷工作日日历说明" }))
    expect(await screen.findByText(/未同步节假日时，不会自动包含法定节假日与调休/)).toBeInTheDocument()
  })

  it.each<[number[], string]>([
    [[1, 3, 6], "周一、周三、周六"],
    [[0, 6, 5, 4, 2, 1, 1, 9], "周一、周二、周四至周六、周日"],
    [[], "周一至周五"],
  ])("工作日 %j 按显示顺序合并连续三天以上", async (days, text) => {
    get.mockResolvedValue({ ...defaultCalendar, weekdays: days })
    renderCard()
    expect(await screen.findByText(text)).toBeInTheDocument()
  })

  it.each(["502 Bad Gateway", "网络不可达"])("读取失败 %s 禁止编辑，重试展示服务端日历", async message => {
    get.mockRejectedValueOnce(new Error(message))
    renderCard()
    const failed = "读取工作日日历失败"
    expect(await screen.findByText(failed)).toBeInTheDocument()
    expect(screen.getByText(message)).toBeInTheDocument()
    expect(screen.queryByText(zone)).not.toBeInTheDocument()
    expect(screen.getByRole("button", editButton)).toBeDisabled()
    get.mockResolvedValue(synced.calendar)
    await user.click(screen.getByRole("button", { name: "重试" }))
    expect(await screen.findByText(source)).toBeInTheDocument()
    expect(screen.queryByText(failed)).not.toBeInTheDocument()
  })

  it("已保存的日历显示覆盖条数与同步来源", async () => {
    get.mockResolvedValue(synced.calendar)
    renderCard()
    expect(await screen.findByText("2 天")).toBeInTheDocument()
    expect(screen.getByText(source)).toBeInTheDocument()
    expect(screen.queryByText(/还没有按日期的覆盖/)).not.toBeInTheDocument()
  })
})

describe("日历草稿与保存", () => {
  it("回填时区、星期、日期行和同步信息", async () => {
    const { form, timezone, button, rows } = await edit(synced.calendar)
    expect(timezone()).toHaveValue(zone)
    for (const day of weekdays) expect(button(day)).toHaveAttribute("aria-pressed", "true")
    expect(button("周六")).toHaveAttribute("aria-pressed", "false")
    const items = rows()
    expect(items).toHaveLength(2)
    expect(items[0].getByLabelText("日期")).toHaveValue("2026-10-01")
    expect(items[0].getByRole("radio", { name: "放假" })).toBeChecked()
    expect(items[1].getByRole("radio", { name: "上班" })).toBeChecked()
    expect(form.getByText(source)).toBeInTheDocument()
  })

  it("无覆盖时只显示说明；重新打开丢弃未保存编辑", async () => {
    const { form, changeZone, click } = await edit()
    expect(form.getByText("还没有任何按日期的覆盖。")).toBeInTheDocument()
    expect(form.queryByRole("list", list)).not.toBeInTheDocument()
    await changeZone("Not/AZone")
    await click("取消")
    await closed()
    expect((await openEditor()).timezone()).toHaveValue(zone)
  })

  it("未识别时区在保存时拦截，保留原值和对话框", async () => {
    const { form, changeZone, click } = await edit()
    await changeZone("Not/AZone")
    expect(form.queryByText(/无法识别/)).not.toBeInTheDocument()
    await click("保存")
    expect(await form.findByText("时区「Not/AZone」无法识别")).toBeInTheDocument()
    expect(update).not.toHaveBeenCalled()
    expect(screen.getByRole("dialog")).toBeInTheDocument()
  })

  it("空日期不提交", async () => {
    const { form, click } = await edit()
    await click("新增日期")
    await click("保存")
    expect(await form.findByText("日期覆盖「」不是 YYYY-MM-DD")).toBeInTheDocument()
    expect(update).not.toHaveBeenCalled()
  })

  it("保存被拦后修正立即清除提示", async () => {
    const { form, timezone, click, changeZone } = await edit()
    await user.type(timezone(), "X")
    await click("保存")
    expect(await form.findByText(/无法识别/)).toBeInTheDocument()
    await changeZone(zone)
    expect(form.queryByText(/无法识别/)).not.toBeInTheDocument()
    expect(form.queryByText(/条）/)).not.toBeInTheDocument()
  })

  it("工作日留空时省略字段", async () => {
    const { click, save } = await edit()
    for (const day of weekdays) await click(day)
    expect((await save()).weekdays).toBeUndefined()
  })

  it.each([
    ["无覆盖", defaultCalendar],
    ["已同步", synced.calendar],
  ] as const)("新增日期整份提交，卡片展示返回值：%s", async (_, result) => {
    update.mockResolvedValue(result)
    const { click, rows, save } = await edit()
    await click("新增日期")
    const [row] = rows()
    fireEvent.change(row.getByLabelText("日期"), { target: { value: "2026-10-01" } })
    await user.click(row.getByRole("radio", { name: "上班" }))
    expect(await save()).toStrictEqual({
      timezone: zone,
      weekdays: [1, 2, 3, 4, 5],
      dateOverrides: { "2026-10-01": "work" },
    })
    await closed()
    if (result.holidaySource) {
      expect(await screen.findByText("2 天")).toBeInTheDocument()
      expect(screen.getByText(source)).toBeInTheDocument()
    } else {
      expect(screen.getByText("无")).toBeInTheDocument()
    }
  })

  it("删除日期后不再提交该行", async () => {
    const { rows, save } = await edit(synced.calendar)
    await user.click(rows()[0].getByRole("button", { name: "删除该日期" }))
    expect((await save()).dateOverrides).toEqual({ "2026-10-08": "work" })
  })

  it("保存失败保留原文、重试入口和卡片", async () => {
    update.mockRejectedValueOnce(new Error(saveFailure))
    const { form, click, button } = await edit()
    await click("保存")
    expect(await form.findByText(saveFailure)).toBeInTheDocument()
    expect(screen.getByRole("dialog")).toBeInTheDocument()
    expect(button("保存")).toBeEnabled()
    expect(screen.queryByText(/同步自/)).not.toBeInTheDocument()
  })

  it("前一次保存晚到时不关闭重新打开的编辑器", async () => {
    const pending = deferNextInAct(update)
    const first = await edit()
    await first.save()
    await first.click("取消")
    const second = await openEditor()
    await second.changeZone("UTC")
    await pending.resolve(synced.calendar)
    expect(screen.getByRole("dialog")).toBeInTheDocument()
    expect(second.timezone()).toHaveValue("UTC")
    await second.click("取消")
    expect((await openEditor()).rows()).toHaveLength(2)
  })
})

describe("节假日同步", () => {
  it("同步和保存互斥；同步迟到只更新持久化结果，不改写新草稿", async () => {
    const pending = deferNextInAct(sync)
    const first = await edit()
    await first.click("从上游同步")
    expect(first.button("保存")).toBeDisabled()
    await first.click("取消")
    const second = await openEditor()
    expect(second.button("保存")).toBeDisabled()
    await pending.resolve(synced)
    expect(second.form.queryByRole("list", list)).not.toBeInTheDocument()
    expect(second.form.getByRole("alert")).toHaveTextContent("已保存的配置有更新")
    expect(second.button("保存")).toBeDisabled()
    await second.click("取消")
    const latest = await openEditor()
    expect(latest.rows()).toHaveLength(2)
    expect(latest.button("保存")).toBeEnabled()
  })
  it("失败保留原文，重试同时更新草稿与卡片，取消不能撤销同步", async () => {
    sync.mockRejectedValueOnce(new Error(syncFailure))
    const { form, click, button } = await edit()
    await click("从上游同步")
    expect(await form.findByText("节假日同步失败")).toBeInTheDocument()
    expect(form.getByText(syncFailure)).toBeInTheDocument()
    expect(update).not.toHaveBeenCalled()
    expect(button("重试同步")).toBeEnabled()
    await click("重试同步")
    const table = await form.findByRole("list", list)
    expect(within(table).getAllByRole("listitem")).toHaveLength(2)
    expect(form.queryByText("节假日同步失败")).not.toBeInTheDocument()
    await click("取消")
    await closed()
    expect(screen.getByText(source)).toBeInTheDocument()
  })

  it.each([
    [zone, false],
    ["UTC", false],
    ["UTC", true],
  ] as const)("同步保留时区 %s、增选周六 %s 和服务端覆盖", async (timezone, saturday) => {
    update.mockResolvedValue(synced.calendar)
    const { form, click, changeZone, save, rows } = await edit()
    if (timezone !== zone) await changeZone(timezone)
    if (saturday) await click("周六")
    await click("从上游同步")
    await form.findByRole("list", list)
    expect(form.getByPlaceholderText(zone)).toHaveValue(timezone)
    expect(rows()).toHaveLength(2)
    expect(await save()).toStrictEqual({
      ...synced.calendar,
      timezone,
      weekdays: saturday ? [1, 2, 3, 4, 5, 6] : [1, 2, 3, 4, 5],
      dateOverrides: { "2026-10-01": "rest", "2026-10-08": "work" },
    })
  })
})
