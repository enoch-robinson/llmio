// @vitest-environment node
import { describe, expect, it } from "vitest"

import { formatExpiryMoment, localEndOfDayIso } from "@/routes/auth-key-expiry"

describe("API Key 有效期时刻", () => {
  it("新选择的日期落在本地日末而不是零点", () => {
    const picked = new Date(2026, 0, 15, 10, 30, 45);
    const expiry = new Date(localEndOfDayIso(picked));

    expect(expiry.getFullYear()).toBe(2026);
    expect(expiry.getMonth()).toBe(0);
    expect(expiry.getDate()).toBe(15);
    expect(expiry.getHours()).toBe(23);
    expect(expiry.getMinutes()).toBe(59);
    expect(expiry.getSeconds()).toBe(59);
    expect(expiry.getMilliseconds()).toBe(999);
  })

  it("处理月末与闰年边界", () => {
    const expiry = new Date(localEndOfDayIso(new Date(2028, 1, 29, 12)));
    expect(expiry.getFullYear()).toBe(2028);
    expect(expiry.getMonth()).toBe(1);
    expect(expiry.getDate()).toBe(29);
    expect(expiry.getHours()).toBe(23);
  })

  it("展示到期时刻时包含具体时分秒", () => {
    const moment = new Date(2026, 5, 15, 9, 8, 7);
    const text = formatExpiryMoment(moment.toISOString());
    expect(text).toBe(
      moment.toLocaleString(undefined, {
        year: "numeric",
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        second: "2-digit",
      }),
    )
    expect(text).not.toBe(moment.toLocaleDateString())
  })

  it("无效时间原样返回", () => {
    expect(formatExpiryMoment("not-a-date")).toBe("not-a-date")
  })
})
