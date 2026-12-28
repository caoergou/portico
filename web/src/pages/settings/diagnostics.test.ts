import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"

import { I18nProvider, translate } from "@/i18n"
import { Diagnostics, ProbeSummary, Stage, stageTone } from "./diagnostics"
import type { Inventory, ProxyRow } from "./proxy"

const baseRow: ProxyRow = {
  id: "px-1",
  name: "Office proxy",
  scheme: "http",
  address: "proxy.example:8080",
  revision: 1,
  has_auth: false,
  configured: true,
  read_only: false,
  connections: [],
}

describe("proxy diagnostics", () => {
  it("colors each stage semantically", () => {
    expect(stageTone("ok")).toBe("text-success")
    for (const s of ["failed", "proxy_tls_failed"]) expect(stageTone(s), s).toBe("text-destructive")
    for (const s of ["rate_limited", "unconfirmed", "unconfigured"]) expect(stageTone(s), s).toBe("text-warning")
    for (const s of ["not_checked", "not_applicable", "echo_unconfigured", "other", undefined]) {
      expect(stageTone(s), String(s)).toBe("text-muted-foreground")
    }

    const html = renderToStaticMarkup(h(I18nProvider, null, h(Stage, { value: "proxy_tls_failed" })))
    expect(html).toContain('class="text-destructive"')
    expect(html).toContain("Proxy TLS failed")
  })

  it("omits zero or missing destination HTTP status and renders positive statuses", () => {
    const renderProbe = (upstream_http_status?: number) =>
      renderToStaticMarkup(
        h(
          I18nProvider,
          null,
          h(ProbeSummary, {
            probe: {
              connection: "ok",
              auth: "ok",
              upstream: "failed",
              tls: "ok",
              upstream_http_status,
              elapsed_ms: 120,
              at: "2026-12-23T06:00:00Z",
            },
          }),
        ),
      )

    const zeroHtml = renderProbe(0)
    expect(zeroHtml).not.toMatch(/Failed<\/span>\s*0\b/)
    expect(renderProbe(undefined)).not.toMatch(/Failed<\/span>\s*0\b/)
    expect(renderProbe(Number.NaN)).not.toMatch(/Failed<\/span>\s*NaN\b/)
    expect(renderProbe(Number.POSITIVE_INFINITY)).not.toMatch(/Failed<\/span>\s*Infinity\b/)
    expect(renderProbe(200.5)).not.toMatch(/Failed<\/span>\s*200\.5\b/)
    expect(renderProbe(502)).toMatch(/Failed<\/span>\s*502\b/)
  })

  it("distinguishes an unavailable proxy from an unconfigured IP lookup service", () => {
    const renderDiag = (row: ProxyRow, source: Inventory) =>
      renderToStaticMarkup(h(I18nProvider, null, h(Diagnostics, { row, source })))

    const unavailable = renderDiag(
      { ...baseRow, configured: false },
      { echo_source: "default", echo_configured: true, proxies: [] },
    )
    expect(unavailable).toContain("Proxy is unavailable; exit IP cannot be checked.")
    expect(unavailable).not.toContain("IP lookup unavailable")
    expect(translate("zh-CN", "settings.proxyUnavailableCheck")).toBe("代理不可用，无法检查出口 IP。")

    const echoOff = renderDiag(
      baseRow,
      { echo_source: "default", echo_configured: false, proxies: [] },
    )
    expect(echoOff).toContain("IP lookup unavailable")
    expect(echoOff).not.toContain("Proxy is unavailable")

    const ready = renderDiag(
      baseRow,
      { echo_source: "default", echo_configured: true, proxies: [] },
    )
    expect(ready).toContain("Check exit IP")
    expect(ready).toContain("Compare with direct")
  })
})
