import { createElement as h, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { SubscriptionDecision } from "./subscription-decision"
import type { Subscription } from "./contract"

vi.mock("@/components/side-panel", () => ({
  usePanelAddress: () => ({ id: "withdraw", select: vi.fn(), close: vi.fn() }),
  SidePanel: ({ children }: { children: ReactNode }) => children,
  PanelFooter: ({ children }: { children: ReactNode }) => children,
}))
afterEach(() => vi.unstubAllGlobals())

it.each([false, true])("allows withdrawal without preview, restricted %s", restricted => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const decision: Subscription = {
    state: "approved", revision: 1, restricted: restricted ? "policy" : undefined,
    plan: { provider: "sample" }, notice: "risk", current_notice_sha256: "notice",
    subscription_id: "sub_12345678",
  }
  const children = h(SubscriptionDecision, {
    account: { id: "p", name: "Sample", revision: 4, base_url: "https://example.invalid", default_groups: [], auto_sync: false, deployments: [], subscription: decision },
    decision, refresh: vi.fn(), blocked: false,
  })
  const html = renderToStaticMarkup(h(I18nProvider, { children }))
  expect(html.match(/Withdraw access/g)).toHaveLength(2)
  expect(html).not.toContain("Approve access")
})

it("restores the receipt instead of offering a second withdrawal after a reload", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  vi.stubGlobal("sessionStorage", { getItem: () => "a".repeat(32) })
  const decision: Subscription = {
    state: "approved", revision: 1, plan: { provider: "sample" },
    notice: "risk", current_notice_sha256: "notice", subscription_id: "sub_12345678",
  }
  const children = h(SubscriptionDecision, {
    account: { id: "reopen", name: "Plan", revision: 4, base_url: "https://example.invalid", default_groups: [], auto_sync: false, deployments: [], subscription: decision },
    decision, refresh: vi.fn(), blocked: false,
  })
  const html = renderToStaticMarkup(h(I18nProvider, { children }))
  expect(html).toContain("Retry checks the original change")
  expect(html.match(/Withdraw access/g)).toHaveLength(1)
})
