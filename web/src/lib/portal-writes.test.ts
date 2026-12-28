import { join } from "node:path"
import { describe, expect, it, onTestFinished, vi } from "vitest"

import { read, repoRoot } from "@/test/source"
import { narrowWrites, PortalReads, readsChangedBy, sharedRead, type Payload } from "./portal-reads"

const admin = "/admin/api/"
const me = "/portal/api/me"
const models = "/portal/api/models"
const range = "?from=2026-01-01&to=2026-01-03"
const reads = [
  me, models, ...["requests?status=pending", "channels", "channels?model_metrics=1", "connections", "slots", "people", "entitlements", "drift",
    "overview", "overview/status", "pending", "overview" + range, "stats/flows" + range].map(path => admin + path),
]

// Every write that the gateway serves for administrators, as a path with sample values.
const writes = [...new Set([...read(join(repoRoot, "internal/gateway/gateway.go")).matchAll(/"(GET|POST|PUT|DELETE|PATCH)? ?\/admin\/api\/([^"]+)"/g)]
  .filter(([, method]) => method !== "GET").map(([, , path]) => path.replace(/\{[^}]*\}/g, "a%2Fb")))]
const narrow = (path: string) => narrowWrites.filter(([written]) => written.test(path))

async function shell() {
  const read = vi.fn<(path: string, signal: AbortSignal) => Promise<Payload>>(async path => ({ value: {}, id: path }))
  const cache = new PortalReads(read, {})
  for (const path of [...reads, "/auth/info"]) cache.subscribe(path, vi.fn())
  await vi.waitFor(() => { for (const path of reads) expect(cache.snapshot(path)?.data, path).toBeDefined() })
  read.mockClear()
  return { cache, again: (written: string) => {
    read.mockClear()
    cache.written(written)
    return read.mock.calls.map(([path]) => path).sort()
  } }
}

describe("what is read again after a write", () => {
  // A write that is new here needs a decision: add it only after checking what it can change.
  it("is narrow only for the writes of this list", () => {
    expect(writes.length).toBeGreaterThan(50)
    expect(writes.filter(path => narrow(path).length).sort()).toEqual([
      "account-pools", "account-pools/a%2Fb", "connections/a%2Fb/subscription-preview",
      "drift/a%2Fb/a%2Fb", "extensions", "grants/a%2Fb/a%2Fb", "guardrails", "guardrails/dry-run", "people/a%2Fb/sign-ins/a%2Fb/end", "people/a%2Fb/sign-out",
      "provider-models/a%2Fb", "proxies", "proxies/a%2Fb", "proxies/a%2Fb/compare", "proxies/a%2Fb/ip", "proxies/a%2Fb/probe", "requests/a%2Fb",
      "service-accounts", "service-accounts/a%2Fb", "service-accounts/a%2Fb/disable", "service-accounts/a%2Fb/enable",
      "service-accounts/a%2Fb/keys", "service-accounts/a%2Fb/keys/a%2Fb", "settings/member-visibility", "slots/review", "subscription-providers",
    ])
    for (const [written, changed] of narrowWrites) {
      expect(writes.filter(path => written.test(path)), String(written)).not.toEqual([])
      for (const prefix of changed) expect(reads.some(path => sharedRead(path) && path.startsWith(prefix)), prefix).toBe(true)
    }
    for (const path of writes) expect(narrow(path).length, path).toBeLessThan(2)
  })

  it("is everything for any other write, known or not", async () => {
    const { again } = await shell()
    for (const path of ["limits/members/bob", "limits/settings", "budget-pools/eng", "groups/eng/models", "model-access/m", "people/bob/offboard",
      "models/rename", "suppliers", "requests", "requests/a/later", "guardrails/later", "a-new-endpoint"]) {
      expect(again(admin + path), path).toEqual([...reads].sort())
    }
  })

  // Each write against every shared read. The sign-in information never changes.
  const overview = ["overview", "overview/status", "overview" + range, "stats/flows" + range]
  const channels = ["channels", "channels?model_metrics=1"]
  it.each<[written: string, own: string[], lists: string[]]>([
    ["extensions", [], []],
    ["subscription-providers", [], []],
    ["account-pools", [], []],
    ["account-pools/team", [], []],
    ["requests/r1", [me, models], ["requests?status=pending", "entitlements", "pending", ...overview]],
    ["grants/bob/model%3Amanaged/m", [me, models], ["entitlements"]],
    ["drift/docs/search", [me], ["drift", "pending", ...overview]],
    ["service-accounts/a", [me], ["people", "entitlements", "pending", ...channels, ...overview]],
    ["proxies/p", [me, models], ["connections", "pending", ...channels, ...overview]],
    ["guardrails", [me], ["pending", ...channels, ...overview]],
    ["settings/member-visibility", [me, models], []],
    ["people/bob/sign-ins/s/end", [me], []],
  ])("is exactly this after %s", async (written, own, lists) => {
    const { again } = await shell()
    expect(again(admin + written)).toEqual([...own, ...lists.map(path => admin + path)].sort())
  })

  it("is nothing after a try, and the profile alone after a sign-out", async () => {
    const { again } = await shell()
    for (const path of ["connections/a/subscription-preview", "provider-models/openai", "guardrails/dry-run", "proxies/p/probe", "slots/review"]) expect(again(admin + path), path).toEqual([])
    expect(again(admin + "people/bob/sign-out")).toEqual([me])
    expect(again("/portal/api/requests")).toEqual([me])
    expect(readsChangedBy("/portal/api/keys")).toEqual([])
  })

  it("waits for the editor after a provider write", async () => {
    const { again } = await shell()
    expect(again(admin + "connections/a/publish")).toEqual([me])
  })
})

it("does not leave one half of a date range waiting for a read that was stopped", async () => {
  const read = vi.fn<(path: string, signal: AbortSignal) => Promise<Payload>>(async path => ({ value: {}, id: path }))
  const cache = new PortalReads(read, {})
  const flows = admin + "stats/flows" + range
  cache.subscribe(flows, vi.fn())
  cache.written(admin + "requests/r1")
  await vi.waitFor(() => expect(cache.snapshot(flows)?.data).toBeDefined())
})

it("reads the badge again with the lists that it counts, unless it is new", async () => {
  let now = 1_000_000
  const clock = vi.spyOn(Date, "now").mockImplementation(() => now)
  onTestFinished(() => clock.mockRestore())
  const read = vi.fn<(path: string, signal: AbortSignal) => Promise<Payload>>(async path => ({ value: {}, id: path }))
  const cache = new PortalReads(read, {})
  const pending = admin + "pending"
  cache.subscribe(pending, vi.fn())
  const badge = () => read.mock.calls.filter(([path]) => path === pending).length
  const settled = () => new Promise(done => setTimeout(done)) // every read here answers at once
  await settled()
  // A page that opens together with the shell.
  cache.subscribe(admin + "channels", vi.fn())()
  expect(badge()).toBe(1)
  await settled()
  // Opening it later, as from another page of the sidebar.
  now += 5_000
  const leave = cache.subscribe(admin + "channels", vi.fn())
  expect(badge()).toBe(2)
  await settled()
  // An editor that was left without closing has marked both as old.
  cache.written(admin + "connections/a")
  leave()
  expect(badge()).toBe(2)
  cache.subscribe(admin + "channels", vi.fn())
  expect(badge()).toBe(3)
  await settled()
  now += 5_000
  cache.subscribe(admin + "requests?status=pending", vi.fn())
  expect(badge()).toBe(4)
  await settled()
  now += 5_000
  cache.subscribe(admin + "people", vi.fn())
  expect(badge()).toBe(4)
})
