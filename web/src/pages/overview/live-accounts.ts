import type { Account, LiveStats, Routes, RouteStatus } from "./overview-data"

export type LiveDirectory = { routes?: Routes | null; accounts?: Account[] | null }
export type Catalog = { capabilities?: { plugin: string; provider?: string; name?: string }[] }
type Identity = { name: string; status?: RouteStatus }

function identities({ routes, accounts }: LiveDirectory) {
  const names = new Map<string, Identity>()
  const owners = new Map<string, string>()
  for (const account of accounts ?? []) {
    names.set(account.id, { name: account.name })
    for (const item of account.deployments ?? []) {
      owners.set(item.id, account.id)
      names.set("deployment:" + item.id, { name: account.name, status: routes?.channel_status?.[item.id] })
    }
  }
  for (const item of routes?.channels ?? []) {
    const status = routes?.channel_status?.[item.id]
    const owner = status?.connection_id || item.connection_id || owners.get(item.id)
    const name = (owner && names.get(owner)?.name) || item.name || item.model || "—"
    const identity = { name, status }
    names.set("deployment:" + item.id, identity)
    // Stats can be attributed to either an account or an individual route.
    if (!names.has(item.id)) names.set(item.id, identity)
    if (owner && (!names.get(owner)?.status || status?.state === "ready")) names.set(owner, identity)
  }
  return names
}

export function hasCoolingPlugin(stats: LiveStats) {
  return Array.isArray(stats.upstreams) && stats.upstreams.some(row =>
    typeof row?.upstream_id === "string" && row.upstream_id.startsWith("plugin:") && (row.cooldown_remaining_seconds ?? 0) > 0)
}

export function liveAccounts(stats: LiveStats, received: number, directory: LiveDirectory, catalog?: Catalog) {
  const names = identities(directory)
  if (Array.isArray(catalog?.capabilities)) {
    for (const cap of catalog.capabilities) {
      if (typeof cap?.plugin !== "string") continue
      const name = cap.provider || cap.name
      const id = "plugin:" + cap.plugin
      if (name && typeof name === "string" && !names.has(id)) names.set(id, { name })
    }
  }
  return (Array.isArray(stats.upstreams) ? stats.upstreams : []).flatMap(row => {
    const id = row?.upstream_id
    if (typeof id !== "string" || !id) return []
    const target = names.get(id)
    const name = target?.name || id.replace(/^(plugin|deployment):/, "") || "—"
    const raw = row.cooldown_remaining_seconds
    const seconds = raw !== null && Number.isSafeInteger(raw) && raw >= 0 ? raw : null
    if (seconds === 0 && target?.status?.state === "cooldown") return []
    const state = seconds ? "cooldown" : target?.status?.state
    if (!state || state === "ready") return []
    // The snapshot covers a rolling hour. Its end can predate receipt, so
    // anchor the remaining seconds to receipt and never move that deadline on a tick.
    const recorded = Date.parse(target?.status?.cooldown_until ?? "")
    const estimate = seconds ? received + seconds * 1000 : NaN
    // The live endpoint reports the maximum for an account. A route in
    // the older directory can expire sooner or belong to a different peer.
    const until = recorded > received && (seconds === null ||
      (id.startsWith("deployment:") && Math.abs(recorded - estimate) <= 1000)) ? recorded : estimate
    return [{
      id, name, state,
      until: state === "cooldown" && Number.isFinite(new Date(until).getTime()) ? until : null,
      seconds: state === "cooldown" ? seconds : null,
    }]
  })
}
