import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { I18nProvider } from "@/i18n"
import { featureCoverage, FeatureCoverage } from "./coverage"
import type { Capability, Model } from "./data"

const model: Model = { id: "demo", name: "Demo", availability: "ready", client_protocols: ["anthropic", "openai-chat"] }
const tool = { passed: 1, failed: 1, total: 2, checked_at: "2026-12-02T14:11:00Z", request_ids: ["admin-only"], channel_id: "private" }
const cap: Capability = {
  kind: "model", id: "model:managed/demo", name: "demo", entitled: true, available: true,
  client_protocols: model.client_protocols, model_profile: { verified_features: { anthropic: { tool_call: tool } } },
}

function render(protocol: string, capabilities = [cap]) {
  const checks = createElement(FeatureCoverage, { model, protocol, capabilities })
  return renderToStaticMarkup(createElement(I18nProvider, { children: checks }))
}

it("distinguishes partial, contradictory, unsupported and untested coverage", () => {
  expect(featureCoverage()).toBe("untested")
  expect(featureCoverage({ total: 2, passed: 0 })).toBe("untested")
  expect(featureCoverage({ total: 2, passed: 1 })).toBe("partial")
  expect(featureCoverage(tool)).toBe("mixed")
  expect(featureCoverage({ total: 2, failed: 2 })).toBe("failed")
  expect(featureCoverage({ total: 2, unsupported: 2 })).toBe("unsupported")
  expect(featureCoverage({ total: 2, passed: 2 })).toBe("passed")
  expect(featureCoverage({ total: 2, passed: 3 })).toBe("untested")
})

it("shows only the selected model and API, omitting all internal evidence", () => {
  const mixed = render("anthropic")
  expect(mixed).toMatch(/Mixed results.*1\/2 routes passed.*1 failed.*Last checked/)
  expect(mixed).not.toMatch(/private|admin-only|data-fp-run/)
  const other = render("openai-chat")
  expect(other.match(/data-state="untested"/g)).toHaveLength(6)
  expect(other).not.toMatch(/Last checked|Mixed results/)
  for (const patch of [{ name: "another" }, { id: "model:private/demo" }, { entitled: false }, { available: false }, { client_protocols: [] }]) {
    expect(render("anthropic", [{ ...cap, ...patch }])).toBe("")
  }
  expect(render("gemini")).toBe("")
})
