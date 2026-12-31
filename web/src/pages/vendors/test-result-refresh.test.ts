import { createElement as h, type ReactElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { PortalError } from "@/lib/portal"
import type { Account, Directory, Outcome } from "./contract"
import { canInviteMembers, Results } from "./results"

const directory: Directory = { presets: [], protocols: [], groups: [], proxy_profiles: [], channel_status: {} }
function render(children: ReactElement, locale = "en") {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, { children }))
}
afterEach(() => vi.unstubAllGlobals())

const account: Account = {
  id: "relay", name: "Demo Relay", revision: 1, base_url: "http://127.0.0.1:9/v1",
  default_groups: [], auto_sync: true, deployments: [],
}

function report(deployments: Outcome["deployments"], syncError: unknown) {
  return { name: account.name, account, results: [{ public_model: "demo-model", upstream_model: "demo-model", groups_status: "unchanged", deployments }], syncError }
}

it("shows a failed test result without the automatic refresh error that followed the same save", () => {
  const page = h(Results, {
    reports: [report([{ protocol: "openai-chat", status: "probe_failed", request_id: "probe-req-1", http_status: 401 }], new PortalError(502, "sync-req-1"))],
    directory, done: vi.fn(),
  })
  const en = render(page)
  expect(en).toContain("Provider saved")
  expect(en).toContain("Failed models (1)")
  expect(en).toContain("HTTP 401")
  expect(en).toContain("/traces?id=probe-req-1")
  expect(en).not.toContain("Refresh failed")
  expect(en).not.toContain("Could not complete the request")
  expect(en).not.toContain("sync-req-1")
  const zh = render(page, "zh-CN")
  expect(zh).toContain("供应商已保存")
  expect(zh).toContain("HTTP 401")
  expect(zh).toContain("/traces?id=probe-req-1")
  expect(zh).not.toContain("刷新失败")
  expect(zh).not.toContain("请求未完成")
  expect(zh).not.toContain("sync-req-1")
})

it("shows a failed test result without the refresh error when another model in the batch passed", () => {
  const page = h(Results, {
    reports: [report([
      { protocol: "openai-chat", status: "enabled", request_id: "probe-req-2" },
      { protocol: "openai-chat", status: "probe_failed", request_id: "probe-req-3", http_status: 404 },
    ], new PortalError(502, "sync-req-2"))],
    directory, done: vi.fn(),
  })
  const en = render(page)
  expect(en).toContain("/traces?id=probe-req-2")
  expect(en).toContain("Enabled")
  expect(en).toContain("HTTP 404")
  expect(en).toContain("/traces?id=probe-req-3")
  expect(en).not.toContain("Refresh failed")
  expect(en).not.toContain("sync-req-2")
})

it("keeps the refresh failure notice and its retry context when the tested models passed", () => {
  const page = h(Results, {
    reports: [report([{ protocol: "openai-chat", status: "enabled", request_id: "probe-req-4" }], new PortalError(502, "sync-req-3"))],
    directory, done: vi.fn(),
  })
  const en = render(page)
  expect(en).toContain("Provider saved")
  expect(en).toContain("Refresh failed. The last saved list is shown.")
  expect(en).toContain("Could not complete the request. Try again.")
  expect(en).toContain("sync-req-3")
  expect(en).toContain("Enabled models (1)")
})

it("offers inviting a member from the test result page when invitations are available", () => {
  const page = h(Results, {
    reports: [report([{ protocol: "openai-chat", status: "enabled", request_id: "probe-req-5" }], undefined)],
    directory, done: vi.fn(), invite: true,
  })
  const en = render(page)
  expect(en).toContain('href="/people?panel=invite"')
  expect(en).toContain("Invite a member")
  expect(en).toContain(">Done<")
  expect(en).toMatch(/<a href="\/people\?panel=invite"[^>]*data-variant="outline"/)
  const zh = render(page, "zh-CN")
  expect(zh).toContain('href="/people?panel=invite"')
  expect(zh).toContain("邀请成员")
  expect(zh).toContain(">完成<")
})

it("hides the invite action when invitations cannot open", () => {
  const reports = [report([{ protocol: "openai-chat", status: "enabled", request_id: "probe-req-6" }], undefined)]
  for (const invite of [undefined, false]) {
    const html = render(h(Results, { reports, directory, done: vi.fn(), invite }))
    expect(html).not.toContain('href="/people?panel=invite"')
    expect(html).not.toContain("Invite a member")
  }
})

it("only offers invitations to local accounts with a non-admin group", () => {
  expect(canInviteMembers({ password: true }, [{ admin: false }])).toBe(true)
  expect(canInviteMembers({ password: true }, [{ admin: true }])).toBe(false)
  expect(canInviteMembers({ password: false }, [{ admin: false }])).toBe(false)
  expect(canInviteMembers({}, [{ admin: false }])).toBe(false)
  expect(canInviteMembers(undefined, [{ admin: false }])).toBe(false)
})
