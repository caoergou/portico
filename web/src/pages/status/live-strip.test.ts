import { describe, expect, it } from "vitest"

import { en } from "@/i18n/en"
import { zhCN } from "@/i18n/zh-CN"

describe("the words of the live strip", () => {
  it("labels the rolling 60-minute total accurately instead of requests per minute", () => {
    expect(zhCN["overview.live.title"]).toBe("近 60 分钟")
    expect(en["overview.live.title"]).toBe("Last 60 minutes")
    expect(zhCN["overview.live.requests"]).toBe("请求数")
    expect(en["overview.live.requests"]).toBe("Requests")
  })
})
