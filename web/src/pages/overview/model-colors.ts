// Model colours follow the model's own name, not its place in the filtered
// list, so reordering or switching the measure keeps a model's colour.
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
