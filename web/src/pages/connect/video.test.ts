import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { expect, it } from "vitest"
import { I18nProvider } from "@/i18n"
import { validDirectory, type Model, type VideoCapability } from "./data"
import { VideoDetails, videoExample } from "./video"

const model = (video?: Partial<VideoCapability>, more: Partial<Model> = {}): Model => ({
  id: "clip-model", name: "Clip model", availability: "ready", client_protocols: ["openai-chat", "anthropic", "openai-responses", "gemini"],
  modalities: { input: ["text", "video"] },
  video: video && { accepted: false, catalog_supported: true, route_allowed: true, probe_status: "unknown", ...video }, ...more,
})
const card = (m: Model, alternatives: Model[] = []) =>
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(VideoDetails, { model: m, alternatives }) }))

it("shows an example only for a clip that the gateway accepts, in the formats it names", () => {
  const chat = card(model({ accepted: true, api_formats: ["openai-chat"] }))
  expect(chat).toContain("/v1/chat/completions")
  expect(chat).toContain("data:video/mp4;base64,")
  expect(chat).not.toContain("inlineData")
  expect(chat).toContain("no limit on the length")
  const gemini = card(model({ accepted: true, api_formats: ["gemini"] }))
  expect(gemini).toContain("/v1beta/models/clip-model:generateContent")
  expect(gemini).toContain("inlineData")
  expect(gemini).not.toContain("video_url")
  const messages = card(model({ accepted: true, api_formats: ["anthropic", "a-later-format"] }))
  expect(messages).toContain("/v1/messages")
  expect(messages).toContain("media_type")
  expect(messages.match(/<pre/g)).toHaveLength(1)
  expect(JSON.parse(videoExample("openai-chat", "clip-model"))).toMatchObject({ model: "clip-model", max_tokens: 1024 })
  expect(JSON.parse(videoExample("gemini", "clip-model"))).toMatchObject({ generationConfig: { maxOutputTokens: 1024 } })
})

it("names the reason why a clip would be refused, and shows no example", () => {
  const reasons = {
    policy: "has not turned on video", format: "cannot carry a clip", spending_limit: "does not know the price or the longest input",
    spending_paused: "Spending is paused for you",
    spending_limit_too_low: "more than your whole spending limit",
    unknown: "Neither the model catalog nor a video test", unavailable: "not available now",
  }
  for (const [blocked, text] of Object.entries(reasons)) {
    const html = card(model({ blocked, api_formats: ["openai-chat"] }), [model({ accepted: true }, { id: "other-model" })])
    expect(html, blocked).toContain(text)
    expect(html, blocked).toContain("other-model")
    expect(html, blocked).not.toContain("<pre")
  }
})

it("reads the verdict, not the catalog, and rejects an answer without one", () => {
  expect(card(model(undefined), [model({ accepted: true }, { id: "other-model" })])).toContain("Neither the model catalog nor a video test")
  expect(card(model(undefined))).toBe("")
  expect(validDirectory({ models: [model({ accepted: true, api_formats: ["gemini"] })] })).toBe(true)
  const old = model({ accepted: true })
  delete (old.video as Partial<VideoCapability>).accepted
  expect(validDirectory({ models: [old] })).toBe(false)
})
