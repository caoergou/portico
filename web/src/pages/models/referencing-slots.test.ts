import { createElement, type ComponentProps } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { PortalError } from "@/lib/portal"
import { ReferencingSlots } from "./referencing-slots"
import type { Slot } from "./slot-data"

const render = (props: ComponentProps<typeof ReferencingSlots>) =>
  renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(ReferencingSlots, props),
  }))

describe("ReferencingSlots", () => {
  const slots: Slot[] = [
    { name: "tollarch/coding", primary_model: "claude-sonnet", fallback_models: ["gpt-4o"], revision: 1 },
    { name: "tollarch/fast", primary_model: "gpt-4o", fallback_models: ["haiku", "claude-sonnet"], revision: 2 },
    { name: "tollarch/other", primary_model: "gemini", revision: 1 },
  ]

  it("lists primary and fallback ordinal references with encoded links and mobile touch target", () => {
    const html = render({
      modelKey: "claude-sonnet",
      slots,
      loading: false,
      error: null,
      reload: vi.fn(),
      keyOnly: false,
    })
    expect(html).toContain("/models?tab=aliases&amp;slot=tollarch%2Fcoding")
    expect(html).toContain("Primary")
    expect(html).toContain("/models?tab=aliases&amp;slot=tollarch%2Ffast")
    expect(html).toContain("Fallback 2")
    expect(html).not.toContain("tollarch/other")
    expect(html).toContain("max-md:min-h-11")
  })

  it("shows explicit empty state when no fixed model name references the model", () => {
    const html = render({
      modelKey: "unreferenced-model",
      slots,
      loading: false,
      error: null,
      reload: vi.fn(),
      keyOnly: false,
    })
    expect(html).toContain("data-slots-empty")
    expect(html).toContain("No fixed model names use this model.")
  })

  it("shows loading state while fetching slots", () => {
    const html = render({
      modelKey: "claude-sonnet",
      slots: undefined,
      loading: true,
      error: null,
      reload: vi.fn(),
      keyOnly: false,
    })
    expect(html).toContain("data-referencing-slots")
    expect(html).toContain('aria-busy="true"')
  })

  it("shows error view with retry button when reading slots fails", () => {
    const html = render({
      modelKey: "claude-sonnet",
      slots: undefined,
      loading: false,
      error: new PortalError(500, "req-slots-500"),
      reload: vi.fn(),
      keyOnly: false,
    })
    expect(html).toContain("req-slots-500")
    expect(html).toContain("Try again")
  })

  it("explains that fixed model names cannot be read with a key sign-in", () => {
    const html = render({
      modelKey: "claude-sonnet",
      slots: undefined,
      loading: false,
      error: null,
      reload: vi.fn(),
      keyOnly: true,
    })
    expect(html).toContain("data-slots-key-only")
    expect(html).toContain("key")
  })
})
