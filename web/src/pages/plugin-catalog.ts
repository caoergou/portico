export const types = {
  provider: "plugins.provider", tool: "plugins.tool", model: "plugins.model",
  skill: "plugins.skill", mcp: "plugins.mcp", sandbox: "plugins.sandbox",
} as const
type Plugin = { id: string; name: string; kind: keyof typeof types; subtype?: "subscription" }
type Offer = Plugin & {
  publisher: string; version: string; digest: string; aliases?: string[] | null
  terms: string; reviewed: string; origin: string; package: string; entry_id: string; contract: number
  vendor: string; product: string; regions: string[]
  capabilities: {
    "usage.read"?: { driver: "local-report-v1"; source: "api" | "export" }
    inference?: { driver: "host-preset"; preset: string }
  }
  host_preset?: { plan: string; protocol: string; endpoint: string }
}
type Installation = Omit<Plugin, "id" | "kind"> & {
  kind: Plugin["kind"] | "subscription"
  digest: string; origin: string; version: string; enabled: boolean
  publisher?: string; permission?: "inference" | "usage.read"; activation?: number
  declaration?: Pick<Offer, "vendor" | "product" | "terms" | "reviewed" | "regions" | "capabilities">
}
type Impact = { preview: string; connections: { id: string; name: string; approval: number }[] }
export type Catalog = {
  demo?: boolean
  dependencies?: Record<string, Impact>
  revision: number; unavailable: boolean; installed: Record<string, Installation>; managed: Plugin[]
  bindings: Record<string, number>; catalog: {
    configured: boolean; load_error?: string; unreadable?: number; bad_signature?: number; rejected: number; offers: Offer[]
  }
}
export type Change = { preview?: string; previous?: string; action: "replace" | "install" | "remove" | "enable" | "disable"; plugin: string; digest: string; origin?: string; acknowledge_risk?: boolean }
export type Entry = Plugin & { installed?: Installation; impact?: Impact; offer?: Offer; replacement?: Offer; fromFile?: boolean }

function validPermission(o: Offer) {
  if (!o.capabilities || Object.keys(o.capabilities).length !== 1) return false
  const read = o.capabilities["usage.read"]
  if (read) return !o.host_preset && read.driver === "local-report-v1" && ["api", "export"].includes(read.source)
  const call = o.capabilities.inference
  const host = o.host_preset
  return call?.driver === "host-preset" && !!call.preset && !!host?.plan && !!host.protocol &&
    host.plan.startsWith(o.vendor + "/") && /^https:\/\/[^/?#@]+\/[^?#]*$/.test(host.endpoint)
}

export function validCatalog(d: Catalog) {
  return Number.isSafeInteger(d.revision) && d.revision >= 0 && !!d.installed && !!d.bindings &&
    Object.entries(d.installed).every(([id, pin]) => {
      if (pin.permission !== "inference") return true
      const impact = d.dependencies?.[id]
      return !!impact && /^[a-f0-9]{64}$/.test(impact.preview) && Array.isArray(impact.connections) &&
        impact.connections.every(c => typeof c?.id === "string" && typeof c.name === "string" && Number.isSafeInteger(c.approval)) &&
        Number.isSafeInteger(pin.activation) && (pin.activation ?? 0) > 0
    }) &&
    Array.isArray(d.managed) && Array.isArray(d.catalog?.offers) &&
    d.catalog.offers.every(o => o.kind === "provider" && o.subtype === "subscription" && o.contract === 1 &&
      validPermission(o) && !!o.vendor && !!o.product && Array.isArray(o.regions) &&
      o.terms.toLowerCase().startsWith("https://") && !!o.package && !!o.entry_id && o.id === o.package + "." + o.entry_id &&
      /^[a-f0-9]{64}$/.test(o.digest) && /^[a-f0-9]{64}$/.test(o.origin) && !!o.name)
}

export function inventory(d: Catalog): Entry[] {
  const verified = new Map(d.catalog.offers.map(o => [o.id, o]))
  const staged = [...new Set([...Object.keys(d.installed), ...verified.keys()])]
  return [
    ...staged.map(id => {
      const installed = Object.hasOwn(d.installed, id) ? d.installed[id] : undefined
      const offer = verified.get(id)
      const entry = installed ?? offer!
      // Legacy readers have a subscription kind and cannot match a signed offer.
      const legacy = installed?.kind === "subscription"
      const { name } = entry
      const kind = legacy ? "provider" : entry.kind as Plugin["kind"]
      const subtype = legacy ? "subscription" : entry.subtype
      const matches = !installed || (offer && installed.digest === offer.digest && installed.origin === offer.origin &&
        installed.kind === offer.kind && installed.subtype === offer.subtype)
      const replacement = installed && offer && installed.declaration && installed.digest !== offer.digest &&
        installed.origin === offer.origin && installed.publisher === offer.publisher && installed.kind === offer.kind &&
        installed.subtype === offer.subtype && installed.declaration.vendor === offer.vendor &&
        installed.declaration.product === offer.product && installed.permission === (offer.host_preset ? "inference" : "usage.read")
        ? offer : undefined
      return { id, name, kind, subtype, installed, impact: d.dependencies?.[id], replacement, offer: matches ? offer : undefined }
    }),
    ...d.managed.map(p => ({ ...p, fromFile: true })),
  ]
}

export function pluginFilter(search: string) {
  const params = new URLSearchParams(search)
  const value = params.get("kind") ?? ""
  const kind = Object.hasOwn(types, value) ? value : ""
  return { kind, subtype: kind === "provider" && params.get("subtype") === "subscription" ? "subscription" : "" }
}

export function pluginMatches(row: Entry, filter: ReturnType<typeof pluginFilter>, query: string, kind: string, subtype: string) {
  if ((filter.kind && row.kind !== filter.kind) || (filter.subtype && row.subtype !== filter.subtype)) return false
  const o = row.offer ?? row.replacement
  const term = query.trim().toLowerCase()
  return [row.name, row.id, kind, subtype, o?.publisher, o?.vendor, o?.product, ...(o?.regions ?? []), ...(o?.aliases ?? [])]
    .some(s => s?.toLowerCase().includes(term))
}

export function selectedPreset(data: Catalog, search: string, plan?: { id: string; base: string }) {
  const params = new URLSearchParams(search)
  if (!plan || params.getAll("plugin").length !== 1 || params.getAll("activation").length !== 1) return
  const row = inventory(data).find(e => e.id === params.get("plugin") && !e.fromFile)
  const host = row?.offer?.host_preset
  const pin = row?.installed
  if (!host || !pin?.enabled || pin.permission !== "inference" || !pin.activation ||
    String(pin.activation) !== params.get("activation") || host.plan !== plan.id || host.endpoint !== plan.base) return
  return { id: row.id, name: row.name, activation: pin.activation, version: pin.version }
}
