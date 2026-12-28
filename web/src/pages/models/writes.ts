import { portalJSON } from "@/lib/portal"
import { strings } from "./data"

export const minimumPriority = -2147483648
export const maximumPriority = 2147483647
export const routePath = (id: string) => "/admin/api/channels/" + encodeURIComponent(id)
export const policyPath = (key: string) => "/admin/api/model-access/" + encodeURIComponent(key)

export type Policy = { subscription_stop_groups?: string[]; groups: string[]; inherited_groups: string[]; revision: number }
export function validPolicy(p: Policy) {
  return strings(p?.groups) && strings(p.inherited_groups) && strings(p.subscription_stop_groups ?? []) && Number.isSafeInteger(p.revision) && p.revision >= 0
}

// When a policy changes concurrently, replay only the local checkbox edits
// on the fresh read. The administrator still has to submit that revision.
export function selectedGroups(policy: Policy, edits: ReadonlyMap<string, boolean>) {
  const selected = new Set(policy.groups)
  for (const [group, enabled] of edits) {
    if (policy.inherited_groups.includes(group)) continue
    if (enabled) selected.add(group)
    else selected.delete(group)
  }
  return selected
}

// An explicit grant can also be inherited. Preserve that explicit grant but
// never copy an inherited-only group into the writable policy.
export function policyBody(policy: Policy, checked: Set<string>) {
  const inherited = new Set(policy.inherited_groups)
  const groups = [...checked].filter((name) => !inherited.has(name))
  groups.push(...policy.groups.filter((name) => inherited.has(name)))
  return { groups, revision: policy.revision }
}

export function savePolicy(key: string, policy: Policy, checked: Set<string>) {
  const body = policyBody(policy, checked)
  return portalJSON<Policy>(policyPath(key), {
    method: "PUT", body, validate: (p) => validPolicy(p) && p.revision >= body.revision
      && p.groups.length === body.groups.length && body.groups.every((group) => p.groups.includes(group)),
  })
}
