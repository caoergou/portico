import { Children, isValidElement, type MouseEvent, type ReactNode } from "react"
import { createElement as h } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { I18nProvider } from "@/i18n"
import { TimeZoneProvider } from "@/lib/time-zone"
import { act, createElement, useEffect } from "react"
import { createRoot } from "react-dom/client"
import { afterEach, describe, expect, it, vi } from "vitest"
import * as portal from "@/lib/portal"
import { locationToHash } from "@/lib/routes"
import { translate } from "@/i18n"
import { eventCost, filtered, impactText, testsPath, tracePath, validImpact, type RequestEvent } from "./data"
import { recordsPath } from "../overview/overview-data"
import { Alerts, EventList } from "../status"
import { useHealthHistory } from "./history"
import { validVerdict, type HealthVerdict, type ProviderHealth as Provider } from "./health"
import { ProviderHealth } from "./upstreams"
import { AlertText, HealthLine, routeState, StateDot } from "./verdict"

// 透传 Table 组件并记录最近渲染的 TableRow / TableCell 属性，以便在 Node 中触发真实点击回调。
const capturedRows: Array<{ "data-testid"?: string; onClick?: (e: MouseEvent) => void }> = []
const capturedCells: Array<{ children?: ReactNode }> = []
vi.mock("@/components/ui/table", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/components/ui/table")>()
  return {
    ...actual,
    TableRow: (props: Parameters<typeof actual.TableRow>[0]) => {
      capturedRows.push(props as { "data-testid"?: string; onClick?: (e: MouseEvent) => void })
      return actual.TableRow(props)
    },
    TableCell: (props: Parameters<typeof actual.TableCell>[0]) => {
      capturedCells.push({ children: props.children })
      return actual.TableCell(props)
    },
  }
})

afterEach(() => {
  capturedRows.length = 0
  capturedCells.length = 0
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe("status to request", () => {
  it("preserves one opaque ID through the legacy trace link", () => {
    const id = "a+/b&user=other?#"
    const url = new URL(tracePath(id), "https://example.invalid")
    expect(url.pathname).toBe("/traces")
    expect([...url.searchParams]).toEqual([["id", id]])
    expect(locationToHash("traces", url.search)).toBe("#traces" + url.search)
  })

  it("asks for all dates unless the link has a period of its own", () => {
    expect(testsPath({ model: "qwen-max" })).toBe("/traces?model=qwen-max&range=all&origin=test")
    expect(testsPath({ from: "2026-12-01", to: "2026-12-08" })).toBe("/traces?from=2026-12-01&to=2026-12-08&origin=test")
    expect(recordsPath({})).toBe("/traces?range=all&origin=all")
    expect(recordsPath({ status: "error" })).toBe("/traces?status=error&range=all&origin=all")
    expect(recordsPath({ from: "2026-12-01" })).toBe("/traces?from=2026-12-01&origin=all")
  })

  it("filters by recorded event, independently of the final outcome", () => {
    const switched: RequestEvent = { request_id: "a", time: "", kind: "failover", status: "ok",
      model: "echo", cost: { USD: 0.01 }, pending: false, unbilled: false, attempts: [] }
    const events: RequestEvent[] = [switched, { ...switched, kind: "failure", status: "error", request_id: "b" }]
    expect(filtered(events, "failover")).toEqual([switched])
    expect(filtered(events, "quota")).toEqual([])
    expect(filtered(events, "all")).toEqual(events)
  })

  it("names a result as the request records do", () => {
    const event: RequestEvent = { request_id: "a", time: "2026-12-18T01:00:00Z", kind: "failure", status: "error", model: "echo", cost: {}, pending: false, unbilled: false, attempts: [] }
    const html = (change: Partial<RequestEvent>) => renderToStaticMarkup(h(I18nProvider, null, h(EventList, { events: [{ ...event, ...change }] })))
    expect(html({ cause: "canceled" })).toMatch(/bg-muted-foreground"><\/span>Canceled by the client</)
    expect(html({ cause: "canceled" }).split("Canceled by the client")).toHaveLength(2)
    expect(html({ cause: "overloaded" })).toMatch(/bg-destructive"><\/span>Failed</)
    expect(html({ status: "unknown" })).toMatch(/bg-muted-foreground"><\/span>Unconfirmed</)
  })

  it("names who asked and with which client, never by an internal ID", () => {
    const event = { request_id: "a", time: "2026-12-18T01:00:00Z", kind: "failure", status: "error", model: "echo", cost: {}, pending: false, unbilled: false, attempts: [] } as RequestEvent
    const words = (change: Partial<RequestEvent>) => renderToStaticMarkup(h(I18nProvider, null, h(EventList, { events: [{ ...event, ...change }] }))).replace(/<[^>]+>/g, " ")
    expect(words({ user: "u-81f", user_name: "Robin Example", client: "claude-code" })).toContain("Robin Example · Claude Code")
    const former = words({ user: "u-81f", client: "codex" })
    expect(former).toContain("Member no longer listed · Codex")
    expect(former).not.toContain("u-81f")
    expect(words({ user: "svc_1", service_account: { name: "Night build" } })).toContain("Night build · Service account")
    // Recorded before the caller was, or without one.
    expect(words({})).not.toMatch(/no longer|Service/)
  })

  it("distinguishes recorded zero, missing prices, and partial multi-currency totals", () => {
    const display = (cost: Record<string, number>, pending = false) => eventCost({cost, pending}, "Pending", "Unknown")
    expect(display({ USD: 0 })).toBe("$0.00")
    expect(display({})).toBe("Unknown")
    expect(display({}, true)).toBe("Pending")
    expect(display({ USD: 0.0002, CNY: 0.001 }, true)).toBe("< $0.01 + < 0.01 CNY + Pending")
  })
})

describe("health history", () => {
  it("reads with the page, keeps the list through a refresh and reads again on refresh", async () => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true)
    const doc = new EventTarget()
    vi.stubGlobal("document", doc)
    vi.stubGlobal("window", { document: doc, location: new URL("https://portal.invalid"), HTMLIFrameElement: class {} })
    let events = [{ id: 1, time: "2026-12-15T07:50:00Z", name: "OpenAI", model: "gpt-5", state: "healthy" }]
    const fetchSpy = vi.spyOn(portal, "portalFetch").mockImplementation(async () =>
      Response.json({ as_of: "2026-12-15T08:00:00Z", truncated: false, events }),
    )
    const root = createRoot(Object.assign(new EventTarget(), { nodeType: 1, tagName: "DIV", ownerDocument: doc }) as HTMLElement)
    let latest!: ReturnType<typeof useHealthHistory>
    const seen: string[] = []
    function Probe({ refresh }: { refresh: number }) {
      const h = useHealthHistory(refresh)
      useEffect(() => { latest = h; seen.push(h.state) })
      return null
    }
    try {
      // No disclosure: the list is read when the page opens.
      await act(async () => {
        root.render(createElement(Probe, { refresh: 0 }))
      })
      expect(fetchSpy).toHaveBeenCalledTimes(1)
      expect(latest.state).toBe("ready")

      // A page refresh reads again without dropping the list in between.
      seen.length = 0
      await act(async () => {
        root.render(createElement(Probe, { refresh: 1 }))
      })
      expect(fetchSpy).toHaveBeenCalledTimes(2)
      expect(seen).not.toContain("loading")
      expect(latest.state).toBe("ready")

      // With no changes the section has nothing to show.
      events = []
      await act(async () => {
        latest.reload()
      })
      expect(fetchSpy).toHaveBeenCalledTimes(3)
      expect(latest.state).toBe("empty")
    } finally {
      await act(async () => root.unmount())
    }
  })
})

describe("an alert's impact", () => {
  const zh = (key: Parameters<typeof translate>[1], ...args: (string | number)[]) => translate("zh-CN", key, ...args)
  it("says a fixed name is on its backup while direct calls to the model fail", () => {
    const alert = { connection: "a", backups: [], model: "claude-sonnet", direct_fails: true, fixed_names: [{ name: "tollarch/coding", served_by: "gpt-5" }, { name: "tollarch/fast" }] }
    expect(validImpact(alert)).toBe(true)
    expect(impactText(alert, zh, "zh-CN")).toEqual(["tollarch/coding 已切换到备用：gpt-5", "调用 tollarch/fast 会失败", "直接调用 claude-sonnet 会失败"])
    // Without a fixed name nobody needs to know what a direct call is.
    expect(impactText({ ...alert, fixed_names: [] }, zh, "zh-CN")).toEqual(["调用 claude-sonnet 会失败"])
    // A working direct route does not cover a fixed name that fails.
    expect(impactText({ ...alert, direct_fails: false, backups: [{ connection: "b", name: "Peer" }], fixed_names: [{ name: "tollarch/fast" }] }, zh, "zh-CN"))
      .toEqual(["调用 tollarch/fast 会失败", "直接调用 claude-sonnet 有可用线路"])
    expect(validImpact({ ...alert, fixed_names: [{ name: "tollarch/coding", served_by: 1 }] } as never)).toBe(false)
    expect(validImpact({ ...alert, disabled_at: "2026-12-31T17:20:00Z" })).toBe(true)
    expect(validImpact({ ...alert, disabled_at: "not-a-time" } as never)).toBe(false)
  })

  it("describes the backup without granting a service account access to a subscription", () => {
    // The same alert covers a subscription approved before a service account was
    // added (member 200, service account 403) and after approval for both.
    const alert = { connection: "alpha", name: "alpha", state: "credential_paused", remaining_seconds: 300, model: "studio",
      direct_fails: false, fixed_names: [], backups: [{ connection: "beta", name: "beta" }], members_affected: false }
    const html = renderToStaticMarkup(h(I18nProvider, null, h(AlertText, { alert })))
    expect(html).toContain("Member requests for studio can go to beta. Service accounts need approval to use subscriptions.")
    expect(impactText(alert, zh, "zh-CN")).toEqual(["studio 的成员请求可由 beta 接替。服务账号使用订阅需获批准。"])
  })

  it("names the providers that answer instead, and not the one that the alert is about", () => {
    const en = (key: Parameters<typeof translate>[1], ...args: (string | number)[]) => translate("en", key, ...args)
    const own = { connection: "a", name: "Lab" }, b = { connection: "b", name: "Peer" }, c = { connection: "c", name: "Third" }
    const alert = { connection: "a", model: "m", direct_fails: false, fixed_names: [], backups: [b] }
    expect(impactText(alert, en, "en")).toEqual(["Member requests for m can go to Peer. Service accounts need approval to use subscriptions."])
    expect(impactText({ ...alert, backups: [own, b, c] }, en, "en")).toEqual(["Member requests for m can go to Peer and Third. Service accounts need approval to use subscriptions."])
    expect(impactText({ ...alert, backups: [b, c] }, zh, "zh-CN")).toEqual(["m 的成员请求可由 Peer和Third 接替。服务账号使用订阅需获批准。"])
    // Another endpoint of the same provider answers, or a provider without a name.
    for (const backups of [[own], [{ ...b, name: "" }]]) {
      expect(impactText({ ...alert, backups }, en, "en")).toEqual(["Member requests for m can use a backup. Service accounts need approval to use subscriptions."])
      expect(impactText({ ...alert, backups }, zh, "zh-CN")).toEqual(["m 的成员请求可由备用线路接替。服务账号使用订阅需获批准。"])
    }
    expect(validImpact(alert)).toBe(true)
    expect(validImpact({ ...alert, backups: undefined } as never)).toBe(false)
  })
})

describe("the state of a route", () => {
  const draw = (node: ReactNode) => renderToStaticMarkup(h(I18nProvider, null, node))
  const alert = { connection: "a", name: "Lab", model: "m", remaining_seconds: 0, direct_fails: false, fixed_names: [], backups: [{ connection: "b", name: "Peer" }], members_affected: false }

  it("has the word and the color of its provider in an alert", () => {
    const pairs = { disabled: "disabled", cooldown: "cooldown", credential_paused: "credential_error", missing_credential: "credential_error",
      unopenable_credential: "credential_error", credential_origin_mismatch: "credential_error", missing_seal_key: "credential_error", failed: "credential_error" } as const
    for (const [route, provider] of Object.entries(pairs)) {
      expect(routeState(route), route).toBe(provider)
      expect(draw(h(AlertText, { alert: { ...alert, state: route } })), route).toContain(draw(h(StateDot, { state: provider })))
    }
    // An alert in a state that this version does not know is no good news.
    expect(draw(h(AlertText, { alert: { ...alert, state: "new-state" } }))).toContain(draw(h(StateDot, { state: "failing" })))
  })

  it("names the provider and its state, then who is affected, and is red only when somebody is", () => {
    const html = draw(h(AlertText, { alert: { ...alert, state: "disabled" } }))
    expect(html.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim())
      .toBe("Lab Disabled Member requests for m can go to Peer. Service accounts need approval to use subscriptions. This model is turned off in provider settings. It stays off until turned back on.")
    expect(html).not.toMatch(/text-destructive|text-warning/)
    expect(draw(h(AlertText, { alert: { ...alert, state: "disabled", direct_fails: true, members_affected: true } })))
      .toMatch(/text-destructive[^>]*>Requests to m fail/)
  })

  it("says why a disabled alert is off, since when and that it stays off until turned back on", () => {
    const off: Provider = { connection: "a", name: "Lab", state: "disabled", models: 0, failing: 0, requests: 0, failures: 0, failure_rate: 0, p50_latency_ms: null, p95_latency_ms: null }
    const drawUTC = (node: ReactNode) => renderToStaticMarkup(h(I18nProvider, null, h(TimeZoneProvider, { local: "UTC", children: node })))
    const since = "2026-12-31T17:20:00Z"
    const providerOff = draw(h(AlertText, { alert: { ...alert, state: "disabled" }, provider: off }))
    expect(providerOff).toContain("All its models are turned off in provider settings.")
    expect(providerOff).toContain("It stays off until turned back on.")
    expect(providerOff).not.toContain("This model is turned off")
    expect(providerOff).not.toContain("Off since")
    // The same alert while other models of the provider are on names only this model.
    const modelOff = draw(h(AlertText, { alert: { ...alert, state: "disabled" }, provider: { ...off, state: "working", models: 1 } }))
    expect(modelOff).toContain("This model is turned off in provider settings.")
    expect(modelOff).not.toContain("All its models are turned off")
    // A disabled route states when it became off; a provider that is wholly off
    // uses its own time rather than the time of this model.
    expect(drawUTC(h(AlertText, { alert: { ...alert, state: "disabled", disabled_at: since } })))
      .toContain("This model is turned off in provider settings. It stays off until turned back on.")
    expect(drawUTC(h(AlertText, { alert: { ...alert, state: "disabled", disabled_at: since } })))
      .toContain("Off since 2026-12-31 17:20 UTC.")
    const providerSince = drawUTC(h(AlertText, { alert: { ...alert, state: "disabled", disabled_at: "2026-12-30T01:00:00Z" }, provider: { ...off, disabled_at: since } }))
    expect(providerSince).toContain("All its models are turned off in provider settings. It stays off until turned back on.")
    expect(providerSince).toContain("Off since 2026-12-31 17:20 UTC.")
    expect(providerSince).not.toContain("2026-12-30")
    // An unknown provider time is omitted, not replaced by a model's time.
    expect(drawUTC(h(AlertText, { alert: { ...alert, state: "disabled", disabled_at: since }, provider: off }))).not.toContain("Off since")
    // Other states do not get the disabled explanation.
    expect(draw(h(AlertText, { alert: { ...alert, state: "cooldown", disabled_at: since }, provider: off }))).not.toContain("stays off until turned back on")
    expect(drawUTC(h(AlertText, { alert: { ...alert, state: "cooldown", disabled_at: since }, provider: off }))).not.toContain("Off since")
    expect(translate("zh-CN", "status.disabled.provider")).toBe("供应商设置中已停用该供应商的全部模型，重新启用前不会恢复。")
    expect(translate("zh-CN", "status.disabled.route")).toBe("供应商设置中已停用该模型，重新启用前不会恢复。")
    expect(translate("zh-CN", "status.disabled.since", "2026-12-31 17:20 UTC")).toBe("自 2026-12-31 17:20 UTC 起停用。")
  })

  it("passes the provider's verdict to the alert on System health", () => {
    const off: Provider = { connection: "a", name: "Lab", state: "disabled", models: 0, failing: 0, requests: 0, failures: 0, failure_rate: 0, p50_latency_ms: null, p95_latency_ms: null }
    const verdict: HealthVerdict = { state: "unreachable", from: "2026-12-23T08:00:00Z", to: "2026-12-24T08:00:00Z", provider_requests: 0, provider_failures: 0, failure_rate: 0, providers: [off] }
    const html = draw(h(Alerts, { alerts: [{ ...alert, state: "disabled" }], verdict }))
    expect(html).toContain("All its models are turned off in provider settings.")
  })
})

describe("the provider table", () => {
  const p: Provider = { connection: "fine", name: "Fine", state: "working", models: 2, failing: 0, requests: 40, failures: 0, failure_rate: 0, p50_latency_ms: 120, p95_latency_ms: 480 }
  const period = { from: "2026-12-23T08:00:00Z", to: "2026-12-24T08:00:00Z" }
  const verdict = (...providers: Provider[]): HealthVerdict => ({ ...period, state: "degraded", provider_requests: 90, provider_failures: 14, failure_rate: 14 / 90, providers })
  const draw = (v?: HealthVerdict) => renderToStaticMarkup(h(I18nProvider, null, h(ProviderHealth, { verdict: v })))
  const rows = (html: string) => [...html.matchAll(/<tr[^>]*data-testid="status-upstream-row".*?<\/tr>/g)].map(([row]) => row)
  const words = (html: string) => html.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ")
  const link = (filter: Record<string, string>) => `href="/traces?${new URLSearchParams({ ...filter, ...period })}"`.replaceAll("&", "&amp;")

  it("shows each provider as the gateway judged and ordered it", () => {
    const html = draw(verdict(
      { ...p, connection: "key", name: "Key", state: "credential_error", requests: 0, p50_latency_ms: null, p95_latency_ms: null },
      { ...p, connection: "bad", name: "R&D <Lab>", state: "degraded", failures: 14, failure_rate: 0.35 },
      { ...p, connection: "cool", name: "Cool", state: "cooldown", cooldown_until: "2026-12-24T09:00:00Z" },
      p, { ...p, connection: "off", name: "Switched off", state: "disabled" }))
    const [key, bad, cool, fine, off, ...more] = rows(html)
    expect(more).toEqual([])
    expect(html).toContain("Last 24 hours")
    expect(words(off)).toContain("Switched off Enabled models 2 Requests 40 Duration P50 120 ms P95 480 ms Disabled")
    expect(words(key)).toContain("Key Enabled models 2 Requests 0 Credential error 0 — ")
    expect(bad).toContain("R&amp;D &lt;Lab&gt;")
    expect(words(bad)).toContain("Failing often 40 14 (35%)")
    expect(words(cool)).toMatch(/Cooldown · Until \d/)
    expect(words(fine)).toContain("Working 40 0 120 ms / 480 ms")
    for (const row of [key, bad, cool, off]) expect(row).not.toContain("bg-success")
    expect(fine).toContain("bg-success")
  })

  it("opens exactly the failures that a number counts, of the provider or of the model that decides", () => {
    const [row] = rows(draw(verdict({ ...p, state: "warning", failures: 2, failure_rate: 0.05,
      worst_model: { model: "opus", upstream_model: "lab/opus", requests: 20, failures: 2, failure_rate: 0.1 } })))
    expect(words(row)).toContain("Some failures opus: 2 of 20 requests failed in the last 24 hours (10%) 40 2 (5%)")
    expect(row).toContain(link({ status: "provider_failure", type: "model", account: "fine" }))
    expect(row).toContain(link({ status: "provider_failure", type: "model", account: "fine", provider_model: "lab/opus" }))
  })

  it("has no page to open for a provider of the configuration file, and no percentile of a few requests", () => {
    const [row] = rows(draw(verdict({ ...p, connection: "plugin", name: "From file", from_config: true, models: 0, requests: 3, p50_latency_ms: null, p95_latency_ms: null })))
    expect(row).not.toContain("/vendors/")
    expect(row).not.toContain("Enabled models")
    expect(words(row)).toContain("Duration Not enough samples")
  })

  it("uses SPA navigation, marks the provider link as the row action, and distinguishes the records icon", () => {
    const pushState = vi.fn()
    const dispatchEvent = vi.fn()
    const assign = vi.fn()
    const getSelection = vi.fn((): { toString: () => string } => ({ toString: () => "" }))
    vi.stubGlobal("PopStateEvent", class extends Event {})
    vi.stubGlobal("window", {
      history: { pushState },
      dispatchEvent,
      location: { assign },
      getSelection,
    })

    const [rowHtml] = rows(draw(verdict(p)))
    expect(rowHtml).toMatch(/<a[^>]*href="\/vendors\/fine"[^>]*data-row-main=""[^>]*data-row-title=""[^>]*>Fine<\/a>/)
    expect(rowHtml).toContain('aria-label="View request records for Fine"')
    expect(rowHtml).toContain('title="View request records for Fine"')
    expect(rowHtml).toContain("lucide-scroll-text")
    expect(rowHtml).not.toContain("lucide-chevron-right")

    const row = capturedRows.find((r) => r["data-testid"] === "status-upstream-row")
    expect(row?.onClick).toBeTypeOf("function")
    const makeEvent = (overrides: Record<string, unknown> = {}) => ({
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      target: { closest: () => null },
      stopPropagation: vi.fn(),
      preventDefault: vi.fn(),
      ...overrides,
    })

    const plainRow = makeEvent()
    row!.onClick!(plainRow as unknown as MouseEvent)
    expect(assign).not.toHaveBeenCalled()
    expect(pushState).toHaveBeenCalledWith(null, "", "/vendors/fine")
    expect(dispatchEvent).toHaveBeenCalledTimes(1)
    expect(dispatchEvent.mock.calls[0][0]).toBeInstanceOf(PopStateEvent)
    expect(dispatchEvent.mock.calls[0][0].type).toBe("popstate")

    // 修饰键、非左键或文本选区均不触发单页跳转。
    pushState.mockClear()
    dispatchEvent.mockClear()
    for (const mod of [{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
      row!.onClick!(makeEvent(mod) as unknown as MouseEvent)
    }
    getSelection.mockReturnValue({ toString: () => "Fine" })
    row!.onClick!(makeEvent() as unknown as MouseEvent)
    getSelection.mockReturnValue({ toString: () => "" })
    expect(pushState).not.toHaveBeenCalled()
    expect(dispatchEvent).not.toHaveBeenCalled()

    const links = capturedCells.flatMap((c) => Children.toArray(c.children))
      .filter((el): el is React.ReactElement<{ href?: string; "aria-label"?: string; onClick?: (e: MouseEvent) => void }> =>
        isValidElement(el) && el.type === "a")
    const vendorLink = links.find((el) => el.props.href === "/vendors/fine")
    const recordsLink = links.find((el) => el.props["aria-label"] === "View request records for Fine")
    expect(vendorLink?.props.onClick).toBeTypeOf("function")
    expect(recordsLink?.props.onClick).toBeTypeOf("function")

    const vendorPlain = makeEvent()
    vendorLink!.props.onClick!(vendorPlain as unknown as MouseEvent)
    expect(vendorPlain.stopPropagation).toHaveBeenCalledTimes(1)
    expect(vendorPlain.preventDefault).toHaveBeenCalledTimes(1)
    expect(pushState).toHaveBeenLastCalledWith(null, "", "/vendors/fine")

    const vendorMod = makeEvent({ ctrlKey: true })
    pushState.mockClear()
    vendorLink!.props.onClick!(vendorMod as unknown as MouseEvent)
    expect(vendorMod.stopPropagation).toHaveBeenCalledTimes(1)
    expect(vendorMod.preventDefault).not.toHaveBeenCalled()
    expect(pushState).not.toHaveBeenCalled()

    const expectedTraces = "/traces?" + new URLSearchParams({ type: "model", account: "fine", ...period })
    const recordsPlain = makeEvent()
    recordsLink!.props.onClick!(recordsPlain as unknown as MouseEvent)
    expect(recordsPlain.stopPropagation).toHaveBeenCalledTimes(1)
    expect(recordsPlain.preventDefault).toHaveBeenCalledTimes(1)
    expect(pushState).toHaveBeenLastCalledWith(null, "", expectedTraces)
    expect(assign).not.toHaveBeenCalled()

    const recordsMod = makeEvent({ metaKey: true })
    pushState.mockClear()
    recordsLink!.props.onClick!(recordsMod as unknown as MouseEvent)
    expect(recordsMod.stopPropagation).toHaveBeenCalledTimes(1)
    expect(recordsMod.preventDefault).not.toHaveBeenCalled()
    expect(pushState).not.toHaveBeenCalled()
  })

  it("heads the column of request-record icons with its purpose", () => {
    const html = draw(verdict(p))
    const head = html.match(/<thead[^>]*>.*?<\/thead>/)?.[0] ?? ""
    expect(head).toContain('<span class="sr-only">Request records</span>')
    expect(translate("zh-CN", "status.providers.col_records")).toBe("请求记录")
  })

  it("is absent without a verdict", () => {
    expect(draw()).toBe("")
    expect(draw(verdict())).toBe("")
  })
})

describe("the line about all providers", () => {
  const verdict: HealthVerdict = { state: "healthy", from: "2026-12-23T08:00:00Z", to: "2026-12-24T08:00:00Z", provider_requests: 24, provider_failures: 6, failure_rate: 0.25, providers: [] }
  const draw = (change: Partial<HealthVerdict> = {}) => renderToStaticMarkup(h(I18nProvider, null, h(HealthLine, { verdict: { ...verdict, ...change }, healthy: "GREEN" })))
  const few: Provider = { connection: "a", name: "A", state: "working", models: 1, failing: 0, requests: 12, failures: 3, failure_rate: 0.25, p50_latency_ms: null, p95_latency_ms: null }

  it("judges all providers together while none has enough requests of its own", () => {
    expect(draw()).toBe("GREEN")
    const together = draw({ state: "degraded", top_cause: "overloaded", providers: [few, { ...few, connection: "b" }] })
    expect(together).toContain("Failing often")
    expect(together).toContain("6 of 24 requests to all providers failed in the last 24 hours (25%)")
    expect(together).toContain('href="/traces?status=provider_failure&amp;type=model&amp;from=')
    expect(together).not.toMatch(/GREEN|\/vendors\//)
  })

  it("counts the other providers that need a look and names the model that decides", () => {
    const bad: Provider = { ...few, state: "degraded", worst_model: { model: "opus", upstream_model: "lab/opus", requests: 30, failures: 9, failure_rate: 0.3, top_cause: "overloaded" } }
    const html = draw({ state: "failing", providers: [{ ...few, connection: "f", name: "First", state: "failing", models: 3, failing: 2 }, bad, few] })
    expect(html).toContain("2 of 3 models failing")
    expect(html).toContain("1 more")
    expect(draw({ state: "degraded", providers: [bad, few] })).toContain("opus: 9 of 30 requests failed in the last 24 hours (30%)")
  })

  it("does not guess from a few requests or without a verdict", () => {
    for (const n of [0, 1, 3]) {
      const line = draw({ state: "insufficient_samples", provider_requests: n, provider_failures: 0, failure_rate: 0 })
      expect(line).toContain(`Too few requests to assess provider health · Model requests used for this check in the last 24 hours (${n})`)
      expect(translate("zh-CN", "health.few", n)).toBe(`近 24 小时有 ${n} 次模型请求计入供应商状态评估，样本不足`)
    }
    expect(draw({ state: "unknown" })).toContain("the state of the providers is not known")
    expect(renderToStaticMarkup(h(I18nProvider, null, h(HealthLine, { healthy: "GREEN" })))).toContain("the state of the providers is not known")
  })

  it("counts a failed model request even when the provider did not reply", () => {
    const line = draw({ state: "insufficient_samples", provider_requests: 1, provider_failures: 1, failure_rate: 1, top_cause: "unreachable" })
    expect(line).toContain("Too few requests to assess provider health · Model requests used for this check in the last 24 hours (1)")
    expect(line).toContain("1 of 1 requests to all providers failed in the last 24 hours (100%)")
    expect(line).toContain('href="/traces?status=provider_failure&amp;type=model&amp;from=')
  })

  it("accepts a verdict only when it is complete", () => {
    const full = { ...verdict, providers: [{ ...few, worst_model: { model: "m", upstream_model: "u", requests: 1, failures: 1, failure_rate: 1 }, disabled_at: "2026-12-31T17:20:00Z" }] }
    expect(validVerdict(full)).toBe(true)
    for (const broken of [undefined, { ...full, from: "x" }, { ...full, providers: null }, { ...full, provider_failures: undefined }, { ...full, providers: [{ ...few, state: "great" }] }, { ...full, providers: [{ ...few, failures: null }] }, { ...full, providers: [{ ...few, disabled_at: "not-a-time" }] }]) {
      expect(validVerdict(broken as never)).toBe(false)
    }
  })
})
