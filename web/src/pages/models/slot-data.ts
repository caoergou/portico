import { PortalError, responseError, portalFetch, portalJSON } from "@/lib/portal"

export const slotsPath = "/admin/api/slots"
type Binding = { primary_model: string; fallback_models?: string[] }
export type Slot = Binding & { name: string; revision: number; review_supported?: true; previous?: Required<Binding> }

function validTargets({ primary_model, fallback_models = [] }: Binding, names?: Set<string>) {
  if (!Array.isArray(fallback_models)) return false
  const keys = [primary_model, ...fallback_models]
  return new Set(keys).size === keys.length && keys.every(key =>
    typeof key === "string" && !!key && key.trim() === key && !names?.has(key))
}

type SlotDirectory = { slots: Slot[]; subscription_models?: string[] }

export function validSlots(data: SlotDirectory) {
  const subscriptions = data?.subscription_models
  if (subscriptions !== undefined && (!Array.isArray(subscriptions) ||
    !subscriptions.every(name => typeof name === "string" && name.trim()))) return false
  if (!Array.isArray(data?.slots)) return false
  const names = new Set(data.slots.map(s => s?.name))
  return names.size === data.slots.length && data.slots.every(s => typeof s?.name === "string" && !!s.name &&
    Number.isSafeInteger(s.revision) && s.revision > 0 && (s.review_supported === undefined || s.review_supported === true) && validTargets(s, names) &&
    // A historical model may no longer exist. Its usability needs a fresh review.
    (s.previous === undefined || s.review_supported === true && Array.isArray(s.previous?.fallback_models) && validTargets(s.previous)))
}

export const loadSlots = () => portalJSON<SlotDirectory>(slotsPath, { validate: validSlots })

export function sameFallbacks(list: string[] = [], expected: string[] = []) {
  return Array.isArray(list) && list.length === expected.length && list.every((key, i) => key === expected[i])
}

const categories = ["alias", "static", "managed", "qualified"] as const
export class NameConflict extends PortalError {
  readonly conflicts: (typeof categories[number])[]
  constructor(id: string, details: unknown) {
    super(409, id)
    this.conflicts = categories.filter(key => Array.isArray(details) && details.includes(key))
  }
}

export async function saveSlot(name: string, revision: number, target: string | null, fallbacks?: string[], proof?: { token: string; rollback?: true; acknowledged?: string[] }) {
  const fallback_models = target === null ? undefined : fallbacks
  const response = await portalFetch(slotsPath, {
    method: target === null ? "DELETE" : "PUT", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, revision, primary_model: target ?? undefined, fallback_models,
      review_token: proof?.token, rollback: proof?.rollback, acknowledged_checks: proof?.acknowledged }),
  })
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  const result = await response.json().catch(() => null)
  if (response.status === 409 && result?.error?.code === "slot_name_conflict") {
    throw new NameConflict(id, result.error.conflicts)
  }
  if (!response.ok || result?.name !== name || result.primary_model !== (target ?? "") ||
    !sameFallbacks(result.fallback_models, fallback_models) ||
    !Number.isSafeInteger(result.revision) || result.revision <= revision) {
    throw responseError(response)
  }
  return result as Slot
}
