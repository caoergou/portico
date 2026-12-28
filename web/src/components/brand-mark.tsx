import { BoxesIcon, CircleDotIcon, CircleIcon, DiamondIcon, HexagonIcon, LayersIcon, SparkleIcon, SquareIcon, TriangleIcon } from "lucide-react"
import catalogMarks from "@/pages/vendors/catalog-marks.json"
import { cn } from "@/lib/utils"

export const BRAND_ICONS = new Set(["deepseek", "openai", "anthropic", "gemini", "qwen", "openrouter"])
export const CATALOG_SPRITES = new Set<string>(catalogMarks)

// 仅对单色暗色 SVG 启用深色模式反色，避免翻转彩色品牌商标。
const DARK_INVERT_PROVIDERS = new Set(["anthropic", "openai", "openrouter"])
const DARK_INVERT_MODELS = new Set(["grok", "kimi"])

export const MARK_SHAPES = {
  circle: CircleIcon,
  square: SquareIcon,
  triangle: TriangleIcon,
  diamond: DiamondIcon,
  hexagon: HexagonIcon,
  ring: CircleDotIcon,
  spark: SparkleIcon,
  layers: LayersIcon,
} as const

export const MARK_COLORS = {
  slate: "text-muted-foreground",
  indigo: "text-primary",
  blue: "text-chart-2",
  teal: "text-chart-3",
  emerald: "text-success",
  amber: "text-warning",
  coral: "text-destructive",
  plum: "text-chart-6",
} as const

type BrandMarkProps = {
  provider?: string
  icon?: string
  sizeClass?: string
  className?: string
}

/** 统一 16px 供应商/自定义形状标志（去除白底贴片，保留 PNG 与语义配色契约）。 */
export function BrandMark(props: BrandMarkProps) {
  return ownMark(props) ?? <BoxesIcon className={cn(props.sizeClass ?? "size-4", "shrink-0 text-muted-foreground", props.className)} aria-hidden />
}

/** The chosen or known mark of a provider, or nothing. A list of providers shows no stand-in, because the same icon on every row names none of them. */
export function ownMark({ provider, icon = "", sizeClass = "size-4", className }: BrandMarkProps) {
  if (icon.length <= 43714 && /^data:image\/png;base64,iVBORw0KGgo[A-Za-z0-9+/]+={0,2}$/.test(icon)) {
    return <img className={cn(sizeClass, "shrink-0 rounded-sm", className)} src={icon} alt="" />
  }
  const parts = icon.split(":")
  const [type, shape, color] = parts
  if (type === "shape" && parts.length === 3 && Object.hasOwn(MARK_SHAPES, shape) && Object.hasOwn(MARK_COLORS, color)) {
    const Icon = MARK_SHAPES[shape as keyof typeof MARK_SHAPES]
    return <Icon className={cn(sizeClass, "shrink-0", MARK_COLORS[color as keyof typeof MARK_COLORS], className)} aria-hidden />
  }
  const id = type === "brand" && parts.length === 2 ? shape : provider
  if (id && BRAND_ICONS.has(id)) {
    return (
      <img
        className={cn(sizeClass, "shrink-0 rounded-sm", DARK_INVERT_PROVIDERS.has(id) && "dark:invert", className)}
        alt=""
        src={"/provider-icons/" + id + ".svg"}
      />
    )
  }
  if (id && CATALOG_SPRITES.has(id)) {
    return (
      <svg aria-hidden className={cn(sizeClass, "shrink-0", className)}>
        <use href={"/provider-icons/catalog/" + id[0] + ".svg#" + id} />
      </svg>
    )
  }
  return null
}

export type ModelArtworkSource = {
  canonical_model_id?: string
  family?: string
  public_model?: string
}

const SPRITE_ALIASES: Record<string, string> = {
  bedrock: "amazon-bedrock",
  amazon: "amazon-bedrock",
  google: "gemini",
  meta: "llama",
  zhipu: "glm",
  zhipuai: "glm",
}

export type ResolvedArtwork =
  | { kind: "img"; src: string; invert?: boolean }
  | { kind: "sprite"; href: string }

/** 解析模型对应品牌图标，优先复用本地高清 SVG，其次回落 catalog-marks 精灵图。 */
export function resolveModelArtwork(s: ModelArtworkSource): ResolvedArtwork | undefined {
  for (const name of [s.canonical_model_id, s.family, s.public_model]) {
    const leaf = name?.toLowerCase().split("/").pop() ?? ""
    const id = leaf.match(/^[a-z]+(?=[.0-9_:-]|$)/)?.[0] ?? ""
    if (id === "mixtral") return { kind: "img", src: "/model-icons/mistral.svg" }
    if (id === "gpt" || /^o[1-9](-|$)/.test(leaf)) return { kind: "img", src: "/provider-icons/openai.svg", invert: true }
    if (id === "deepseek" || id === "gemini") return { kind: "img", src: "/provider-icons/" + id + ".svg" }
    if (["claude", "qwen", "gemma", "mistral", "kimi", "llama", "grok", "glm"].includes(id)) {
      return { kind: "img", src: "/model-icons/" + id + ".svg", invert: DARK_INVERT_MODELS.has(id) }
    }
  }
  for (const name of [s.family, s.canonical_model_id, s.public_model]) {
    if (!name || name.includes("..")) continue
    const lower = name.toLowerCase().trim()
    const segments = lower.includes("/") ? lower.split("/") : [lower]
    for (const seg of segments) {
      const token = seg.replace(/[^a-z0-9-]+.*$/, "")
      if (!/^[a-z0-9-]+$/.test(token)) continue
      const mapped = SPRITE_ALIASES[token] ?? token
      if (CATALOG_SPRITES.has(mapped)) {
        return { kind: "sprite", href: `/provider-icons/catalog/${mapped[0]}.svg#${mapped}` }
      }
      if (BRAND_ICONS.has(mapped)) {
        return { kind: "img", src: `/provider-icons/${mapped}.svg`, invert: DARK_INVERT_PROVIDERS.has(mapped) }
      }
    }
  }
  return undefined
}

/** 统一 16px 模型商标图标。 */
export function ModelBrandMark({ model, className }: { model: ModelArtworkSource; className?: string }) {
  const art = resolveModelArtwork(model)
  if (!art) return <BoxesIcon className={cn("size-4 shrink-0 text-muted-foreground", className)} aria-hidden />
  if (art.kind === "sprite") {
    return (
      <svg aria-hidden className={cn("size-4 shrink-0", className)}>
        <use href={art.href} />
      </svg>
    )
  }
  return <img alt="" width="16" height="16" src={art.src} className={cn("size-4 shrink-0", art.invert && "dark:invert", className)} />
}
