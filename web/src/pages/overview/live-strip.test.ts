import { describe, expect, it } from "vitest"

import { en } from "@/i18n/en"
import { zhCN } from "@/i18n/zh-CN"

describe("overview live strip copy and range wording", () => {
  it("labels the rolling 60-minute total accurately instead of requests per minute", () => {
    expect(zhCN["overview.live.requests"]).toBe("近 60 分钟请求")
    expect(en["overview.live.requests"]).toBe("Requests (60 min)")
    expect(zhCN["overview.live.independent_window"]).toContain("不受上方时间范围影响")
    expect(en["overview.live.independent_window"]).toContain("unaffected by the date range above")
  })
})
