import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider, type Locale } from "@/i18n"
import { ThemeProvider } from "@/lib/theme"

vi.mock("./signin/account", async importOriginal => {
  const actual = await importOriginal<typeof import("./signin/account")>()
  const { SetupError } = await import("./setup/data")
  return {
    ...actual,
    useAccountAction: () => ({ pending: false, error: new SetupError(429, "req-test", false, 2), run: async () => {} }),
  }
})

import Setup from "./setup"

afterEach(() => vi.unstubAllGlobals())

function render(locale: Locale) {
  vi.stubGlobal("localStorage", {
    getItem: (key: string) => (key === "tollarch-lang" ? locale : ""),
    setItem: () => {},
  })
  vi.stubGlobal("window", {
    location: { origin: "http://localhost:8080" },
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    addEventListener: () => {},
    removeEventListener: () => {},
  })
  vi.stubGlobal("document", {
    head: { querySelector: () => null },
    documentElement: { lang: locale, classList: { toggle: () => {}, contains: () => false } },
    querySelector: () => null,
  })
  return renderToStaticMarkup(createElement(I18nProvider, null, createElement(ThemeProvider, null, createElement(Setup))))
}

it("shows the Retry-After wait on the setup page for a rate-limited attempt", () => {
  expect(render("en")).toContain("Too many attempts. Wait 2 s and try again.")
  expect(render("zh-CN")).toContain("尝试次数过多。请等待 2 秒后重试。")
})
