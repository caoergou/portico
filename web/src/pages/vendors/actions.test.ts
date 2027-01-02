import { afterEach, describe, expect, it, vi } from "vitest"
import { PortalError } from "@/lib/portal"
import { BlockedAddress, RateLimited, publish, retestModels, retryRoute, save, saveEnabled, savePrice, setPaused, sync, testExplicit } from "./actions"
import { unresolvedGrants, confirmGrants, reviewGrants } from "./grants"
import { type Account } from "./contract"

const draft = {
  name: "West", provider: "lab", base_url: "https://lab.invalid/v1", proxy: "office", credential_env: "",
  auto_sync: true, default_groups: ["Readers"], icon: "", weight: 1,
}
const account: Account = { ...draft, id: "west", revision: 4, deployments: [] }

function fake(handler: (path: string, body: Record<string, unknown>) => unknown) {
  vi.stubGlobal("window", { location: { origin: "https://gateway.invalid" } })
  const fetch = vi.fn(async (url, init) => {
    const result = handler(new URL(url).pathname, init.body ? JSON.parse(init.body) : undefined)
    return Response.json(result, { status: typeof result === "number" ? result : 200, headers: { "X-Tollarch-Request-Id": "trace-id" } })
  })
  vi.stubGlobal("fetch", fetch)
  return fetch
}

afterEach(() => vi.unstubAllGlobals())

describe("provider actions", () => {
  it("stages an empty account then publishes against its own revision and inherits default grants", async () => {
    const network = fake((path, body) => {
      if (path.endsWith("/connections")) return { ...body, revision: 1 }
      return {
        connection: { ...account, id: path.split("/")[4], revision: 3 },
        results: ["slow", "fast"].map((name, i) => ({
          upstream_model: name, groups_status: i ? "applied" : "skipped",
          deployments: [{ protocol: "anthropic", status: i ? "enabled" : "probe_failed", request_id: "probe-" + i }],
        })),
      }
    })
    const saved = await save(undefined, draft, "test-value")
    const report = await publish(saved, ["slow", "fast"])
    expect(network).toHaveBeenCalledTimes(2)
    expect(JSON.parse(network.mock.calls[0][1].body)).toMatchObject({ deployments: [], default_groups: ["Readers"], revision: 0 })
    expect(JSON.parse(network.mock.calls[1][1].body)).toEqual({ revision: 1, models: ["slow", "fast"], groups: "inherit", probe: true })
    expect(report.results.map(r => r.deployments[0].status)).toEqual(["probe_failed", "enabled"])
  })

  it("sets cache-preserving prices on staged routes before probing, without altering other models", async () => {
    const price = { currency: "USD", input_microdollars_per_1m: 5, output_microdollars_per_1m: 7, cache_read_microdollars_per_1m: 0 }
    const deployment = { id: "one", upstream_model: "first", public_model: "first", enabled: false, revision: 1 }
    const staged = new Set<string>()
    const network = fake((path, body) => {
      if (!path.endsWith("/publish")) return { ...body, revision: 6 }
      const probe = body.probe === true
      return { connection: { ...account, revision: probe ? 7 : 5, deployments: [{ ...deployment, enabled: probe }] },
        results: (body.models as string[]).map(name => {
          const existed = staged.has(name)
          if (!probe) staged.add(name)
          return { upstream_model: name, public_model: name, groups_status: "unchanged",
            deployments: [{ status: probe ? (existed ? "reenabled" : "enabled") : "staged" }] }
        }) }
    })
    const result = await publish(account, ["first", "second"], new Map([["first", price]]))
    expect(network.mock.calls.map(c => c[1].method)).toEqual(["POST", "PUT", "POST"])
    expect(JSON.parse(network.mock.calls[0][1].body)).toMatchObject({ revision: 4, models: ["first"], probe: false })
    expect(JSON.parse(network.mock.calls[1][1].body)).toMatchObject({ revision: 5, deployments: [{ ...deployment, rate_card: price }] })
    expect(JSON.parse(network.mock.calls[2][1].body)).toMatchObject({ revision: 6, models: ["first", "second"], probe: true })
    // The route staged for its price is enabled for the first time in this save.
    expect(result.results.map(r => [r.upstream_model, r.deployments[0].status])).toEqual([["first", "enabled"], ["second", "enabled"]])
    expect(result.results.map(r => r.groups_status)).toEqual(["review", "unchanged"])
  })

  it("keeps a saved disabled route reported as re-enabled beside a priced new one", async () => {
    const price = { currency: "USD", input_microdollars_per_1m: 5, output_microdollars_per_1m: 7 }
    const saved = { id: "saved", name: "saved", public_model: "saved", upstream_model: "saved", protocol: "openai-chat", priority: 0, revision: 3, enabled: false }
    const owner = { ...account, deployments: [saved] }
    const staged = new Set<string>()
    const network = fake((path, body) => {
      if (!path.endsWith("/publish")) return { ...body, revision: 9 }
      const probe = body.probe === true
      return { connection: { ...owner, revision: probe ? 10 : 5, deployments: [...owner.deployments,
          { id: "fresh", name: "fresh", public_model: "fresh", upstream_model: "fresh", protocol: "openai-chat", priority: 0, revision: probe ? 2 : 1, enabled: probe }] },
        results: (body.models as string[]).map(name => {
          const existed = staged.has(name) || name === "saved"
          if (!probe) staged.add(name)
          return { upstream_model: name, public_model: name, groups_status: "unchanged",
            deployments: [{ protocol: "openai-chat", status: probe ? (existed ? "reenabled" : "enabled") : "staged" }] }
        }) }
    })
    const result = await publish(owner, ["fresh", "saved"], new Map([["fresh", price]]))
    expect(result.results.map(r => [r.upstream_model, r.deployments[0].status, r.groups_status])).toEqual([
      ["fresh", "enabled", "review"],
      ["saved", "reenabled", "unchanged"],
    ])
    expect(network).toHaveBeenCalledTimes(3)
  })

  it("exposes only a blocked-address classification and request ID, allowing an explicit sync retry", async () => {
    vi.stubGlobal("window", { location: { origin: "https://gateway.invalid" } })
    const network = vi.fn()
      .mockResolvedValueOnce(Response.json({ error: { type: "egress_address_blocked", message: "hidden provider response" } },
        { status: 502, headers: { "X-Tollarch-Request-Id": "blocked-id" } }))
      .mockResolvedValueOnce(Response.json({ sync_state: { upstream: [] }, diff: { truncated: false } }))
    vi.stubGlobal("fetch", network)
    const error = await sync(account).catch(err => err)
    expect(error).toBeInstanceOf(BlockedAddress)
    expect(error.requestId).toBe("blocked-id")
    expect(JSON.stringify(error)).not.toContain("hidden provider")
    expect(network).toHaveBeenCalledTimes(1)
    await expect(sync(account)).resolves.toHaveProperty("sync_state")
  })

  it("clears a custom price explicitly instead of sending an empty one", async () => {
    const network = fake((_path, body) => ({ ...body, revision: Number(body.revision) + 1 }))
    const route = { id: "a", name: "a", public_model: "Alpha", upstream_model: "a", priority: 0, revision: 6, enabled: true,
      protocol: "anthropic", rate_card: { currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 2 } }
    const owner = { ...account, deployments: [route] }
    await savePrice(owner, route).catch(() => undefined)
    const [sent] = JSON.parse(network.mock.calls[0][1].body).deployments
    expect(sent).toMatchObject({ id: "a", clear_rate_card: true })
    expect(sent).not.toHaveProperty("rate_card")
  })

  it("names a provider rate limit without exposing the response", async () => {
    vi.stubGlobal("window", { location: { origin: "https://gateway.invalid" } })
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(Response.json(
      { error: { type: "provider_rate_limited", message: "hidden provider response" } },
      { status: 502, headers: { "X-Tollarch-Request-Id": "limited-id" } })))
    const error = await sync(account).catch(err => err)
    expect(error).toBeInstanceOf(RateLimited)
    expect(error.requestId).toBe("limited-id")
    expect(JSON.stringify(error)).not.toContain("hidden provider")
  })

  it("keeps a console address refusal distinct from a failed save or provider probe", async () => {
    vi.stubGlobal("window", { location: { origin: "https://old.invalid" } })
    const error = { code: "origin_mismatch", type: "origin_mismatch", expected_origin: "https://new.invalid" }
    const network = vi.fn(async () => Response.json({ error }, { status: 403, headers: { "X-Tollarch-Request-Id": "req-origin" } }))
    vi.stubGlobal("fetch", network)
    const problem = { code: error.code, requestId: "req-origin", detail: { expectedOrigin: error.expected_origin } }
    const route = { id: "a", name: "a", public_model: "Alpha", upstream_model: "a", priority: 0, revision: 6, enabled: false, protocol: "anthropic" }
    await expect(save(account, draft, "")).rejects.toMatchObject(problem)
    await expect(retryRoute({ ...account, deployments: [route] }, route)).rejects.toMatchObject(problem)
    expect(network).toHaveBeenCalledTimes(2)
  })

  it("never retries conflicts, malformed partial results or failed syncs", async () => {
    const network = fake((path) => path.endsWith("sync") ? 502 : path.endsWith("publish") ? { connection: account, results: [] } : 409)
    await expect(save(account, draft, "")).rejects.toMatchObject({ status: 409, requestId: "trace-id" })
    await expect(publish(account, ["model"])).rejects.toBeInstanceOf(PortalError)
    await expect(sync(account)).rejects.toMatchObject({ requestId: "trace-id" })
    expect(network).toHaveBeenCalledTimes(3)
    expect(JSON.parse(network.mock.calls[2][1].body)).toEqual({})
    expect(() => publish(account, Array.from({ length: 201 }, (_, i) => String(i)))).toThrow()
  })

  it("undoes only this account pause, using the updated revision and preserving all grants", async () => {
    const network = fake((_path, body) => ({ ...body, revision: Number(body.revision) + 1 }))
    const routes = ["a", "b"].map(id => ({ id, name: id, public_model: "Alpha", upstream_model: id, priority: 3,
      revision: 6, enabled: id === "a", protocol: "anthropic" }))
    const paused = await setPaused({ ...account, deployments: routes })
    expect(paused.updated.deployments.every(d => !d.enabled)).toBe(true)
    expect(paused.prior).toEqual(["a"])
    const restored = await setPaused(paused.updated, paused.prior)
    expect(restored.updated.deployments).toEqual(routes)
    expect(JSON.parse(network.mock.calls[1][1].body)).toMatchObject({ revision: 5, default_groups: draft.default_groups })
  })

  it("retries the selected saved protocol alone and never enables on failed probes", async () => {
    const network = fake((path, body) => {
      if (path.endsWith("/probe")) return path.endsWith("a/probe") ? { channel_id: "a", request_id: "id", revision: 6 } : 502
      return { ...body, revision: Number(body.revision) + 1 }
    })
    const routes = ["a", "b"].map(id => ({ id, name: id, public_model: "Alpha", upstream_model: "same", priority: 3,
      revision: 6, enabled: false, protocol: id === "a" ? "anthropic" : "gemini" }))
    const { connection } = await retryRoute({ ...account, deployments: routes }, routes[0])
    expect(connection.deployments.map(d => d.enabled)).toEqual([true, false])
    const failed = await retryRoute(connection, connection.deployments[1])
    expect(failed.results[0].deployments[0].status).toBe("probe_failed")
    expect(network).toHaveBeenCalledTimes(3)
    expect(network.mock.calls.filter(c => c[1].method === "PUT")).toHaveLength(1)
  })

  it("tests every off format of a row and reports a partial result truthfully", async () => {
    const network = fake((path, body) => {
      if (path.endsWith("/probe")) return path.endsWith("a/probe") ? { channel_id: "a", request_id: "pass", revision: 6 } : 502
      return { ...body, revision: Number(body.revision) + 1 }
    })
    const routes = ["a", "b", "c"].map(id => ({ id, name: id, public_model: "Alpha", upstream_model: id === "c" ? "other" : "same",
      priority: 3, revision: 6, enabled: false, protocol: id === "a" ? "anthropic" : "gemini" }))
    const result = await retryRoute({ ...account, deployments: routes }, routes.slice(0, 2))
    expect(result.connection.deployments.map(d => d.enabled)).toEqual([true, false, false])
    expect(result.results).toHaveLength(1)
    expect(result.results[0].deployments.map(d => [d.protocol, d.status])).toEqual([["anthropic", "reenabled"], ["gemini", "probe_failed"]])
    expect(network.mock.calls.filter(c => c[1].method === "PUT")).toHaveLength(1)
  })

  it("reports a passing retest as enabled for a never-enabled route and re-enabled for a paused one", async () => {
    const network = fake((path, body) => {
      if (path.endsWith("/probe")) return { channel_id: path.split("/")[4], request_id: "pass", revision: 6 }
      return { ...body, revision: Number(body.revision) + 1 }
    })
    const owner = (id: string, everEnabled: boolean) => ({ ...account, deployments: [{
      id, name: id, public_model: "Alpha", upstream_model: id, priority: 3, revision: 6, enabled: false,
      protocol: "anthropic", ever_enabled: everEnabled,
    }] })
    // A route whose first test failed was never enabled.
    const fresh = owner("fresh", false)
    expect((await retestModels(fresh, ["fresh"], [])).results[0].deployments[0].status).toBe("enabled")
    expect((await retryRoute(fresh, fresh.deployments[0])).results[0].deployments[0].status).toBe("enabled")
    // A route enabled before and then disabled is re-enabled.
    const paused = owner("paused", true)
    expect((await retestModels(paused, ["paused"], [])).results[0].deployments[0].status).toBe("reenabled")
    expect((await retryRoute(paused, paused.deployments[0])).results[0].deployments[0].status).toBe("reenabled")
    expect(network).toHaveBeenCalledTimes(8)
  })

  it("prices and turns off every route of a row in one account write", async () => {
    const network = fake((_path, body) => ({ ...body, revision: Number(body.revision) + 1 }))
    const routes = ["a", "b", "c"].map(id => ({ id, name: id, public_model: "Alpha", upstream_model: "same", priority: 3,
      revision: 6, enabled: true, protocol: "anthropic" }))
    const owner = { ...account, deployments: routes }
    const rate = { currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 2 }
    await savePrice(owner, routes.slice(0, 2), rate)
    await saveEnabled(owner, routes.slice(0, 2), false)
    const [priced, off] = network.mock.calls.map(c => JSON.parse(c[1].body))
    expect(priced.deployments.map((d: { rate_card?: unknown }) => d.rate_card)).toEqual([rate, rate, undefined])
    expect(off.deployments.map((d: { enabled: boolean }) => d.enabled)).toEqual([false, false, true])
    expect(() => saveEnabled(owner, [], false)).toThrow()
  })

  // An account write empties most settings that it leaves out, and one to an
  // earlier version all of them, so a change of a route sends the saved ones.
  const rate = { currency: "USD", input_microdollars_per_1m: 1, output_microdollars_per_1m: 2 }
  it.each<[string, (owner: Account) => unknown]>([
    ["changes a price", a => savePrice(a, a.deployments[0], rate)],
    ["clears a price", a => savePrice(a, a.deployments[0])],
    ["turns a model off", a => saveEnabled(a, a.deployments.slice(0, 1), false)],
    ["pauses the provider", a => setPaused(a)],
    ["resumes the provider", a => setPaused(a, ["on"])],
    ["tests one model again", a => retryRoute(a, a.deployments[1])],
    ["tests failed models again", a => retestModels(a, ["idle"], [])],
    ["tests staged models", a => testExplicit(a)],
    ["adds a model with a price", a => publish(a, ["new"], new Map([["new", rate]]))],
  ])("keeps every saved setting of the account when it %s", async (_name, act) => {
    const saved = {
      billing_mode: "subscription_quota" as const, cost_factor_bps: 8000, preferred_currency: "CNY",
      default_groups: ["Readers"], proxy: "office", credential_env: "TOLLARCH_CHANNEL_KEY_TEST", icon: "openai", weight: 3, auto_sync: false,
    }
    const routes = [["on", true], ["idle", false]].map(([id, enabled]) => ({ id: String(id), name: String(id), public_model: String(id),
      upstream_model: String(id), priority: 3, revision: 6, enabled: Boolean(enabled), protocol: "anthropic" }))
    const network = fake((path, body) => {
      if (path.endsWith("/probe")) return { channel_id: path.split("/")[4], request_id: "pass", revision: 6 }
      if (!path.endsWith("/publish")) return { ...body, revision: Number(body.revision) + 1 }
      const added = { ...routes[1], id: "new", name: "new", public_model: "new", upstream_model: "new", enabled: body.probe === true }
      return { connection: { ...account, ...saved, revision: Number(body.revision) + 1, deployments: [...routes, added] },
        results: [{ upstream_model: "new", public_model: "new", groups_status: "unchanged", deployments: [{ status: "staged" }] }] }
    })
    await act({ ...account, ...saved, deployments: routes })
    const writes = network.mock.calls.filter(c => c[1].method === "PUT").map(c => JSON.parse(c[1].body))
    expect(writes).toHaveLength(1)
    expect(writes[0]).toMatchObject(saved)
  })

  it("sends no billing setting for an account that has none", async () => {
    const network = fake((_path, body) => ({ ...body, revision: Number(body.revision) + 1 }))
    await setPaused(account)
    const body = JSON.parse(network.mock.calls[0][1].body)
    expect(Object.keys(body).filter(k => /billing|factor|preferred/.test(k))).toEqual([])
  })

  it("reviews only unresolved grants and requires new confirmation after a partial conflict", async () => {
    const models = ["alpha", "beta", "restricted", "failed"]
    const deployments = models.map((name, i) => ({
      id: name, name, public_model: name, upstream_model: name, protocol: "gemini", priority: 0, revision: 1, enabled: i !== 3,
    }))
    const grants = unresolvedGrants({ ...account, default_groups: ["Inherited", "Readers"], deployments },
      deployments.map((d, i) => ({ ...d, groups_status: ["failed", "review", "unchanged", "failed"][i],
        deployments: [{ protocol: d.protocol, status: d.enabled ? "enabled" : "probe_failed" }] })))
    expect(grants.map(item => item.model)).toEqual(["alpha", "beta"])
    let conflict = false
    const network = fake((path, body) => {
      if (!body) return { groups: [conflict ? "Later" : "Existing"], inherited_groups: ["Inherited"], revision: conflict ? 10 : 9 }
      if (path.endsWith("/beta") && !conflict) { conflict = true; return 409 }
      return { groups: body.groups, inherited_groups: ["Inherited"], revision: Number(body.revision) + 1 }
    })
    const reviewed = await reviewGrants(grants)
    expect(reviewed[0].add).toEqual(["Readers"])
    expect(network.mock.calls.every(c => c[1].method === "GET")).toBe(true)
    const partial = await confirmGrants(reviewed)
    expect(partial.map(g => g.status)).toEqual(["applied", "pending"])
    expect(partial[1].error).toMatchObject({ status: 409, requestId: "trace-id" })
    await confirmGrants(partial)
    expect(network).toHaveBeenCalledTimes(4)
    const reloaded = await reviewGrants(partial)
    expect(network.mock.calls[4][0]).toMatch(/model-access\/beta$/)
    expect(reloaded[1].policy?.groups).toEqual(["Later"])
    const completed = await confirmGrants(reloaded)
    expect(completed.every(g => g.status === "applied")).toBe(true)
    expect(network).toHaveBeenCalledTimes(6)
    expect(JSON.parse(network.mock.calls[5][1].body)).toEqual({ revision: 10, groups: ["Later", "Readers"] })
  })

  it("enables only verified explicit routes and never grants a concurrent admin’s restricted name", async () => {
    const models = ["new", "other", "failure", "stale"]
    const network = fake((path, body) => {
      if (path.endsWith("/connections")) return { ...body, deployments: (body.deployments as object[]).map(r => ({ ...r, revision: 1 })), revision: 1 }
      if (path.endsWith("probe")) {
        const i = network.mock.calls.filter(c => c[0].endsWith("/probe")).length
        return i === 3 ? 502 : { channel_id: path.split("/")[4], request_id: "probe-" + i, revision: i === 4 ? 2 : 1 }
      }
      if (path.includes("/model-access/")) return { groups: ["Existing"], inherited_groups: ["Staff"], revision: 9 }
      return { ...body, revision: 2 }
    })
    const saved = await save(undefined, { ...draft, default_groups: ["Staff", "Readers"] }, "test-value", false, { protocol: "anthropic", models })
    expect(saved.deployments.every(r => !r.enabled && r.protocol === "anthropic")).toBe(true)
    const report = await testExplicit(saved)
    expect(report.connection.deployments.map(r => r.enabled)).toEqual([true, true, false, false])
    const writes = network.mock.calls.filter(c => c[1].method === "PUT")
    expect(writes).toHaveLength(1)
    expect(writes[0][0]).toContain("/connections/")
    expect(network.mock.calls.some(([url]) => url.includes("/model-access/"))).toBe(false)
    expect(report.results.map(r => r.groups_status)).toEqual(["review", "review", "skipped", "skipped"])
  })
})
