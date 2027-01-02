import type { Model, Summary } from "./data"
import type { Slot } from "./slot-data"

export function isModelAvailable(model?: Model): boolean {
  return Boolean(model && model.s?.status !== "disabled")
}

// What the gateway says about a target. Undefined means that nobody could ask.
export type TargetState = { targetAvailable?: boolean; unpricedEffect?: string; missingRate?: string }
export const targetState = (s?: Pick<Summary, "status" | "unpriced_effect" | "missing_rate">): TargetState =>
  ({ targetAvailable: !!s && s.status !== "disabled", unpricedEffect: s?.unpriced_effect, missingRate: s?.missing_rate })

export function usableTargets(models: Model[], slotNames: Set<string>): string[] {
  return models.filter(m => !slotNames.has(m.key) && isModelAvailable(m)).map(m => m.key)
}

export function allTargets(models: Model[], slotNames: Set<string>): string[] {
  return models.filter(m => !slotNames.has(m.key)).map(m => m.key)
}

export function pickDefaultTarget(models: Model[], slotNames: Set<string>): string {
  return usableTargets(models, slotNames)[0] ?? ""
}

export function findExactSlot(slots: Slot[], name: string): Slot | undefined {
  return slots.find(s => s.name === name)
}

// Filter existing fixed model names strictly against their full name.
// Never merge or deduplicate distinct names such as "coding" and "tollarch/coding".
export function filterFullSlotNames(slots: Slot[], query: string): Slot[] {
  const q = query.trim().toLowerCase()
  if (!q) return slots
  return slots.filter(s => s.name.toLowerCase().includes(q))
}

export function computePreservedFallbacks(existing: Slot | undefined, nextPrimary: string, editedFallbacks?: string[]): string[] {
  const base = editedFallbacks ?? existing?.fallback_models ?? []
  const seen = new Set<string>([nextPrimary])
  const out: string[] = []
  for (const key of base) {
    if (!key || seen.has(key)) continue
    seen.add(key)
    out.push(key)
  }
  return out
}

export type SlotChangePreview = {
  name: string
  isCreate: boolean
  previousPrimary?: string
  nextPrimary: string
  preservedFallbacks: string[]
  revision: number
  subscriptionImpact?: "review" | "remove"
} & TargetState

export function subscriptionImpact(current: string[], proposed: string[], subscriptionModels?: string[]): SlotChangePreview["subscriptionImpact"] {
  const usesPlan = (model: string) => subscriptionModels?.includes(model)
  if (proposed.some(usesPlan)) return "review"
  if (current.some(usesPlan)) return "remove"
}

export function buildSlotChangePreview({
  name,
  existing,
  nextPrimary,
  fallbacks,
  subscriptionModels,
  targetAvailable,
  unpricedEffect,
  missingRate,
}: {
  name: string
  existing?: Slot
  nextPrimary: string
  fallbacks?: string[]
  subscriptionModels?: string[]
} & TargetState): SlotChangePreview {
  const preservedFallbacks = computePreservedFallbacks(existing, nextPrimary, fallbacks)
  const current = existing ? [existing.primary_model, ...existing.fallback_models ?? []] : []
  return {
    name,
    isCreate: !existing,
    previousPrimary: existing?.primary_model,
    nextPrimary,
    preservedFallbacks,
    subscriptionImpact: subscriptionImpact(current, [nextPrimary, ...preservedFallbacks], subscriptionModels),
    revision: existing?.revision ?? 0,
    targetAvailable,
    unpricedEffect,
    missingRate,
  }
}
