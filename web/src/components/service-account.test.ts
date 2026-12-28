import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider, useI18n } from "@/i18n"
import { callerText, ServiceAccountName, validServiceAccount, type ServiceAccount } from "./service-account"

afterEach(() => { vi.unstubAllGlobals() })

const cases: [string, ServiceAccount, string, string][] = [
  ["a live one", { name: "Report job" }, "Report job · Service account", "Report job · 服务账号"],
  ["a deleted one", { deleted: true }, "Deleted service account · svc_1", "已删除的服务账号 · svc_1"],
  ["one whose name could not be read", {}, "Service account · svc_1", "服务账号 · svc_1"],
]

it("words the gateway's answer the same in a line and as an element", () => {
  for (const [name, account, en, zh] of cases) for (const [locale, want] of [["en", en], ["zh-CN", zh]] as const) {
    vi.stubGlobal("localStorage", { getItem: () => locale })
    const draw = (node: Parameters<typeof renderToStaticMarkup>[0]) => renderToStaticMarkup(h(I18nProvider, null, node))
    // A member of the list with the same ID or name never stands in for it.
    const Line = () => callerText({ user: "svc_1", service_account: account }, new Map([["svc_1", "Erin"]]), useI18n().t)
    expect(draw(h(Line)), name).toBe(want)
    const html = draw(h(ServiceAccountName, { id: "svc_1", account, href: "/people?services=svc_1" }))
    expect(html.replace(/<[^>]+>/g, ""), name).toBe(want.replace(" · ", " "))
    expect(html.includes("<a "), name).toBe(name === "a live one")
  }
})

it("names a person by the list, else by the ID", () => {
  const t = () => ""
  expect(callerText({ user: "u1" }, new Map([["u1", "Erin"]]), t)).toBe("Erin")
  expect(callerText({ user: "u2" }, new Map([["u1", "Erin"]]), t)).toBe("u2")
  expect(callerText({}, undefined, t)).toBe("")
})

it("refuses an answer of another shape", () => {
  for (const good of [undefined, {}, { name: "a" }, { deleted: true }]) expect(validServiceAccount(good)).toBe(true)
  for (const bad of [null, "a", { name: 1 }, { deleted: "yes" }]) expect(validServiceAccount(bad as never)).toBe(false)
})
