import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it } from "vitest"
import { BrandMark, ModelBrandMark } from "./brand-mark"
import { CapabilityMatrix } from "./capability-matrix"
import { HairlineBar } from "./hairline-bar"
import { StatusDot } from "./status-dot"

const html = (el: React.ReactElement) => renderToStaticMarkup(el)

describe("UI primitives", () => {
  it("renders StatusDot without pill borders or extra chrome", () => {
    const out = html(createElement(StatusDot, { tone: "ok", label: "正常" }))
    expect(out).toContain("size-1.5")
    expect(out).toContain("bg-success")
    expect(out).toContain("正常")
    expect(out).not.toContain("border")
  })

  it("renders HairlineBar as 2px SVG track without inline styles", () => {
    const out = html(createElement(HairlineBar, { pct: 64, heldPct: 12, tone: "warn", label: "64%" }))
    expect(out).toContain("h-0.5")
    expect(out).toContain('viewBox="0 0 100 2"')
    expect(out).toContain('width="64"')
    expect(out).toContain('width="12"')
    expect(out).not.toContain("style=")
  })

  it("renders BrandMark at 16px without white sticker backgrounds", () => {
    const openai = html(createElement(BrandMark, { provider: "openai" }))
    expect(openai).toContain("size-4")
    expect(openai).toContain("dark:invert")
    expect(openai).not.toContain("bg-white")

    const claude = html(createElement(ModelBrandMark, {
      model: { public_model: "internal", canonical_model_id: "anthropic/claude-sonnet-5-5" },
    }))
    expect(claude).toContain("/model-icons/claude.svg")
    expect(claude).not.toContain("dark:invert")

    const unknown = html(createElement(ModelBrandMark, { model: { public_model: "../unknown" } }))
    expect(unknown).not.toContain("<img")
    expect(unknown).not.toContain("href=")
  })

  it("renders CapabilityMatrix with fixed 6 slots and dotted unknown indicator without 未知 text", () => {
    const labels = {
      tool_call: "工具调用",
      reasoning: "推理",
      image: "视觉",
      audio: "音频",
      pdf: "PDF",
      structured_output: "结构化输出",
    }
    const out = html(createElement(CapabilityMatrix, {
      values: { tool_call: true, reasoning: false },
      labels,
      unknownLabel: "未知",
    }))
    expect(out).toContain("grid-cols-6")
    expect(out).toContain('aria-label="工具调用"')
    expect(out).not.toContain('aria-label="推理"')
    expect(out).toContain('aria-label="视觉 · 未知"')
    expect(out).not.toContain(">未知<")
  })
})
