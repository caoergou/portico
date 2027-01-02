import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import type { HealthVerdict } from "./health"
import { ProviderHealth } from "./upstreams"

afterEach(() => vi.unstubAllGlobals())

it("keeps a provider name compact on a phone so the lines below it stay close", () => {
  vi.stubGlobal("localStorage", { getItem: () => "en" })
  const verdict: HealthVerdict = {
    state: "warning", from: "2026-12-14T10:00:00Z", to: "2026-12-15T10:00:00Z",
    provider_requests: 77, provider_failures: 2, failure_rate: 2 / 77,
    providers: [{ connection: "a", name: "Demo Anthropic", state: "working", models: 3, failing: 0,
      requests: 77, failures: 2, failure_rate: 2 / 77, p50_latency_ms: 1000, p95_latency_ms: 2000 }],
  }
  const html = renderToStaticMarkup(h(I18nProvider, null, h(ProviderHealth, { verdict })))
  const name = html.match(/<a [^>]*data-row-title=""[^>]*>Demo Anthropic<\/a>/)?.[0] ?? ""
  expect(name).toContain('href="/vendors/a"')
  expect(name).toContain("max-sm:min-h-0!")
  // The row stays clickable as a whole, so the link itself needs no 44px box that would separate the name from its lines below.
  expect(html).toContain('data-testid="status-upstream-row"')
})
