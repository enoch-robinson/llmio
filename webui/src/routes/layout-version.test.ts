// @vitest-environment node
import { describe, expect, it } from "vitest"

import {
  compareForkVersions,
  isNewerForkRelease,
  parseForkVersion,
} from "@/routes/layout-version"

describe("Fork 版本比较", () => {
  it("只接受可比较的 Fork 正式版本标签", () => {
    expect(parseForkVersion("v0.10.4")).toEqual({ major: 0, minor: 10, patch: 4, fork: 0 })
    expect(parseForkVersion("v0.10.4-enoch.10")).toEqual({
      major: 0,
      minor: 10,
      patch: 4,
      fork: 10,
    })
    for (const value of ["dev", "sha-0123456789ab", "v0.11.0-rc.1", "", "0.10.4"]) {
      expect(parseForkVersion(value)).toBeNull()
    }
  })

  it("同一上游版本上 enoch 迭代高于基础版，并按数字比较", () => {
    expect(
      compareForkVersions(
        parseForkVersion("v0.10.4-enoch.10")!,
        parseForkVersion("v0.10.4-enoch.9")!,
      ),
    ).toBeGreaterThan(0)
    expect(isNewerForkRelease("v0.10.4", "v0.10.4-enoch.1")).toBe(true)
    expect(isNewerForkRelease("v0.10.4-enoch.1", "v0.10.4")).toBe(false)
    expect(isNewerForkRelease("v0.10.4-enoch.10", "v0.10.4-enoch.9")).toBe(false)
    expect(isNewerForkRelease("v0.10.4-enoch.10", "v0.10.4-enoch.10")).toBe(false)
    expect(isNewerForkRelease("v0.10.4-enoch.10", "v0.10.5")).toBe(true)
  })

  it("任意一侧不可比较时不提示更新", () => {
    expect(isNewerForkRelease("dev", "v0.10.4-enoch.10")).toBe(false)
    expect(isNewerForkRelease("sha-0123456789ab", "v0.10.4-enoch.10")).toBe(false)
    expect(isNewerForkRelease("v0.10.4-enoch.10", "dev")).toBe(false)
    expect(isNewerForkRelease("v0.10.4-enoch.10", "sha-0123456789ab")).toBe(false)
  })
})
