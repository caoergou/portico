import { portalJSON } from "@/lib/portal"
import { PAGE_SIZE, type Account, type Outcome } from "./contract"

type Policy = { revision: number; groups: string[]; inherited_groups: string[] }
export type Grant = {
  model: string; desired: string[]; policy?: Policy; add?: string[]
  error?: unknown; status: "pending" | "ready" | "applied" | "unchanged"
}

const strings = (value: string[]) => Array.isArray(value) && value.every(g => typeof g === "string")
const valid = (p: Policy) => Number.isSafeInteger(p.revision) && p.revision >= 0 && strings(p.groups) && strings(p.inherited_groups)

export function unresolvedGrants(account: Account | undefined, rows: Outcome[], desired = account?.default_groups) {
  const intents = new Map<string, Grant>()
  if (!account || !desired?.length) return []
  for (const row of rows) {
    const model = row.public_model
    if (row.groups_status !== "failed" && row.groups_status !== "review") continue
    if (!row.deployments.some(d => d.status === "enabled" || d.status === "reenabled")) continue
    if (!account.deployments.some(d => d.enabled && d.public_model === model && d.upstream_model === row.upstream_model)) continue
    intents.set(model, { model, desired, status: "pending" })
  }
  return Array.from(intents.values())
}

// Read fresh revisions on every explicit review, including after conflicts.
// A review never writes. Confirmation only adds the grants shown to the user.
export async function reviewGrants(items: Grant[], signal?: AbortSignal): Promise<Grant[]> {
  const next = items.slice()
  let count = 0
  for (const [i, item] of items.entries()) {
    if (item.status !== "pending" || signal?.aborted) continue
    if (++count > PAGE_SIZE) break
    const { model, desired } = item
    try {
      const policy = await portalJSON<Policy>("/admin/api/model-access/" + encodeURIComponent(model), { signal, validate: valid })
      const add = desired.filter(g => !policy.groups.includes(g) && !policy.inherited_groups.includes(g))
      next[i] = { model, desired, policy, add, status: add.length ? "ready" : "unchanged" }
    } catch (error) {
      next[i] = { model, desired, error, status: "pending" }
    }
  }
  return next
}

export async function confirmGrants(items: Grant[], signal?: AbortSignal): Promise<Grant[]> {
  const next = items.slice()
  for (const [i, item] of items.entries()) {
    const { model, desired, policy, add } = item
    if (item.status !== "ready" || !policy || !add?.length || signal?.aborted) continue
    const groups = [...new Set([...policy.groups, ...add])]
    try {
      const result = await portalJSON<Policy>("/admin/api/model-access/" + encodeURIComponent(model), {
        method: "PUT", signal, body: { revision: policy.revision, groups },
        validate: p => valid(p) && p.revision > policy.revision && groups.every(g => p.groups.includes(g)),
      })
      next[i] = { model, desired, policy: result, status: "applied" }
    } catch (error) {
      next[i] = { model, desired, error, status: "pending" }
    }
  }
  return next
}
