import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"

import { I18nProvider } from "@/i18n"
import { accountSpeeds, ModelSpeed, speedValues } from "./speed"

describe("administrative speed history", () => {
  const measured = { speed_samples: 7, ttft_p50_ms: 41, ttft_p95_ms: 147, output_tps_p50: 81.7, output_tps_p95: 199.4 }

  it("uses the measured account totals independently of per-model samples", () => {
    const account = { id: "one", name: "Research", revision: 1, base_url: "https://example.invalid", deployments: [], default_groups: [] }
    const stats = { ...measured, upstream_id: "one", models: [{ upstream_model: "a", speed_samples: 3 }] }
    const groups = accountSpeeds({ upstreams: [stats, { upstream_id: "unmapped" }] }, [account])
    expect(groups).toEqual([{ name: "Research", stats }])
    expect(speedValues(groups[0].stats).at(-1)).toBe(7)
  })

  it("shows missing or ineligible speeds as unknown", () => {
    for (const speed_samples of [null, undefined, 0, -1, 1.2, NaN]) {
      expect(speedValues({ ...measured, speed_samples })).toEqual([null, null, null, null, null])
    }
  })

  it("rounds both percentiles without substituting missing output", () => {
    expect(speedValues(measured)).toEqual([41, 147, 82, 199, 7])
    expect(speedValues({ ...measured, output_tps_p50: null, output_tps_p95: null })).toEqual([41, 147, null, null, 7])
  })

  it("renders escaped provider model names with both percentile directions", () => {
    const models = [{ ...measured, upstream_model: "<img src=x onerror=1>" }, { upstream_model: "no-speed" }]
    const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(ModelSpeed, { models }) }))
    expect(html).toContain("&lt;img src=x onerror=1&gt;")
    expect(html).not.toContain("<img")
    expect(html.match(/—/g)).toHaveLength(5)
    for (const label of ["First byte P50", "P95 (slow end)", "Output P50", "P95 (fast end)", "Samples",
      "41 ms", "147 ms", "82 tok/s", "199 tok/s", "Only successful streaming requests with reported output usage count"]) {
      expect(html).toContain(label)
    }
  })
})
