import { createContext, createElement, useContext, type ReactNode } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import * as portal from "@/lib/portal"
import ConnectPage from "../connect"
import { Sheet } from "@/components/ui/sheet"
import { ModelDetails, Models } from "../connect/models"
import type { Model } from "./data"
import { saveSlot, validSlots, type Slot } from "./slot-data"
import { fallbackFocus, SlotsPanel, useModelSlots } from "./slots"

// The real list opens in a portal, which static markup cannot show.
vi.mock("@/components/ui/select", () => {
  const Value = createContext<string | undefined>("")
  type Props = { children?: ReactNode; value?: string; disabled?: boolean; "aria-label"?: string }
  return {
    Select: ({ children, value }: Props) => createElement(Value.Provider, { value }, createElement("fieldset", { "data-select": "" }, children)),
    SelectTrigger: (props: Props) => createElement("legend", { "aria-label": props["aria-label"] }),
    SelectValue: () => null,
    SelectContent: ({ children }: Props) => children,
    SelectItem: ({ children, value, disabled }: Props) =>
      createElement("option", { "aria-selected": useContext(Value) === value || undefined, disabled }, children),
  }
})

const name = "tollarch/coding"
const origin = "https://example.invalid"
const headers = { "X-Tollarch-Request-Id": "slot-check" }
const fetchMock = () => {
  vi.stubGlobal("window", { location: { origin } })
  const mock = vi.fn()
  vi.stubGlobal("fetch", mock)
  return mock
}
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

it("exposes slot query state without dead strip markup", () => {
  const query = vi.spyOn(portal, "usePortal")
  let state: ReturnType<typeof useModelSlots> | undefined
  function Admin() {
    state = useModelSlots()
    return null
  }
  const slots = [{ name, primary_model: "beta", revision: 9876 }]
  query.mockReturnValue({ data: { slots }, loading: false, error: null, reload: vi.fn() })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Admin) }))
  expect(state?.list).toEqual(slots)
  expect(state?.loading).toBe(false)
  expect(state?.error).toBeNull()
  expect("strip" in (state ?? {})).toBe(false)
  expect("add" in (state ?? {})).toBe(false)
})

it("renders all configured slots simultaneously in SlotsPanel and guides empty setup", () => {
  const models = ["alpha", "beta", "gamma"].map(key => ({ key })) as Model[]
  const emptyHtml = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SlotsPanel, {
      models, slots: [], loading: false, error: null, reload: vi.fn(),
    }),
  }))
  expect(emptyHtml).toContain("No fixed model names yet")
  expect(emptyHtml).toContain("tollarch/coding")
  expect(emptyHtml.match(/tollarch\/coding/g)).toHaveLength(1)
  expect(emptyHtml.match(/Add fixed model name/g)).toHaveLength(1)

  const list: Slot[] = [
    { name: "tollarch/coding", primary_model: "alpha", fallback_models: ["beta", "gamma"], revision: 2 },
    { name: "tollarch/fast", primary_model: "gamma", revision: 1 },
  ]
  const html = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SlotsPanel, {
      models, slots: list, loading: false, error: null, reload: vi.fn(),
    }),
  }))
  expect(html).toContain("tollarch/coding")
  expect(html).toContain("tollarch/fast")
  expect(html.match(/Add fixed model name/g)).toHaveLength(1)
  expect(html).toContain("1. beta")
  expect(html).toContain("2. gamma")
  expect(html).toContain("No fallbacks")
})

it("sends only the chosen public model and the revision read for each change", async () => {
  const send = fetchMock()
  for (const [revision, target] of ["a", "b", "a", null].entries()) {
    send.mockResolvedValueOnce(Response.json({ name, primary_model: target ?? "", revision: revision + 1 }))
    await saveSlot(name, revision, target)
    expect(send).toHaveBeenLastCalledWith(origin + "/admin/api/slots", expect.objectContaining({
      method: target ? "PUT" : "DELETE", body: JSON.stringify({ name, revision, primary_model: target ?? undefined }),
    }))
  }
})

it("keeps keyboard focus on an enabled action for the moved fallback", () => {
  expect(fallbackFocus({ action: "down", index: 1 }, 2)).toEqual({ action: "up", index: 1 })
  expect(fallbackFocus({ action: "up", index: 0 }, 2)).toEqual({ action: "down", index: 0 })
  for (const action of ["up", "down"] as const) {
    expect(fallbackFocus({ action, index: 1 }, 3)).toEqual({ action, index: 1 })
  }
})

it("focuses the next removal, the previous one at the end, or the picker for an empty list", () => {
  expect(fallbackFocus({ action: "remove", index: 1 }, 2)).toEqual({ action: "remove", index: 1 })
  expect(fallbackFocus({ action: "remove", index: 2 }, 2)).toEqual({ action: "remove", index: 1 })
  expect(fallbackFocus({ action: "remove", index: 0 }, 0)).toBeNull()
})

it("rejects malformed chains, repeated targets, self references and nested slots on read", () => {
  const row = { name, revision: 1, primary_model: "a" }
  const other = { name: "plan", revision: 2, primary_model: "b" }
  for (const fallback_models of [[], ["b", "c"]]) {
    expect(validSlots({ slots: [{ ...row, fallback_models }, other] })).toBe(true)
  }
  for (const invalid of [null, "b", [false], [""], [" "], ["b", "b"], ["a"], [name], ["plan"]]) {
    expect(validSlots({ slots: [{ ...row, fallback_models: invalid } as Slot, other] })).toBe(false)
  }
  expect(validSlots({ slots: [{ ...row, primary_model: "plan" }, other] })).toBe(false)
})

it("sends the whole chain in order, clears it explicitly and omits it from deletion", async () => {
  const send = fetchMock()
  const chain = ["c", "b"]
  for (const [revision, primary_model, fallback_models] of [
    [0, "a", chain], [1, "d", chain], [2, "d", ["b", "c"]], [3, "d", []], [4, null, chain],
  ] as [number, string | null, string[]][]) {
    const result = { name, primary_model: primary_model ?? "", revision: revision + 1,
      fallback_models: primary_model && fallback_models.length ? fallback_models : undefined }
    send.mockResolvedValueOnce(Response.json(result))
    await saveSlot(name, revision, primary_model, fallback_models)
    expect(send).toHaveBeenLastCalledWith(origin + "/admin/api/slots", expect.objectContaining({
      method: primary_model ? "PUT" : "DELETE",
      body: JSON.stringify(primary_model ? { name, revision, primary_model, fallback_models } : { name, revision }),
    }))
  }
})

it("never reports a missing, malformed or reordered fallback receipt as saved", async () => {
  const send = fetchMock()
  for (const fallback_models of [undefined, null, "bc", ["b"], ["c", "b"]]) {
    send.mockResolvedValueOnce(Response.json({ name, revision: 2, primary_model: "a", fallback_models }, { headers }))
    await expect(saveSlot(name, 1, "a", ["b", "c"])).rejects.toMatchObject({ requestId: "slot-check" })
  }
  expect(send).toHaveBeenCalledTimes(5)
})

it("rejects unreadable lists and stale or mismatched receipts without replay", async () => {
  const row = { name, revision: 8, primary_model: "b" }
  expect(validSlots({ slots: [] })).toBe(true)
  expect(validSlots({ slots: [row] })).toBe(true)
  expect(validSlots({ slots: [{ ...row, revision: 0 }] })).toBe(false)
  const send = fetchMock()
  for (const reply of [row, { ...row, revision: 9, primary_model: "other" }, { ...row, revision: 9, name: "other" }]) {
    send.mockResolvedValueOnce(Response.json(reply, { headers }))
    await expect(saveSlot(name, 8, "b")).rejects.toMatchObject({ requestId: "slot-check" })
  }
  send.mockResolvedValueOnce(Response.json({ error: { code: "conflict" } }, { status: 409, headers }))
  await expect(saveSlot(name, 8, null)).rejects.toMatchObject({ status: 409, requestId: "slot-check" })
  expect(send).toHaveBeenCalledTimes(4)
})

it("exposes only recognized collision types to the administrator", async () => {
  const error = { code: "slot_name_conflict", conflicts: ["alias", "private", "qualified"] }
  fetchMock().mockResolvedValueOnce(Response.json({ error }, { status: 409, headers }))
  await expect(saveSlot(name, 0, "a")).rejects.toMatchObject({ conflicts: ["alias", "qualified"], requestId: "slot-check" })
})

it("pins fixed names in one searchable directory and keeps their actions on the public ID", () => {
  const models = [
    { id: "other" },
    { id: name, fixed_name: true, via_backup: true, primary_model: "private" },
    { id: "tollarch/fast", fixed_name: true },
    { id: "<img src=x onerror=1>" },
  ].map(m => ({ ...m, name: m.id, availability: "ready" as const }))
  const render = (initial: string) => renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(Models, { directory: { models }, initial, onRun: () => {} }),
  }))
  const all = render("")
  expect(all.indexOf('data-model="' + name + '"')).toBeLessThan(all.indexOf('data-model="other"'))
  expect(all).toContain("&lt;img")
  expect(all).not.toMatch(/private|<img|<select/)
  const html = render("TOLLARCH")
  expect(html.match(/data-model="/g)).toHaveLength(2)
  expect(html).toContain("2 of 2 available")
  expect(html).toContain("Available via backup")
  // The row opens the details, and the way to a client starts there.
  expect(renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Sheet, { children:
    createElement(ModelDetails, { model: models[1], show: false, onRun: () => {} }) }) }))).toContain("/connect/tools?model=" + encodeURIComponent(name))
  expect(html.match(/data-copy-name="/g)).toHaveLength(2)
  expect(render("no-match")).not.toMatch(/data-model=|data-copy-name|tollarch\//)
})

it.each([true, false])("uses just the model directory for fixed names (key-only=%s)", keyOnly => {
  vi.spyOn(portal, "hasPortalKey").mockReturnValue(keyOnly)
  const query = vi.spyOn(portal, "usePortal").mockReturnValue({
    data: undefined, loading: false, error: null, reload: vi.fn(),
  })
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(ConnectPage, { hash: "" }) }))
  const paths = query.mock.calls.map(([path]) => path)
  expect(paths).toContain("/portal/api/models")
  expect(paths).not.toContain("/portal/api/slots")
})

it.each([true, false])("reserves slot edits for browser sessions (key-only=%s)", keyOnly => {
  vi.spyOn(portal, "hasPortalKey").mockReturnValue(keyOnly)
  const query = vi.spyOn(portal, "usePortal").mockReturnValue({
    data: undefined, loading: false, error: null, reload: vi.fn(),
  })
  function Admin() {
    useModelSlots()
    return null
  }
  renderToStaticMarkup(createElement(I18nProvider, { children: createElement(Admin) }))
  expect(query.mock.calls.map(([path]) => path).includes("/admin/api/slots")).toBe(!keyOnly)
})

it("flags fixed model names whose primary target was removed or disabled in SlotsPanel (#311)", () => {
  const models = [
    { key: "beta", s: { status: "ready" } },
    { key: "disabled-m", s: { status: "disabled" } },
  ] as unknown as Model[]
  const list: Slot[] = [
    { name: "tollarch/broken", primary_model: "removed-m", revision: 1 },
    { name: "tollarch/degraded", primary_model: "disabled-m", fallback_models: ["beta"], revision: 1 },
  ]
  const html = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SlotsPanel, {
      models, slots: list, loading: false, error: null, reload: vi.fn(),
    }),
  }))
  expect(html).toContain("No provider of the target model is available")
  expect(html).toContain("Primary target unavailable; using fallback")
})

it("skips disabled models when choosing default target and blocks add when none are usable (#531)", async () => {
  const { pickDefaultTarget, isModelAvailable, computePreservedFallbacks, filterFullSlotNames, buildSlotChangePreview } = await import("./slot-binding")
  const disabledFirst = [
    { key: "demo-gpt-5", s: { status: "disabled" } },
    { key: "enabled-model", s: { status: "ready" } },
  ] as unknown as Model[]
  expect(isModelAvailable(disabledFirst[0])).toBe(false)
  expect(isModelAvailable(disabledFirst[1])).toBe(true)
  expect(pickDefaultTarget(disabledFirst, new Set())).toBe("enabled-model")
  expect(pickDefaultTarget([{ key: "demo-gpt-5", s: { status: "disabled" } }] as unknown as Model[], new Set())).toBe("")

  const allDisabledHtml = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SlotsPanel, {
      models: [{ key: "demo-gpt-5", s: { status: "disabled" } }] as unknown as Model[],
      slots: [], loading: false, error: null, reload: vi.fn(),
    }),
  }))
  expect(allDisabledHtml).toContain("No enabled models are available to bind")

  const slots: Slot[] = [
    { name: "coding", primary_model: "a", fallback_models: ["b", "c"], revision: 1 },
    { name: "tollarch/coding", primary_model: "x", fallback_models: ["b", "d"], revision: 3 },
  ]
  expect(filterFullSlotNames(slots, "coding").map(s => s.name)).toEqual(["coding", "tollarch/coding"])
  expect(filterFullSlotNames(slots, "tollarch/").map(s => s.name)).toEqual(["tollarch/coding"])
  expect(computePreservedFallbacks(slots[1], "y")).toEqual(["b", "d"])
  expect(computePreservedFallbacks(slots[1], "b")).toEqual(["d"])
  expect(buildSlotChangePreview({
    name: "tollarch/coding",
    existing: slots[1],
    nextPrimary: "y",
    targetAvailable: true,
  })).toEqual({
    name: "tollarch/coding",
    isCreate: false,
    previousPrimary: "x",
    nextPrimary: "y",
    preservedFallbacks: ["b", "d"],
    revision: 3,
    targetAvailable: true,
  })
})

it("can revisit only the audited last change after reopening fixed names", () => {
  const current = { name, revision: 2, primary_model: "beta", review_supported: true as const }
  const previous = { primary_model: "alpha", fallback_models: ["beta", "gamma"] }
  const peer = { ...current, name: "tollarch/fast" }
  const slots = [{ ...current, previous }, peer]
  const html = renderToStaticMarkup(createElement(I18nProvider, {
    children: createElement(SlotsPanel, { models: [], slots, loading: false, error: null, reload: vi.fn() }),
  }))
  expect(html).toContain('data-testid="slot-last-change-tollarch/coding"')
  expect(html).not.toContain('data-testid="slot-last-change-tollarch/fast"')
  expect(html).not.toContain('data-testid="slot-confirm-rollback"')
  expect(validSlots({ slots })).toBe(true)
  const invalid = [{ ...current, previous: { ...previous, fallback_models: ["beta", "beta"] } }]
  expect(validSlots({ slots: invalid })).toBe(false)
})

it("warns on subscription primary and fallback changes without flagging metered-only edits", async () => {
  const { buildSlotChangePreview } = await import("./slot-binding")
  const { SlotTargetReview } = await import("./slot-review")
  const existing = { name: "team", primary_model: "api", fallback_models: ["plan"], revision: 3 }
  const options = { name: "team", existing, nextPrimary: "api", subscriptionModels: ["plan"] }
  const show = (fallbacks: string[]) => {
    const preview = buildSlotChangePreview({ ...options, fallbacks })
    return renderToStaticMarkup(createElement(I18nProvider, { children: createElement(SlotTargetReview,
      { preview, onConfirm: vi.fn(), onCancel: vi.fn() }) }))
  }
  expect(show(["demo", "plan"])).toContain("Review the subscription")
  expect(show(["demo"])).toContain("will stop using")
  expect(buildSlotChangePreview({ ...options, existing: undefined, nextPrimary: "plan" }).subscriptionImpact).toBe("review")
  expect(buildSlotChangePreview({ ...options, existing: undefined }).subscriptionImpact).toBeUndefined()
  expect(validSlots({ slots: [existing], subscription_models: [12] as unknown as string[] })).toBe(false)
})
