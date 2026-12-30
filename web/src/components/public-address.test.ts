import { createElement, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { chooseRole } from "@/lib/demo"
import { hasPortalKey, portalFetch, portalJSON, responseError, setPortalKey } from "@/lib/portal"
import { AccountError } from "@/pages/signin/account"
import { authenticate } from "@/pages/signin/data"
import { PortalErrorView } from "./portal"

const expected = "https://tollarch.example.test:8443"
const send = vi.fn<typeof fetch>()
function reject(expected_origin: unknown = expected, code = "origin_mismatch") {
  send.mockResolvedValueOnce(Response.json({ error: { code, type: code, expected_origin, message: "private response" } },
    { status: 403, headers: { "X-Tollarch-Request-Id": "req-address" } }))
}

function render(node: ReactNode, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(createElement(I18nProvider, null, node))
}

beforeEach(() => {
  vi.stubGlobal("window", { location: new URL("https://old.test/signin?next=/keys#private") })
  vi.stubGlobal("fetch", send.mockReset())
})

afterEach(() => {
  setPortalKey("")
  vi.unstubAllGlobals()
})

it("identifies the console address before offering passwords, keys or OIDC, without sending a return path", async () => {
  reject()
  const error = await portalJSON("/auth/info").catch(e => e)
  expect(new Headers(send.mock.calls[0][1]?.headers).get("X-Tollarch-Console-Origin")).toBe("https://old.test")
  const html = render(createElement(PortalErrorView, { error }))
  expect(html).toContain("public URL")
  expect(html).toContain(`href="${expected}"`)
  expect(html).toContain("req-address")
  expect(html).not.toMatch(/private|next=|access/)
  reject()
  await portalFetch("/portal/api/me")
  expect(new Headers(send.mock.calls[1][1]?.headers).has("X-Tollarch-Console-Origin")).toBe(false)
})

it("keeps the same correction and request ID on sign-in, demo choices and member and admin changes", async () => {
  for (const call of [
    () => authenticate({ email: "user@example.test", password: "fixture" }, new AbortController().signal),
    () => authenticate({ key: "fixture" }, new AbortController().signal),
    () => chooseRole(false, "/", "UTC"),
    () => portalJSON("/portal/api/keys", { method: "POST" }),
    async () => { throw responseError(await portalFetch("/admin/api/requests/test", { method: "POST" })) },
  ]) {
    reject()
    const error = await call().catch(e => e)
    expect(error).toMatchObject({ status: 403, code: "origin_mismatch", requestId: "req-address" })
    expect(hasPortalKey()).toBe(false)
    const props = { error, message: "incorrect account" }
    for (const view of [createElement(PortalErrorView, props), createElement(AccountError, props)]) {
      const html = render(view, "zh-CN")
      expect(html).toContain("对外地址")
      expect(html).toContain(`href="${expected}"`)
      expect(html).toContain("req-address")
      expect(html).not.toMatch(/incorrect account|private|fixture|没有访问权限/)
    }
  }
  expect(send).toHaveBeenCalledTimes(5)
})

it("shows HTTP as text and never exposes arbitrary destinations or other refusals as a public URL", async () => {
  async function show(origin: unknown, code?: string) {
    reject(origin, code)
    return render(createElement(PortalErrorView, { error: await portalJSON("/auth/info").catch(e => e) }))
  }
  const http = await show("http://localhost:8080")
  expect(http).toContain("http://localhost:8080")
  expect(http).not.toContain("href=")
  for (const origin of [null, ["private"], "javascript:private", "//private", expected + "/private", expected + "?private",
    expected + "#private", "https://user:private@tollarch.test", "https://private\\@tollarch.test", "<img src=private>"]) {
    const html = await show(origin)
    expect(html).not.toMatch(/href=|private|<img|have access/)
    expect(html).toContain("administrator")
  }
  const denied = await show(expected, "not_entitled")
  expect(denied).toContain("have access")
  expect(denied).not.toContain(expected)
})
