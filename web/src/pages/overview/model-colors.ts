// Model colors follow a range-wide model list ordered by the range's spend and
// calls, so switching the measure or requester keeps each model's color and
// both overview charts agree. The palette has six colors; models after the
// sixth reuse the palette in order. A date-range change that changes the set or
// order of models in the range can move a model to another color.
import { isModel, modelName } from "./overview-data"

export const MODEL_COLORS = [
  "var(--chart-1)",
  "var(--chart-2)",
  "var(--chart-3)",
  "var(--chart-4)",
  "var(--chart-5)",
  "var(--chart-6)",
] as const
export const MODEL_DOTS = [
  "bg-chart-1",
  "bg-chart-2",
  "bg-chart-3",
  "bg-chart-4",
  "bg-chart-5",
  "bg-chart-6",
] as const
export const OTHER_COLOR = "var(--chart-other)"
export const OTHER_DOT = "bg-chart-other"

export type ModelColor = { color: string; dot: string }

export function orderedModelColors(models: readonly string[]): Map<string, ModelColor> {
  return new Map([...new Set(models)].map((model, i) => [model, {
    color: MODEL_COLORS[i % MODEL_COLORS.length],
    dot: MODEL_DOTS[i % MODEL_DOTS.length],
  }]))
}

export function modelColors(models: readonly string[]): Map<string, ModelColor> {
  const sorted = [...new Set(models)].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  return orderedModelColors(sorted)
}

// Every model seen in the range by either chart, so both charts share one
// mapping even when a measure folds a different model into "Other". The order
// follows the whole range, not the current measure or requester filter.
export function overviewModels(days: readonly { by_capability?: Record<string, number> }[], flows: readonly { model: string; calls?: number; usd?: number }[]): string[] {
  const spend = new Map<string, number>()
  const calls = new Map<string, number>()
  const add = (map: Map<string, number>, key: string, amount: number) => map.set(key, (map.get(key) ?? 0) + (Number.isFinite(amount) ? amount : 0))
  for (const day of days) {
    for (const [capability, usd] of Object.entries(day.by_capability ?? {})) {
      if (isModel(capability)) add(spend, modelName(capability), usd)
    }
  }
  for (const flow of flows) {
    if (!flow.model) continue
    add(spend, flow.model, flow.usd ?? 0)
    add(calls, flow.model, flow.calls ?? 0)
  }
  return [...new Set([...spend.keys(), ...calls.keys()])].sort((a, b) =>
    (spend.get(b) ?? 0) - (spend.get(a) ?? 0) || (calls.get(b) ?? 0) - (calls.get(a) ?? 0) || (a < b ? -1 : a > b ? 1 : 0))
}
