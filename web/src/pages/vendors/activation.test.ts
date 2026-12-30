import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { I18nProvider } from "@/i18n"
import { Results } from "./results"
import { afterEach, expect, it, vi } from "vitest"
import { retryRoute, testExplicit } from "./actions"
import type { Account } from "./contract"
import { unresolvedGrants } from "./grants"

const account: Account = {
  id: "a", name: "A", base_url: "https://example.invalid", revision: 4, default_groups: ["Readers"], auto_sync: true,
  deployments: ["a", "b"].map(id => ({ id, public_model: id, name: id, revision: 3, upstream_model: id,
    protocol: "anthropic", priority: 1, enabled: false })),
}

function recording(status: number) {
  vi.stubGlobal("window", { location: { origin: "https://gateway.invalid" } })
  const calls: string[] = []
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    const path = new URL(url).pathname
    calls.push(init.method + " " + path)
    if (path.endsWith("a/probe")) return Response.json({ request_id: "probe-ok", channel_id: "a", revision: 3 })
    const failed = path.endsWith("b/probe")
    return Response.json({}, { status: failed ? 502 : status,
      headers: { "X-Tollarch-Request-Id": failed ? "probe-failed" : "activation-id" } })
  })
  return calls
}

afterEach(() => vi.unstubAllGlobals())

it("retains successful and failed probe IDs alongside the activation conflict without grants or retries", async () => {
  const calls = recording(409)
  const report = await testExplicit(account)
  expect(report.activationError).toMatchObject({ status: 409, requestId: "activation-id" })
  expect(report.results.map(row => row.deployments[0])).toMatchObject([
    { status: "activation_conflict", request_id: "probe-ok" },
    { status: "probe_failed", request_id: "probe-failed" },
  ])
  expect(report.connection.deployments.every(d => !d.enabled)).toBe(true)
  expect(report.results.every(r => r.groups_status === "skipped")).toBe(true)
  expect(unresolvedGrants(report.connection, report.results)).toEqual([])
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Results, {
    reports: [{ name: account.name, account, results: report.results, error: report.activationError }],
    directory: { protocols: [], groups: [], presets: [], proxy_profiles: [], channel_status: {} },
    done: vi.fn(),
  }) }))
  expect(html).toContain("activation-id")
  expect(html).toContain("version conflict prevented activation")
  expect(html).toContain("/traces?id=probe-ok")
  expect(html).toContain("/traces?id=probe-failed")
  expect(html).not.toContain("vendor-retry-groups")
  expect(calls).toEqual(["POST /admin/api/channels/a/probe", "POST /admin/api/channels/b/probe", "PUT /admin/api/connections/a"])
})

it("reports unconfirmed activation separately when retrying one saved route", async () => {
  const calls = recording(503)
  const report = await retryRoute(account, account.deployments[0])
  expect(report.activationError).toMatchObject({ status: 503, requestId: "activation-id" })
  expect(report.results[0].deployments[0]).toMatchObject({ status: "activation_unknown", request_id: "probe-ok" })
  expect(calls).toEqual(["POST /admin/api/channels/a/probe", "PUT /admin/api/connections/a"])
})
