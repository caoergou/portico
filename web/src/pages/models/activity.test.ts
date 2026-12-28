import { describe, expect, it } from "vitest"

import { auditPath } from "../traces/data"
import { activityNames, activityPeriod, activityURL, failedOnly, periodDays, recordsURL, validActivity, type Activity } from "./activity-data"

const bounds = { from: "2026-12-01T14:31:02.123Z", to: "2026-12-08T14:31:02.123Z" }
const selected = { model: "team/gpt+6 & next", account: "one+two" }

describe("the activity behind one model", () => {
  it("defaults to seven days and reopens the period in the address", () => {
    for (const period of [null, "", "30", "30D"]) expect(activityPeriod(period)).toBe("7d")
    for (const period of ["24h", "7d", "30d"] as const) {
      expect(activityPeriod(period)).toBe(period)
      const url = new URL(activityURL(selected, period), "http://localhost")
      expect(url.pathname).toBe("/admin/api/stats/model")
      expect(Object.fromEntries(url.searchParams)).toEqual({ model: selected.model, attempt_account: selected.account, period })
    }
  })

  it("carries the exact route, attempt, instant and measurement through the list and CSV", () => {
    for (const extra of [{}, { sample: "total" }, { cost: "unknown" }, { cause: "rate_limited" }, { user: "A & B" }] as Record<string, string>[]) {
      const link = new URL(recordsURL(selected, bounds, extra), "http://localhost")
      expect(link.pathname).toBe("/traces")
      for (const csv of [false, true]) {
        const api = new URL(auditPath(link.searchParams, csv)!, "http://localhost")
        expect(api.pathname).toBe(csv ? "/admin/api/audit.csv" : "/admin/api/audit")
        expect(Object.fromEntries(api.searchParams)).toEqual({
          ...(csv ? {} : { limit: "50", include_config: "0" }), ...bounds, ...extra,
          resolved_model: selected.model, attempt_account: selected.account,
        })
      }
    }
    const ordinary = auditPath(new URLSearchParams("model=gpt-6&account=one"))
    expect(ordinary).toBe("/admin/api/audit?limit=50&include_config=0&model=gpt-6&account=one")
  })

  it("asks for the days of the reader around the period", () => {
    const days = periodDays("7d", "2026-12-25", "Asia/Shanghai")
    expect([days[0], days.at(-1), days.length]).toEqual(["2026-12-17T00:00:00.000+08:00", "2026-12-26T00:00:00.000+08:00", 10])
    expect(periodDays("30d", "2026-12-25", "Asia/Shanghai")).toHaveLength(33)
    // The clock changed on 1 November.
    expect(periodDays("7d", "2026-11-03", "America/New_York").slice(5, 8)).toEqual(
      ["2026-10-31T00:00:00.000-04:00", "2026-11-01T00:00:00.000-04:00", "2026-11-02T00:00:00.000-05:00"])
    expect(periodDays("30d", "2026-12-25", "UTC")).toEqual([])
    expect(periodDays("24h", "2026-12-25", "Asia/Shanghai")).toEqual([])
    const url = new URL(activityURL(selected, "7d", days), "http://localhost")
    expect(url.searchParams.getAll("day_start")).toEqual(days)
  })

  // A request that a backup answered failed at the first provider, but not for the model.
  it("selects the failures of the model, or of the chosen provider", () => {
    expect(failedOnly({ model: "m", account: "" })).toEqual({ status: "unanswered" })
    expect(failedOnly({ model: "m", account: "one" })).toEqual({ status: "provider_failure" })
  })

  it("knows the names of all senders, and that someone without one has left", () => {
    const sent = (user: string, name?: string) => ({ user, name })
    const names = activityNames({ members: [sent("u-1", "Ada Park")], rows: [sent("u-13", "Noa Lind"), sent("gone")], failed_rows: [sent("u-7", "Kai Moss")] } as unknown as Activity)
    expect(["u-1", "u-13", "u-7", "gone"].map(user => names.get(user))).toEqual(["Ada Park", "Noa Lind", "Kai Moss", undefined])
    // The record of a request reads an empty map as names that are not known yet.
    expect(activityNames({ members: [sent("gone")], rows: [sent("gone")], failed_rows: [] } as unknown as Activity).size).toBeGreaterThan(0)
  })

  it("rejects malformed counts, costs, records and ranges before rendering", () => {
    const valid = {
      ...bounds, requests: 1, successful: 0, failed: 1, canceled: 0, rejected: 0, unsent: 0, running: 0, failovers: 0, cache_input_reports: 0, cost: {}, pending_cost_rows: 1,
      accounts: [], members: [], causes: [{ cause: "provider", requests: 1 }],
      buckets: [{ time: bounds.from, end: bounds.to, calls: 1, failed: 1, cost: {}, pending_cost_rows: 1 }],
      rows: [], failed_rows: [], speed_samples: 0, total_p95_ms: null, cached_input_share: null, median_cost_microdollars: null,
    }
    expect(validActivity(valid)).toBe(true)
    for (const bad of [{ from: bounds.to }, { rows: [{}] }, { failed: -1 }, { canceled: 1 }, { unsent: undefined }, { cost: { USD: NaN } },
      { attempts: [], failed_rows: [{}] }, { members: [null] }, { speed_samples: 0.5 }, { total_p95_ms: -1 }]) {
      expect(validActivity({ ...valid, ...bad } as typeof valid)).toBe(false)
    }
  })
})
