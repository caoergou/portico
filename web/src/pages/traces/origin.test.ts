import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { TooltipProvider } from "@/components/ui/tooltip"
import { I18nProvider } from "@/i18n"
import { validAudit, type Trace } from "./data"
import { LeftOut } from "./origin"
import { RequestView } from "./request"
import { Results } from "./results"

afterEach(() => vi.unstubAllGlobals())

const text = (html: string) => html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")
const draw = (locale: string, node: React.ReactNode) => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, h(TooltipProvider, null, node)))
}
const names = new Map([["a", "Admin B"], ["m", "Member A"]])
const base: Trace = { request_id: "r1", time: "2026-12-24T06:00:00Z", user: "m", capability: "model:qwen-max", requested_model: "qwen-max", status: "ok", client: "claude-code", client_version: "2.1",
  client_ip: "203.0.113.7", observed: { kind: "ok" } }
const rows: Record<string, Trace> = {
  client: { ...base, origin: "client" },
  trial: { ...base, origin: "trial", client: "other", client_version: undefined },
  route: { ...base, origin: "test", tested: "route", user: "a", client: "other", capability: "channel:probe/x" },
  feature: { ...base, origin: "test", tested: "vision", user: "a", client: "other", capability: "channel:probe/x" },
  oldTest: { ...base, origin: "test", user: "a", client: undefined, capability: "channel:probe/x" },
  old: { ...base, client: "other", client_version: undefined },
}

describe("the origin of a request", () => {
  it("stands in place of the client in the list, on both widths and in both languages", () => {
    const cells = (row: Trace, locale: string) => {
      expect(validAudit({ rows: [row], matched: 1 })).toBe(true)
      const html = draw(locale, h(Results, { rows: [row], names, open: () => {} }))
      const found = [...html.slice(html.indexOf("data-request-id") - 2000).matchAll(/<td[^>]*>(.*?)<\/td>/g)].map((m) => m[1]).slice(-7)
      return { person: text(found[1]), phone: text(found[2]), client: text(found[3]), icon: found[3].includes("<svg") }
    }
    for (const [locale, words] of [["en", { client: "Claude Code 2.1", trial: "Trial in the console", test: "Administrator test", feature: "Image input", other: "Other client", dot: "|" }],
      ["zh-CN", { client: "Claude Code 2.1", trial: "控制台试用", test: "管理员测试", feature: "图片输入", other: "其他客户端", dot: "|" }]] as const) {
      expect(cells(rows.client, locale)).toMatchObject({ client: `|${words.client}|203.0.113.7|`, icon: false })
      expect(cells(rows.trial, locale)).toMatchObject({ client: `|${words.trial}|203.0.113.7|`, icon: true, person: "|Member A|" })
      expect(cells(rows.route, locale)).toMatchObject({ client: `|${words.test}|203.0.113.7|`, icon: true, person: "|Admin B|" })
      expect(cells(rows.feature, locale)).toMatchObject({ client: `|${words.test}|${words.feature}|203.0.113.7|`, icon: true })
      expect(cells(rows.oldTest, locale).client).toBe(`|${words.test}|203.0.113.7|`)
      // An older trial is not guessed.
      expect(cells(rows.old, locale)).toMatchObject({ client: `|${words.other}|203.0.113.7|`, icon: false })
      expect(cells(rows.feature, locale).phone).toContain(`|Admin B| · |${words.test}| · ${words.feature} · 203.0.113.7`)
      expect(cells(rows.trial, locale).phone).toContain(`|Member A| · |${words.trial}| · 203.0.113.7`)
      expect(cells(rows.client, locale).phone).toContain(`|Member A| · ${words.client} · 203.0.113.7`)
    }
  })

  it("leads the record, names who ran a test, and links to the model and its other tests", () => {
    const view = (row: Trace, locale: string) => draw(locale, h(RequestView, { row, names }))
    const route = view(rows.route, "en")
    expect(text(route)).toContain("|Succeeded|Administrator test of a route · run by Admin B|qwen-max|\u00a0· |")
    expect(text(route)).toContain("|The prompt of a test is fixed. |All tests of this model|Where it came from|")
    expect(route).toContain('href="/traces?model=qwen-max&amp;range=all&amp;origin=test"')
    expect(route).toContain('href="/models/qwen-max"')
    // Said once, and not as a member's request.
    expect(text(route).split("Admin B")).toHaveLength(2)
    expect(text(route)).not.toContain("|Member|")
    expect(text(view(rows.feature, "en"))).toContain("|Administrator test of a feature: Image input · run by Admin B|")
    expect(text(view(rows.oldTest, "en"))).toContain("|Administrator test · run by Admin B|")
    expect(text(view(rows.route, "zh-CN"))).toContain("|管理员线路测试 · 由 Admin B 发起|")
    expect(text(view(rows.route, "zh-CN"))).toContain("|测试使用固定的提示词。 |这个模型的全部测试|")
    expect(text(view(rows.feature, "zh-CN"))).toContain("|管理员功能测试：图片输入 · 由 Admin B 发起|")
    // Someone who left the list of members still has an ID.
    expect(text(draw("en", h(RequestView, { row: rows.route, names: new Map([["m", "Member A"]]) })))).toContain("run by a|")

    const trial = view(rows.trial, "en")
    expect(text(trial)).toContain("|Succeeded|Trial in the console|")
    expect(text(trial)).toContain("|Member|Member A|")
    expect(trial).not.toMatch(/origin=test|\/models\//)
    expect(text(view(rows.trial, "zh-CN"))).toContain("|控制台试用|")
    // The section is about the origin, so its first fact has another name.
    expect(text(view(rows.client, "en"))).toContain("|Where it came from|Request type|Client request|Member|Member A|Client|Claude Code 2.1|")
    expect(text(view(rows.client, "zh-CN"))).toContain("|请求来源|请求类型|客户端请求|")
    expect(view(rows.old, "en")).not.toMatch(/request-kind|Client request|Trial/)
  })

  it("never shows the ID of a route as a model, and leads to the provider account instead", () => {
    const nameless: Trace = { ...rows.oldTest, capability: "channel:probe/dep-7f3a", requested_model: undefined }
    const via: Trace = { ...nameless, attempts: [{ status: "ok", connection_id: "con 1", deployment_id: "dep-7f3a", account_name: "East" }] }
    for (const [locale, words] of [["en", "Model not recorded"], ["zh-CN", "未记录模型"]] as const) {
      for (const row of [nameless, via]) {
        const list = draw(locale, h(Results, { rows: [row], names, open: () => {} })), view = draw(locale, h(RequestView, { row, names }))
        for (const html of [list, view]) {
          expect(text(html)).toContain(words)
          expect(html).not.toContain("dep-7f3a")
        }
        expect(view).not.toContain('href="/models/')
        expect(view.includes('href="/vendors/con%201"')).toBe(row === via)
      }
    }
    expect(draw("en", h(RequestView, { row: rows.route, names }))).not.toContain('href="/vendors/')
  })

  it("is the gateway's word, whatever the names in a record look like", () => {
    const row = { ...base, capability: "channel:probe/x", origin: "client" }
    expect(text(draw("en", h(Results, { rows: [row], names, open: () => {} })))).not.toContain("Administrator test")
  })

  it("says how many tests are left out, and which requests cannot be sorted", () => {
    const line = (origin: string, data?: object, locale = "en") => text(draw(locale, h(LeftOut, { origin, data, show: () => {} })))
    expect(line("", { hidden_tests: 1234 })).toBe("|1,234 administrator tests in this period are not shown.|Show|")
    expect(line("", { hidden_tests: 1 })).toBe("|1 administrator test in this period is not shown.|Show|")
    expect(line("", { hidden_tests: 12 }, "zh-CN")).toBe("|这段时间有 12 笔管理员测试没有列出。|显示|")
    const bar = (n: number, locale: string) => text(draw(locale, h(LeftOut, { origin: "", data: { hidden_tests: n }, bar: true, show: () => {} })))
    expect(bar(2, "en")).toBe("|2 administrator tests in the selected bar are not shown.|Show|")
    expect(bar(1, "zh-CN")).toBe("|所选时段有 1 笔管理员测试没有列出。|显示|")
    expect(line("all", { hidden_tests: 0 })).toBe("|Administrator tests are shown.|Hide|")
    expect(line("client", { unknown_origin: 41 })).toBe("|41 older requests also match, but their origin was not recorded.|")
    for (const empty of [line(""), line("", { hidden_tests: 0 }), line("test", { hidden_tests: 0, unknown_origin: 0 })]) expect(empty).toBe("")
  })
})
