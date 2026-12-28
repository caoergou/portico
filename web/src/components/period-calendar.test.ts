import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import PeriodCalendar from "./period-calendar"

afterEach(() => { vi.useRealTimers() })

it("highlights the day the page calls today, not the day of the browser", () => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(2026, 11, 23, 12) })
  const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(PeriodCalendar, {
    days: { from: "2026-12-22", to: "2026-12-22" }, today: "2026-12-22", choose: () => {},
  })))
  expect([...html.matchAll(/<td[^>]*data-today="true"[^>]*>/g)].map(([cell]) => /data-day="([^"]+)"/.exec(cell)?.[1])).toEqual(["2026-12-22"])
})
