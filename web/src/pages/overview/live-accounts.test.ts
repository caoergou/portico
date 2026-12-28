import { describe, expect, it } from "vitest"

import { translate } from "@/i18n"
import { hasCoolingPlugin, liveAccounts, type LiveDirectory } from "./live-accounts"
import type { LiveStats } from "./overview-data"

const received = Date.parse("2026-12-05T09:00:30Z")
function stats(...rows: [string, number | null][]): LiveStats {
  return {
    from: "2026-12-05T08:00:00Z", to: "2026-12-05T09:00:00Z", bucket_seconds: 60,
    overall: Array.from({ length: 60 }, () => ({ requests: 0, errors: 0, failovers: 0 })),
    requests: Array.from({ length: 60 }, () => ({ requests: 0, errors: 0, failovers: 0 })),
    upstreams: rows.map(([upstream_id, cooldown_remaining_seconds]) => ({ upstream_id, cooldown_remaining_seconds })),
  }
}

const directory: LiveDirectory = {
  routes: {
    channels: [
      { id: "cooling", name: "Cooling route", enabled: true },
      { id: "ready", name: "Ready route", enabled: true },
      { id: "fallback", name: "Backup", enabled: true },
    ],
    channel_status: {
      cooling: { state: "ready", connection_id: "research" },
      ready: { state: "ready", connection_id: "other" },
    },
  },
  accounts: [
    { id: "research", name: "Research account" },
    { id: "other", name: "Other account" },
    { id: "archive", name: "Archive", deployments: [{ id: "old", public_model: "Echo", enabled: true }] },
  ],
}

describe("live cooldowns", () => {
  it("uses the account name, positive remaining seconds and viewer's local clock", () => {
    const data = stats(["deployment:cooling", 42], ["deployment:ready", 0])
    const rows = liveAccounts(data, received, directory)
    expect(rows).toEqual([{ id: "deployment:cooling", name: "Research account", state: "cooldown", seconds: 42, until: received + 42000 }])
    for (const locale of ["en", "zh-CN"] as const) {
      const clock = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone: "Asia/Shanghai" })
      expect(translate(locale, "overview.live.cooldown", clock.format(rows[0].until!))).toBe(locale === "en" ? "Cooling until 17:01" : "冷却到 17:01")
    }
  })

  it("resolves direct accounts, historical routes and plugin names without displaying internal prefixes", () => {
    const data = stats(["research", 5], ["deployment:old", 5], ["deployment:fallback", 5], ["plugin:fixture", 5], ["plugin:extra", 5])
    const capabilities = [{ plugin: "fixture", provider: "Provider name", name: "Model" }, { plugin: "extra", name: "Plugin name" }]
    expect(hasCoolingPlugin(data)).toBe(true)
    expect(hasCoolingPlugin(stats(["plugin:fixture", null],["research", 3]))).toBe(false)
    expect(liveAccounts(data, received, directory, { capabilities }).map(a => a.name))
      .toEqual(["Research account", "Archive", "Backup", "Provider name", "Plugin name"])
    expect(liveAccounts(stats(["plugin:unlisted", 1]), received, {})[0].name).toBe("unlisted")
  })

  it("honors an explicit future deadline and rejects invalid timing data", () => {
    const routes = { ...directory.routes, channel_status: {
      cooling: { state: "cooldown", cooldown_until: "2026-12-05T09:01:00Z" },
      ready: { state: "cooldown", cooldown_until: "not a date" },
    } }
    const rows = liveAccounts(stats(["deployment:cooling", 29], ["deployment:ready", 15], ["invalid", NaN], ["past", -1]), received, { routes })
    expect(rows.map(row => row.until)).toEqual([received + 30000, received + 15000])
  })
})

it("uses the latest account duration over a stale per-route deadline", () => {
  const routes = { ...directory.routes, channel_status: {
    cooling: { state: "cooldown", connection_id: "research", cooldown_until: "2026-12-05T09:01:00Z" },
    ready: { state: "cooldown", connection_id: "research", cooldown_until: "2026-12-05T09:02:00Z" },
  } }
  const data = { ...directory, routes }
  expect(liveAccounts(stats(["research", 90]), received, data)[0].until).toBe(received + 90000)
  expect(liveAccounts(stats(["research", 0]), received + 150000, data)).toEqual([])
})
