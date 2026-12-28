import type { en } from "@/i18n/en"

// What a feature test can be about. The gateway records the same names.
export const features = ["tool_call", "vision", "video", "structured_output", "streaming", "disconnect", "reasoning"] as const
export type Feature = typeof features[number]

export const featureKey = (feature: Feature) => (feature === "vision" ? "models.image" : `models.${feature}`) satisfies keyof typeof en
export const isFeature = (name?: string): name is Feature => features.some((f) => f === name)
