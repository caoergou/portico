import { createElement, Fragment } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { Sheet } from "@/components/ui/sheet"
import { I18nProvider } from "@/i18n"
import { ModelDetails, ModelName, Models } from "./models"
import type { Model, VideoCapability } from "./data"

const model: Model = {
  id: "m<private>", name: "Model", context: 1048576, availability: "ready", client_protocols: ["openai-chat"],
  canonical_model_id: "anthropic/claude-sonnet-5-5", tool_call: false, reasoning: true, price: { currency: "USD", input: 0, output: null },
  prices_by_provider: [{ provider: "hidden supplier", price: { currency: "EUR", input: 3 } }],
}

function render(show: boolean) {
  const card = createElement(Fragment, null, createElement(ModelName, { model, show }), createElement(ModelDetails, { model, show, onRun: () => undefined }))
  return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sheet, null, card) }))
}

it("shows the member's rates without describing the organization's funding, even on an older server", () => {
  const item = { ...model, subscription: true, price: { currency: "USD", input: 0, output: 0 } }
  const list = createElement(Models, { directory: { models: [item] }, onRun: () => undefined })
  const card = createElement(ModelDetails, { model: item, show: false, onRun: () => undefined })
  for (const children of [list, createElement(Sheet, null, card)]) {
    const html = renderToStaticMarkup(createElement(I18nProvider, { children }))
    expect(html).not.toMatch(/subscription|plan fee|account pool|provider overage/i)
    expect(html).toContain("$0.00 / $0.00")
  }
})

it("renders hidden model details without any supplier hints, preserves missing prices and escapes text", () => {
  const html = render(false)
  expect(html).not.toContain("hidden supplier")
  expect(html).not.toMatch(/model-icons|provider-icons/)
  expect(html).toContain('data-cap="tool_call" data-state="no"')
  expect(html).toContain('data-cap="reasoning" data-state="yes"')
  expect(html).toContain('data-cap="pdf" data-state="unknown"')
  expect(html).not.toContain("EUR")
  expect(html).toContain("m&lt;private&gt;")
  expect(html).toContain("$0.00 / —")
  expect(html).toContain("Unknown")
  expect(html).toContain("1,048,576")
  expect(html).toContain("Prices per million tokens")
  expect(html).not.toContain("<details")
  expect(html).toContain("Unsupported")
  expect(html).toContain("Supported")
  expect(html).toContain("OpenAI Chat Completions")
  expect(html).not.toContain("Anthropic Messages")
  expect(render(true)).toContain("hidden supplier")
  expect(render(true)).toContain("/model-icons/claude.svg")
})

it("shows unknown video only in capabilities even when another model accepts clips", () => {
  const accepted: VideoCapability = { accepted: true, catalog_supported: true, route_allowed: true, probe_status: "unknown", api_formats: ["openai-chat"] }
  const alternatives = [{ ...model, id: "takes-clips", video: accepted }]
  function panel(video?: VideoCapability) {
    const card = createElement(ModelDetails, { model: { ...model, video }, show: false, alternatives, onRun: () => undefined })
    return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sheet, null, card) }))
  }
  const unknown = panel()
  expect(unknown).toContain('data-cap="video" data-state="unknown"')
  expect(unknown.match(/Video input/g)).toHaveLength(1)
  expect(unknown).not.toContain("Neither the model catalog")
  const blocked = panel({ ...accepted, accepted: false, route_allowed: false, blocked: "policy", api_formats: [] })
  expect(blocked).toContain("has not turned on video")
  expect(blocked).toContain("takes-clips")
  expect(panel(accepted)).toContain("data:video/mp4;base64,")
})

it("says in words what a model can do, leaves out what is unknown, and draws only known model artwork in the member table", () => {
  function table(id: string, show: boolean) {
    const item = { ...model, id, canonical_model_id: undefined, modalities: { input: ["file"] } }
    const list = createElement(Models, { directory: { models: [item], show_providers: show }, onRun: () => undefined })
    return renderToStaticMarkup(createElement(I18nProvider, { children: list }))
  }
  const visible = table("anthropic/claude-sonnet-5-5", true)
  expect(visible).toContain("/model-icons/claude.svg")
  expect(visible).toContain("Reads documents")
  expect(visible).toContain("Reasoning")
  expect(visible).not.toMatch(/Tool use|Structured output|images|video|data-state="unknown"/)
  expect(visible).toContain("Reads documents · Reasoning")
  expect(visible).toContain("Context 1M · ")
  expect(visible).toContain('title="1,048,576"')
  expect(render(true)).toContain('data-cap="structured_output" data-state="unknown"')
  expect(table("claude-sonnet-5-5", false)).not.toContain("<img")
  expect(table("../remote", true)).not.toContain("<img")
})

it("renders inline requestable models with preset reason chips, protocol badges, pending status and privacy guard", () => {
  const capabilities = [
    {
      id: "model:managed/claude-opus-4-6",
      kind: "model",
      name: "claude-opus-4-6",
      entitled: false,
      available: true,
      client_protocols: ["anthropic", "openai-chat"],
    },
    {
      id: "model:managed/gpt-5-pro",
      kind: "model",
      name: "gpt-5-pro",
      entitled: false,
      available: true,
      request: { status: "pending", created: "2026-12-15T01:00:00Z", reason: "Daily development" },
    },
  ]
  const hiddenHtml = renderToStaticMarkup(
    createElement(I18nProvider, {
      children: createElement(Models, {
        directory: { models: [model], show_providers: false },
        capabilities,
        onRun: () => undefined,
      }),
    }),
  )
  expect(hiddenHtml).toContain("Available by request")
  expect(hiddenHtml).toContain("claude-opus-4-6")
  expect(hiddenHtml).toContain("gpt-5-pro")
  expect(hiddenHtml).toContain('data-testid="request-trigger-claude-opus-4-6"')
  expect(hiddenHtml).not.toContain('data-testid="request-panel-claude-opus-4-6"')
  expect(hiddenHtml).not.toContain('data-testid="inline-request-claude-opus-4-6"')
  expect(hiddenHtml).not.toContain('data-testid="request-trigger-gpt-5-pro"')
  expect(hiddenHtml).not.toContain('data-testid="inline-request-gpt-5-pro"')
  expect(hiddenHtml).toContain("Pending approval")
  expect(hiddenHtml).toContain("Available to request")
  expect(hiddenHtml).toContain("Anthropic Messages")
  expect(hiddenHtml).toContain("Daily development")
  expect(hiddenHtml).not.toContain("Architecture &amp; code review")
  expect(hiddenHtml).not.toContain("Debugging &amp; incident triage")
  expect(hiddenHtml).not.toContain("Model evaluation")
  expect(hiddenHtml).not.toContain("<img")
})

it("keeps the withdrawn name visible without trial, setup or pricing controls", () => {
  const gone: Model = { id: "tollarch/coding", name: "tollarch/coding", availability: "disabled" }
  const card = createElement(Fragment, null, createElement(ModelName, { model: gone, show: false }),
    createElement(ModelDetails, { model: gone, show: false, missing: true, onRun: () => undefined }))
  const html = renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sheet, null, card) }))
  expect(html).toContain("tollarch/coding")
  expect(html).toContain("Unavailable")
  expect(html).toContain("This model is not in your list.")
  expect(html).not.toMatch(/<form|\/connect\/tools|<details/)
})
