import { expect, it, onTestFinished } from "vitest"
import { setDisplayCurrency } from "@/lib/currency"
import { firstLimit, keysPathFor, limitHelp, sortedLimits, trialChoices, trialFailure, validLimits, welcome, type Limit, type Model } from "./data"

const limit: Limit = { layer: "person", period: "daily", currency: "USD", limit: 5000000,
  spent: 4000000, held: 1000000, remaining: 0, resets_at: "2026-12-14T00:00:00+08:00" }
const ready: Model = { id: "m+a", name: "Model", availability: "ready", client_protocols: ["anthropic", "unknown", "gemini"] }
const row = { time: "2026-12-10T12:00:00Z", capability: "model:managed/m+a", status: "ok", client: "codex", request_id: "r", latency_ms: 0 }

it("keeps effective limits distinct from held and unknown balances and sorts by the lowest comparable balance", () => {
  const monthly: Limit = { ...limit, period: "monthly", layer: "group", currency: "EUR", remaining: 5000 }
  const openDaily: Limit = { ...limit, remaining: 5000 }
  const exhaustedMonthly: Limit = { ...monthly, remaining: 0 }
  expect(sortedLimits([monthly, limit])).toEqual([limit, monthly])
  expect(sortedLimits([exhaustedMonthly, openDaily])).toEqual([exhaustedMonthly, openDaily])
  const close = { ...monthly, currency: "USD", remaining: 1 }
  expect(sortedLimits([openDaily, close])).toEqual([close, openDaily])
  expect(limitHelp(limit)).toBe("wait")
  expect(limitHelp({ ...limit, spent: 5000000, held: 0 })).toBe("full")
  expect(limitHelp({ ...limit, remaining: null })).toBe("pending")
  expect(limitHelp(monthly)).toBeNull()
  const keyTotal: Limit = { layer: "key", label: "bob-cli", period: "total", currency: "USD", limit: 2000000, spent: 500000, held: 0, remaining: 1500000, resets_at: "0001-01-01T00:00:00Z" }
  expect(sortedLimits([keyTotal, monthly, limit])).toEqual([limit, monthly, keyTotal])
  expect(validLimits({ limits: [limit, keyTotal] })).toBe(true)
  expect(validLimits({ limits: [] })).toBe(true)
  expect(validLimits({ limits: [{ ...limit, currency: "?" }] })).toBe(false)
})

it("only starts onboarding on an explicit negative verdict", () => {
  expect(welcome(false)).toBe("first")
  expect(welcome(true)).toBe("verified")
  for (const unknown of [undefined, null, "false", 0, [], [row]]) expect(welcome(unknown)).toBeNull()
})

it("respects server protocol order, availability and spending refusals", () => {
  expect(trialChoices(ready)).toEqual(["anthropic", "gemini"])
  expect(trialChoices({ ...ready, availability: "cooldown" })).toEqual([])
  expect(trialFailure(403, "public_demo_not_available")).toBe("demo.unavailable")
  expect(trialFailure(403, "forbidden")).toBe("portal.forbidden")
  expect(trialFailure(429, "quota_exceeded")).toBe("connect.quota")
  expect(trialFailure(402, "budget_exhausted")).toBe("connect.quota")
  expect(trialFailure(402, "budget_exhausted", "paused")).toBe("connect.spending_paused")
  expect(trialFailure(429, "session_paused", "paused")).toBe("connect.later")
  expect(trialFailure(429)).toBe("connect.later")
  expect(trialFailure(502, "private error")).toBe("connect.unconfirmed")
  expect(trialFailure(502, "unavailable")).toBe("connect.offline")
})

it("forwards the selected tool from both old bookmarks and native queries", () => {
  expect(keysPathFor("#connect-mcp-docs")).toBe("/keys?open=mcp-docs")
  expect(keysPathFor("#connect?open=mcp-docs&ignored=1")).toBe("/keys?open=mcp-docs")
  expect(keysPathFor("#connect-mcp-a&b")).toBe("/keys?open=mcp-a%26b")
  expect(keysPathFor("#connect")).toBe("/keys")
})

it("compares the exact decimal rate in both directions without losing a single micro-unit", () => {
  onTestFinished(() => setDisplayCurrency(undefined))
  const dollars: Limit = { ...limit, currency: "USD", remaining: 1400000 }
  for (const display of ["USD", "CNY"]) {
    setDisplayCurrency({ display, rates: { CNY: 0.14 } })
    for (const delta of [0, -1, 1]) {
      const yuan: Limit = { ...limit, period: "monthly", currency: "CNY", remaining: 10000000 + delta }
      for (const rows of [[dollars, yuan], [yuan, dollars]]) {
        expect(firstLimit(rows)).toBe(delta === 0 ? undefined : delta < 0 ? yuan : dollars)
      }
    }
  }
})
