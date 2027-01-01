import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"
import { I18nProvider } from "@/i18n"
import { SpendCard, StatusLine } from "../overview/cards"
import type { FlowStats, Overview } from "../overview/overview-data"
import { Alerts } from "../status"
import Traces from "../traces"
import { auditPath } from "../traces/data"
import UsagePage, { buildUsageParams, parseUsageFilter, serializeUsageSearch } from "../usage"

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const sampleOverview: Overview = {
  from: "2026-12-01",
  to: "2026-12-15",
  bucket: "day",
  calls: 120,
  errors: 7,
  error_rate: 7 / 120,
  cost: { USD: 42.5 },
  pending_cost_rows: 3,
  active_people: 4,
  daily: [],
  by_group: [],
  by_capability: [],
  by_plugin: [],
  by_person: [],
  pending_requests: 0,
  held_tools: 0,
  service_accounts_needing_owner: [],
  budget: { month: "2026-12", near_budget: [] },
}

const emptyFlows: FlowStats = {
  from: "2026-12-01T00:00:00Z",
  to: "2026-12-15T23:59:59Z",
  flows: [],
  failovers: [],
  accounts: [],
  probes: 0,
  alerts: [],
}

describe("Cross-page pre-filtered triage deep-links and URL state hydration", () => {
  it("renders 1-click error drilldown in Overview SpendCard only when errors > 0 and date-scoped pending cost link", () => {
    const withErrors = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement("div", null,
          createElement(StatusLine, { overview: sampleOverview, flows: emptyFlows }),
          createElement(SpendCard, {
            overview: sampleOverview,
            flows: emptyFlows,
            range: { from: "2026-12-01", to: "2026-12-15" },
          }),
        ),
      ),
    )
    expect(withErrors).toContain('data-testid="overview-errors-drilldown"')
    // These numbers count tests too, so their lists have them.
    expect(withErrors).toContain('href="/traces?status=failure&amp;from=2026-12-01&amp;to=2026-12-15&amp;origin=all"')
    expect(withErrors).toContain('href="/traces?from=2026-12-01&amp;to=2026-12-15&amp;origin=all"')
    // The unknown costs leave tests out, as the amount above does.
    expect(withErrors).toContain('href="/traces?cost=unknown&amp;from=2026-12-01&amp;to=2026-12-15"')

    const zeroErrors = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(SpendCard, {
          overview: { ...sampleOverview, errors: 0, error_rate: 0 },
          flows: emptyFlows,
          range: { from: "2026-12-01", to: "2026-12-15" },
        }),
      ),
    )
    expect(zeroErrors).not.toContain('data-testid="overview-errors-drilldown"')
  })

  it("renders 1-click pre-filtered request log link on Status route alerts", () => {
    vi.stubGlobal("localStorage", { getItem: () => "zh-CN" })
    const html = renderToStaticMarkup(
      createElement(
        I18nProvider,
        null,
        createElement(Alerts, {
          alerts: [
            {
              name: "OpenAI Prod",
              connection: "openai-prod",
              model: "gpt-5",
              state: "cooldown",
              remaining_seconds: 45,
              direct_fails: false,
              fixed_names: [],
              backups: [{ connection: "backup", name: "Backup" }],
              members_affected: false,
            },
          ],
        }),
      ),
    )
    expect(html).toContain('data-testid="status-alert-traces"')
    expect(html).toContain('href="/traces?status=error&amp;model=gpt-5&amp;range=all&amp;origin=all"')
    expect(html).toContain("失败的请求")
    expect(html).toContain("查看供应商")
  })

  it("hydrates Traces filters from window.location.search and asks the gateway for status, user, model, and q", () => {
    vi.stubGlobal("window", {
      location: new URL("https://portal.invalid/traces?status=error&model=gpt-5&q=timeout&from=2026-12-01&to=2026-12-15"),
    })
    const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(Traces, { hash: "#traces", title: "Traces" })))
    expect(html).toContain('value="timeout"')
    expect(html).toMatch(/<button[^>]*data-filter="status"[^>]*data-value="error"/)
    expect(html).toMatch(/<button[^>]*data-filter="model"[^>]*data-value="gpt-5"/)
    // The phone button counts the filters, not the search and the period, which are visible.
    expect(html).toMatch(/<button[^>]*data-filter-sheet[^>]*>(Filters|筛选) · 2</)

    const asked = new URLSearchParams(auditPath(new URLSearchParams("status=error&model=gpt-5&user=alice&q=timeout"))!.split("?")[1])
    expect(Object.fromEntries(asked)).toEqual({ limit: "50", include_config: "0", status: "error", model: "gpt-5", user: "alice", q: "timeout" })
    const failures = "status=provider_failure&type=model&account=lab&provider_model=lab%2Fopus&from=2026-12-23T08%3A00%3A00Z&to=2026-12-24T08%3A00%3A00Z"
    for (const csv of [false, true]) {
      const sent = new URLSearchParams(auditPath(new URLSearchParams(failures), csv)!.split("?")[1])
      for (const [key, value] of new URLSearchParams(failures)) expect(sent.get(key)).toBe(value)
    }
  })

  it.each([["en", "Failed at a provider", "Not sent to a provider", "Provider model"], ["zh-CN", "供应商处理失败", "没有发给供应商", "供应商模型"]])(
    "names every result and the provider model that a link asks for (%s)", (language, failed, unsent, model) => {
      vi.stubGlobal("localStorage", { getItem: () => language })
      const chips = (search: string) => {
        vi.stubGlobal("window", { location: new URL("https://portal.invalid/traces?" + search) })
        const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(Traces, { hash: "#traces", title: "Traces" })))
        return html.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ")
      }
      const shown = chips("status=provider_failure&provider_model=lab%2Fopus")
      const scope = language === "en"
        ? "A backup can answer after a provider fails. Totals count each request once."
        : "每笔请求只计一次。供应商调用失败后，备用供应商仍可能成功响应。"
      expect(shown).toContain(scope)
      expect(chips("status=provider_failure&account=lab")).toContain(scope)
      expect(chips("status=failure")).not.toContain(scope)
      const account = chips("status=provider_failure&attempt_account=lab")
      expect(account).not.toContain(scope)
      expect(account).toContain(language === "en" ? "once per request. Records show the full request." : "每笔请求计一次。记录显示完整请求。")
      expect(shown).toContain(failed)
      expect(shown).toContain(model)
      expect(shown).toContain("lab/opus")
      expect(chips("status=unsent")).toContain(unsent)
      expect(chips("status=unsent")).not.toContain(model)
    })

  it.each([["en", "Model in Tollarch", "Provider model"], ["zh-CN", "Tollarch 中的模型", "供应商模型"]])(
    "tells the model of the list from the one at the provider (%s)", (language, listed, provider) => {
      vi.stubGlobal("localStorage", { getItem: () => language })
      vi.stubGlobal("window", { location: new URL("https://portal.invalid/traces?resolved_model=gpt-6&provider_model=lab%2Fgpt-6") })
      const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(Traces, { hash: "#traces", title: "Traces" })))
      const chip = (id: string) => (html.match(new RegExp(`<button[^>]*data-filter="${id}"[^>]*>.*?</button>`))?.[0] ?? "").replace(/<[^>]+>/g, " ")
      expect(chip("resolved_model")).toContain(listed)
      expect(chip("provider_model")).toContain(provider)
    })

  it.each([["en", "Answered by a provider", "Failed, no provider answered", "Canceled by the client", "Refused by the provider"],
    ["zh-CN", "供应商已答复", "失败，没有供应商答复", "客户端取消", "被供应商拒绝"]])(
    "names the results that only the page of a model links to (%s)", (language, ...labels) => {
      vi.stubGlobal("localStorage", { getItem: () => language })
      const statuses = ["answered", "unanswered", "canceled", "rejected"]
      const chip = (search: string) => {
        vi.stubGlobal("window", { location: new URL("https://portal.invalid/traces?" + search) })
        const html = renderToStaticMarkup(createElement(I18nProvider, null, createElement(Traces, { hash: "#traces", title: "Traces" })))
        return html.match(/<button[^>]*data-filter="status"[^>]*>.*?<\/button>/)?.[0] ?? ""
      }
      expect(statuses.map((status) => labels.filter((label) => chip("status=" + status).includes(label)))).toEqual(labels.map((label) => [label]))
    })

  it("hydrates and serializes Member Usage filter state from URL query parameters cleanly", () => {
    expect(parseUsageFilter("?range=days30&model=gpt-5&client=codex&key=laptop&failed=1&q=req_9")).toEqual({
      range: "days30",
      model: "gpt-5",
      client: "codex",
      key: "laptop",
      failed: true,
      query: "req_9",
    })
    expect(parseUsageFilter("?model=gpt-5&status=failed")).toEqual({
      range: "month",
      model: "gpt-5",
      client: "",
      key: "",
      failed: true,
      query: "",
    })
    expect(parseUsageFilter("")).toEqual({
      range: "week",
      model: "",
      client: "",
      key: "",
      failed: false,
      query: "",
    })
    // The personal keys page links each key to its requests this month.
    expect(parseUsageFilter("?key=k-1")).toEqual({ range: "month", model: "", client: "", failed: false, query: "", key: "k-1" })
    expect(serializeUsageSearch({ range: "month", model: "", client: "", failed: false, query: "", key: "k-1" })).toBe("?range=month&key=k-1")

    expect(
      serializeUsageSearch({
        range: "days30",
        model: "gpt-5",
        client: "codex",
        key: "laptop",
        failed: true,
        query: "req_9",
      }),
    ).toBe("?range=days30&model=gpt-5&client=codex&key=laptop&failed=1&q=req_9")

    expect(
      serializeUsageSearch({
        range: "week",
        model: "",
        client: "",
        key: "",
        failed: false,
        query: "",
      }),
    ).toBe("")

    const estimated = parseUsageFilter("?cost=estimated&failed=1&key=laptop")
    const saved = serializeUsageSearch(estimated)
    expect(new URLSearchParams(saved).get("cost")).toBe("estimated")
    expect(serializeUsageSearch({ ...estimated, estimated: false }, saved)).not.toContain("cost=")
    const page = buildUsageParams(estimated, "", 1, "UTC", { from: "2026-12-24", to: "2026-12-24" })
    expect(Object.fromEntries(new URLSearchParams(page))).toMatchObject({ cost: "estimated", failed: "1", key: "laptop" })

    // The number beside a limit opens its requests in the exact period of the limit.
    const uncounted = { from: "2026-12-01T00:00:00+08:00", to: "2027-01-01T00:00:00+08:00" }
    const search = "?" + new URLSearchParams({ cost: "uncounted", ...uncounted })
    const missing = parseUsageFilter(search)
    expect(missing.uncounted).toEqual(uncounted)
    expect(serializeUsageSearch(missing, search)).toBe(search)
    expect(serializeUsageSearch({ ...missing, uncounted: undefined }, search)).toBe("")
    const asked = new URLSearchParams(buildUsageParams(missing, "", 0, "UTC", { from: "2026-12-24", to: "2026-12-24" }))
    expect(Object.fromEntries(asked)).toMatchObject({ cost: "uncounted", from: "2026-11-30T16:00:00.000Z", to: "2026-12-31T16:00:00.000Z" })
    expect(asked.has("user")).toBe(false)
    for (const broken of ["?cost=uncounted", "?cost=unknown&from=2026-12-01T00:00:00Z&to=2027-01-01T00:00:00Z", "?cost=uncounted&from=x&to=2027-01-01T00:00:00Z"])
      expect(parseUsageFilter(broken).uncounted).toBeUndefined()

    vi.stubGlobal("window", {
      location: new URL("https://portal.invalid/usage?range=today&model=gpt-5&client=codex&failed=1&q=err_42"),
    })
    const usageHtml = renderToStaticMarkup(createElement(I18nProvider, null, createElement(UsagePage, { hash: "#usage" })))
    expect(usageHtml).toContain('value="err_42"')
    for (const name of ["Model: gpt-5", "Client: Codex"]) expect(usageHtml).toContain(`aria-label="${name}, filter on"`)
    expect(usageHtml).toMatch(/<button[^>]*data-filter="failed"[^>]*data-value="1"[^>]*aria-pressed="true"[^>]*>.*?Unsuccessful/)
    expect(usageHtml).toContain('data-filter="key" data-value=""')
    expect(usageHtml).toContain('aria-label="Date range: Today"')
  })
})
