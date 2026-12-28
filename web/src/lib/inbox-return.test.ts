import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { PortalPage } from "@/components/portal"
import { I18nProvider } from "@/i18n"
import { navigate } from "@/pages/models/changes"
import { INBOX_PATH, inboxReturnFrom, keepInboxReturn, withInboxReturn, withoutInboxReturn } from "./inbox-return"

describe("inbox return path helpers (#623)", () => {
  it("attaches from=/inbox to internal paths", () => {
    expect(withInboxReturn("/settings")).toBe("/settings?from=%2Finbox")
    expect(withInboxReturn("/models/lab%2Fmax")).toBe("/models/lab%2Fmax?from=%2Finbox")
    expect(withInboxReturn("/people?groups&budget=eng&mode=pool")).toBe("/people?groups=&budget=eng&mode=pool&from=%2Finbox")
    expect(withInboxReturn("/people/alice")).toBe("/people/alice?from=%2Finbox")
  })

  it("accepts only safe in-app inbox return addresses", () => {
    expect(inboxReturnFrom("?from=/inbox")).toBe(INBOX_PATH)
    expect(inboxReturnFrom("?from=%2Finbox")).toBe(INBOX_PATH)
    expect(inboxReturnFrom("tab=instance&from=%2Finbox")).toBe(INBOX_PATH)
    expect(inboxReturnFrom("?from=/inbox?tab=all")).toBe("/inbox?tab=all")

    for (const bad of [
      "",
      "?other=1",
      "?from=https://evil.example",
      "?from=//evil.example",
      "?from=/\\evil",
      "?from=/inbox#frag",
      "?from=/overview",
      "?from=/settings",
      "?from=/inbox?token=secret",
      "?from=/a\nb",
    ]) {
      expect(inboxReturnFrom(bad), bad).toBeNull()
    }
  })

  it("keeps the way back on every step and leaves it out of a remembered address", () => {
    expect(keepInboxReturn("/models/a", "?show=unpriced&from=%2Finbox")).toBe("/models/a?from=%2Finbox")
    expect(keepInboxReturn("/models/a", "?show=unpriced")).toBe("/models/a")
    expect(withoutInboxReturn("/people?q=ann&from=%2Finbox&page=2")).toBe("/people?q=ann&page=2")
    expect(withoutInboxReturn("/people?from=%2Finbox")).toBe("/people")
    expect(withoutInboxReturn("/people?groups")).toBe("/people?groups")
  })

  it("keeps the way back from the list of models to a model and its forms", () => {
    const go = (search: string, query: Record<string, string>) => {
      const pushState = vi.fn()
      vi.stubGlobal("window", { location: { pathname: "/models", search }, history: { pushState }, dispatchEvent: vi.fn() })
      vi.stubGlobal("PopStateEvent", class {})
      navigate(query)
      vi.unstubAllGlobals()
      return pushState.mock.calls[0][2]
    }
    expect(go("?show=unpriced&from=%2Finbox", { model: "gpt-a" })).toBe("/models/gpt-a?from=%2Finbox")
    expect(go("?from=%2Finbox", { model: "gpt-a", add: "1" })).toContain("from=%2Finbox")
    expect(go("?show=unpriced", { model: "gpt-a" })).toBe("/models/gpt-a")
  })

  it("renders the link back of a page", () => {
    const html = renderToStaticMarkup(createElement(I18nProvider, {
      children: createElement(PortalPage, {
        title: "Settings",
        back: { href: "/inbox", label: "Back to Inbox" },
        children: createElement("div", null, "content"),
      }),
    }))
    expect(html).toContain('href="/inbox"')
    expect(html).toContain("Back to Inbox")
  })
})
