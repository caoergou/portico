import { demoMessage, originMismatch, originRefusal, PortalError, responseError, portalFetch, requestId } from "@/lib/portal"
import { validSupplier } from "../models/suppliers"
import { validVerdict } from "../status/health"
import { accountRates, accountWrite, addressConflict, defaultRate, randomID, validModel, type Draft } from "./account"
import { ACCOUNTS, MAX_SELECTION, accountPath, type Account, type Directory, type Form, type Model, type Outcome, type Probe, type Published, type Rate, type Route, type Snapshot } from "./contract"

export const validCard = (item: Model) => typeof item.id === "string" && !!item.id && (!item.name || typeof item.name === "string")
export const validSnapshot = (s: Snapshot) => Array.isArray(s.upstream) && s.upstream.every(validCard)
export const validAccount = (a: Account) =>
  typeof a.id === "string" && !!a.id && typeof a.name === "string" && typeof a.base_url === "string" &&
  Number.isSafeInteger(a.revision) && a.revision > 0 && Array.isArray(a.deployments) &&
  a.deployments.every(d => !!d.id && !!d.public_model && !!d.upstream_model && Number.isSafeInteger(d.revision) &&
    (d.ever_enabled === undefined || typeof d.ever_enabled === "boolean")) &&
  (a.default_groups === null || Array.isArray(a.default_groups)) && (!a.sync_state || validSnapshot(a.sync_state))

export const validDirectory = (data: Directory) =>
  Array.isArray(data.presets) && data.presets.every(p => !!p.id && !!p.name && Array.isArray(p.deployments)) &&
  Array.isArray(data.groups) && Array.isArray(data.protocols) && !!data.channel_status && Array.isArray(data.proxy_profiles) &&
  (data.suppliers ?? []).every(validSupplier) && (data.health_verdict === undefined || validVerdict(data.health_verdict)) &&
  (data.credential_encryption === undefined || typeof data.credential_encryption === "boolean")

export class BlockedAddress extends PortalError {}
export class RateLimited extends PortalError {}
export class AlreadyAdded extends Error {}

// The ordinary request helper deliberately discards error bodies. Only these
// specific, public error codes carry actionable directory guidance.
export async function directoryPost<T>(path: string, options: {
  body: unknown; validate: (value: T) => boolean; signal?: AbortSignal
}): Promise<T> {
  const response = await portalFetch(path, {
    method: "POST", signal: options.signal, body: JSON.stringify(options.body),
    headers: { Accept: "application/json", "Content-Type": "application/json" },
  })
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  const data = await response.json().catch(() => null)
  if (response.status === 409 && path.endsWith("/publish")) throw new AccountSaveError(response.status, id, data?.error)
  if (!response.ok && data?.error?.type === "egress_address_blocked") throw new BlockedAddress(response.status, id)
  if (!response.ok && data?.error?.type === "provider_rate_limited") throw new RateLimited(response.status, id)
  try {
    if (response.ok && options.validate(data)) return data
  } catch { /* malformed response */ }
  throw responseError(response)
}

export function sync(account: Account) {
  return directoryPost<{ sync_state: Snapshot; diff: { truncated: boolean } }>(accountPath(account.id) + "/sync", {
    body: {}, validate: r => validSnapshot(r.sync_state) && typeof r.diff.truncated === "boolean",
  })
}

function nativePublish(account: Account, models: string[], probe: boolean, baseModels?: ReadonlyMap<string, string>, groups?: string[]) {
  if (!models.length || models.length > MAX_SELECTION || !models.every(validModel)) throw new Error()
  const payloadModels = models.map(id => {
    const bm = baseModels?.get(id)?.trim()
    return bm ? { upstream_model: id, base_model: bm } : id
  })
  return directoryPost<Published>(accountPath(account.id) + "/publish", {
    body: { revision: account.revision, models: payloadModels, groups: groups ?? "inherit", probe },
    validate: r => r.connection.id === account.id && validAccount(r.connection) && Array.isArray(r.results) &&
      models.every(id => r.results.some(m => m.upstream_model === id && Array.isArray(m.deployments))) &&
      r.results.every(row => Array.isArray(row.deployments) && row.deployments.every(d => typeof d.status === "string")),
  })
}

type Current = () => boolean
function checkWrite(current?: Current) {
  if (current && !current()) throw new AccountSaveError(0, "")
}

export function publish(account: Account, models: string[], prices = new Map<string, Rate>(), current?: Current, baseModels?: ReadonlyMap<string, string>, groups?: string[]) {
  checkWrite(current)
  if (!models.length || models.length > MAX_SELECTION || !models.every(validModel)) throw new Error()
  const priced = models.filter(id => prices.has(id))
  if (!priced.length) return nativePublish(account, models, true, baseModels, groups)
  return publishWithPrices(account, models, priced, accountRates(prices, defaultRate(account)), current, baseModels, groups)
}

// Expand protocols on the server and set prices while routes are disabled.
// Pre-staging forfeits automatic new-name grants, so ask for explicit review.
async function publishWithPrices(account: Account, models: string[], priced: string[], prices: Map<string, Rate>, current?: Current, baseModels?: ReadonlyMap<string, string>, groups?: string[]) {
  if (account.deployments.some(d => priced.includes(d.upstream_model))) throw new AlreadyAdded()
  const { connection } = await nativePublish(account, priced, false, baseModels, groups)
  const routes = connection.deployments.map(route => {
    if (!priced.includes(route.upstream_model)) return route
    if (route.enabled) throw new Error()
    return { ...route, rate_card: prices.get(route.upstream_model) }
  })
  if (!priced.every(id => routes.some(route => route.upstream_model === id))) throw new Error()
  checkWrite(current)
  const updated = await saveRoutes(connection, routes)
  checkWrite(current)
  const final = await nativePublish(updated, models, true, baseModels, groups)
  for (const item of final.results) {
    if (!priced.includes(item.upstream_model)) continue
    const passed = item.deployments.some(d => d.status === "enabled" || d.status === "reenabled")
    // The staging publish above created these routes disabled only to set their
    // prices. The probe publish sees them as existing disabled routes and calls
    // them re-enabled; for the administrator this is their first enable.
    for (const deployment of item.deployments) {
      if (deployment.status === "reenabled") deployment.status = "enabled"
    }
    if (passed && item.groups_status === "unchanged" && (groups ?? final.connection.default_groups)?.length) item.groups_status = "review"
  }
  return final
}

// Without a price, the routes return to the account or catalog price. All routes
// of one provider row change in one account write: it succeeds or fails whole.
export function savePrice(account: Account, route: Route | Route[], price?: Rate) {
  const routes = Array.isArray(route) ? route : [route]
  if (!routes.length || !routes.every(r => account.deployments.includes(r))) throw new Error()
  return saveRoutes(account, account.deployments.map(d => !routes.includes(d) ? d
    : price ? { ...d, rate_card: price } : { ...d, rate_card: undefined, clear_rate_card: true }))
}

// Turn every route of one provider row on or off in one account write.
export function saveEnabled(account: Account, routes: Route[], enabled: boolean) {
  if (!routes.length || !routes.every(r => account.deployments.includes(r))) throw new Error()
  return saveRoutes(account, account.deployments.map(d => routes.includes(d) ? { ...d, enabled } : d))
}

export function publicAlias(id: string) {
  const name = id.replaceAll("/", ":").replace(/[^A-Za-z0-9._:-]+/g, "-").replace(/^[^A-Za-z0-9]+/, "")
  return name.length <= 128 ? name : ""
}

function explicitRoutes(models: string[], protocol: string, prices?: Map<string, Rate>, baseModels?: ReadonlyMap<string, string>) {
  return models.map(id => {
    const alias = publicAlias(id)
    const bm = baseModels?.get(id)?.trim()
    return {
      id: randomID(), name: [...id].slice(0, 120).join(""), public_model: alias || "model-" + randomID(),
      protocol, upstream_model: id, ...(bm ? { base_model: bm } : {}), rate_card: prices?.get(id), enabled: false, priority: 0, revision: 0,
    }
  })
}

export function stageSubscription(id: string, draft: Draft, key: string, targets: Map<string, string>, protocol: string, preset?: { id: string; activation: number }) {
  if (addressConflict(draft.base_url, undefined, draft.provider, protocol) || draft.billing_mode !== "subscription_quota") throw new Error()
  const routes = explicitRoutes([...targets.keys()], protocol).map(d => ({ ...d, public_model: targets.get(d.upstream_model)! }))
  const body = { ...accountWrite(undefined, draft, key, false, routes), id, prepare_subscription: true,
    subscription_preset: preset ? { id: preset.id, activation: preset.activation } : undefined }
  return persist(undefined, body)
}

export function save(saved: Account | undefined, draft: Draft, secret: string, reseal = false, custom?: { protocol: string; models: string[]; prices?: Map<string, Rate>; baseModels?: ReadonlyMap<string, string> }, form?: Form) {
  if (addressConflict(draft.base_url, saved, draft.provider, custom?.protocol)) throw new Error()
  const body = accountWrite(saved, draft, secret, reseal, undefined, form)
  // Metadata edits retain all route revisions. Omitting unchanged cards lets
  // the gateway preserve the stored rates, including additional price fields.
  if (saved) body.deployments = saved.deployments.map(d => ({ ...d, rate_card: undefined }))
  // A native publish grants only new public names. Keep normal accounts empty
  // until publish. Explicit protocols for custom endpoints need staging first.
  if (custom && !saved) body.deployments = explicitRoutes(custom.models, custom.protocol, accountRates(custom.prices ?? new Map(), draft.rate_card), custom.baseModels)
  return persist(saved, body)
}

type Hint = { code?: unknown; message?: unknown; next_step?: unknown }

export class AccountSaveError extends PortalError {
  readonly rejected: boolean
  readonly messageKey: ReturnType<typeof rejection> | "vendors.unconfirmed"
  constructor(status: number, id: string, error?: Hint) {
    super(status, /^[a-zA-Z0-9._-]{1,128}$/.test(id) ? id : "", "", demoMessage(error?.code) ? String(error?.code) : "")
    this.rejected = !!demoMessage(error?.code) || status === 400 || status === 409 || status === 413
    this.messageKey = this.rejected ? rejection(status, error) : "vendors.unconfirmed"
  }
}

// The account API has no distinct code for these hints. Match the gateway's
// fixed phrases, never retain or display its free text or model identifier.
function rejection(status: number, error?: Hint) {
  const reason = demoMessage(error?.code)
  if (reason) return reason
  if (status === 413) return "vendors.tooLarge"
  const hints = [error?.message, error?.next_step]
  if (status === 400) {
    if (hints.includes("Configure credential encryption before saving an API key.") ||
        hints.includes("Configure credential encryption before resealing.")) return "vendors.encryption"
    if (hints.includes("Configure SQLite state store before saving upstream API keys.")) return "vendors.storage"
    if (hints.includes("public_model conflicts with an existing model; choose another name.")) return "vendors.modelInUse"
    return "vendors.invalid"
  }
  const message = error?.message
  if (message === "channel conflict: subscription draft needs an independent model name") return "vendors.startConflict"
  if (typeof message === "string" &&
      ((message.startsWith('channel conflict: model "') && message.endsWith('" conflicts with a model slot')) ||
       (message.startsWith('channel conflict: provider-qualified model "') &&
        message.endsWith('" conflicts with a configured static plugin model; choose another provider ID or public model'))))
    return "vendors.modelInUse"
  return "portal.conflict"
}

async function persist(saved: Account | undefined, body: ReturnType<typeof accountWrite> & { prepare_subscription?: boolean }): Promise<Account> {
  const response = await portalFetch(saved ? accountPath(saved.id) : ACCOUNTS, {
    method: saved ? "PUT" : "POST", body: JSON.stringify(body),
    headers: { Accept: "application/json", "Content-Type": "application/json" },
  }).catch(() => { throw new AccountSaveError(0, "") })
  const refusal = originRefusal(response)
  if (refusal) throw refusal
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  const data = await response.json().catch(() => null)
  if (!response.ok) throw new AccountSaveError(response.status, id, data?.error)
  try {
    if (data?.id === body.id && validAccount(data) && data.revision > body.revision) return data
  } catch { /* A malformed receipt does not establish whether the account was saved. */ }
  throw new AccountSaveError(response.status, id)
}

async function probe(route: Route): Promise<Probe> {
  try {
    const response = await portalFetch("/admin/api/channels/" + encodeURIComponent(route.id) + "/probe", {
      method: "POST", body: "{}",
      headers: { Accept: "application/json", "Content-Type": "application/json" },
    })
    const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
    const data = await response.json().catch(() => null)
    if (response.ok && data?.channel_id === route.id && data?.revision === route.revision && !!data?.request_id) {
      return { protocol: route.protocol, status: "enabled", request_id: String(data.request_id) }
    }
    if (demoMessage(data?.error?.code) || originRefusal(response)) throw responseError(response)
    const status = Number.isSafeInteger(data?.http_status) ? { http_status: data.http_status as number } : {}
    const reqID = typeof data?.request_id === "string" && data.request_id ? data.request_id : id
    const blocked = data?.error?.type === "egress_address_blocked"
    return {
      protocol: route.protocol, status: "probe_failed", request_id: reqID, ...status,
      ...(blocked ? { error: { type: "egress_address_blocked" } } : {}),
    }
  } catch (error) {
    if (originMismatch(error) || (error instanceof PortalError && demoMessage(error.code))) throw error
    return { protocol: route.protocol, status: "probe_failed", request_id: requestId(error) }
  }
}

export function saveRoutes(account: Account, deployments: Route[], prepareSubscription = false) {
  // Route-only operations keep the original address. In particular, allow
  // an operator to pause an account with a pre-existing path mismatch.
  const body = accountWrite(account, {
    name: account.name, provider: account.provider, base_url: account.base_url, proxy: account.proxy ?? "",
    credential_env: account.credential_env ?? "", icon: account.icon ?? "", auto_sync: account.auto_sync,
    default_groups: account.default_groups ?? [], weight: account.weight ?? 1,
    // The gateway keeps a billing setting that is left out, but a replica of an
    // earlier version erases it.
    billing_mode: account.billing_mode, cost_factor_bps: account.cost_factor_bps ?? undefined, preferred_currency: account.preferred_currency,
  }, "", false, deployments)
  return persist(account, prepareSubscription ? { ...body, prepare_subscription: true } : body)
}

// Pause changes only enabled rows. Its undo targets the IDs changed by this
// action and uses the response revisions. Never enable a previously idle row.
export async function setPaused(account: Account, restore?: string[]) {
  const active = account.deployments.filter(d => d.enabled).map(d => d.id)
  const deployments = account.deployments.map(d => ({ ...d, enabled: restore?.includes(d.id) ?? false }))
  const updated = await saveRoutes(account, deployments)
  return { updated, prior: active }
}

// Probes and activation are different requests. Keep all probe IDs if the
// activation write conflicts or has an unknown outcome. Neither case grants
// access, retries probes, or claims that a passing route is now enabled.
async function activate(account: Account, deployments: Route[], results: Outcome[]): Promise<Published> {
  if (!results.some(r => r.deployments.some(d => d.status === "enabled" || d.status === "reenabled")))
    return { connection: account, results }
  try {
    return { connection: await saveRoutes(account, deployments), results }
  } catch (activationError) {
    const status = activationError instanceof PortalError && activationError.status === 409 ? "activation_conflict" : "activation_unknown"
    return { connection: account, activationError, results: results.map(row => ({
      ...row, groups_status: "skipped",
      deployments: row.deployments.map(p => p.status === "probe_failed" ? p : { ...p, status }),
    })) }
  }
}

// A route the gateway reports as never enabled is enabled for the first time.
// Older gateways do not send ever_enabled and keep their re-enabled wording.
const enabledStatus = (route: Route) => route.ever_enabled === false ? "enabled" : "reenabled"

// Test the disabled routes of one provider row and enable those that pass, without
// touching other rows or changing grants. Each API format reports its own result,
// so a row where only some formats pass says so.
export async function retryRoute(account: Account, route: Route | Route[], current?: Current): Promise<Published> {
  checkWrite(current)
  const routes = Array.isArray(route) ? route : [route]
  if (!routes.length || routes.some(r => r.enabled || !account.deployments.includes(r))) throw new Error()
  const results = new Map<Route, Probe>()
  for (const r of routes) {
    results.set(r, await probe(r))
    checkWrite(current)
  }
  const deployments = account.deployments.map(d => results.has(d) ? { ...d, enabled: results.get(d)!.status === "enabled" } : d)
  return activate(account, deployments, [{ public_model: routes[0].public_model, upstream_model: routes[0].upstream_model,
    groups_status: "unchanged", deployments: routes.map(r => {
      const result = results.get(r)!
      return { ...result, status: result.status === "enabled" ? enabledStatus(r) : result.status }
    }) }])
}

// Four paid tests at a time.
async function probeAll(routes: Route[], current?: Current) {
  const probes: Probe[] = []
  for (let i = 0; i < routes.length; i += 4) {
    checkWrite(current)
    probes.push(...await Promise.all(routes.slice(i, i + 4).map(probe)))
  }
  checkWrite(current)
  return probes
}

// Test the disabled routes of the named models again and enable those that pass.
// Their public names exist by now, so granting access stays a user decision.
export async function retestModels(account: Account, models: string[], desired: string[], current?: Current): Promise<Published> {
  const routes = account.deployments.filter(d => !d.enabled && models.includes(d.upstream_model))
  if (!routes.length) throw new Error()
  const probes = await probeAll(routes, current)
  const passed = new Set(routes.filter((_, i) => probes[i].status === "enabled"))
  const results = [...new Set(routes.map(r => r.upstream_model))].map((id): Outcome => {
    const own = routes.filter(r => r.upstream_model === id)
    return { public_model: own[0].public_model, upstream_model: id,
      groups_status: desired.length && own.some(r => passed.has(r)) ? "review" : "unchanged",
      deployments: own.map(r => {
        const result = probes[routes.indexOf(r)]
        return result.status === "enabled" ? { ...result, status: enabledStatus(r) } : result
      }) }
  })
  return activate(account, account.deployments.map(d => passed.has(d) ? { ...d, enabled: true } : d), results)
}

// Custom endpoints can request a single native protocol other than Chat.
// Batch publish cannot create those routes. Probe the staged rows, then save
// only passing rows against the same account and child revisions.
export async function testExplicit(account: Account, current?: Current): Promise<Published> {
  const staged = account.deployments
  const probes = await probeAll(staged, current)
  const deployments = staged.map((d, i) => ({ ...d, enabled: probes[i].status === "enabled" }))
  // Only native publish can atomically decide which names are new. An admin
  // may have created or restricted any alias while this drawer was open.
  // Make all grant changes for explicitly staged routes user decisions.
  const results: Outcome[] = deployments.map((d, i) => ({
    public_model: d.public_model, upstream_model: d.upstream_model,
    groups_status: d.enabled && account.default_groups?.length ? "review" : "skipped", deployments: [probes[i]],
  }))
  return activate(account, deployments, results)
}
