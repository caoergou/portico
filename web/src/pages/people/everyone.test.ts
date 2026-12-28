import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"

import { I18nProvider } from "@/i18n"
import { everyoneWrite, type LimitEffect, type Quota } from "./data"
import { TimeZoneProvider } from "@/lib/time-zone"
import { EffectText } from "./limit-shared"

describe("the default for everyone", () => {
  const saved: Quota = { revision: 2, limits: [{ period: "monthly", currency: "USD", amount: 500_000_000 }] }
  it("removes an emptied amount and refuses zero or text", () => {
    expect(everyoneWrite(saved, { monthly: "" })).toEqual({ revision: 2, limits: [] })
    expect(everyoneWrite(saved, { weekly: " 90 " })?.limits).toHaveLength(2)
    for (const bad of ["0", "-1", "abc"]) expect(everyoneWrite(saved, { monthly: bad })).toBeNull()
  })

  const text = (effect: Partial<LimitEffect>) => renderToStaticMarkup(h(I18nProvider, null, h(EffectText, {
    effect: { affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [], ...effect },
  })))
  it("states who is affected and who will be refused", () => {
    const heidi = { user: "heidi", name: "Heidi <img>", refused: true, period: "monthly" as const, currency: "USD", used: 31_200_000 }
    const html = text({ affected: 7, refused: 1, unknown: 2, members: [heidi, ...["a", "b", "c", "d", "e"].map((user) => ({ user, name: user, refused: false }))] })
    expect(html).toContain("Affects 7 members, including those who only have a shared group limit")
    expect(html).toContain("1 already reached the new limit. Their next request will be refused.")
    expect(html).toContain("Heidi &lt;img&gt;")
    expect(html).toContain("$31.20 used this month")
    expect(html).toContain("and 2 more")
    expect(html).toContain("The groups of 2 people could not be read")
    expect(html).not.toContain("UTC")
    // The zone of the limits, once, where it is not the selected one.
    const zoned = (limitsZone: string) => renderToStaticMarkup(h(I18nProvider, null, h(TimeZoneProvider, { local: "Asia/Shanghai", children: h(EffectText, { limitsZone,
      effect: { affected: 2, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [heidi, { ...heidi, user: "b" }] } }) })))
    expect(zoned("UTC").match(/Times and days in UTC</g)).toHaveLength(1)
    expect(zoned("UTC+8")).not.toContain("UTC")
    expect(text({ affected: 1, unlimited: 1, members: [{ user: "h", name: "H", refused: false }] })).toContain("Affects 1 member. 1 of them will have no limit.")
    expect(text({})).toContain("No member is affected now.")
  })
})
