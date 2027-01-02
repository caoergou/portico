import * as React from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider, translate } from "@/i18n"
import * as i18n from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import * as portal from "@/lib/portal"
import { PortalError } from "@/lib/portal"
import { Limits, SharedPoolLimits } from "./actions"
import { ChangeLimit } from "./change-limit"
import type { BudgetPool, BudgetPoolPreview, EveryoneEffect, Group, LimitEffect, PausableQuota, Person } from "./data"
import { EveryoneLimit } from "./everyone"
import { Members } from "./list"
import type { MemberPolicy } from "./policy"

type Fiber = {
  states: unknown[]
  refs: { current: unknown }[]
  memos: { value: unknown; deps?: readonly unknown[] }[]
  sIdx: number
  rIdx: number
  mIdx: number
}

const activeFibers = vi.hoisted(() => ({ current: null as Fiber | null }))

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>()
  const depsEqual = (a?: readonly unknown[], b?: readonly unknown[]) =>
    !!a && !!b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))
  const useState = ((init?: unknown) => {
    const f = activeFibers.current
    if (!f) return (actual.useState as (i?: unknown) => unknown)(init)
    const i = f.sIdx++
    if (!(i in f.states)) f.states[i] = typeof init === "function" ? (init as () => unknown)() : init
    const set = (next: unknown) => {
      f.states[i] = typeof next === "function" ? (next as (prev: unknown) => unknown)(f.states[i]) : next
    }
    return [f.states[i], set]
  }) as typeof actual.useState
  const useRef = ((init: unknown) => {
    const f = activeFibers.current
    if (!f) return actual.useRef(init)
    const i = f.rIdx++
    if (!(i in f.refs)) f.refs[i] = { current: init }
    return f.refs[i]
  }) as typeof actual.useRef
  const useMemo = ((fn: () => unknown, deps: React.DependencyList) => {
    const f = activeFibers.current
    if (!f) return actual.useMemo(fn, deps)
    const i = f.mIdx++
    if (!(i in f.memos) || !depsEqual(f.memos[i].deps, deps)) f.memos[i] = { value: fn(), deps }
    return f.memos[i].value
  }) as typeof actual.useMemo
  const useCallback = ((fn: unknown, deps?: readonly unknown[]) => {
    if (!activeFibers.current) return actual.useCallback(fn as never, deps as never)
    return fn
  }) as typeof actual.useCallback
  const useEffect = ((effect: React.EffectCallback, deps?: React.DependencyList) => {
    if (!activeFibers.current) actual.useEffect(effect, deps)
  }) as typeof actual.useEffect
  const useId = (() => (activeFibers.current ? "test-id" : actual.useId())) as typeof actual.useId
  const useSyncExternalStore = ((sub: () => () => void, getSnap: () => unknown, getServerSnap?: () => unknown) => {
    if (!activeFibers.current) return actual.useSyncExternalStore(sub, getSnap, getServerSnap)
    return getSnap()
  }) as typeof actual.useSyncExternalStore
  const useDeferredValue = ((v: unknown) => (activeFibers.current ? v : actual.useDeferredValue(v))) as typeof actual.useDeferredValue
  const useContext = ((ctx: React.Context<unknown>) => {
    if (!activeFibers.current) return actual.useContext(ctx)
    return (ctx as unknown as { _currentValue?: unknown })._currentValue
  }) as typeof actual.useContext
  const wrapped = { ...actual, useState, useRef, useMemo, useCallback, useEffect, useLayoutEffect: useEffect, useId, useSyncExternalStore, useDeferredValue, useContext }
  return { ...wrapped, default: wrapped }
})

vi.mock("./panel", () => ({
  SidePanel: ({ open, children, title, close }: { open: boolean; title: string; close: () => void; children?: React.ReactNode }) =>
    open ? React.createElement("div", { "data-mock-panel": title, "data-close-handler": close }, children) : null,
}))

// The hooks above are stand-ins, and no page is refreshed here.
vi.mock("@/lib/use-refresh", () => ({ useRefresh() {} }))

vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: { open?: boolean; onOpenChange?: (v: boolean) => void; children?: React.ReactNode }) =>
    open ? React.createElement("div", { "data-mock-dialog": "open" }, children) : null,
  DialogContent: ({ children, ...rest }: React.ComponentProps<"div"> & { showCloseButton?: boolean }) => {
    const props = { ...rest }
    delete (props as { showCloseButton?: boolean }).showCloseButton
    return React.createElement("div", props, children)
  },
  DialogHeader: ({ children, ...rest }: React.ComponentProps<"div">) => React.createElement("div", rest, children),
  DialogTitle: ({ children, ...rest }: React.ComponentProps<"h2">) => React.createElement("h2", rest, children),
  DialogDescription: ({ children, ...rest }: React.ComponentProps<"p">) => React.createElement("p", rest, children),
  DialogFooter: ({ children, ...rest }: React.ComponentProps<"div">) => React.createElement("div", rest, children),
}))

type El = React.ReactElement<Record<string, unknown>>

function walkElements(node: React.ReactNode, visit: (el: El) => void): void {
  if (Array.isArray(node)) {
    for (const item of node) walkElements(item, visit)
    return
  }
  if (!React.isValidElement(node)) return
  const el = node as El
  visit(el)
  walkElements(el.props.children as React.ReactNode, visit)
}

function createHarness<P extends Record<string, unknown>>(Comp: (props: P) => React.ReactNode) {
  const fiber: Fiber = { states: [], refs: [], memos: [], sIdx: 0, rIdx: 0, mIdx: 0 }
  let tree: React.ReactNode = null
  let lastProps!: P
  const run = (p: P) => {
    lastProps = p
    fiber.sIdx = 0
    fiber.rIdx = 0
    fiber.mIdx = 0
    activeFibers.current = fiber
    try {
      tree = Comp(p)
    } finally {
      activeFibers.current = null
    }
    return tree
  }
  return {
    render: (p?: P) => run(p ?? lastProps),
    find: (pred: (el: El) => boolean): El | undefined => {
      let found: El | undefined
      walkElements(tree, (el) => {
        if (!found && pred(el)) found = el
      })
      return found
    },
    findAll: (pred: (el: El) => boolean): El[] => {
      const list: El[] = []
      walkElements(tree, (el) => {
        if (pred(el)) list.push(el)
      })
      return list
    },
    text: () => {
      const out: string[] = []
      walkElements(tree, (el) => {
        if (typeof el.props.children === "string") out.push(el.props.children)
      })
      return out.join(" ")
    },
  }
}

function mockEnglish() {
  vi.spyOn(i18n, "useI18n").mockReturnValue({
    locale: "en",
    setLocale: vi.fn(),
    t: (key, ...args) => translate("en", key, ...args),
  })
}

const emptyLevel = { status: "none" as const, limits: [] }
const makePolicy = (overrides: Partial<MemberPolicy> = {}): MemberPolicy => ({
  revision: 3,
  timezone: "UTC",
  paused: false,
  limits: [{ period: "monthly", currency: "USD", amount: 100_000_000 }],
  groups: [{ id: "eng", name: "Engineering" }],
  groups_unknown: false,
  periods: (["monthly", "weekly", "daily"] as const).map((period) => ({
    period,
    personal: period === "monthly" ? { status: "set" as const, limits: [{ currency: "USD", amount: 100_000_000 }] } : emptyLevel,
    group: emptyLevel,
    everyone: emptyLevel,
    source: period === "monthly" ? "person" as const : "none" as const,
    in_effect: [],
  })),
  shared: [],
  next_request_refused: false,
  missing_exchange_rates: [],
  ...overrides,
})

const testGroup: Group = {
  name: "eng",
  admin: false,
  members: ["alice", "bob"],
  allow: ["*"],
}

afterEach(() => {
  vi.restoreAllMocks()
  setDisplayCurrency(undefined)
})

describe("ChangeLimit (#621)", () => {
  function mountForm(saved: MemberPolicy, preview: MemberPolicy, opts: { close?: () => void } = {}) {
    mockEnglish()
    setDisplayCurrency({ display: "USD", rates: {} })
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (!path) return { data: undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
      if (path.includes("limits=")) return { data: preview, error: null, loading: false, refreshing: false, reload: vi.fn() }
      return { data: saved, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })
    vi.spyOn(portal, "useLastGood").mockReturnValue(saved)
    vi.spyOn(portal, "useDebounced").mockImplementation((v) => v)
    const outer = createHarness(ChangeLimit)
    const props = { user: "alice", name: "Alice", groupName: (g: string) => g, close: opts.close ?? vi.fn() }
    outer.render(props)
    outer.render(props)
    const formEl = outer.find((el) => typeof el.type === "function" && el.type.name === "Form")!
    const form = createHarness(formEl.type as (p: Record<string, unknown>) => React.ReactNode)
    form.render(formEl.props)
    return { outer, form }
  }

  it("opens centered confirmation when lowering would immediately block, and closes it on edit", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 4, paused: false, limits: [] })
    const { form } = mountForm(
      makePolicy({ next_request_refused: false }),
      makePolicy({ next_request_refused: true }),
    )
    const input = form.find((el) => el.props?.name === "limit-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "10" } })
    form.render()

    const formNode = form.find((el) => el.type === "form")!
    await (formNode.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    form.render()

    // Must not PUT before confirmation.
    expect(put).not.toHaveBeenCalled()
    expect(form.find((el) => el.props?.open === true)).toBeDefined()

    // Any edit closes the confirmation immediately.
    const editedInput = form.find((el) => el.props?.name === "limit-monthly")!
    ;(editedInput.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "12" } })
    form.render()
    expect(form.find((el) => el.props?.open === true)).toBeUndefined()
  })

  it("sends the confirmed snapshot when confirmed", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 4, paused: false, limits: [] })
    const { form } = mountForm(
      makePolicy({ next_request_refused: false }),
      makePolicy({ next_request_refused: true }),
    )
    const input = form.find((el) => el.props?.name === "limit-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "10" } })
    form.render()
    await (form.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    form.render()

    const confirmDialog = form.find((el) => el.props?.open === true)!
    await (confirmDialog.props.onConfirm as () => void)()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/limits/members/alice",
      expect.objectContaining({
        method: "PUT",
        body: { revision: 3, limits: [{ period: "monthly", currency: "USD", amount: 10_000_000 }] },
      }),
    )
  })
})

describe("EveryoneLimit (#621)", () => {
  function mountEditor(effect: EveryoneEffect) {
    mockEnglish()
    setDisplayCurrency({ display: "USD", rates: {} })
    const quota = { revision: 2, limits: [{ period: "monthly" as const, currency: "USD", amount: 500_000_000 }] }
    vi.spyOn(portal, "usePortal").mockImplementation((path) => {
      if (!path) return { data: undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
      if (path.includes("/preview")) return { data: effect, error: null, loading: false, refreshing: false, reload: vi.fn() }
      return { data: quota, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })
    vi.spyOn(portal, "useDebounced").mockImplementation((v) => v)
    const outer = createHarness(EveryoneLimit)
    outer.render({ limitsZone: "UTC" })
    const editorEl = outer.find((el) => typeof el.type === "function" && el.type.name === "Editor")!
    const editor = createHarness(editorEl.type as (p: Record<string, unknown>) => React.ReactNode)
    editor.render(editorEl.props)
    return editor
  }

  it("saves in one click when nobody would be refused", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 3, limits: [] })
    const editor = mountEditor({ affected: 2, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, without_limit: 0, members: [], service_accounts_without_limit: [] })
    const input = editor.find((el) => el.props?.name === "everyone-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "600" } })
    editor.render()

    await (editor.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    expect(put).toHaveBeenCalledTimes(1)
    expect(editor.find((el) => el.props?.open === true)).toBeUndefined()
  })

  it("opens centered confirmation when refused > 0 and closes it on edit", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 3, limits: [] })
    const editor = mountEditor({ affected: 2, refused: 1, newly_refused: 1, unlimited: 0, unknown: 1, without_limit: 0, members: [], service_accounts_without_limit: [] })
    const input = editor.find((el) => el.props?.name === "everyone-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "50" } })
    editor.render()

    await (editor.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    editor.render()
    expect(put).not.toHaveBeenCalled()
    expect(editor.find((el) => el.props?.open === true)).toBeDefined()

    const edited = editor.find((el) => el.props?.name === "everyone-monthly")!
    ;(edited.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "60" } })
    editor.render()
    expect(editor.find((el) => el.props?.open === true)).toBeUndefined()
  })

  it("shows conflict banner on 409 instead of retrying stale revision", async () => {
    vi.spyOn(portal, "portalJSON").mockRejectedValue(new PortalError(409, "req-409"))
    const editor = mountEditor({ affected: 1, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, without_limit: 0, members: [], service_accounts_without_limit: [] })
    const input = editor.find((el) => el.props?.name === "everyone-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "600" } })
    editor.render()

    await (editor.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    editor.render()
    expect(editor.find((el) => el.props?.["data-testid"] === "everyone-conflict")).toBeDefined()
  })
})

describe("Group Limits editor (#621)", () => {
  function mountLimits(saved: PausableQuota, effect: (limits: string) => LimitEffect) {
    mockEnglish()
    setDisplayCurrency({ display: "USD", rates: {} })
    vi.spyOn(portal, "useDebounced").mockImplementation((v) => v)
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: !path ? undefined : path.includes("/preview") ? effect(decodeURIComponent(path)) : saved, error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    const outer = createHarness(Limits)
    outer.render({ path: "/admin/api/limits/groups/eng", group: testGroup, limitsZone: "UTC" })
    const editorEl = outer.find((el) => typeof el.type === "function" && el.type.name === "LimitsEditor")!
    const editor = createHarness(editorEl.type as (p: Record<string, unknown>) => React.ReactNode)
    editor.render(editorEl.props)
    return editor
  }

  const noEffect = () => ({ affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [] })
  const editorInput = (editor: ReturnType<typeof mountLimits>, name: string) =>
    editor.find((el) => el.props?.name === name)!.props.value
  const editorPressed = (editor: ReturnType<typeof mountLimits>) =>
    Object.fromEntries(editor.findAll((el) => typeof el.props?.["data-testid"] === "string" && String(el.props["data-testid"]).startsWith("budget-preset-"))
      .map((el) => [String(el.props["data-testid"]), el.props["aria-pressed"]]))
  const pressEditorPreset = (editor: ReturnType<typeof mountLimits>, id: string) => {
    ;(editor.find((el) => el.props?.["data-testid"] === `budget-preset-${id}`)!.props.onClick as () => void)()
    editor.render()
  }
  const typeEditor = (editor: ReturnType<typeof mountLimits>, name: string, value: string) => {
    ;(editor.find((el) => el.props?.name === name)!.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value } })
    editor.render()
  }

  it("saves directly when nobody is blocked anew, confirms when somebody is, and closes confirm on edit", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue({ revision: 2, paused: false, limits: [] })
    const editor = mountLimits({ revision: 1, paused: false, limits: [{ period: "monthly", currency: "USD", amount: 100_000_000 }] },
      (limits) => ({ affected: 2, refused: 2, newly_refused: limits.includes(":50000000") ? 1 : 0, unlimited: 0, unknown: 0, members: [] }))

    const input = editor.find((el) => el.props?.name === "monthlyUSD")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "200" } })
    editor.render()
    await (editor.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    expect(put).toHaveBeenCalledTimes(1)

    put.mockClear()
    const input2 = editor.find((el) => el.props?.name === "monthlyUSD")!
    ;(input2.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "50" } })
    editor.render()
    await (editor.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    editor.render()
    expect(put).not.toHaveBeenCalled()
    expect(editor.find((el) => el.props?.open === true)).toBeDefined()

    const input3 = editor.find((el) => el.props?.name === "monthlyUSD")!
    ;(input3.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "60" } })
    editor.render()
    expect(editor.find((el) => el.props?.open === true)).toBeUndefined()
  })

  it("fills only the monthly limit and keeps saved and typed daily and weekly values", () => {
    const typed = { daily: "5", weekly: "20" }
    const editor = mountLimits({
      revision: 1, paused: false, limits: [
        { period: "monthly", currency: "USD", amount: 100_000_000 },
        { period: "weekly", currency: "USD", amount: 20_000_000 },
        { period: "daily", currency: "USD", amount: 5_000_000 },
      ],
    }, noEffect)
    pressEditorPreset(editor, "50")
    expect(editorInput(editor, "monthlyUSD")).toBe("50")
    expect(editorInput(editor, "weeklyUSD")).toBe(typed.weekly)
    expect(editorInput(editor, "dailyUSD")).toBe(typed.daily)

    typeEditor(editor, "dailyUSD", "7")
    pressEditorPreset(editor, "150")
    expect(editorInput(editor, "monthlyUSD")).toBe("150")
    expect(editorInput(editor, "weeklyUSD")).toBe("20")
    expect(editorInput(editor, "dailyUSD")).toBe("7")
  })

  it("marks the preset matching the monthly value and moves or clears the mark", () => {
    const editor = mountLimits({ revision: 1, paused: false, limits: [{ period: "monthly", currency: "USD", amount: 50_000_000 }] }, noEffect)
    expect(editorPressed(editor)).toEqual({
      "budget-preset-50": true,
      "budget-preset-150": false,
      "budget-preset-400": false,
      "budget-preset-unlimited": false,
    })
    const chosen = editor.find((el) => el.props?.["data-testid"] === "budget-preset-50")!
    for (const cls of ["aria-pressed:border-primary", "aria-pressed:bg-primary/10", "dark:aria-pressed:border-primary", "dark:aria-pressed:bg-primary/10"]) {
      expect(String(chosen.props.className)).toContain(cls)
    }

    pressEditorPreset(editor, "150")
    expect(editorPressed(editor)["budget-preset-150"]).toBe(true)
    expect(editorPressed(editor)["budget-preset-50"]).toBe(false)

    typeEditor(editor, "monthlyUSD", "60")
    expect(Object.values(editorPressed(editor))).toEqual([false, false, false, false])

    typeEditor(editor, "monthlyUSD", "400")
    expect(editorPressed(editor)["budget-preset-400"]).toBe(true)
  })

  it("clears only the monthly limit with the unlimited preset and marks it", () => {
    const editor = mountLimits({
      revision: 1, paused: false, limits: [
        { period: "monthly", currency: "USD", amount: 100_000_000 },
        { period: "weekly", currency: "USD", amount: 20_000_000 },
        { period: "daily", currency: "USD", amount: 5_000_000 },
      ],
    }, noEffect)
    pressEditorPreset(editor, "unlimited")
    expect(editorInput(editor, "monthlyUSD")).toBe("")
    expect(editorInput(editor, "weeklyUSD")).toBe("20")
    expect(editorInput(editor, "dailyUSD")).toBe("5")
    expect(editorPressed(editor)["budget-preset-unlimited"]).toBe(true)
    expect(editorPressed(editor)["budget-preset-50"]).toBe(false)

    const none = mountLimits({ revision: 1, paused: false, limits: [] }, noEffect)
    expect(editorPressed(none)["budget-preset-unlimited"]).toBe(true)
  })

  it("marks a preset chosen while the saved limits are unknown", () => {
    const clicked = mountLimits({ revision: 1, paused: true, limits: null }, noEffect)
    expect(editorPressed(clicked)["budget-preset-unlimited"]).toBe(false)
    pressEditorPreset(clicked, "50")
    expect(editorInput(clicked, "monthlyUSD")).toBe("50")
    expect(editorPressed(clicked)["budget-preset-50"]).toBe(true)

    const typed = mountLimits({ revision: 1, paused: true, limits: null }, noEffect)
    typeEditor(typed, "monthlyUSD", "150")
    expect(editorPressed(typed)["budget-preset-150"]).toBe(true)
  })

  it("trims padded amounts so the marked preset and save agree", () => {
    const editor = mountLimits({ revision: 1, paused: false, limits: [{ period: "monthly", currency: "USD", amount: 100_000_000 }] }, noEffect)
    typeEditor(editor, "monthlyUSD", " 150.00 ")
    expect(editorInput(editor, "monthlyUSD")).toBe("150.00")
    expect(editorPressed(editor)["budget-preset-150"]).toBe(true)
    expect(editor.find((el) => el.props?.["data-testid"] === "group-limits-save")!.props.disabled).toBe(false)

    typeEditor(editor, "monthlyUSD", " ")
    expect(editorInput(editor, "monthlyUSD")).toBe("")
    expect(editorPressed(editor)["budget-preset-unlimited"]).toBe(true)
    expect(editor.find((el) => el.props?.["data-testid"] === "group-limits-save")!.props.disabled).toBe(false)
  })
})

describe("SharedPoolLimits (#621)", () => {
  function mountPool(pool: BudgetPool, answer: Partial<BudgetPoolPreview> = {}) {
    mockEnglish()
    setDisplayCurrency({ display: "USD", rates: {} })
    vi.spyOn(portal, "useDebounced").mockImplementation((v) => v)
    vi.spyOn(portal, "usePortal").mockImplementation((path) => ({
      data: path ? { ...pool, ...JSON.parse(new URLSearchParams(path.split("?")[1]).get("pool")!), blocks: false, ...answer } : undefined,
      error: null, loading: false, refreshing: false, reload: vi.fn(),
    }))
    const harness = createHarness(SharedPoolLimits)
    harness.render({ group: testGroup, displayName: "Engineering", pool, limitsZone: "UTC", updated: vi.fn() })
    return harness
  }

  const poolInput = (pool: ReturnType<typeof mountPool>, name: string) =>
    pool.find((el) => el.props?.name === name)!.props.value
  const poolPressed = (pool: ReturnType<typeof mountPool>) =>
    Object.fromEntries(pool.findAll((el) => typeof el.props?.["data-testid"] === "string" && String(el.props["data-testid"]).startsWith("budget-preset-"))
      .map((el) => [String(el.props["data-testid"]), el.props["aria-pressed"]]))
  const pressPoolPreset = (pool: ReturnType<typeof mountPool>, id: string) => {
    ;(pool.find((el) => el.props?.["data-testid"] === `budget-preset-${id}`)!.props.onClick as () => void)()
    pool.render()
  }
  const typePool = (pool: ReturnType<typeof mountPool>, name: string, value: string) => {
    ;(pool.find((el) => el.props?.name === name)!.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value } })
    pool.render()
  }
  const togglePool = (pool: ReturnType<typeof mountPool>, checked: boolean) => {
    ;(pool.find((el) => el.type === "input" && el.props?.type === "checkbox")!.props.onChange as (e: { target: { checked: boolean } }) => void)({ target: { checked } })
    pool.render()
  }
  const submitPool = async (pool: ReturnType<typeof mountPool>) => {
    await (pool.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
    pool.render()
  }
  const openDialog = (pool: ReturnType<typeof mountPool>) => pool.find((el) => el.props?.open === true)
  const removalNote = (pool: ReturnType<typeof mountPool>) => pool.find((el) => el.props?.["data-testid"] === "shared-pool-removal")
  const saveReason = (pool: ReturnType<typeof mountPool>) => pool.find((el) => el.props?.["data-testid"] === "shared-pool-save-reason")
  const saveButton = (pool: ReturnType<typeof mountPool>) => pool.find((el) => el.props?.["data-testid"] === "shared-pool-save")!

  const basePool = (overrides: Partial<BudgetPool> = {}): BudgetPool => ({
    group_id: "eng",
    name: "Engineering",
    shared_pool_enabled: true,
    shared_pool_currency: "USD",
    shared_pool_daily_micros: 0,
    shared_pool_weekly_micros: 0,
    shared_pool_monthly_micros: 200_000_000,
    spent_monthly_micros: 80_000_000,
    held_monthly_micros: 20_000_000,
    ...overrides,
  })

  it("asks before saving exactly when the gateway says that saving blocks", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue(basePool())
    for (const blocks of [false, true]) {
      put.mockClear()
      const pool = mountPool(basePool(), { blocks, monthly_state: "reached" })
      const input = pool.find((el) => el.props?.name === "pool-monthly")!
      ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "100" } })
      pool.render()
      await (pool.find((el) => el.type === "form")!.props.onSubmit as (e: { preventDefault: () => void }) => Promise<void>)({ preventDefault: vi.fn() })
      pool.render()
      expect(put).toHaveBeenCalledTimes(blocks ? 0 : 1)
      expect(!!pool.find((el) => el.props?.open === true)).toBe(blocks)
    }
  })

  it("shows usage unknown warning when spent is undefined instead of claiming nobody is blocked", () => {
    const pool = mountPool(basePool({ spent_monthly_micros: undefined, held_monthly_micros: undefined }))
    const input = pool.find((el) => el.props?.name === "pool-monthly")!
    ;(input.props.onChange as (e: { currentTarget: { value: string } }) => void)({ currentTarget: { value: "100" } })
    pool.render()
    const preview = pool.find((el) => el.props?.["data-testid"] === "shared-pool-preview")
    expect(preview).toBeDefined()
    expect(pool.text()).toContain("Current usage is unknown")
  })

  it("fills only the monthly shared limit and keeps saved and typed daily and weekly values", () => {
    const pool = mountPool(basePool({ shared_pool_daily_micros: 5_000_000, shared_pool_weekly_micros: 20_000_000 }))
    pressPoolPreset(pool, "50")
    expect(poolInput(pool, "pool-monthly")).toBe("50")
    expect(poolInput(pool, "pool-weekly")).toBe("20")
    expect(poolInput(pool, "pool-daily")).toBe("5")

    typePool(pool, "pool-daily", "7")
    pressPoolPreset(pool, "150")
    expect(poolInput(pool, "pool-monthly")).toBe("150")
    expect(poolInput(pool, "pool-weekly")).toBe("20")
    expect(poolInput(pool, "pool-daily")).toBe("7")
  })

  it("marks the shared preset matching the monthly value and moves or clears the mark", () => {
    const pool = mountPool(basePool({ shared_pool_monthly_micros: 50_000_000 }))
    expect(poolPressed(pool)).toEqual({
      "budget-preset-50": true,
      "budget-preset-150": false,
      "budget-preset-400": false,
      "budget-preset-unlimited": false,
    })
    const chosen = pool.find((el) => el.props?.["data-testid"] === "budget-preset-50")!
    for (const cls of ["dark:aria-pressed:border-primary", "dark:aria-pressed:bg-primary/10"]) {
      expect(String(chosen.props.className)).toContain(cls)
    }

    pressPoolPreset(pool, "400")
    expect(poolPressed(pool)["budget-preset-400"]).toBe(true)
    expect(poolPressed(pool)["budget-preset-50"]).toBe(false)

    typePool(pool, "pool-monthly", "60")
    expect(Object.values(poolPressed(pool))).toEqual([false, false, false, false])
  })

  it("clears only the monthly shared limit with the unlimited preset and keeps the others", () => {
    const pool = mountPool(basePool({
      shared_pool_enabled: false,
      shared_pool_daily_micros: 5_000_000,
      shared_pool_weekly_micros: 20_000_000,
    }))
    pressPoolPreset(pool, "unlimited")
    expect(poolInput(pool, "pool-monthly")).toBe("")
    expect(poolInput(pool, "pool-weekly")).toBe("20")
    expect(poolInput(pool, "pool-daily")).toBe("5")
    expect(poolPressed(pool)["budget-preset-unlimited"]).toBe(true)
    expect(poolPressed(pool)["budget-preset-50"]).toBe(false)

    pressPoolPreset(pool, "50")
    expect(poolInput(pool, "pool-monthly")).toBe("50")
    expect(poolPressed(pool)["budget-preset-50"]).toBe(true)
  })

  it("trims padded amounts so the marked preset and save agree", () => {
    const pool = mountPool(basePool())
    typePool(pool, "pool-monthly", " 150.00 ")
    expect(poolInput(pool, "pool-monthly")).toBe("150.00")
    expect(poolPressed(pool)["budget-preset-150"]).toBe(true)
    expect(saveButton(pool).props.disabled).toBe(false)

    typePool(pool, "pool-monthly", " ")
    expect(poolInput(pool, "pool-monthly")).toBe("")
    expect(poolPressed(pool)["budget-preset-unlimited"]).toBe(true)
    expect(saveButton(pool).props.disabled).toBe(false)
  })

  it("asks before saving when turning off or clearing the shared limit and names the effect", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue(basePool({ shared_pool_enabled: false }))
    const pool = mountPool(basePool())
    expect(saveButton(pool).props.disabled).toBe(true)
    expect(saveReason(pool)!.props.children).toBe("No unsaved changes")

    togglePool(pool, false)
    expect(removalNote(pool)!.props.children).toBe("Saving turns off the shared group limit for this group. Members and service accounts will no longer share a cap.")
    expect(saveButton(pool).props.disabled).toBe(false)
    await submitPool(pool)
    expect(put).not.toHaveBeenCalled()
    const off = openDialog(pool)!
    expect(off.props.title).toBe("Turn off shared group limit?")
    expect(off.props.confirmLabel).toBe("Turn off shared group limit")
    ;(off.props.onCancel as () => void)()
    pool.render()
    expect(openDialog(pool)).toBeUndefined()

    togglePool(pool, true)
    expect(removalNote(pool)).toBeUndefined()
    pressPoolPreset(pool, "unlimited")
    expect(removalNote(pool)!.props.children).toBe("Saving removes the shared group limit for this group. Members and service accounts will no longer share a cap.")
    await submitPool(pool)
    expect(put).not.toHaveBeenCalled()
    const remove = openDialog(pool)!
    expect(remove.props.title).toBe("Remove shared group limit?")
    expect(remove.props.confirmLabel).toBe("Remove shared group limit")
    await (remove.props.onConfirm as () => Promise<void>)()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/budget-pools/eng",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({
        shared_pool_enabled: true, shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 0,
      }) }),
    )
  })

  it("asks before saving when an empty field removes one shared limit and keeps the others", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue(basePool({ shared_pool_weekly_micros: 20_000_000, shared_pool_monthly_micros: 0 }))
    const pool = mountPool(basePool({ shared_pool_weekly_micros: 20_000_000 }))
    typePool(pool, "pool-monthly", "")
    expect(removalNote(pool)!.props.children).toBe("Saving removes the Monthly shared limit. Other periods stay.")
    expect(saveButton(pool).props.disabled).toBe(false)
    await submitPool(pool)
    expect(put).not.toHaveBeenCalled()
    const dialog = openDialog(pool)!
    expect(dialog.props.title).toBe("Remove the Monthly shared limit?")
    expect(dialog.props.description).toBe("Saving removes the Monthly shared limit. Other periods stay.")
    expect(dialog.props.confirmLabel).toBe("Remove shared limit")
    await (dialog.props.onConfirm as () => Promise<void>)()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/budget-pools/eng",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({
        shared_pool_enabled: true, shared_pool_weekly_micros: 20_000_000, shared_pool_monthly_micros: 0,
      }) }),
    )
  })

  it("asks once when several periods are cleared and names the shared limits", async () => {
    const put = vi.spyOn(portal, "portalJSON").mockResolvedValue(basePool())
    const pool = mountPool(basePool({ shared_pool_daily_micros: 5_000_000, shared_pool_weekly_micros: 20_000_000 }))
    typePool(pool, "pool-monthly", "")
    typePool(pool, "pool-weekly", "")
    expect(removalNote(pool)!.props.children).toBe("Saving removes the shared limits for the periods you cleared. Other periods stay.")
    await submitPool(pool)
    expect(put).not.toHaveBeenCalled()
    const dialog = openDialog(pool)!
    expect(dialog.props.title).toBe("Remove shared limits?")
    expect(dialog.props.confirmLabel).toBe("Remove shared limit")
    await (dialog.props.onConfirm as () => Promise<void>)()
    expect(put).toHaveBeenCalledWith(
      "/admin/api/budget-pools/eng",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({
        shared_pool_daily_micros: 5_000_000, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 0,
      }) }),
    )
  })

  it("says why Save is unavailable while nothing changed or a save runs", async () => {
    let finish!: (pool: BudgetPool) => void
    const put = vi.spyOn(portal, "portalJSON").mockReturnValue(new Promise<BudgetPool>((resolve) => { finish = resolve }))
    const pool = mountPool(basePool())
    expect(saveButton(pool).props.disabled).toBe(true)
    expect(saveReason(pool)!.props.children).toBe("No unsaved changes")

    typePool(pool, "pool-monthly", "100")
    expect(saveButton(pool).props.disabled).toBe(false)
    expect(saveReason(pool)).toBeUndefined()
    await submitPool(pool)
    expect(put).toHaveBeenCalledWith(
      "/admin/api/budget-pools/eng",
      expect.objectContaining({ method: "PUT", body: expect.objectContaining({ shared_pool_monthly_micros: 100_000_000 }) }),
    )
    expect(saveButton(pool).props.disabled).toBe(true)
    expect(saveReason(pool)!.props.children).toBe("Saving…")
    finish(basePool({ shared_pool_monthly_micros: 100_000_000, revision: 1 }))
    await Promise.resolve()
    await Promise.resolve()
    pool.render()
    expect(saveButton(pool).props.disabled).toBe(true)
    expect(saveReason(pool)).toBeUndefined()
  })
})

describe("Members blocked view and Everyone default summary (#621)", () => {
  it("renders blocked segment, unknown warning when unreadable, and distinct unknown Everyone default", () => {
    const prevWindow = globalThis.window
    vi.stubGlobal("window", {
      location: { pathname: "/people", search: "?show=blocked" },
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    })
    try {
      const unknownPerson: Person = {
        user: "u1",
        name: "Unknown Member",
        source: "local_account",
        groups: ["eng"],
        calls: 1,
        spent: {},
        pending_cost_rows: 0,
        limit_state: "unknown",
        limits: [],
      }
      const blocked = (people: Person[]) => renderToStaticMarkup(React.createElement(I18nProvider, null, React.createElement(Members, {
        people,
        groups: [testGroup],
        everyoneLimitSet: undefined,
        groupName: (id: string) => id,
        page: { current: null },
        openGroups: vi.fn(),
      })))
      const html = blocked([unknownPerson])
      expect(html).toContain("Paused or at limit")
      expect(html).toContain("people-blocked-unknown")
      expect(html).not.toContain("No active members are paused or at their limit.")
      expect(html).toContain("Default for everyone: could not be read")

      const refused: Person = {
        ...unknownPerson, user: "recent", limit_state: "near", last_refusal: { request_id: "too-large", cause: "limit" },
      }
      expect(blocked([refused])).toContain("No active members are paused or at their limit.")
      const rows = blocked([
        refused,
        { ...unknownPerson, user: "stopped", limit_state: "paused" },
        { ...unknownPerson, user: "exhausted", limit_state: "reached" },
        { ...unknownPerson, user: "inactive", limit_state: "paused", disabled: "2026-10-01T00:00:00Z" },
      ])
      expect(rows).toContain('data-member="stopped"')
      expect(rows).toContain('data-member="exhausted"')
      expect(rows).not.toContain('data-member="recent"')
      expect(rows).not.toContain('data-member="inactive"')
    } finally {
      vi.stubGlobal("window", prevWindow)
    }
  })
})
