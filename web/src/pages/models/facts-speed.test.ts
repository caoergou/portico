import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import type { Activity } from "./activity-data"
import { Facts } from "./facts"

const summary = {
  requests: 40, successful: 40, failed: 0, cost: {}, pending_cost_rows: 0,
  from: "2026-12-01T00:00:00Z", to: "2026-12-08T00:00:00Z",
}

afterEach(() => vi.unstubAllGlobals())

function render(speed: Record<string, number | string | null | undefined>, locale = "en", cost: Record<string, number> = {}) {
  vi.stubGlobal("localStorage", { getItem: () => locale })
  const activity = { ...summary, ...speed, cost } as Activity
  return renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Facts, { activity, selection: { model: "m", account: "" } }),
  }))
}

describe("model speed", () => {
  it("leaves the speed out when no request was measured", () => {
    for (const speed_samples of [undefined, null, 0]) {
      const html = render({ speed_samples, ttft_p50_ms: null, output_tps_p50: null })
      expect(html).not.toContain("Streaming TTFT")
      expect(html).not.toContain("data-speed")
    }
  })

  it("shows progress below twenty without publishing a median", () => {
    const html = render({ speed_samples: 19, ttft_p50_ms: 410, output_tps_p50: 80 })
    expect(html).toContain('data-speed="few"')
    expect(html).toContain("19 of 20 samples")
    expect(html).not.toContain("410")
  })

  it("shows only the medians that were measured", () => {
    const html = render({ speed_samples: 20, ttft_p50_ms: 410, output_tps_p50: null })
    expect(html).toContain('data-speed="known"')
    expect(html).toContain("410 ms")
    expect(html).not.toContain("tok/s")
    expect(html).toMatch(/data-speed="known"><dt[^>]*>[^<]*<\/dt><dd[^>]*>410 ms<\/dd>/)
  })
})

describe.each(["en", "zh-CN"])("speed explanations in %s", locale => {
  const zh = locale === "zh-CN"
  it.each([
    ["no_stream", zh ? "无流式请求" : "No streaming requests"],
    ["few", zh ? "样本 7/20" : "7 of 20 samples"],
    ["missing_usage", zh ? "供应商未报告用量" : "Usage not reported"],
    ["no_success", zh ? "没有成功的请求" : "No successful requests"],
    ["stream_failed", zh ? "没有成功的流式请求" : "No successful streaming requests"],
    ["unmeasured", zh ? "未记录速度" : "Speed unavailable"],
  ])("explains %s and withholds streaming medians", (speed_status, reason) => {
    const html = render({ speed_status, speed_samples: speed_status === "few" ? 7 : null, ttft_p50_ms: 345 }, locale)
    expect(html).toContain(reason)
    expect(html).not.toContain("345")
  })

  it("labels a non-streaming rate and keeps first token separate", () => {
    const html = render({ speed_status: "no_stream", requests: 800, total_p50_ms: 600, non_stream_tps_p50: 138.1 }, locale)
    expect(html).toContain(zh ? "总耗时" : "Total time")
    expect(html).toContain(zh ? "600 毫秒" : "600 ms")
    expect(html).toContain(zh ? "无流式请求" : "No streaming requests")
    expect(html).toContain(zh ? "约 138 Token/秒 · 含等待" : "About 138 tokens/s · includes waiting")
    expect(html).not.toMatch(/Not enough samples|样本不足/)
  })

  it("uses streaming values alone at the threshold", () => {
    const html = render({ speed_status: "known", speed_samples: 20, total_p50_ms: 2000,
      ttft_p50_ms: 400, output_tps_p50: 70.2, non_stream_tps_p50: 138 }, locale)
    expect(html).toContain(zh ? "2.0 秒" : "2.0 s")
    expect(html).toContain(zh ? "400 毫秒" : "400 ms")
    expect(html).toContain(zh ? "70 Token/秒" : "70 tok/s")
    expect(html).not.toMatch(/138|含等待|includes waiting/)
  })

  it("leaves unused models unmeasured", () => {
    const html = render({ requests: 0, successful: 0 }, locale)
    expect(html).not.toMatch(/无流式请求|No streaming requests|没有成功的请求|No successful requests/)
    expect(html).toContain('data-speed="none"')
    const timing = html.slice(html.indexOf(zh ? "总耗时" : "Total time"))
    expect(timing.match(/>—<\/dd>/g)).toHaveLength(3)
  })
})

it("links each measured figure to the recorded name, exact period and matching sample", () => {
  const html = render({
    speed_samples: 14, requests: 1011, successful: 919, failed: 92, pending_cost_rows: 11,
    total_p50_ms: 3100, total_p95_ms: 9800, median_cost_microdollars: 9550, cached_input_share: 0.5, cache_input_reports: 640,
  }, "en", { USD: 10.18 })
  expect(html).toContain("90.9%")
  expect(html).toContain("14 of 20 samples")
  expect(html).toContain("p95 9.8 s")
  expect(html).toContain("11 cost unknown")
  expect(html).toContain("50% of input cached, reported by 640 requests")
  const links = [...html.matchAll(/href="(\/traces\?[^"]+)"/g)].map(match => new URL(match[1].replaceAll("&amp;", "&"), "http://localhost"))
  expect(links.map(url => url.searchParams.get("sample"))).toEqual(expect.arrayContaining(["cache", "streaming", "total", "spend", "median_cost"]))
  expect(links.some(url => url.searchParams.get("cost") === "unknown")).toBe(true)
  expect(links.map(url => url.searchParams.get("status")).filter(Boolean)).toEqual(["answered", "unanswered"])
  for (const { searchParams } of links) {
    expect(searchParams.get("resolved_model")).toBe("m")
    expect(searchParams.get("from")).toBe(summary.from)
    expect(searchParams.get("to")).toBe(summary.to)
  }
})

it("does not claim an empty cost or duration as a measured sample", () => {
  const html = render({ speed_status: "no_success", successful: 0, failed: 40, pending_cost_rows: 40 })
  expect(html).not.toContain("sample=spend")
  expect(html).not.toContain("sample=total")
  expect(html).toContain("cost=unknown")
})

it.each([["en", "30 canceled by the client", "12 not sent to a provider", "3 refused by the provider", "1 in progress"],
  ["zh-CN", "30 笔由客户端取消", "12 笔没有发给供应商", "3 笔被供应商拒绝", "1 笔进行中"]])(
  "keeps what says nothing about a provider out of the success rate and opens each (%s)", (locale, ...texts) => {
    const html = render({ requests: 486, successful: 430, failed: 10, canceled: 30, unsent: 12, rejected: 3, running: 1 }, locale)
    expect(html).toContain("97.7%")
    expect(html).not.toContain("88.5%")
    const opened = new Map([...html.matchAll(/href="([^"]+)"[^>]*>([^<]+)</g)].map(([, href, text]) =>
      [text, new URL(href.replaceAll("&amp;", "&"), "http://localhost").searchParams.get("status")]))
    expect(texts.map(text => opened.get(text))).toEqual(["canceled", "unsent", "rejected", "pending"])
  })

it("says how often a backup was used, in words and without a link", () => {
  for (const [locale, failovers, text] of [["en", 9, "Switched to a backup 9 times"], ["en", 1, "Switched to a backup once"], ["zh-CN", 9, "切换到备用 9 次"]] as const) {
    const html = render({ failovers }, locale)
    expect(html).toContain(`<p class="text-xs text-muted-foreground">${text}</p>`)
  }
  expect(render({ failovers: 0 })).not.toMatch(/backup/)
})

it("names no period of its own for the streaming samples", () => {
  expect(render({ speed_status: "known", speed_samples: 40, ttft_p50_ms: 400, output_tps_p50: 70 })).toMatch(/>40 streaming samples</)
})
