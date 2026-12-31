import { describe, expect, it } from "vitest"
import { providerPrices } from "./validation"
import {
  amount, artwork, catalog, groupDisplayName, isStandardRoute, matches, median, missingMedian, selectableGroups, spend,
  validDirectory, type Directory,
} from "./data"

describe("administrative model list", () => {
  const route = {
    public_model: "team", upstream_model: "x/one", priority: 10, revision: 1,
    enabled: true, base_url: "https://example.invalid", protocol: "openai-chat",
  }
  const status = { state: "unknown", connection_id: "lab" }
  const d: Directory = {
    channels: [{ ...route, id: "a", name: "First" }, { ...route, id: "b", name: "Second", protocol: "anthropic" }],
    channel_status: { a: status, b: status },
    model_summaries: { team: {
      public_model: "team", status: "unknown", providers: ["sample"], member_groups: ["test"], requests_30d: 1,
      mixed_upstreams: false, ready_route_count: 0, route_count: 2, all_members: false, price: null,
      supplier_status: "failing", capabilities_known: false, success_rate_30d: null, failovers_30d: 1, cost_30d: {}, pending_cost_rows_30d: 1,
    } },
    model_clients: { team: { model: "team", protocols: null, claude_code: false } },
    route_stats: { a: { requests: 1, price: null }, b: { requests: 1, price: null } },
    protocols: [], groups: [],
    stats_30d: { available: true, requests: 1, success_rate: 1, failovers: 1, cost: {}, pending_cost_rows: 1 },
  }

  it("keeps the gateway's request count, group and state across protocol peers", () => {
    const [m] = catalog(d, [])
    expect(m.routes).toHaveLength(2)
    expect(m.owners).toBe(1)
    expect(m.s.requests_30d).toBe(1)
    expect(matches(m, "X/ONE", "failing", "test")).toBe(true)
    expect(matches(m, "sample", "working", "test")).toBe(false)
    expect(matches(m, "first", "", "admin")).toBe(false)
  })

  it("classifies standard catalog models versus custom renamed or mixed models", () => {
    expect(isStandardRoute({ public_model: "gpt-5", upstream_model: "gpt-5" })).toBe(true)
    expect(isStandardRoute({ public_model: "anthropic:claude-4", upstream_model: "anthropic/claude-4" })).toBe(true)
    expect(isStandardRoute({ public_model: "team-coder", upstream_model: "anthropic/claude-4" })).toBe(false)

    const summaryBase = d.model_summaries.team
    const snapshot: Directory = {
      ...d,
      channels: [
        { ...route, id: "s1", name: "Std1", public_model: "x:one", upstream_model: "x/one" },
        { ...route, id: "s2", name: "Std2", public_model: "gpt-5", upstream_model: "gpt-5" },
        { ...route, id: "s3", name: "StdDate", public_model: "claude-opus-4-5", upstream_model: "claude-opus-4-5-20251101" },
        { ...route, id: "s4p", name: "StdPri", public_model: "claude-sonnet-4-5", upstream_model: "claude-sonnet-4-5-20250929" },
        { ...route, id: "s4b", name: "StdBak", public_model: "claude-sonnet-4-5", upstream_model: "apac.anthropic.claude-sonnet-4-5-v1:0" },
        { ...route, id: "c1", name: "Alias1", public_model: "team", upstream_model: "x/one" },
        { ...route, id: "c2", name: "Alias2", public_model: "team", upstream_model: "x/one" },
        { ...route, id: "m1", name: "Mix1", public_model: "mixed", upstream_model: "mixed" },
      ],
      channel_status: { s1: status, s2: status, s3: status, s4p: status, s4b: status, c1: status, c2: status, m1: status },
      model_summaries: {
        "x:one": { ...summaryBase, public_model: "x:one", mixed_upstreams: false },
        "gpt-5": { ...summaryBase, public_model: "gpt-5", mixed_upstreams: false },
        "claude-opus-4-5": { ...summaryBase, public_model: "claude-opus-4-5", mixed_upstreams: false, different_models: false },
        "claude-sonnet-4-5": { ...summaryBase, public_model: "claude-sonnet-4-5", mixed_upstreams: true, different_models: false },
        team: { ...summaryBase, public_model: "team", mixed_upstreams: false },
        mixed: { ...summaryBase, public_model: "mixed", mixed_upstreams: true },
      },
      model_clients: {
        "x:one": { model: "x:one", protocols: null, claude_code: false },
        "gpt-5": { model: "gpt-5", protocols: null, claude_code: false },
        "claude-opus-4-5": { model: "claude-opus-4-5", protocols: null, claude_code: false },
        "claude-sonnet-4-5": { model: "claude-sonnet-4-5", protocols: null, claude_code: false },
        team: { model: "team", protocols: null, claude_code: false },
        mixed: { model: "mixed", protocols: null, claude_code: false },
      },
      route_stats: {
        s1: { requests: 0, price: null }, s2: { requests: 0, price: null },
        s3: { requests: 0, price: null }, s4p: { requests: 0, price: null }, s4b: { requests: 0, price: null },
        c1: { requests: 0, price: null }, c2: { requests: 0, price: null }, m1: { requests: 0, price: null },
      },
    }
    const items = catalog(snapshot, [])
    const byKey = new Map(items.map((item) => [item.key, item]))
    expect(byKey.get("x:one")?.kind).toBe("standard")
    expect(byKey.get("gpt-5")?.kind).toBe("standard")
    expect(byKey.get("claude-opus-4-5")?.kind).toBe("standard")
    expect(byKey.get("claude-sonnet-4-5")?.kind).toBe("standard")
    expect(byKey.get("team")?.kind).toBe("custom")
    expect(byKey.get("team")?.providerModels).toEqual(["x/one"])
    expect(byKey.get("mixed")?.kind).toBe("custom")

    expect(items.filter((m) => matches(m, "", "", "", "standard")).map((m) => m.key)).toEqual([
      "x:one", "gpt-5", "claude-opus-4-5", "claude-sonnet-4-5",
    ])
    expect(items.filter((m) => matches(m, "", "", "", "custom")).map((m) => m.key)).toEqual(["team", "mixed"])
  })

  it("compares enabled provider rates by value including cache discounts", () => {
    const price = { currency: "USD", source: "catalog", input: 1, output: 2 }
    const peer = { ...status, provider_id: "one" }
    const directory = {
      ...d, channel_status: { a: peer, b: { ...status, provider_id: "two" }, c: peer },
      route_stats: {
        a: { requests: 1, price }, b: { requests: 0, price: { ...price, source: "rate_card" } },
        c: { requests: 0, price: null },
      },
    }
    const routes = [{ ...d.channels[0], id: "c", enabled: false }, ...d.channels]
    expect(providerPrices(routes, directory)).toEqual([])
    const cooling = { ...directory, channel_status: {
      a: { ...peer, state: "ready" }, b: { ...directory.channel_status.b, state: "ready" }, c: { ...peer, state: "cooldown" },
    }, route_stats: { ...directory.route_stats,
      c: { requests: 0, price: { ...price, input: 6 } },
      b: { requests: 0, price: { ...price, input: 6 } },
    } }
    const active = [{ ...routes[0], enabled: true }, ...d.channels]
    expect(providerPrices(active, cooling).map(o => o.price?.input)).toEqual([1, 6])
    const discount = { ...directory.route_stats.b, price: { ...price, cache_read: 0 } }
    const offers = providerPrices(routes, { ...directory, route_stats: { ...directory.route_stats, b: discount } })
    expect(offers.map((offer) => offer.name)).toEqual(["one", "two"])
    expect(offers[0].price).toEqual(price)
  })

  it("keeps zero, pending-only and unrelated currencies distinct", () => {
    expect(amount(0, "USD")).toBe("$0.00")
    expect(amount(0.000002, "USD", true)).toBe("$0.000002")
    expect(amount(0.000002, "USD")).toBe("< $0.01")
    expect(amount(2)).toBe("—")
    expect(amount(null, "USD")).toBe("—")
    expect(spend({})).toBe("—")
    expect(spend({ USD: 1, EUR: 2 })).toBe("$1.00 + 2.00 EUR")
  })

  it("distinguishes unreadable metrics from a small sample", () => {
    expect(missingMedian({})).toBe("models.unknown")
    expect(missingMedian({ sample_count_30d: 0 })).toBe("models.collecting")
    expect(missingMedian({ sample_count_30d: 19 })).toBe("models.collecting")
    expect(missingMedian({ sample_count_30d: 20 })).toBe("models.unknown")
    expect(artwork({ public_model: "mixtral-8x7b" })).toBe("/model-icons/mistral.svg")
  })

  it("requires twenty settled samples and a measured median", () => {
    expect(median({ sample_count_30d: 19, median_cost_microdollars_30d: 12 })).toBeNull()
    expect(median({ sample_count_30d: 20 })).toBeNull()
    expect(median({ sample_count_30d: 20, median_cost_microdollars_30d: 0 })).toBe(0)
    expect(median({ sample_count_30d: 30, median_cost_microdollars_30d: 13330 })).toBe(.01333)
  })

  it("rejects malformed snapshots, invalid expiry times and unsafe artwork", () => {
    expect(validDirectory(d)).toBe(true)
    expect(validDirectory({ ...d, model_clients: {} })).toBe(false)
    expect(artwork({ public_model: "https://attacker.invalid" })).toBeUndefined()
    expect(artwork({ public_model: "alpha", family: "Claude" })).toBe("/model-icons/claude.svg")
  })

  it("offers the default group before it has members and keeps admin groups optional", () => {
    const groups = [
      { name: "selfhost", admin: false, member_count: 0 },
      { name: "newteam", admin: false, member_count: 0 },
      { name: "admins", admin: true, member_count: 2 },
    ]
    expect(selectableGroups(groups).map((g) => g.name)).toEqual(["selfhost", "newteam"])
    expect(selectableGroups(groups, { includeAdmins: true }).map((g) => g.name)).toEqual(["selfhost", "newteam", "admins"])
  })

  it("names the default group in the reader's language unless a saved name exists", () => {
    expect(groupDisplayName("selfhost", "Admins", "Default group")).toBe("Default group")
    expect(groupDisplayName("selfhost", "管理员", "默认分组")).toBe("默认分组")
    expect(groupDisplayName("selfhost", "Admins", "Default group", new Map([["selfhost", "Studio"]]))).toBe("Studio")
    expect(groupDisplayName("eng_team", "Admins", "Default group")).toBe("Eng Team")
  })
})
