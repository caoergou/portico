import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider, translate } from "@/i18n"
import { CostReasons } from "./cost-reasons"
import { auditPath, validRequests, type CostReason, type RequestList } from "./data"
import { costLabel, costOptions } from "./filters"

afterEach(() => { vi.unstubAllGlobals() })

const reasons: CostReason[] = [
  { reason: "no_usage", requests: 6, held: 0, items: ["a", "b", "c", "d", "e"].map((model, i) => ({ model, account: "West", requests: 5 - i })) },
  { reason: "ended", requests: 2, items: [] },
  { reason: "running", requests: 1, held: 1, items: [] },
]
const draw = (cost: string, list: CostReason[] | undefined = reasons, locale = "en") => {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  return renderToStaticMarkup(h(I18nProvider, null, h(CostReasons, { reasons: list, cost, busy: false, choose: () => {} })))
}

it("explains unknown costs only while they are asked for", () => {
  expect(draw("")).toBe("")
  expect(draw("known")).toBe("")
  expect(draw("unknown", [])).toBe("")
  const html = draw("unknown")
  expect(html).toContain("West · a")
  expect(html).toContain("and 2 more")
  // A failed read of the holds is not "none".
  expect(html).toContain("Could not read whether")
  expect(html).not.toContain("Show all")
  expect(draw("ended")).toContain("Show all 9")
  // An old test may have neither a model nor an account.
  expect(draw("ended", [{ reason: "ended", requests: 2, items: [] }, { reason: "no_usage", requests: 3, items: [{ model: "", requests: 3 }] }])).toContain("Model not recorded")
  // The switch of a reason is no link: it has a border and says whether it is on.
  expect(html).toMatch(/<button[^>]*aria-pressed="false"[^>]*data-slot="toggle"[^>]*>|<button[^>]*data-slot="toggle"[^>]*aria-pressed="false"[^>]*>/)
  expect(draw("ended").match(/aria-pressed="true"/g)).toHaveLength(1)
  expect(draw("ended", [{ reason: "ended", requests: 2, held: 0, items: [] }], "zh-CN")).toContain("都已不再占用额度")
})

it("names the reasons of the requests missing beside a limit, without a switch to other requests", () => {
  const html = draw("uncounted", reasons.slice(0, 2))
  expect(html.replace(/<[^>]+>/g, "|").replace(/\|+/g, "|")).toMatch(/No usage reported\|6\|.*Ended early\|2\|/)
  expect(html).not.toContain("aria-pressed")
  expect(html).not.toContain("Show all")
  expect(draw("uncounted", [])).toBe("")
})

it("sends the cost to the list and to the CSV, and offers the reason in effect", () => {
  const q = new URLSearchParams("cost=ended&status=failure&user=bob")
  for (const csv of [false, true]) {
    const sent = new URLSearchParams(auditPath(q, csv)!.split("?")[1])
    expect(Object.fromEntries(sent)).toEqual({ ...(csv ? {} : { limit: "50", include_config: "0" }), cost: "ended", status: "failure", user: "bob" })
  }
  const t = (key: Parameters<typeof translate>[1], ...args: (string | number)[]) => translate("en", key, ...args)
  expect(costOptions("", t).map((o) => o.value)).toEqual(["known", "estimated", "unknown", "not_billed"])
  expect(costLabel("estimated", t)).toBe("Estimated")
  expect(costOptions("ended", t).at(-1)).toEqual({ value: "ended", label: "Unknown: Ended early" })
  expect(costOptions("uncounted", t).at(-1)).toEqual({ value: "uncounted", label: "Unknown, not in spent" })
  expect(costLabel("something-new", t)).toBe("something-new")
})

it("refuses reasons it cannot count", () => {
  const list: RequestList = { rows: [], matched: 0, summary: { calls: 0, failed: 0, unknown: 0, buckets: [] }, choices: { models: [], accounts: [] }, cost_reasons: reasons }
  expect(validRequests(list)).toBe(true)
  expect(validRequests({ ...list, cost_reasons: [{ ...reasons[0], requests: -1 }] })).toBe(false)
  expect(validRequests({ ...list, cost_reasons: [{ ...reasons[0], held: 0.5 }] })).toBe(false)
})
