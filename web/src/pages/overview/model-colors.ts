// Model colors follow the model's own name within one range-wide model list,
// so reordering by a filter or switching the measure keeps a model's color.
// The palette has six colors, so a date-range change that adds or removes a
// model can shift the colors of names sorted after it.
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

export function modelColors(models: readonly string[]): Map<string, ModelColor> {
  const sorted = [...new Set(models)].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
  return new Map(sorted.map((model, i) => [model, {
    color: MODEL_COLORS[i] ?? OTHER_COLOR,
    dot: MODEL_DOTS[i] ?? OTHER_DOT,
  }]))
}

// Every model seen in the range by either chart, so both charts share one
// mapping even when a measure folds a different model into "Other".
export function overviewModels(days: readonly { by_capability?: Record<string, number> }[], flows: readonly { model: string }[]): string[] {
  const names = new Set<string>()
  for (const day of days) {
    for (const capability of Object.keys(day.by_capability ?? {})) {
      if (isModel(capability)) names.add(modelName(capability))
    }
  }
  for (const flow of flows) {
    if (flow.model) names.add(flow.model)
  }
  return [...names]
}
