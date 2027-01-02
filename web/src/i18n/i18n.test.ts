import { describe, expect, it } from "vitest"

import { en } from "./en"
import { LOCALES, pickLocale, translate } from "./index"
import { en as vendorsEn } from "./vendors"
import { zhCN } from "./zh-CN"

const placeholders = (s: string) => [...s.matchAll(/\{\d+\}/g)].map((m) => m[0]).sort()

describe("locales", () => {
  it("names the destination before the separate action to connect a report", () => {
    expect(en["plugins.use"]).toBe("Go to " + en["vendors.subUsage"])
    expect(zhCN["plugins.use"]).toBe("前往" + zhCN["vendors.subUsage"])
    expect(en["vendors.plugAdd"]).toBe("Connect report")
    expect(zhCN["vendors.plugAdd"]).toBe("接入报告")
  })

  it("have the same keys and placeholders", () => {
    for (const [code, messages] of Object.entries(LOCALES)) {
      expect(Object.keys(messages).sort(), code).toEqual(Object.keys(en).sort())
      for (const key of Object.keys(en) as (keyof typeof en)[]) {
        expect(placeholders(messages[key]), `${code} ${key}`).toEqual(placeholders(en[key]))
        expect(messages[key].trim(), `${code} ${key}`).not.toBe("")
      }
    }
  })

  it("use full-width punctuation in Chinese", () => {
    for (const [key, value] of Object.entries(zhCN)) {
      expect(value, key).not.toMatch(/[一-鿿][,.;:!?]|[,;:!?][一-鿿]/)
    }
  })

  it("use straight apostrophes in the English vendor texts", () => {
    for (const [key, value] of Object.entries(vendorsEn)) expect(value, key).not.toContain("’")
    expect(vendorsEn["vendors.subRisk"]).not.toContain("’")
    expect(vendorsEn["vendors.subMissing"]).toContain("account's approval")
    expect(vendorsEn["vendors.fundEstimateBasis"]).toContain("model's metered rates")
  })

  it("pick the saved language, then the browser's, then English", () => {
    expect(pickLocale(["zh-CN", "en-US"])).toBe("zh-CN")
    expect(pickLocale(["", "zh-TW"])).toBe("zh-CN")
    expect(pickLocale(["en", "zh-CN"])).toBe("en")
    expect(pickLocale(["fr-FR"])).toBe("en")
    expect(pickLocale([])).toBe("en")
  })

  it("fill placeholders", () => {
    expect(translate("zh-CN", "shell.request_id", "abc")).toBe("请求 ID abc")
  })
})

describe("first-run and gateway terminology", () => {
  it("uses current navigation labels and keeps the two kinds of codes separate", () => {
    expect(en["settings.budgetHint"]).toContain("in " + en["nav.people"])
    expect(en["devices.allAsk"]).toContain("connect codes")
    // The sign-in page names a button and the page it is on.
    for (const texts of [en, zhCN]) for (const name of ["devices.others", "nav.account"] as const) expect(texts["signin.browserOnly"]).toContain(texts[name])
    expect(en["setup.token"]).toBe("Setup code")
    expect(en["tools.agentIntro"]).toContain("never asks for a key in chat.")
    expect(zhCN["tools.agentIntro"]).toContain("不会让你在聊天里粘贴密钥。")
    expect(translate("en", "tools.sent", "target")).toBe("New request received for model target.")
  })

  it("directs an administrator to the Providers page when a client protocol has no model", () => {
    const enText = translate("en", "tools.unsupportedAdmin", "Codex", "OpenAI Responses", en["nav.vendors"])
    expect(enText).toBe("Codex needs a model that supports OpenAI Responses. Add one on the Providers page.")
    expect(enText).not.toContain("administrator")
    const zhText = translate("zh-CN", "tools.unsupportedAdmin", "Codex", "OpenAI Responses", zhCN["nav.vendors"])
    expect(zhText).toBe("Codex 需要支持 OpenAI Responses 的模型，请在「供应商」页面添加。")
    expect(zhText).not.toContain("管理员")
  })

  it.each(["tools.start", "tools.secret", "tools.finish"])("omits the retired setup prompt fragment %s", (key) => {
    for (const [code, messages] of Object.entries(LOCALES)) {
      expect(Object.hasOwn(messages, key), code).toBe(false)
    }
  })

  it("keeps periods, unknown prices and permission outcomes distinct", () => {
    expect(en["people.unused"]).toBe("No calls this month")
    expect(en["usage.cache"]).toBe("Cache hit rate")
    expect(zhCN["usage.unknown"]).toBe("未知")
    expect(zhCN["usage.unknown"]).not.toBe(zhCN["usage.unpriced"])
    expect(zhCN["models.slots"]).toBe("固定模型名")
    for (const locale of [en, zhCN]) {
      expect(locale["connect.pdf"]).toBe(locale["models.pdf"])
      expect(locale["setup.address"]).toBe(locale["settings.url"])
      expect(locale["usage.denied"]).toBe(locale["status.denied"])
      expect(locale["invite.invalid"]).toContain("1,024")
    }
  })

  it("keeps the public terms on the existing identifiers", () => {
    expect(en["overview.flow.supplier"]).toBe("Provider")
    expect(zhCN["overview.live.failovers"]).toBe("切换到备用")
    expect(zhCN["people.revoke"]).toBe("撤销")
    expect(zhCN["traces.copy"]).toBe(zhCN["usage.copy"])
    expect(zhCN["status.id"]).toBe("请求 ID")
    expect(en["status.denied"]).toBe("Refused")
    expect(zhCN["status.denied"]).toBe("已拒绝")
  })

  it("names each metric, backup and refusal the same way throughout", () => {
    for (const [key, enText, zhText] of [
      ["overview.spend.error_rate", "Failure rate", "失败率"], ["overview.live.point_errors", "Failed: {0}", "失败 {0}"], ["status.standby", "Backup available", "有备用线路"], ["status.denied", "Refused", "已拒绝"],
      ["status.quota", "Refused by spending limit", "超额被拒"], ["usage.latency", "Duration", "耗时"], ["sessions.elapsed", "Total request duration", "累计请求耗时"], ["traces.volumePeak", "Peak {0} · each bar is {1}", "峰值 {0} · 每根柱代表 {1}"],
      ["status.providers.latency", "Duration", "耗时"], ["status.providers.col_latency", "P50 / P95 duration", "P50 / P95 耗时"], ["models.activityTotal", "Duration · median", "耗时中位数"], ["vendors.totalTime", "Duration", "耗时"],
    ] as const) {
      expect(en[key], key).toBe(enText)
      expect(zhCN[key], key).toBe(zhText)
    }
    for (const [key, value] of Object.entries(en)) expect(value, key).not.toMatch(/\b(standby|buckets|latency|total time)\b/i)
    for (const [key, value] of Object.entries(zhCN)) expect(value, key).not.toMatch(/分桶|延迟|总耗时/)
    for (const messages of [en, zhCN]) expect(messages["cause.short.policy"]).toBe(messages["reason.short.policy_blocked"])
    expect(en["traces.stepDayOne"]).toBe("1 day"); expect(en["traces.stepDay"]).toBe("{0} days")
    expect(en["models.markRefused"]).toBe("Hidden and refused by spending limits")
    expect(zhCN["models.markRefused"]).toBe("对有限额的成员隐藏，请求会被拒绝")
    expect(zhCN["settings.guardrailDesc.audit"]).toBe("只记录找到了哪类内容、几处，不改也不拒绝请求。")
    expect(zhCN["people.zeroBlocksWarning"]).toBe("填 0 会立即停止这个周期的消费，新请求都会被拒绝。不想设上限请留空。")
    expect(en["people.serviceDisableNote"]).toContain("refuse new live requests")
    expect(en["reference.err.secret_detected"]).toContain("refused this attempt")
    expect(zhCN["reference.err.secret_detected"]).toContain("已拒绝本次尝试")
  })
})

it("warns visitors about sharing, resets and private data before and after sign-in", () => {
  for (const key of ["demo.intro", "demo.notice"] as const) {
    for (const phrase of ["Shared demo", "Others can see", "resets regularly", "Never enter real keys or personal information"]) {
      expect(en[key]).toContain(phrase)
    }
    for (const phrase of ["共享演示", "其他人能看到", "定期重置", "请勿输入真实密钥或个人信息"]) {
      expect(zhCN[key]).toContain(phrase)
    }
  }
})
