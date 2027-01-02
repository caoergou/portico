import { createElement as h, type ComponentType } from "react"
import { renderToStaticMarkup } from "react-dom/server"
import { afterEach, describe, expect, it, vi } from "vitest"

import { I18nProvider } from "@/i18n"
import { setDisplayCurrency } from "@/lib/currency"
import * as portal from "@/lib/portal"
import { PAGES, type PageId } from "@/lib/routes"
import ChangesPage from "@/pages/changes"
import ConnectPage from "@/pages/connect"
import InboxPage from "@/pages/inbox"
import type { PageProps } from "@/pages/index"
import CliPage from "@/pages/cli"
import KeysPage from "@/pages/keys"
import { CreateKeyDialog } from "@/pages/keys/create"
import ModelsPage from "@/pages/models"
import { medianAmount } from "@/pages/models/data"
import OverviewPage from "@/pages/overview"
import PeoplePage from "@/pages/people"
import { Limits, SharedPoolLimits } from "@/pages/people/actions"
import ReferencePage from "@/pages/reference"
import AccountPage from "@/pages/account"
import SettingsPage from "@/pages/settings"
import StatusPage from "@/pages/status"
import ToolsPage from "@/pages/tools"
import TracesPage from "@/pages/traces"
import UsagePage from "@/pages/usage"
import { Trend } from "@/pages/usage/trend"
import VendorsPage from "@/pages/vendors"
import PluginsPage from "@/pages/plugins"
import type { Account, Directory, Route } from "@/pages/vendors/contract"
import { AccountDetail } from "@/pages/vendors/detail"
import { AccountOptions } from "@/pages/vendors/options"

vi.mock("@/components/ui/dialog", () => ({
  Dialog: ({ open, children }: { open?: boolean; children?: React.ReactNode }) =>
    open ? h("div", { "data-testid": "mock-dialog" }, children) : null,
  DialogTrigger: () => null,
  DialogContent: ({ children }: { children?: React.ReactNode }) => h("div", null, children),
  DialogHeader: ({ children }: { children?: React.ReactNode }) => h("div", null, children),
  DialogTitle: ({ children }: { children?: React.ReactNode }) => h("h2", null, children),
  DialogDescription: ({ children }: { children?: React.ReactNode }) => h("p", null, children),
  DialogFooter: ({ children }: { children?: React.ReactNode }) => h("div", null, children),
}))

afterEach(() => {
  vi.useRealTimers()
  setDisplayCurrency(undefined)
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const TODAY = "2026-12-18"
const MONTH_START = "2026-12-01"

const CNY_FIXTURES: Record<string, unknown> = {
  "/auth/info": { methods: ["oidc"], password: true, oidc: true, session_keys: false },
  "/portal/api/me": {
    principal: { user: "alice", name: "Alice Chen", admin: true },
    can_administer: true,
    public_url: "https://tollarch.example.test",
    currency: { display: "CNY", rates: { CNY: 0.125 } },
    capabilities: [
      {
        id: "model:managed/qwen-plus",
        kind: "model",
        name: "qwen-plus",
        entitled: true,
        available: true,
        client_protocols: ["openai-chat"],
      },
    ],
  },
  "/portal/api/me/limits": {
    limits: [
      {
        layer: "person",
        period: "monthly",
        currency: "CNY",
        limit: 300_000_000,
        spent: 8_960_000,
        held: 0,
        remaining: 291_040_000,
        resets_at: "2027-01-01T00:00:00Z",
      },
      {
        layer: "group_pool",
        label: "Engineering",
        group_name: "eng",
        period: "monthly",
        currency: "CNY",
        limit: 2_000_000_000,
        spent: 8_960_000,
        held: 0,
        remaining: 1_991_040_000,
        resets_at: "2027-01-01T00:00:00Z",
      },
    ],
  },
  "/portal/api/models": {
    show_providers: true,
    models: [
      {
        id: "qwen-plus",
        name: "Qwen Plus",
        availability: "ready",
        context: 131072,
        max_output: 8192,
        client_protocols: ["openai-chat"],
        price: { currency: "CNY", input: 2, output: 8 },
      },
    ],
  },
  "/portal/api/slots": { slots: [] },
  "/portal/api/sessions/live?limit=50&offset=0": { sessions: [], total: 0 },
  "/portal/api/usage/daily": {
    daily: [
      {
        day: TODAY,
        calls: 2,
        errors: 0,
        cost: { USD: 0.84, CNY: 2 },
        by_capability: { "model:managed/qwen-plus": 0.84, "tool:wanx-img": 0.25 },
        pending_cost_rows: 0,
      },
    ],
    by_capability: [
      { capability: "model:managed/qwen-plus", calls: 1, cost: { USD: 0.84 }, pending_cost_rows: 0 },
      { capability: "tool:wanx-img", calls: 1, cost: { CNY: 2 }, pending_cost_rows: 0 },
    ],
  },
  "/portal/api/usage?n=5": {
    recent: [
      {
        request_id: "req-1",
        time: `${TODAY}T10:00:00Z`,
        capability: "model:managed/qwen-plus",
        requested_model: "qwen-plus",
        status: "ok",
        client: "codex",
        latency_ms: 420,
        cost: { USD: 0.84 },
      },
      {
        request_id: "req-2",
        time: `${TODAY}T10:05:00Z`,
        capability: "tool:wanx-img",
        status: "ok",
        client: "codex",
        latency_ms: 810,
        cost: { CNY: 2 },
      },
    ],
  },
  "/portal/api/usage?n=50": { recent: [] },
  "/portal/api/keys": {
    keys: [
      {
        id: "k-cny",
        name: "ci-deploy-bot",
        prefix: "pk-live-cny123",
        created: `${TODAY}T08:00:00Z`,
        sub_budget_micros: 300_000_000,
        sub_budget_currency: "CNY",
        month: { calls: 2, cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 },
      },
    ],
  },
  "/connect/bin/manifest.json": { version: "0.1.0", builds: [] },
  "/admin/api/overview/status": {
    channels: [],
    channel_status: {},
    preset_credentials: {},
    accounts: [{ id: "qwen-cn", name: "Qwen CN", deployments: [] }],
    people: [{ user: "carol", name: "Carol", groups: ["eng"], monthly_budget: { CNY: 300 } }],
    groups: [{ name: "eng", budget: { CNY: 300 } }],
    pending_requests: 0,
    drifted_count: 0,
  },
  [`/admin/api/overview?from=${MONTH_START}&to=${TODAY}`]: {
    from: MONTH_START,
    to: TODAY,
    bucket: "day",
    calls: 2,
    errors: 0,
    error_rate: 0,
    cost: { USD: 0.84, CNY: 2 },
    pending_cost_rows: 0,
    active_people: 2,
    daily: [
      {
        day: TODAY,
        calls: 2,
        errors: 0,
        cost: { USD: 0.84, CNY: 2 },
        by_capability: { "model:managed/qwen-plus": 0.84, "tool:wanx-img": 0.25 },
        pending_cost_rows: 0,
      },
    ],
    by_group: [{ group: "eng", people: 1, calls: 2, cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 }],
    by_capability: [
      { capability: "model:managed/qwen-plus", calls: 1, cost: { USD: 0.84 }, pending_cost_rows: 0 },
      { capability: "tool:wanx-img", calls: 1, cost: { CNY: 2 }, pending_cost_rows: 0 },
    ],
    by_person: [{ user: "carol", name: "Carol Lin", calls: 2, cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 }],
    pending_requests: 0,
    held_tools: 0,
    service_accounts_needing_owner: [],
    budget: {
      month: MONTH_START.slice(0, 7),
      members: [{ user: "carol", spent: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 }],
      near_budget: [{ user: "carol", name: "Carol Lin", currency: "CNY", spent: 255, limit: 300 }],
    },
  },
  "/admin/api/overview": {
    by_group: [{ group: "eng", people: 1, calls: 2, cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 }],
    service_accounts_needing_owner: [],
    budget: {
      near_budget: [{ user: "carol", name: "Carol Lin", currency: "CNY", spent: 255, limit: 300 }],
    },
  },
  [`/admin/api/stats/flows?from=${MONTH_START}&to=${TODAY}`]: {
    from: `${MONTH_START}T00:00:00Z`,
    to: `${TODAY}T23:59:59Z`,
    flows: [
      {
        group: "eng",
        user: "carol",
        client: "codex",
        model: "qwen-plus",
        connection: "qwen-cn",
        outcome: "ok",
        calls: 2,
        usd: 1.09,
      },
    ],
    failovers: [],
    accounts: [{ id: "qwen-cn", name: "Qwen CN" }],
    probes: 0,
    alerts: [],
    served_by: [{ id: "qwen-cn", name: "Qwen CN", calls: 2 }],
  },
  "/admin/api/requests?status=pending": { requests: [] },
  "/admin/api/drift": { drifted: {} },
  "/admin/api/service-accounts": { service_accounts: [] },
  "/admin/api/people": {
    people: [
      {
        user: "carol",
        name: "Carol Lin",
        email: "carol@acme.dev",
        source: "oidc",
        groups: ["eng"],
        calls: 2,
        spent: { USD: 0.84, CNY: 2 },
        monthly_budget: { CNY: 300 },
        pending_cost_rows: 0,
        limits: [{ layer: "group", label: "eng", period: "monthly", currency: "CNY", limit: 300_000_000, spent: 6_000_000, held: 2_000_000, used_percent: 2, state: "ok", unpriced_requests: 0 }],
        limit_state: "ok",
      },
      {
        user: " idle",
        name: "Idle Member",
        email: "idle@acme.dev",
        source: "oidc",
        groups: ["eng"],
        calls: 0,
        spent: {},
        pending_cost_rows: 0,
      },
    ],
  },
  "/admin/api/entitlements": {
    groups: [
      { name: "admins", admin: true, members: ["alice"], allow: ["*"] },
      { name: "eng", admin: false, members: ["carol"], allow: ["model:managed/qwen-plus"], budget: { CNY: 300 } },
    ],
    grants: [],
    default_groups: ["eng"],
  },
  "/admin/api/budget-pools": {
    pools: [
      {
        group_id: "eng",
        name: "Engineering",
        shared_pool_enabled: true,
        shared_pool_currency: "CNY",
        shared_pool_daily_micros: 0,
        shared_pool_weekly_micros: 0,
        shared_pool_monthly_micros: 2_000_000_000,
        spent_monthly_micros: 1_700_000_000,
        held_monthly_micros: 0,
        monthly_state: "near",
      },
    ],
  },
  "/admin/api/limits/groups/eng": {
    revision: 1,
    limits: [{ period: "monthly", currency: "CNY", amount: 300_000_000 }],
    paused: false,
  },
  "/admin/api/extensions": { revision: 0, installed: {}, bindings: {}, managed: [{ id: "local", name: "Local", kind: "model" }], catalog: { offers: [], rejected: 0, configured: false } },
  "/admin/api/connections": {
    connections: [
      {
        id: "qwen-cn",
        revision: 2,
        name: "Qwen CN",
        provider: "custom",
        base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1",
        credential_env: "TOLLARCH_CHANNEL_KEY_QWEN",
        has_secret: false,
        default_groups: ["eng"],
        weight: 1,
        rate_card: {
          currency: "CNY",
          input_microdollars_per_1m: 2_000_000,
          output_microdollars_per_1m: 8_000_000,
        },
        deployments: [
          {
            id: "qwen-plus-chat",
            revision: 2,
            name: "Qwen Plus",
            protocol: "openai-chat",
            public_model: "qwen-plus",
            upstream_model: "qwen-plus",
            priority: 10,
            enabled: true,
          },
        ],
        sync_state: { upstream: [] },
      },
    ],
  },
  "/admin/api/stats/upstreams": {
    upstreams: [
      {
        upstream_id: "qwen-cn",
        requests: 2,
        success_rate: 1,
        cost: { USD: 0.84, CNY: 2 },
        pending_cost_rows: 0,
      },
    ],
  },
  "/admin/api/stats/model?model=qwen-plus&period=7d": {
    from: "2026-12-01T00:00:00Z", to: "2026-12-08T00:00:00Z",
    requests: 25, successful: 25, failed: 0, canceled: 0, rejected: 0, unsent: 0, running: 0, failovers: 0, cache_input_reports: 0, median_cost_microdollars: 125_000,
    cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0, members: [], causes: [], accounts: [], rows: [], failed_rows: [],
    buckets: [{ time: "2026-12-07T00:00:00Z", end: "2026-12-08T00:00:00Z",
      calls: 25, failed: 0, cost: { USD: 0.84, CNY: 2 }, pending_cost_rows: 0 }],
  },
  "/admin/api/channels": {
    channels: [
      {
        id: "qwen-plus-chat",
        revision: 2,
        name: "Qwen Plus",
        protocol: "openai-chat",
        base_url: "https://dashscope.aliyuncs.com/compatible-mode/v1",
        public_model: "qwen-plus",
        upstream_model: "qwen-plus",
        priority: 10,
        enabled: true,
      },
    ],
    channel_status: {
      "qwen-plus-chat": { state: "ready", connection_id: "qwen-cn", provider_id: "custom" },
    },
    model_summaries: {
      "qwen-plus": {
        public_model: "qwen-plus",
        status: "ready",
        providers: ["custom"],
        member_groups: ["eng"],
        requests_30d: 25,
        mixed_upstreams: false,
        ready_route_count: 1,
        route_count: 1,
        all_members: false,
        price: { currency: "CNY", source: "rate_card", input: 2, output: 8 },
        capabilities_known: false,
        success_rate_30d: 1,
        failovers_30d: 0,
        cost_30d: { USD: 0.84, CNY: 2 },
        pending_cost_rows_30d: 0,
        sample_count_30d: 25,
        median_cost_microdollars_30d: 125_000,
      },
    },
    model_clients: {
      "qwen-plus": { model: "qwen-plus", protocols: ["openai-chat"], claude_code: false },
    },
    route_stats: {
      "qwen-plus-chat": {
        requests: 25,
        price: { currency: "CNY", source: "rate_card", input: 2, output: 8 },
      },
    },
    presets: [],
    protocols: [{ id: "openai-chat", name: "Chat Completions" }],
    groups: [{ name: "eng", admin: false, member_count: 1 }],
    proxy_profiles: ["system", "direct"],
    stats_30d: {
      available: true,
      requests: 25,
      success_rate: 1,
      failovers: 0,
      cost: { USD: 0.84, CNY: 2 },
      pending_cost_rows: 0,
    },
  },
  "/admin/api/slots": { slots: [] },
  "/admin/api/settings/member-visibility": { show_providers: true },
  "/admin/api/settings/proxies": { proxies: [] },
  "/admin/api/settings/guardrails": { revision: 1, mode: "off", categories: [] },
  "/admin/api/settings/diagnostics/targets": { targets: [] },
  "/admin/api/limits/settings": {
    revision: 2,
    settings: { timezone: "UTC", display_currency: "CNY", exchange_rates: { CNY: 0.125 } },
  },
  "/admin/api/config-audit?limit=50&offset=0": { events: [], total: 0 },
}

// Strip <script>, <style>, and <option> choice tags before scanning visible text for USD or $ amounts.
function visibleCopy(html: string): string {
  return html
    .replace(/<option\b[^>]*>[\s\S]*?<\/option>/gi, " ")
    .replace(/<[^>]+>/g, " ")
    .replace(/\s+/g, " ")
    .trim()
}

function assertNoUSDLeak(html: string, context: string, allowExchangeRateLabel = false) {
  const copy = visibleCopy(html)
  // No dollar-formatted currency figure ($0.00, $50, < $0.01, etc.) may appear when CNY is display currency
  // and all configured prices/limits are in CNY.
  expect(copy, `${context} leaked a $ amount: ${copy}`).not.toMatch(/\$[\d.,]/)
  if (!allowExchangeRateLabel) {
    expect(copy, `${context} leaked USD text: ${copy}`).not.toMatch(/\bUSD\b/)
  }
}

describe("full-portal CNY display currency acceptance", () => {
  it("walks every admin and member page in PAGES with CNY display currency and emits zero USD amounts or USD-default inputs", () => {
    vi.useFakeTimers({ now: new Date(`${TODAY}T12:00:00Z`), toFake: ["Date"] })
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })

    vi.spyOn(portal, "usePortal").mockImplementation((path: string | null) => {
      if (!path) return { data: undefined, error: null, loading: false, refreshing: false, reload: vi.fn() }
      const value = CNY_FIXTURES[path.replace(/&day_start=[^&]*/g, "")] ?? (path === "/admin/api/channels?model_metrics=1" ? CNY_FIXTURES["/admin/api/channels"] : undefined)
      return { data: value as never, error: null, loading: value === undefined, refreshing: false, reload: vi.fn() }
    })

    const pageEntries: readonly [PageId, string, ComponentType<PageProps>, string][] = [
      ["connect", "/connect", ConnectPage as unknown as ComponentType<PageProps>, ""],
      ["member-tools", "/keys", KeysPage as unknown as ComponentType<PageProps>, ""],
      ["member-connect", "/connect/tools", ToolsPage as unknown as ComponentType<PageProps>, ""],
      ["cli", "/cli", CliPage as unknown as ComponentType<PageProps>, ""],
      ["usage", "/usage", UsagePage as unknown as ComponentType<PageProps>, ""],
      ["member-api", "/api-reference", ReferencePage as unknown as ComponentType<PageProps>, ""],
      ["account", "/account", AccountPage as unknown as ComponentType<PageProps>, ""],
      ["home", `/overview?from=${MONTH_START}&to=${TODAY}`, OverviewPage as unknown as ComponentType<PageProps>, ""],
      ["inbox", "/inbox", InboxPage as unknown as ComponentType<PageProps>, ""],
      ["vendors", "/vendors", VendorsPage as unknown as ComponentType<PageProps>, ""],
      ["models", "/models", ModelsPage as unknown as ComponentType<PageProps>, ""],
      ["people", "/people", PeoplePage as unknown as ComponentType<PageProps>, ""],
      ["status", "/status", StatusPage as unknown as ComponentType<PageProps>, ""],
      ["traces", "/traces", TracesPage as unknown as ComponentType<PageProps>, ""],
      ["plugins", "/plugins", PluginsPage as unknown as ComponentType<PageProps>, ""],
      ["settings", "/settings", SettingsPage as unknown as ComponentType<PageProps>, ""],
      ["changes", "/changes", ChangesPage as unknown as ComponentType<PageProps>, ""],
    ]

    // Guarantee every single admin and member page registered in routes.ts is covered.
    expect(pageEntries.map(([id]) => id)).toEqual(PAGES.map((p) => p.id))

    const rendered = new Map<PageId, string>()
    for (const [id, url, Component, hash] of pageEntries) {
      const loc = new URL("https://portal.invalid" + url)
      vi.stubGlobal("window", {
        location: loc,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        setInterval: vi.fn(() => 0),
        clearInterval: vi.fn(),
        setTimeout: vi.fn(() => 0),
        clearTimeout: vi.fn(),
        matchMedia: () => ({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }),
      })
      const html = renderToStaticMarkup(h(I18nProvider, null, h(Component, { hash, title: id })))
      rendered.set(id, html)
      // /settings intentionally displays "1 USD in CNY" in the exchange-rate configuration form,
      // but must still never show any $-formatted monetary figure.
      assertNoUSDLeak(html, `page ${id} (${url})`, id === "settings")
    }

    // Spot-check converted CNY figures, headings, and native CNY limits across pages:
    // 0.84 USD @ 0.125 = 6.72 CNY + 2.00 CNY tool spend = 8.72 CNY total!
    expect(rendered.get("connect")).toContain("8.72 CNY")
    expect(rendered.get("connect")).toContain("300.00 CNY")
    expect(rendered.get("connect")).toContain("2,000.00 CNY")

    expect(rendered.get("member-tools")).toContain("Total cap 300.00 CNY")
    expect(rendered.get("member-tools")).toContain("8.72 CNY")

    expect(rendered.get("home")).toContain("Daily spend · CNY")
    expect(rendered.get("home")).toContain("8.72 CNY")
    expect(rendered.get("home")).toContain("8.72 CNY / 300.00 CNY")
    expect(rendered.get("home")).not.toContain("Some requests were priced in another currency")

    expect(rendered.get("inbox")).toContain("1,700.00 CNY / 2,000.00 CNY")
    expect(rendered.get("inbox")).toContain("255.00 CNY")
    expect(rendered.get("inbox")).toContain("300.00 CNY")

    expect(rendered.get("vendors")).toContain("8.72 CNY")

    expect(rendered.get("models")).toContain("8.72 CNY")
    // Wide lists put the unit in the heading. Stacked rows keep it beside the price.
    const modelList = visibleCopy(rendered.get("models") ?? "")
    expect(modelList).toContain("Input / output CNY per million tokens")
    expect(modelList).toContain("2.00 / 8.00 CNY per million tokens")
    expect(medianAmount(0.125)).toBe("1.00 CNY")

    // The model page lists its providers with their own prices.
    vi.stubGlobal("window", {
      location: new URL("https://portal.invalid/models/qwen-plus"),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    })
    const modelHtml = renderToStaticMarkup(h(I18nProvider, null, h(ModelsPage, { hash: "", title: "models" })))
    assertNoUSDLeak(modelHtml, "page models/qwen-plus")
    expect(modelHtml).toContain("Input 2.00 · output 8.00 CNY per million tokens")
    expect(modelHtml).toContain("8.72 CNY")
    expect(modelHtml).toContain("Median 1.00 CNY per request")

    expect(rendered.get("people")).toContain("8.00 / 300.00 CNY")
    expect(rendered.get("people")).toContain("0.00 CNY")

    // Also verify /people?groups tab renders shared group pool meters in CNY with zero $ leaks.
    vi.stubGlobal("window", {
      location: new URL("https://portal.invalid/people?groups"),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    })
    const peopleGroupsHtml = renderToStaticMarkup(
      h(I18nProvider, null, h(PeoplePage, { hash: "#people?groups", title: "people" })),
    )
    assertNoUSDLeak(peopleGroupsHtml, "page people?groups")
    expect(peopleGroupsHtml).toContain("1,700.00 / 2,000.00 CNY")
  })

  it("shows a provider's saved models in CNY, for a catalog price and a custom price", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    const route = (id: string, extra: Partial<Route> = {}): Route => ({ id, name: id, enabled: true, priority: 1, revision: 1,
      protocol: "openai-chat", public_model: id, upstream_model: id, ...extra })
    const account = {
      id: "lab", name: "Lab", provider: "lab", base_url: "https://lab.invalid/v1", has_secret: true, revision: 1,
      deployments: [route("listed"), route("custom", { rate_card: { currency: "USD", input_microdollars_per_1m: 53_945, output_microdollars_per_1m: 2_000_000 } }),
        route("euro", { rate_card: { currency: "EUR", input_microdollars_per_1m: 1_000_000, output_microdollars_per_1m: 2_000_000 } })],
    } as unknown as Account
    const directory = {
      presets: [], protocols: [], groups: [], proxy_profiles: [], channel_status: {},
      route_stats: { listed: { price: { currency: "USD", input: 1.599696, output: 4.799079 } } },
    } as unknown as Directory
    const html = renderToStaticMarkup(h(I18nProvider, null, h(AccountDetail, {
      account, directory, edit: vi.fn(), refresh: vi.fn(), complete: vi.fn(), changed: vi.fn(), saved: vi.fn(),
    })))
    assertNoUSDLeak(html, "saved model rows")
    expect(html).toContain("12.80 / 38.39 CNY")
    expect(html).toContain("0.432 / 16.00 CNY")
    expect(html).toContain("1.00 / 2.00 EUR")
  })

  it("renders CNY headings, presets, and default currency inputs across usage Trend, people limit drawers, CreateKeyDialog, and vendor DefaultRateFields", () => {
    setDisplayCurrency({ display: "CNY", rates: { CNY: 0.125 } })
    vi.spyOn(portal, "usePortal").mockImplementation((path: string | null) => {
      if (path === "/admin/api/limits/members/new-member") {
        return { data: { revision: 0, limits: [], paused: false } as never, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      if (path === "/admin/api/limits/groups/new-group") {
        return { data: { revision: 0, limits: [], paused: false } as never, error: null, loading: false, refreshing: false, reload: vi.fn() }
      }
      const value = path ? CNY_FIXTURES[path] : undefined
      return { data: value as never, error: null, loading: false, refreshing: false, reload: vi.fn() }
    })

    // 1. Usage Trend chart heading & peak in CNY (including converted model + tool spend)
    const trendHtml = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(Trend, {
          buckets: [
            {
              label: TODAY,
              calls: 2,
              cost: { USD: 0.84, CNY: 2 },
              pending_cost_rows: 0,
              tokens: 1500,
              models: new Map([
                ["qwen-plus", 6.72],
                ["wanx-img", 2],
              ]),
            },
          ],
        }),
      ),
    )
    assertNoUSDLeak(trendHtml, "Usage Trend")
    expect(trendHtml).toContain("Trend · CNY")
    expect(trendHtml).toContain("Cost · CNY · Peak 8.72 CNY")

    // 2. Group Limits drawer on a group with no prior limits defaults to CNY with CNY quick-pick presets
    const groupLimitsHtml = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(Limits, {
          path: "/admin/api/limits/groups/new-group",
          group: { name: "new-group", admin: false, members: ["carol"], allow: [] },
        }),
      ),
    )
    assertNoUSDLeak(groupLimitsHtml, "People Group Limits drawer")
    expect(groupLimitsHtml).toContain("Monthly · CNY")
    expect(groupLimitsHtml).toContain("400 CNY/mo")
    expect(groupLimitsHtml).toContain("1,200 CNY/mo")
    expect(groupLimitsHtml).toContain("3,200 CNY/mo")

    // 3. SharedPoolLimits drawer on a group with no saved pool defaults to CNY with CNY quick-pick presets
    const poolDrawerHtml = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(SharedPoolLimits, {
          group: { name: "new-group", admin: false, members: ["carol"], allow: [] },
          displayName: "New Group",
          updated: () => {},
        }),
      ),
    )
    assertNoUSDLeak(poolDrawerHtml, "People SharedPoolLimits drawer")
    expect(poolDrawerHtml).toContain("Monthly · CNY")
    expect(poolDrawerHtml).toContain("400 CNY/mo")
    // One currency for the whole console: the pool has no currency picker of its own.
    expect(poolDrawerHtml).not.toContain("pool-currency-select")

    // 4. Personal key CreateKeyDialog labels spending limit in CNY
    const keyDialogHtml = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(CreateKeyDialog, {
          open: true,
          suggestedName: "laptop-2026-12-18",
          pending: false,
          error: null,
          user: "bob",
          returnFocus: { current: null },
          onClose: () => {},
          onCreate: () => {},
        }),
      ),
    )
    assertNoUSDLeak(keyDialogHtml, "Keys CreateKeyDialog")

    // 5. Custom provider DefaultRateFields on /vendors/new enters prices in CNY, with no picker
    const vendorOptionsHtml = renderToStaticMarkup(
      h(
        I18nProvider,
        null,
        h(AccountOptions, {
          directory: {
            presets: [],
            protocols: [{ id: "openai-chat", name: "Chat Completions" }],
            groups: [],
            proxy_profiles: ["direct"],
            channel_status: {},
          },
          entitlements: { groups: [], default_groups: [] },
          base: "https://custom.example/v1",
          address: () => {},
          proxy: "direct",
          setProxy: () => {},
          protocol: "openai-chat",
          setProtocol: () => {},
          setUploading: () => {},
          env: "",
          setEnv: () => {},
          name: "Custom CN",
          setName: () => {},
          moreOpen: true,
        }),
      ),
    )
    assertNoUSDLeak(vendorOptionsHtml, "Vendors DefaultRateFields")
    expect(vendorOptionsHtml).toMatch(/<input type="hidden" name="rate_currency" value="CNY"\/>/)
    expect(vendorOptionsHtml).not.toContain("<select name=\"rate_currency\"")
    expect(vendorOptionsHtml).toContain("Input · CNY")
  })
})
